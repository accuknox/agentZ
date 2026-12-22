package gateway

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// TestAgentCompute exercises access checks and history across a sleeping agent's lifetime.
func TestAgentCompute(t *testing.T) {
	agent := hibernatingAgent(agentzv1alpha1.ReasonAsleep)
	agent.CreationTimestamp = metav1.NewTime(time.Now().Add(-40 * time.Minute))
	upstream := newReadinessUpstream(t)
	svc, queries, _ := readinessService(t, upstream, agent)
	router := gatewayapi.HandlerWithOptions(svc, gatewayapi.ChiServerOptions{
		Middlewares: []gatewayapi.MiddlewareFunc{sandboxTestAuth, requireAgentBoundAccess(svc)},
	})
	call := func(window string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, "/api/agent/agent/compute?range="+window, nil)
		r.Header.Set("X-AgentZ-Workspace-ID", testWorkspaceID)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		return w
	}
	if w := call("1h"); w.Code != 404 {
		t.Fatalf("disabled: %d %s", w.Code, w.Body)
	}
	var hits, served atomic.Int32
	var down atomic.Bool
	down.Store(true)
	lookbacks := regexp.MustCompile(`\[(\d+)s(?::1m)?\]`)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if down.Load() {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		served.Add(1)
		query := r.FormValue("query")
		if !strings.Contains(query, `namespace="`+testWorkspaceNS+`"`) {
			t.Errorf("missing workspace scope in %s", query)
		}
		if !strings.Contains(query, `persistentvolumeclaim="agent-nix"`) {
			t.Errorf("missing agent volume scope in %s", query)
		}
		start, _ := strconv.ParseInt(r.FormValue("start"), 10, 64)
		end, _ := strconv.ParseInt(r.FormValue("end"), 10, 64)
		step, _ := strconv.ParseInt(r.FormValue("step"), 10, 64)
		if start-step < agent.CreationTimestamp.Unix() {
			t.Error("read earlier agent's metrics")
		}
		if !strings.Contains(query, "container_cpu_usage_seconds_total") {
			for _, match := range lookbacks.FindAllStringSubmatch(query, -1) {
				lookback, _ := strconv.ParseInt(match[1], 10, 64)
				if start-lookback < agent.CreationTimestamp.Unix() {
					t.Errorf("volume seed reads before creation: %s", match[0])
				}
			}
			fmt.Fprintf(w, `{"status":"success","data":{"resultType":"matrix","result":[
				{"metric":{"field":"disk"},"values":[[%d,"5"]]}
			]}}`, start)
			return
		}
		fmt.Fprintf(w, `{"status":"success","data":{"resultType":"matrix","result":[
			{"metric":{"field":"cpu"},"values":[[%d,"0"],[%d,"NaN"],[%d,"0.3"]]},
			{"metric":{"field":"sleeping"},"values":[[%d,"1"]]},
			{"metric":{"field":"oom"},"values":[[%d,"%d"]]},
			{"metric":{"field":"disk"},"values":[[%d,"7"]]}
		]}}`, start, end-step, end, end-2*step, end, end-step, end-step)
	}))
	defer server.Close()
	var err error
	svc.compute, err = newComputeClient(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	if w := call("7d"); w.Code != 400 || hits.Load() != 0 {
		t.Fatalf("unsupported range: %d %s", w.Code, w.Body)
	}
	if w := call("1h"); w.Code != 503 {
		t.Fatalf("unavailable: %d %s", w.Code, w.Body)
	}
	down.Store(false)
	for window, count := range map[string]int{"1h": 120, "6h": 180, "12h": 144, "24h": 144} {
		w := call(window)
		var body gatewayapi.AgentCompute
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if w.Code != http.StatusOK || len(body.Points) != count || body.Status != gatewayapi.SLEEPING {
			t.Fatalf("%s: %d %s", window, w.Code, w.Body)
		}
		last := body.Points[count-1]
		if last.Cpu == nil || *last.Cpu != 0.3 || last.Disk == nil || *last.Disk != 7 || last.Sleeping != nil {
			t.Fatalf("%s: unexpected latest sample %+v", window, last)
		}
		previous := body.Points[count-2]
		duration, err := time.ParseDuration(window)
		if err != nil || (last.At-previous.At)*int64(count) != int64(duration.Seconds()) {
			t.Fatalf("%s: unexpected compute interval", window)
		}
		if previous.Oom == nil || !*previous.Oom || previous.Cpu != nil {
			t.Fatalf("%s: expected delayed OOM and missing CPU, got %+v", window, previous)
		}
		if asleep := body.Points[count-3].Sleeping; asleep == nil || !*asleep {
			t.Fatalf("%s: missing sleep interval", window)
		}
		disk := body.Points[count-3].Disk
		if disk == nil || *disk != 5 || body.Points[0].Disk != nil {
			t.Fatalf("%s: disk not carried from its last reading after creation", window)
		}
		zero := slices.ContainsFunc(body.Points, func(p gatewayapi.AgentComputePoint) bool {
			return p.Cpu != nil && *p.Cpu == 0
		})
		if !zero {
			t.Fatalf("%s: zero usage lost", window)
		}
	}
	queries.permissions = nil
	if w := call("1h"); w.Code != 403 {
		t.Fatalf("revoked permission: %d %s", w.Code, w.Body)
	}
	if served.Load() != 8 || upstream.hits.Load() != 0 {
		t.Fatalf("prometheus calls %d, agent calls %d", served.Load(), upstream.hits.Load())
	}
}

// TestComputeSharedReads checks that only viewers of the same agent and refresh interval share a read.
func TestComputeSharedReads(t *testing.T) {
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		fmt.Fprint(w, `{"status":"success","data":{"resultType":"matrix","result":[]}}`)
	}))
	defer server.Close()
	c, err := newComputeClient(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	a := readinessAgent(agentzv1alpha1.ConditionTypeReady)
	read := func(now int64) {
		if _, err := c.points(t.Context(), a, computeRanges[gatewayapi.N1h], now); err != nil {
			t.Error(err)
		}
	}
	var viewers sync.WaitGroup
	for i := range 25 {
		viewers.Go(func() { read(3600 + int64(i)) })
	}
	viewers.Wait()
	// Each read queries usage and the volume seed.
	if hits.Load() != 2 {
		t.Fatalf("concurrent viewers made %d queries", hits.Load())
	}
	read(3630)
	a.UID = "replacement"
	read(3630)
	if hits.Load() != 6 {
		t.Fatalf("refresh and replacement should each make a new query, got %d total", hits.Load())
	}
}
