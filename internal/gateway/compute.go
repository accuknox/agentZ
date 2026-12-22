package gateway

import (
	"cmp"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"text/template"
	"time"

	"github.com/hashicorp/golang-lru/v2/simplelru"
	"github.com/prometheus/common/model"
	"golang.org/x/sync/errgroup"
	"k8s.io/apimachinery/pkg/types"

	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

type computeRange struct {
	intervals     int
	step, refresh int64 // seconds
}

// volumeLookback bounds, in seconds, how long a sleeping agent's last volume reading is carried.
const volumeLookback = 7 * 24 * 60 * 60

var computeRanges = map[gatewayapi.GetAgentComputeParamsRange]computeRange{
	gatewayapi.N1h:  {intervals: 120, step: 30, refresh: 30},
	gatewayapi.N6h:  {intervals: 180, step: 120, refresh: 30},
	gatewayapi.N12h: {intervals: 144, step: 300, refresh: 60},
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
	httpURL := err == nil && (u.Scheme == "http" || u.Scheme == "https")
	if !httpURL || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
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
		unavailable := apiutil.NewError(http.StatusServiceUnavailable, "metrics_unavailable", "Compute metrics are temporarily unavailable.", err)
		apiutil.WriteError(w, r, unavailable)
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
	read.points, read.err = c.load(context.WithoutCancel(ctx), a, w, key.end)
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

//go:embed compute.promql.tmpl
var computePromQL string

var computeTemplate = template.Must(template.New("compute").Parse(computePromQL))

type computeQueryData struct {
	Namespace         string
	Deployment        string
	Claim             string
	PodPattern        string
	ReplicaSetPattern string
	Step              int64
	TerminationWindow int64
	Lookback          int64
}

func computeQueries(namespace, name string, step, lookback int64) (usage, volume string, err error) {
	replicaSet := regexp.QuoteMeta(name) + "-[a-z0-9]{1,10}"
	data := computeQueryData{
		Namespace:         strconv.Quote(namespace),
		Deployment:        strconv.Quote(name),
		Claim:             strconv.Quote(name + "-nix"),
		PodPattern:        strconv.Quote(replicaSet + "-[a-z0-9]{5}"),
		ReplicaSetPattern: strconv.Quote(replicaSet),
		Step:              step,
		TerminationWindow: 2 * step,
		Lookback:          lookback,
	}
	var query strings.Builder
	query.Grow(4096)
	if err := computeTemplate.Execute(&query, data); err != nil {
		return "", "", fmt.Errorf("render compute query: %w", err)
	}
	usage = query.String()
	query.Reset()
	if err := computeTemplate.ExecuteTemplate(&query, "volume", data); err != nil {
		return "", "", fmt.Errorf("render volume query: %w", err)
	}
	return usage, query.String(), nil
}

func (c *computeClient) load(ctx context.Context, a *agentzv1alpha1.Agent, w computeRange, end int64) ([]gatewayapi.AgentComputePoint, error) {
	points := make([]gatewayapi.AgentComputePoint, w.intervals)
	start := end - int64(w.intervals-1)*w.step
	for i := range points {
		points[i].At = start + int64(i)*w.step
	}
	// A range selector reads the entire preceding interval, including across name reuse.
	first := start
	created := a.CreationTimestamp.Unix()
	for first <= end && first-w.step < created {
		first += w.step
	}
	if first > end {
		return points, nil
	}
	usage, volume, err := computeQueries(a.Namespace, a.Name, w.step, min(first-created, volumeLookback))
	if err != nil {
		return nil, err
	}
	var seed, matrix model.Matrix
	group, groupCtx := errgroup.WithContext(ctx)
	read := func(result *model.Matrix, query string, until int64) {
		group.Go(func() (err error) {
			*result, err = c.queryRange(groupCtx, url.Values{
				"query":   {query},
				"start":   {strconv.FormatInt(first, 10)},
				"end":     {strconv.FormatInt(until, 10)},
				"step":    {strconv.FormatInt(w.step, 10)},
				"timeout": {"5s"},
			})
			return err
		})
	}
	read(&seed, volume, first)
	read(&matrix, usage, end)
	if err := group.Wait(); err != nil {
		return nil, err
	}
	// A reading in the first bucket replaces the volume seed.
	for _, series := range slices.Concat(seed, matrix) {
		field := series.Metric["field"]
		for _, sample := range series.Values {
			at := sample.Timestamp.Unix()
			v := float64(sample.Value)
			if at < first || at > end {
				continue
			}
			if math.IsNaN(v) || math.IsInf(v, 0) {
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
	// Volume usage persists while no pod mounts the claim to report it.
	var disk, capacity *float64
	for i := (first - start) / w.step; i < int64(len(points)); i++ {
		p := &points[i]
		disk, capacity = cmp.Or(p.Disk, disk), cmp.Or(p.Capacity, capacity)
		p.Disk, p.Capacity = disk, capacity
	}
	return points, nil
}

type prometheusResponse struct {
	Status string
	Data   prometheusRange
}

type prometheusRange struct {
	ResultType string
	Result     model.Matrix
}

func (c *computeClient) queryRange(ctx context.Context, form url.Values) (model.Matrix, error) {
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
		return nil, fmt.Errorf("query Prometheus: %s", res.Status)
	}
	var response prometheusResponse
	if err := json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&response); err != nil {
		return nil, err
	}
	if response.Status != "success" || response.Data.ResultType != "matrix" {
		return nil, errors.New("invalid Prometheus range response")
	}
	return response.Data.Result, nil
}
