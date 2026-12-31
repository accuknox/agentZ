package observer

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tidwall/gjson"
	tracev1 "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/proto"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/accuknox/agentz/internal/link/linkpb"
	observerdb "github.com/accuknox/agentz/internal/observer/db"
	"github.com/accuknox/agentz/internal/runtime/runtimepb"
	api "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

type testCluster struct {
	*worker
	kube      client.Client
	namespace string
	dir       string
	stop      context.CancelFunc
	stopped   chan struct{}
}

const testCapacity = 64 << 20

func newTestCluster(t *testing.T) *testCluster {
	t.Helper()
	id := uuid.NewString()
	c := &testCluster{
		namespace: api.ScopeNamespace(api.ResourceScopeWorkspace, "ws-"+id),
		dir:       t.TempDir(),
	}
	scheme := runtime.NewScheme()
	if err := errors.Join(api.AddToScheme(scheme), metav1.AddMetaToScheme(scheme)); err != nil {
		t.Fatal(err)
	}
	c.kube = fake.NewClientBuilder().WithScheme(scheme).WithObjects(
		&api.Installation{
			ObjectMeta: metav1.ObjectMeta{Name: api.InstallationName},
			Spec: api.InstallationSpec{
				Identity: &api.InstallationIdentity{
					OrganizationID: "org-" + id,
					InstallationID: id,
				},
			},
		},
		&api.Agent{
			ObjectMeta: metav1.ObjectMeta{
				Name:              "agent",
				Namespace:         c.namespace,
				UID:               "uid-1",
				CreationTimestamp: metav1.NewTime(time.Now().Add(-time.Hour).Truncate(time.Second)),
			},
		},
	).Build()
	c.start(t, testCapacity)
	t.Cleanup(c.kill)
	return c
}

// start runs the observer on the cluster's volume.
func (c *testCluster) start(t *testing.T, capacity int64) {
	t.Helper()
	store, err := openArchive(t.Context(), c.dir, capacity)
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(context.Background())
	c.stop, c.stopped = stop, make(chan struct{})
	go func() {
		defer close(c.stopped)
		store.run(ctx)
	}()
	c.worker = &worker{archive: store, retention: 24 * time.Hour, cached: c.kube, live: c.kube}
}

func (c *testCluster) kill() {
	c.stop()
	<-c.stopped
	c.archive.close()
}

func (c *testCluster) next(t *testing.T) *linkpb.ObservationBatch {
	t.Helper()
	batch, err := c.archive.next(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return batch
}

func randomID(n int) []byte {
	id := make([]byte, n)
	_, _ = rand.Read(id)
	return id
}

func intAttr(key string, value int64) *commonpb.KeyValue {
	return &commonpb.KeyValue{
		Key:   key,
		Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_IntValue{IntValue: value}},
	}
}

func request(service string, resource []*commonpb.KeyValue, spans ...*tracepb.Span) *tracev1.ExportTraceServiceRequest {
	return &tracev1.ExportTraceServiceRequest{
		ResourceSpans: []*tracepb.ResourceSpans{{
			Resource: &resourcepb.Resource{
				Attributes: append(resource, stringAttr("service.name", service)),
			},
			ScopeSpans: []*tracepb.ScopeSpans{{Spans: spans}},
		}},
	}
}

func spanAt(at time.Time, attrs ...*commonpb.KeyValue) *tracepb.Span {
	return &tracepb.Span{
		TraceId:           randomID(16),
		SpanId:            randomID(8),
		Kind:              tracepb.Span_SPAN_KIND_SERVER,
		Name:              "span",
		StartTimeUnixNano: uint64(at.UnixNano()),
		EndTimeUnixNano:   uint64(at.Add(time.Second).UnixNano()),
		Attributes:        attrs,
	}
}

// modelCall is a native agent's model span with a prompt of its own.
func (c *testCluster) modelCall(prompt string) *tracev1.ExportTraceServiceRequest {
	encoded, _ := json.Marshal([]map[string]string{{"role": "user", "content": prompt}})
	resource := []*commonpb.KeyValue{
		stringAttr(attrAgentZAgentName, "agent"),
		stringAttr(attrAgentZAgentUID, "uid-1"),
		stringAttr(attrAgentZTenantNamespace, c.namespace),
	}
	return request("opencode", resource, spanAt(
		time.Now(),
		stringAttr(attrSpanKind, "LLM"),
		stringAttr(attrSessionID, "session"),
		stringAttr(attrLLMModelName, "model"),
		intAttr(attrLLMTokenPrompt, 7),
		intAttr(attrLLMTokenCompletion, 3),
		stringAttr(attrLLMInputMessages, string(encoded)),
		stringAttr(attrLLMOutputMessages, `[{"content":"private answer"}]`),
	))
}

