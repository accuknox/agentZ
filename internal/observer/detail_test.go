package observer

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/protobuf/types/known/timestamppb"

	pb "github.com/accuknox/agentz/internal/runtime/runtimepb"
	api "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

type chunks struct {
	grpc.ServerStream
	ctx     context.Context
	values  map[uint32]string
	missing map[uint32]bool
	largest int
}

func (c *chunks) Context() context.Context { return c.ctx }

func (c *chunks) Send(chunk *pb.ObservedChunk) error {
	c.values[chunk.Index] += string(chunk.Data)
	c.largest = max(c.largest, len(chunk.Data))
	if chunk.Missing {
		c.missing[chunk.Index] = true
	}
	return nil
}

func readValues(t *testing.T, a *archive, values ...*pb.ObservedValue) *chunks {
	t.Helper()
	out := &chunks{
		ctx:     t.Context(),
		values:  map[uint32]string{},
		missing: map[uint32]bool{},
	}
	err := a.read(&pb.ReadObservationsRequest{
		Workspace: &pb.WorkspaceRef{WorkspaceId: "ws"},
		Values:    values,
	}, out)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestReadCapturedValues(t *testing.T) {
	dir := t.TempDir()
	open := func() (*archive, func()) {
		a, err := openArchive(t.Context(), dir, 64<<20)
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() { defer close(done); a.run(ctx) }()
		return a, func() { cancel(); <-done; a.close() }
	}
	a, stop := open()
	start := time.Date(2026, 3, 21, 17, 57, 0, 123456789, time.UTC)
	large := `"` + strings.Repeat("x", 300<<10) + `"`
	key := detailKey{
		namespace: api.ScopeNamespace(api.ResourceScopeWorkspace, "ws"),
		kind:      kindApp,
		traceID:   bytes.Repeat([]byte{1}, 16),
		spanID:    bytes.Repeat([]byte{1}, 8),
		start:     start,
	}
	content := &pb.ObservationDetail{
		InputMessages: []byte(`{"messages":[
			{"role":"tool","tool_call_id":"call","content":"chat one"},
			{"role":"user","content":[{"type":"text","text":"hi"},{"type":"tool_result","tool_use_id":"call","content":` + large + `}]},
			{"role":"tool","tool_call_id":"call","content":{"n":12345678901234567890}}],
			"input":[{"type":"message"},{"type":"custom_tool_call_output","call_id":"call","output":"response"}]}`),
		OutputMessages: []byte(`{"completion":["done"],"tool_calls":[
			{"id":"call","name":"read","arguments":{"path":"first"}},{"id":"call","name":"read","arguments":{"path":"again"}}]}`),
		ErrorMessage: "the full error",
	}
	err := a.update(t.Context(), func(tx *archiveTx) error {
		return tx.keep(detailRow{
			detailKey: key,
			owner:     "client",
			expires:   time.Now().Add(time.Hour),
			content:   content,
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	// Detail must survive the observer that captured it.
	stop()
	a, stop = open()
	defer stop()

	value := func(change func(*pb.ObservedValue)) *pb.ObservedValue {
		v := &pb.ObservedValue{
			Kind:    pb.ObservedValue_APP,
			TraceId: key.traceID,
			SpanId:  key.spanID,
			Owner:   "client",
			// What PostgreSQL returns has lost its nanoseconds.
			StartTime: timestamppb.New(start.Truncate(time.Microsecond)),
			Part:      &pb.ObservedValue_Field_{Field: pb.ObservedValue_COMPLETION},
		}
		change(v)
		return v
	}
	field := func(field pb.ObservedValue_Field) *pb.ObservedValue {
		return value(func(v *pb.ObservedValue) { v.Part = &pb.ObservedValue_Field_{Field: field} })
	}
	result := func(protocol string, ordinal int64) *pb.ObservedValue {
		return value(func(v *pb.ObservedValue) {
			v.Part = &pb.ObservedValue_ToolResult{
				ToolResult: &pb.ToolResultPosition{Protocol: protocol, Ordinal: ordinal},
			}
		})
	}
	call := func(id string) *pb.ObservedValue {
		return value(func(v *pb.ObservedValue) { v.Part = &pb.ObservedValue_ToolCallId{ToolCallId: id} })
	}
	out := readValues(t, a, field(pb.ObservedValue_COMPLETION), call("call"), call("unknown"),
		result("chat", 1), result("chat", 2), result("messages", 1), result("responses", 1), result("messages", 2),
		field(pb.ObservedValue_TOOL_RESULT), field(pb.ObservedValue_ERROR_MESSAGE))
	want := []string{
		`{"completion":["done"]}`, `{"path":"first"}`, "null",
		`"chat one"`, `{"n":12345678901234567890}`, large, `"response"`, "null", "null", "the full error",
	}
	for i, want := range want {
		if got := out.values[uint32(i)]; got != want || out.missing[uint32(i)] {
			t.Errorf("value %d = %.80s, missing %t, want %.80s", i, got, out.missing[uint32(i)], want)
		}
	}
	if out.largest > readChunk {
		t.Errorf("a message carried %d bytes", out.largest)
	}

	// Nothing else may stand in for the operation that was asked for.
	changes := map[string]func(*pb.ObservedValue){
		"another client": func(v *pb.ObservedValue) { v.Owner = "other" },
		"no client":      func(v *pb.ObservedValue) { v.Owner = "" },
		"a native span":  func(v *pb.ObservedValue) { v.Kind = pb.ObservedValue_TRACE },
		"another span":   func(v *pb.ObservedValue) { v.SpanId = bytes.Repeat([]byte{2}, 8) },
		"a later start":  func(v *pb.ObservedValue) { v.StartTime = timestamppb.New(start.Add(time.Microsecond)) },
	}
	for name, change := range changes {
		if out := readValues(t, a, value(change)); !out.missing[0] || out.values[0] != "" {
			t.Errorf("%s read %q", name, out.values[0])
		}
	}
	foreign := &chunks{
		ctx:     t.Context(),
		values:  map[uint32]string{},
		missing: map[uint32]bool{},
	}
	err = a.read(&pb.ReadObservationsRequest{
		Workspace: &pb.WorkspaceRef{WorkspaceId: "other"},
		Values:    []*pb.ObservedValue{call("call")},
	}, foreign)
	if err != nil || !foreign.missing[0] {
		t.Errorf("another workspace read %q, %v", fmt.Sprint(foreign.values), err)
	}
}
