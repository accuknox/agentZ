package observer

import (
	"bytes"
	"context"
	"errors"
	"log/slog"

	"github.com/tidwall/gjson"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "github.com/accuknox/agentz/internal/runtime/runtimepb"
	api "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

const (
	// maxValues covers every value on the largest page of a recording.
	maxValues = 1000
	// readChunk stays well within one link message.
	readChunk = 128 << 10
)

var detailKinds = map[pb.ObservedValue_Kind]string{
	pb.ObservedValue_TRACE:     kindTrace,
	pb.ObservedValue_APP:       kindApp,
	pb.ObservedValue_GUARDRAIL: kindGuardrail,
}

// read streams captured values in the order they were requested.
func (a *archive) read(req *pb.ReadObservationsRequest, stream grpc.ServerStreamingServer[pb.ObservedChunk]) error {
	if req.GetWorkspace().GetWorkspaceId() == "" || len(req.Values) > maxValues {
		return status.Error(codes.InvalidArgument, "Invalid request for captured content")
	}
	namespace := api.ScopeNamespace(api.ResourceScopeWorkspace, req.Workspace.WorkspaceId)
	// Neighboring values usually come from the same operation.
	var last *pb.ObservedValue
	var content *pb.ObservationDetail
	for i, value := range req.Values {
		if last == nil || !sameOperation(last, value) {
			var err error
			content, err = a.captured(stream.Context(), namespace, value)
			if err != nil {
				return err
			}
			last = value
		}
		if content == nil {
			err := stream.Send(&pb.ObservedChunk{Index: uint32(i), Missing: true, Last: true})
			if err != nil {
				return err
			}
			continue
		}
		data := capturedValue(content, value)
		for {
			n := min(len(data), readChunk)
			chunk := &pb.ObservedChunk{Index: uint32(i), Data: data[:n], Last: n == len(data)}
			if err := stream.Send(chunk); err != nil {
				return err
			}
			if data = data[n:]; chunk.Last {
				break
			}
		}
	}
	return nil
}

// captured returns nil when the cluster no longer has the operation's content.
func (a *archive) captured(ctx context.Context, namespace string, value *pb.ObservedValue) (*pb.ObservationDetail, error) {
	kind, ok := detailKinds[value.Kind]
	if !ok || value.StartTime == nil {
		return nil, status.Error(codes.InvalidArgument, "Invalid request for captured content")
	}
	content, err := a.detail(ctx, detailKey{
		namespace: namespace,
		kind:      kind,
		traceID:   value.TraceId,
		spanID:    value.SpanId,
		start:     value.StartTime.AsTime(),
	}, value.Owner)
	if errors.Is(err, errNoDetail) {
		return nil, nil
	}
	if err != nil {
		slog.ErrorContext(ctx, "read captured detail", slog.Any("err", err))
		return nil, status.Error(codes.Internal, "Captured content could not be read")
	}
	return content, nil
}

func sameOperation(a, b *pb.ObservedValue) bool {
	return a.Kind == b.Kind && a.Owner == b.Owner && bytes.Equal(a.TraceId, b.TraceId) &&
		bytes.Equal(a.SpanId, b.SpanId) && a.StartTime.AsTime().Equal(b.StartTime.AsTime())
}

func capturedValue(content *pb.ObservationDetail, value *pb.ObservedValue) []byte {
	if value.GetField() == pb.ObservedValue_ERROR_MESSAGE {
		return []byte(content.ErrorMessage)
	}
	var data []byte
	switch part := value.Part.(type) {
	case *pb.ObservedValue_Field_:
		data = capturedField(content, part.Field)
	case *pb.ObservedValue_ToolCallId:
		data = toolArguments(content.OutputMessages, part.ToolCallId)
	case *pb.ObservedValue_ToolResult:
		want := part.ToolResult
		toolResults(content.InputMessages, func(protocol string, ordinal int64, block gjson.Result) {
			if protocol != want.GetProtocol() || ordinal != want.GetOrdinal() {
				return
			}
			key := "content"
			if protocol == "responses" {
				key = "output"
			}
			data = []byte(block.Get(key).Raw)
		})
	}
	if len(data) == 0 {
		return []byte(null)
	}
	return data
}

func capturedField(content *pb.ObservationDetail, field pb.ObservedValue_Field) []byte {
	switch field {
	case pb.ObservedValue_INPUT_MESSAGES:
		return content.InputMessages
	case pb.ObservedValue_OUTPUT_MESSAGES:
		return content.OutputMessages
	case pb.ObservedValue_COMPLETION:
		completion := gjson.GetBytes(content.OutputMessages, "completion")
		if !completion.Exists() {
			return nil
		}
		return []byte(`{"completion":` + completion.Raw + `}`)
	case pb.ObservedValue_TOOL_ARGUMENTS:
		return content.ToolArguments
	case pb.ObservedValue_TOOL_RESULT:
		return content.ToolResult
	case pb.ObservedValue_TOOL_ERROR:
		return content.ToolError
	case pb.ObservedValue_GUARDRAIL_REQUEST:
		return content.GuardrailRequest
	}
	return nil
}

// toolArguments takes the first call with this ID, as InsertAppOperation does.
func toolArguments(output []byte, callID string) []byte {
	for _, call := range gjson.GetBytes(output, "tool_calls").Array() {
		if call.Get("id").String() == callID && call.Get("name").String() != "" {
			return []byte(call.Get("arguments").Raw)
		}
	}
	return nil
}
