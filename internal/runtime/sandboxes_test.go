package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/url"
	"strings"
	"testing"

	"github.com/google/uuid"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"

	pb "github.com/accuknox/agentz/internal/runtime/runtimepb"
	api "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

type failingPolicyReader struct {
	client.Reader
	err error
}

func (r *failingPolicyReader) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	if _, ok := obj.(*api.GuardrailPolicy); ok && r.err != nil {
		return r.err
	}
	return r.Reader.Get(ctx, key, obj, opts...)
}

// TestSandboxSaveSurvivesPolicyReadFailure needs a retryable answer, because
// the control plane closes an operation for good on a permanent one.
func TestSandboxSaveSurvivesPolicyReadFailure(t *testing.T) {
	t.Parallel()
	w := newGuardrailWorker(t)
	w.create(t, connectionKind, "detector", webhook(privateDetector))
	w.create(t, policyKind, "screen", policyUsing(local("detector")))
	reader := &failingPolicyReader{Reader: w.kube}
	server := &sandboxes{scopedTarget: w.scopedTarget}
	server.Reader = reader

	write := func(policy string) *pb.SandboxWrite {
		t.Helper()
		spec, err := json.Marshal(api.SandboxSpec{
			Guardrails: api.GuardrailAssignment{Policies: []api.ResourceReference{local(policy)}},
		})
		if err != nil {
			t.Fatal(err)
		}
		return &pb.SandboxWrite{
			SpecJson: spec,
			Change: &pb.ConfigurationChange{
				Scope:       w.scope,
				Name:        "box",
				ResourceId:  uuid.NewString(),
				OperationId: uuid.NewString(),
				Digest:      "digest",
			},
		}
	}
	_, err := server.Stage(t.Context(), write("missing"))
	if status.Code(err) != codes.InvalidArgument {
		t.Fatalf("a missing policy = %v, want InvalidArgument", err)
	}

	req := write("screen")
	outages := map[string]error{
		"API error": apierrors.NewInternalError(errors.New("etcd 10.0.0.1")),
		"refused": &url.Error{
			Op:  "Get",
			URL: "https://10.0.0.1:443/apis",
			Err: &net.OpError{
				Op:  "dial",
				Net: "tcp",
				Err: errors.New("connection refused"),
			},
		},
		"deadline": context.DeadlineExceeded,
		"canceled": context.Canceled,
	}
	unavailable := func(t *testing.T, call func(context.Context, *pb.SandboxWrite) (*pb.SandboxRecord, error)) {
		t.Helper()
		for name, outage := range outages {
			reader.err = outage
			_, err := call(t.Context(), req)
			if status.Code(err) != codes.Unavailable || strings.Contains(err.Error(), "10.0.0.1") {
				t.Errorf("%s = %v, want Unavailable without cluster details", name, err)
			}
		}
		reader.err = nil
	}

	unavailable(t, server.Stage)
	var list api.SandboxList
	if err := w.kube.List(t.Context(), &list); err != nil || len(list.Items) != 0 {
		t.Fatalf("refused writes left %d sandboxes, %v", len(list.Items), err)
	}
	staged, err := server.Stage(t.Context(), req)
	if err != nil {
		t.Fatalf("retry after recovery = %v", err)
	}

	req.Change.Uid, req.Change.Generation = staged.Uid, staged.Generation
	saved, err := server.Save(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	req.Change.OperationId = uuid.NewString()
	req.Change.Generation, req.Change.Predecessor = saved.Generation, saved.Decision
	unavailable(t, server.Save)
	edited, err := server.Save(t.Context(), req)
	if err != nil || edited.Decision == saved.Decision {
		t.Fatalf("edit after recovery = %v, %v", edited, err)
	}
}