func (c *testCluster) mustExport(t *testing.T, req *tracev1.ExportTraceServiceRequest, app bool) {
	t.Helper()
	rejected, err := c.export(t.Context(), req, app)
	if err != nil || rejected != 0 {
		t.Fatalf("export rejected %d: %v", rejected, err)
	}
}

func onlySpan(req *tracev1.ExportTraceServiceRequest) *tracepb.Span {
	return req.ResourceSpans[0].ScopeSpans[0].Spans[0]
}

func (c *testCluster) stored(t *testing.T, owner string, span *tracepb.Span) (*runtimepb.ObservationDetail, error) {
	t.Helper()
	return c.archive.detail(t.Context(), detailKey{
		namespace: c.namespace,
		kind:      kindTrace,
		traceID:   span.TraceId,
		spanID:    span.SpanId,
		start:     unixNano(span.StartTimeUnixNano),
	}, owner)
}

type projectionCase struct {
	req *tracev1.ExportTraceServiceRequest
	app bool
}

// TestProjectionIndexesWhatHostedDoes normalizes spans before and after content
// is removed from them. Only the content may differ.
func TestProjectionIndexesWhatHostedDoes(t *testing.T) {
	t.Parallel()
	const secret = "private content"
	app := func(kind string, attrs ...*commonpb.KeyValue) []*commonpb.KeyValue {
		names := []string{
			"organization_id", "workspace_id", "client_id", "app_name", "grant_id", "user_id",
			"resource_namespace", "resource_name", "resource_uid", "target_id", "tenant_namespace",
		}
		for _, name := range names {
			attrs = append(attrs, stringAttr("agentz."+name, "v-"+name))
		}
		return append(attrs, stringAttr("agentz.resource_kind", kind))
	}
	native := []*commonpb.KeyValue{
		stringAttr(attrAgentZAgentName, "agent"),
		stringAttr(attrAgentZAgentUID, "uid"),
		stringAttr(attrAgentZTenantNamespace, "ns"),
		stringAttr(attrSessionID, "s"),
	}
	evaluations := `[{"phase":"request","guard":"webhook","action":"allow"},{"phase":"request","guard":"webhook","action":"reject","agentz":{"inspected":["` + secret + `"]}}]`
	tests := map[string]projectionCase{
		"model": {
			req: request("opencode", native, spanAt(
				time.Now(),
				stringAttr(attrSpanKind, "LLM"),
				stringAttr(attrLLMModelName, "m"),
				intAttr(attrLLMTokenPrompt, 5),
				intAttr(attrLLMTokenCacheRead, 2),
				stringAttr(attrLLMFinishReason, "stop"),
				stringAttr(attrLLMInputMessages, `[{"content":"`+secret+`"}]`),
				stringAttr("custom", secret),
			)),
		},
		"failed tool": {
			req: request("opencode", native, spanAt(
				time.Now(),
				stringAttr(attrSpanKind, "TOOL"),
				stringAttr(attrMCPToolName, "search"),
				stringAttr(attrMCPConnectionName, "docs"),
				stringAttr(attrToolParameters, `{"q":"`+secret+`"}`),
				stringAttr(attrOutputValue, `{"isError":true,"content":"`+secret+`"}`),
			)),
		},
		"tool error": {
			req: request("opencode", native, spanAt(
				time.Now(),
				stringAttr(attrSpanKind, "TOOL"),
				stringAttr(attrMCPToolName, "search"),
				stringAttr(attrMCPConnectionName, "docs"),
				stringAttr(attrToolError, `"`+secret+`"`),
			)),
		},
		"guardrail": {
			app: true,
			req: request("agentz-inference-gateway", nil, spanAt(
				time.Now(),
				stringAttr(attrAgentZTenantNamespace, "ns"),
				stringAttr(attrAgentZAgentName, "agent"),
				stringAttr(attrGuardrailEvaluations, evaluations),
				stringAttr(attrGuardrailRequest, `{"messages":"`+secret+`"}`),
			)),
		},
		"app model": {
			app: true,
			req: request("agentz-oauth-gateway", nil, spanAt(time.Now(), app(
				"inference",
				intAttr(attrGenAIInputTokens, 9),
				stringAttr("agw.ai.usage.cost.total", "0.5"),
				stringAttr(attrLLMInputMessages, `{"messages":[{"role":"user","content":"`+secret+`"}]}`),
				stringAttr(attrLLMOutputMessages, `{"completion":["`+secret+`"]}`),
			)...)),
		},
		"app tool failure": {
			app: true,
			req: request("agentz-oauth-gateway", nil, spanAt(time.Now(), app(
				"mcp",
				stringAttr(attrMCPMethodName, "tools/call"),
				stringAttr(attrGenAIToolName, "search"),
				stringAttr(attrOutputValue, `{"isError":true,"content":"`+secret+`"}`),
				stringAttr(attrToolParameters, `{"q":"`+secret+`"}`),
			)...)),
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			original, _ := traceEventsFromOTLPRequest(tt.req, tt.app)
			projected := &tracev1.ExportTraceServiceRequest{}
			eachSpan(tt.req, tt.app, func(r *resourcepb.Resource, s *tracepb.Span, events []event) {
				projected.ResourceSpans = append(projected.ResourceSpans, projectSpan(r, s, events))
			})
			if strings.Contains(projected.String(), secret) {
				t.Fatalf("the index carries captured content: %s", projected)
			}
			indexed, rejected := traceEventsFromOTLPRequest(projected, tt.app)
			if rejected != 0 || len(indexed) != len(original) || len(original) == 0 {
				t.Fatalf("normalized %d records instead of %d, rejecting %d", len(indexed), len(original), rejected)
			}
			for i := range original {
				for _, ev := range []event{original[i], indexed[i]} {
					switch {
					case ev.trace != nil:
						ev.trace.payload = observerdb.InsertTraceSpanPayloadParams{}
						ev.trace.span.SpanAttributes, ev.trace.span.ResourceAttributes = nil, nil
					case ev.app != nil:
						ev.app.InputMessages, ev.app.OutputMessages, ev.app.ToolArguments, ev.app.ToolResult, ev.app.ToolError = nil, nil, nil, nil, nil
					case ev.guardrail != nil:
						ev.guardrail.request = nil
					}
				}
				if !reflect.DeepEqual(original[i], indexed[i]) {
					t.Errorf("record %d differs:\nhosted  %+v %+v %+v\ncluster %+v %+v %+v", i,
						original[i].trace, original[i].app, original[i].guardrail,
						indexed[i].trace, indexed[i].app, indexed[i].guardrail)
				}
			}
		})
	}
}

