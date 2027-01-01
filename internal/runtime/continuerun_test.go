package runtime

import (
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	pb "github.com/accuknox/agentz/internal/runtime/runtimepb"
	api "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// TestStartContinuesNamedRun continues a failed run once on its own cluster,
// returns that run to a retry and to another request, and starts nothing when the
// reference is refused.
func TestStartContinuesNamedRun(t *testing.T) {
	t.Parallel()
	f := newWorkflowFixture(t)
	write := f.stage()
	if _, err := f.Publish(t.Context(), write); err != nil {
		t.Fatal(err)
	}
	failed := &api.WorkflowRun{
		ObjectMeta: metav1.ObjectMeta{Name: "digest-1", Namespace: f.ns},
		Spec: api.WorkflowRunSpec{
			AgentName:    "helper",
			WorkflowName: "digest",
			WorkflowUID:  write.Change.Uid,
			Inputs:       apiextensionsv1.JSON{Raw: []byte(`{"cinema":"north"}`)},
		},
		Status: api.WorkflowRunStatus{Phase: api.WorkflowRunPhaseFailed, SessionID: "ses_run"},
	}
	if err := f.client.Create(t.Context(), failed); err != nil {
		t.Fatal(err)
	}
	start := func(key, name string) (*pb.WorkflowRunRecord, error) {
		return f.StartRun(t.Context(), &pb.StartRunRequest{
			Agent:          scopedRef(),
			WorkflowName:   "digest",
			RequestKey:     key,
			InputsJson:     []byte("null"),
			TimeoutSeconds: 3600,
			ContinueRun:    name,
		})
	}
	first, err := start("call-1", "digest-1")
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"call-1", "call-2"} {
		again, err := start(key, "digest-1")
		if err != nil || again.Name != first.Name {
			t.Fatalf("%s = %v, %v, want %s", key, again, err, first.Name)
		}
	}
	_, err = start("call-3", "missing")
	fields := WorkflowFields(err)
	if status.Code(err) != codes.InvalidArgument || len(fields) != 1 || fields[0].Field != "continue_run" {
		t.Fatalf("unknown run = %v, fields %v", err, fields)
	}
	runs := &api.WorkflowRunList{}
	if err := f.client.List(t.Context(), runs); err != nil {
		t.Fatal(err)
	}
	continued := 0
	for _, run := range runs.Items {
		named := run.Annotations[api.WorkflowRunAnnotationContinues] == "digest-1"
		if named && string(run.Spec.Inputs.Raw) == `{"cinema":"north"}` {
			continued++
		}
	}
	if len(runs.Items) != 2 || continued != 1 {
		t.Fatalf("%d runs, %d continue the failed one", len(runs.Items), continued)
	}
}
