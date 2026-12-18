package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hashicorp/golang-lru/v2/simplelru"
	"github.com/prometheus/common/model"
	"k8s.io/apimachinery/pkg/types"

	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

type computeRange struct {
	intervals     int
	step, refresh int64 // seconds
}

var computeRanges = map[gatewayapi.GetAgentComputeParamsRange]computeRange{
	gatewayapi.N1h:  {intervals: 120, step: 30, refresh: 30},
	gatewayapi.N6h:  {intervals: 180, step: 120, refresh: 30},
	gatewayapi.N24h: {intervals: 144, step: 600, refresh: 60},
}

type computeKey struct {
	agent  types.UID
	window computeRange
	end    int64
}

type computeRead struct {
	done   chan struct{}
	points []gatewayapi.AgentComputePoint
	err    error
}

type computeClient struct {
	endpoint string
	http     *http.Client
	mu       sync.Mutex
	cache    *simplelru.LRU[computeKey, *computeRead]
}

func newComputeClient(base string) (*computeClient, error) {
	if base == "" {
		return nil, nil
	}
	u, err := url.Parse(base)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("invalid Prometheus service URL")
	}
	cache, err := simplelru.NewLRU[computeKey, *computeRead](256, nil)
	if err != nil {
		return nil, err
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	transport.MaxConnsPerHost = 8
	transport.MaxIdleConnsPerHost = 8
	return &computeClient{
		endpoint: u.JoinPath("api/v1/query_range").String(),
		cache:    cache,
		http: &http.Client{
			Transport:     transport,
			Timeout:       5 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}, nil
}

// GetAgentCompute reads the workspace authorized by requireAgentBoundAccess without waking the agent.
func (s *Service) GetAgentCompute(w http.ResponseWriter, r *http.Request, name string, params gatewayapi.GetAgentComputeParams) {
	ctx := r.Context()
	auth, ok := requestAuthState(ctx)
	if !ok || auth.claims == nil || auth.tenantNamespace == "" {
		apiutil.WriteError(w, r, apiutil.Forbidden("workspace access required", nil))
		return
	}
	if s.compute == nil {
		apiutil.WriteError(w, r, apiutil.NotFound("compute monitoring is disabled", nil))
		return
	}
	window, ok := computeRanges[params.Range]
	if !ok {
		apiutil.WriteError(w, r, apiutil.BadRequest("unsupported compute range", errBadRequest))
		return
	}
	var agent agentzv1alpha1.Agent
	key := types.NamespacedName{Namespace: auth.tenantNamespace, Name: name}
	if err := s.kube.authorityReader().Get(ctx, key, &agent); err != nil {
		apiutil.WriteError(w, r, mapKubeHTTPError("get agent", err))
		return
	}
	points, err := s.compute.points(ctx, &agent, window, time.Now().Unix())
	if err != nil {
		apiutil.WriteError(w, r, apiutil.NewError(http.StatusServiceUnavailable, "metrics_unavailable", "Compute metrics are temporarily unavailable.", err))
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	apiutil.WriteJSON(w, http.StatusOK, gatewayapi.AgentCompute{Status: agentStatus(&agent), Points: points})
}

func (c *computeClient) points(ctx context.Context, a *agentzv1alpha1.Agent, w computeRange, now int64) ([]gatewayapi.AgentComputePoint, error) {
	key := computeKey{a.UID, w, now - now%w.refresh}
	c.mu.Lock()
	if read, ok := c.cache.Get(key); ok {
		c.mu.Unlock()
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-read.done:
			return read.points, read.err
		}
	}
	read := &computeRead{done: make(chan struct{})}
	c.cache.Add(key, read)
	c.mu.Unlock()

	// The first viewer can leave while others still need this bounded read.
	read.points, read.err = c.query(context.WithoutCancel(ctx), a, w, key.end)
	if read.err != nil {
		c.mu.Lock()
		if current, _ := c.cache.Peek(key); current == read {
			c.cache.Remove(key)
		}
		c.mu.Unlock()
	}
	close(read.done)
	return read.points, read.err
}

func computeQuery(namespace, name string, step int64) string {
	// A Deployment adds the ReplicaSet hash and the pod suffix. The owner check
	// excludes unrelated jobs and steps even when they share the Agent label.
	pod := fmt.Sprintf(`namespace=%q,pod=~%q`, namespace, name+"-[a-z0-9]{1,10}-[a-z0-9]{5}")
	owner := fmt.Sprintf(`%s,owner_kind="ReplicaSet",owner_name=~%q`, pod, name+"-[a-z0-9]{1,10}")
	sleep := fmt.Sprintf(`namespace=%q,deployment=%q,label_agentz_accuknox_com_asleep="true"`, namespace, name)
	claim := fmt.Sprintf("namespace=%q,persistentvolumeclaim=%q", namespace, name+"-nix")
	bucket := fmt.Sprintf("[%ds]", step)
	field := func(key, expr string) string {
		return fmt.Sprintf(`label_replace(%s, "field", "%s", "", "")`, expr, key)
	}
	// The pod cgroup has no image or container. The pause container owns the network interface.
	group := pod + `,container="",image=""`
	network := pod + `,interface!="lo"`
	rate := func(metric, filter string) string {
		return "rate(" + metric + "{" + filter + "}" + bucket + ")"
	}
	last := func(metric, filter string) string {
		return "last_over_time(" + metric + "{" + filter + "}" + bucket + ")"
	}
	// KSM may first report a termination in the following bucket.
	terminated := last("kube_pod_container_status_last_terminated_timestamp", pod) + " > time() - " + strconv.FormatInt(2*step, 10)
	reason := last("kube_pod_container_status_last_terminated_reason", pod+`,reason="OOMKilled"`)
	owned := func(fields ...string) string {
		return "(" + strings.Join(fields, " or ") + ") and on(pod) " + last("kube_pod_owner", owner)
	}
	rates := owned(
		field("cpu", rate("container_cpu_usage_seconds_total", group)),
		field("received", rate("container_network_receive_bytes_total", network)),
		field("sent", rate("container_network_transmit_bytes_total", network)),
	)
	gauges := owned(
		field("memory", "max_over_time(container_memory_working_set_bytes{"+group+"}"+bucket+")"),
		field("cpu_limit", last("kube_pod_resource_limit", pod+`,resource="cpu"`)+" > 0"),
		field("memory_limit", last("kube_pod_resource_limit", pod+`,resource="memory"`)+" > 0"),
	)
	events := owned(
		field("terminated", terminated),
		field("restart", "(increase(kube_pod_container_status_restarts_total{"+pod+"}"+bucket+") > 0) unless on(pod,container) ("+terminated+")"),
		field("oom", "("+terminated+") and on(pod,container) ("+reason+" == 1)"),
	)
	// A claim can move between kubelets. Keep the series with the newest sample.
	volume := func(metric string) string {
		selector := "kubelet_volume_stats_" + metric + "_bytes{" + claim + "}"
		newest := fmt.Sprintf("topk(1, max_over_time(timestamp(%s)[%ds:15s]))", selector, step)
		return "max(last_over_time(" + selector + bucket + ") and " + newest + ")"
	}
	return strings.Join([]string{
		"sum by(field) (" + rates + ")",
		"max by(field) (" + gauges + ")",
		"(" + events + ")",
		field("sleeping", "max("+last("kube_deployment_labels", sleep)+")"),
		field("disk", volume("used")),
		field("capacity", volume("capacity")),
	}, " or ")
}

func (c *computeClient) query(ctx context.Context, a *agentzv1alpha1.Agent, w computeRange, end int64) ([]gatewayapi.AgentComputePoint, error) {
	points := make([]gatewayapi.AgentComputePoint, w.intervals)
	start := end - int64(w.intervals-1)*w.step
	for i := range points {
		points[i].At = start + int64(i)*w.step
	}
	// A range selector reads the entire preceding interval, including across name reuse.
	first := start
	for first <= end && first-w.step < a.CreationTimestamp.Unix() {
		first += w.step
	}
	if first > end {
		return points, nil
	}
	form := url.Values{
		"query":   {computeQuery(a.Namespace, a.Name, w.step)},
		"start":   {strconv.FormatInt(first, 10)},
		"end":     {strconv.FormatInt(end, 10)},
		"step":    {strconv.FormatInt(w.step, 10)},
		"timeout": {"5s"},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	res, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("Prometheus returned %s", res.Status)
	}
	var response struct {
		Status string
		Data   struct {
			ResultType string
			Result     model.Matrix
		}
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&response); err != nil {
		return nil, err
	}
	if response.Status != "success" || response.Data.ResultType != "matrix" {
		return nil, errors.New("invalid Prometheus range response")
	}
	for _, series := range response.Data.Result {
		field := series.Metric["field"]
		for _, sample := range series.Values {
			at := sample.Timestamp.Unix()
			v := float64(sample.Value)
			if at < first || at > end || math.IsNaN(v) || math.IsInf(v, 0) {
				continue
			}
			if field == "terminated" || field == "oom" {
				event := int64(v)
				if event <= first-w.step || event > end {
					continue
				}
				at = end - (end-event)/w.step*w.step
			}
			p := &points[(at-start)/w.step]
			switch field {
			case "cpu":
				p.Cpu = &v
			case "cpu_limit":
				p.CpuLimit = &v
			case "memory":
				p.Memory = &v
			case "memory_limit":
				p.MemoryLimit = &v
			case "received":
				p.Received = &v
			case "sent":
				p.Sent = &v
			case "disk":
				p.Disk = &v
			case "capacity":
				p.Capacity = &v
			case "restart", "terminated":
				p.Restart = new(true)
			case "oom":
				p.Oom = new(true)
			case "sleeping":
				p.Sleeping = new(true)
			}
		}
	}
	return points, nil
}