func TestReplayResumesFromLastReceipt(t *testing.T) {
	c := newTestCluster(t)
	const reports = 300
	// The older source has the higher ID, so only age can put it first.
	sources := []uuid.UUID{{2}, {1}}
	for _, source := range sources {
		c.archive.source = source
		err := c.archive.update(t.Context(), func(tx *archiveTx) error {
			for range reports {
				_, err := tx.report(&linkpb.ObservationReport{
					Namespace:   c.namespace,
					NativeSpans: randomID(12 << 10),
				}, false)
				if err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}

	restart := func() {
		c.kill()
		c.start(t, testCapacity)
	}
	restart()

	for i, source := range sources {
		for through := int64(0); through < reports; {
			batch := c.next(t)
			if !bytes.Equal(batch.GetSourceId(), source[:]) || batch.FirstSequence != through+1 {
				t.Fatalf("source %d: after report %d came %d of %x", i, through, batch.GetFirstSequence(), batch.GetSourceId())
			}
			if through == 0 {
				restart()
			}
			if replay := c.next(t); !proto.Equal(batch, replay) {
				t.Fatalf("source %d: report %d was not offered again unchanged", i, through+1)
			}
			through += int64(len(batch.Reports))
			err := c.archive.acknowledge(t.Context(), &linkpb.ObservationReceipt{SourceId: batch.SourceId, Through: through})
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	if batch := c.next(t); batch != nil || c.archive.usage.total() != 0 {
		t.Errorf("%d reports and %d bytes remain", len(batch.GetReports()), c.archive.usage.total())
	}
}

func TestFullVolumeGivesWayFairly(t *testing.T) {
	c := newTestCluster(t)
	c.kill()
	c.start(t, 4<<20)
	keep := func(namespace, kind string, i int) error {
		return c.archive.update(t.Context(), func(tx *archiveTx) error {
			return tx.keep(detailRow{
				detailKey: detailKey{
					namespace: namespace,
					kind:      kind,
					traceID:   []byte(namespace),
					spanID:    []byte(fmt.Sprint(i)),
					start:     time.Unix(1, 0),
				},
				expires: time.Now().Add(time.Hour + time.Duration(i)*time.Second),
				content: &runtimepb.ObservationDetail{InputMessages: randomID(20 << 10)},
			})
		})
	}
	for i := range 10 {
		if err := keep("quiet", kindTrace, i); err != nil {
			t.Fatal(err)
		}
	}
	quiet := c.archive.usage.detail["quiet"]
	for i := range 400 {
		if err := keep("busy", kindTrace, i); err != nil {
			t.Fatal(err)
		}
	}
	if got := c.archive.usage.detail["quiet"]; got != quiet {
		t.Errorf("a busy workspace displaced a quiet one: %d of %d bytes left", got, quiet)
	}
	if total := c.archive.usage.total(); total > c.archive.limit {
		t.Errorf("stored %d bytes over the limit of %d", total, c.archive.limit)
	}
	newest := detailKey{
		namespace: "busy",
		kind:      kindTrace,
		traceID:   []byte("busy"),
		start:     time.Unix(1, 0),
	}
	newest.spanID = []byte("399")
	if _, err := c.archive.detail(t.Context(), newest, ""); err != nil {
		t.Errorf("the newest detail is gone: %v", err)
	}
	newest.spanID = []byte("0")
	if _, err := c.archive.detail(t.Context(), newest, ""); !errors.Is(err, errNoDetail) {
		t.Errorf("the oldest detail was not the one removed: %v", err)
	}

	// Evidence displaces every optional byte, and is refused only after that.
	var err error
	stored := 0
	for ; err == nil && stored < 1000; stored++ {
		err = keep("busy", kindGuardrail, stored)
	}
	if !errors.Is(err, errArchiveFull) || len(c.archive.usage.detail) != 0 {
		t.Fatalf("evidence was refused after %d with %d workspaces' detail left: %v", stored, len(c.archive.usage.detail), err)
	}
	before := c.archive.usage
	reloaded := &archive{db: c.archive.db, retired: map[string]bool{}}
	if err := reloaded.load(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(before, reloaded.usage) {
		t.Errorf("counters drifted from the database: %+v and %+v", before, reloaded.usage)
	}
}

// TestLongHistoryKeepsPositions repeats more tool results than an index holds.
// The newest must keep the positions that hosted correlation gives them.
func TestLongHistoryKeepsPositions(t *testing.T) {
	t.Parallel()
	const results = 5000
	blocks := make([]map[string]any, 0, results)
	for i := range results {
		blocks = append(blocks, map[string]any{
			"type":        "tool_result",
			"tool_use_id": fmt.Sprintf("toolu_%040d", i),
			"content":     "private",
			"is_error":    i%2 == 0,
		})
	}
	input, _ := json.Marshal(map[string]any{
		"messages": []any{map[string]any{"role": "user", "content": blocks}},
	})
	skeleton := marshalJSON(inputSkeleton(input))
	if len(skeleton) > 512<<10 || bytes.Contains(skeleton, []byte("private")) {
		t.Fatalf("the skeleton has %d bytes", len(skeleton))
	}
	seen, kept := int64(0), 0
	toolResults(skeleton, func(protocol string, ordinal int64, block gjson.Result) {
		seen++
		id := block.Get("tool_use_id").String()
		if id == "" {
			if kept > 0 {
				t.Fatalf("result %d is missing after a newer one was kept", ordinal)
			}
			return
		}
		kept++
		want := fmt.Sprintf("toolu_%040d", ordinal-1)
		failed := block.Get("is_error").Bool()
		if id != want || protocol != "messages" || failed != ((ordinal-1)%2 == 0) {
			t.Fatalf("position %d holds %s", ordinal, block.Raw)
		}
	})
	if seen != results || kept == 0 || kept == results {
		t.Errorf("kept %d of %d positions and %d identities", seen, results, kept)
	}
}

func TestLargePromptIsReadBack(t *testing.T) {
	c := newTestCluster(t)
	prompt := strings.Repeat("a long private conversation ", 1<<20)
	call := c.modelCall(prompt)
	c.mustExport(t, call, false)
	detail, err := c.stored(t, "uid-1", onlySpan(call))
	if err != nil || len(detail.InputMessages) < len(prompt) {
		t.Fatalf("read %d of %d bytes: %v", len(detail.GetInputMessages()), len(prompt), err)
	}
}

// TestNearlyFullVolumeStillIndexes leaves room for an index and not for content.
func TestNearlyFullVolumeStillIndexes(t *testing.T) {
	c := newTestCluster(t)
	c.kill()
	c.start(t, 1<<20)
	for i := 0; c.archive.usage.evidence < c.archive.limit/100*92; i++ {
		err := c.archive.update(t.Context(), func(tx *archiveTx) error {
			return tx.keep(detailRow{
				detailKey: detailKey{
					namespace: "ns",
					kind:      kindGuardrail,
					traceID:   []byte("t"),
					spanID:    []byte(fmt.Sprint(i)),
					start:     time.Unix(1, 0),
				},
				expires: time.Now().Add(time.Hour),
				content: &runtimepb.ObservationDetail{GuardrailRequest: randomID(4 << 10)},
			})
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	call := c.modelCall(fmt.Sprintf("%x", randomID(64<<10)))
	c.mustExport(t, call, false)
	if batch := c.next(t); batch == nil || len(batch.Reports) != 1 {
		t.Error("the operation lost its index along with its content")
	}
	if _, err := c.stored(t, "uid-1", onlySpan(call)); !errors.Is(err, errNoDetail) {
		t.Errorf("content was stored without room: %v", err)
	}
}
