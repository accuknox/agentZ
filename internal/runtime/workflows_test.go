package runtime

import (
	"context"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/accuknox/agentz/internal/runtime/configuration"
	pb "github.com/accuknox/agentz/internal/runtime/runtimepb"
	api "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

type workflowFixture struct {
	*workflows
	t      *testing.T
	client client.WithWatch
	ns     string
}

func workflowsOver(c client.Client) *workflows {
	return &workflows{
		scopedTarget: scopedTarget{Target: configuration.Target{Reader: c, Writer: c}},
		client:       c,
	}
}

// newWorkflowFixture serves a workspace with one agent that can run workflows.
func newWorkflowFixture(t *testing.T) *workflowFixture {
	t.Helper()
	ns := api.ScopeNamespace(api.ResourceScopeWorkspace, "one")
	ws := &api.Workspace{ObjectMeta: metav1.ObjectMeta{Name: ns, UID: "one"}}
	agent := &api.Agent{
		ObjectMeta: metav1.ObjectMeta{
			Name:            "helper",
			Namespace:       ns,
			UID:             "agent-uid",
			Annotations:     map[string]string{configuration.ResourceID: "agent-id"},
			OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(ws, api.SchemeGroupVersion.WithKind("Workspace"))},
		},
		Spec: api.AgentSpec{
			SandboxRef: api.ResourceReference{Scope: api.ResourceScopeWorkspace, Name: "box"},
		},
	}
	sandbox := &api.Sandbox{ObjectMeta: metav1.ObjectMeta{Name: "box", Namespace: ns}}
	c := newAgentFixture(t, 1, agent, sandbox).client
	return &workflowFixture{workflows: workflowsOver(c), t: t, client: c, ns: ns}
}

// stage returns the write that would activate the stage it leaves.
func (f *workflowFixture) stage() *pb.WorkflowWrite {
	f.t.Helper()
	write := &pb.WorkflowWrite{
		Change: &pb.ConfigurationChange{
			Scope:       agentScope("one"),
			Name:        api.WorkflowDefinitionName("helper", "digest"),
			ResourceId:  "resource",
			OperationId: "operation",
			Digest:      "digest",
		},
		Agent: &pb.AgentRef{
			Scope:      agentScope("one"),
			Name:       "helper",
			Uid:        "agent-uid",
			ResourceId: "agent-id",
		},
		DefinitionJson: []byte(`{"workflow_name":"digest"}`),
	}
	record, err := f.Stage(f.t.Context(), write)
	if err != nil {
		f.t.Fatal(err)
	}
	write.Change.Uid, write.Change.Generation = record.Uid, record.Generation
	return write
}

func (f *workflowFixture) definitions() []api.WorkflowDefinition {
	f.t.Helper()
	var list api.WorkflowDefinitionList
	if err := f.client.List(f.t.Context(), &list, client.InNamespace(f.ns)); err != nil {
		f.t.Fatal(err)
	}
	return list.Items
}

// stop runs the step of a workspace removal that ends its workflows, with a
// record of the agent only.
func (f *workflowFixture) stop() (bool, error) {
	f.t.Helper()
	ws := &api.Workspace{}
	if err := f.client.Get(f.t.Context(), client.ObjectKey{Name: f.ns}, ws); err != nil {
		f.t.Fatal(err)
	}
	scope := newRemovalScope([]*pb.OwnedResource{{Kind: "Agent", Name: "helper", Uid: "agent-uid"}})
	server := &workspaces{reader: f.client, client: f.client}
	return server.stopWorkspace(f.t.Context(), ws, scope, "admin", false)
}

// TestAbandonedWorkflowStageFreesItsWorkspace removes a stage the control plane
// gave up on. A workspace removal refuses to touch it.
func TestAbandonedWorkflowStageFreesItsWorkspace(t *testing.T) {
	t.Parallel()
	abandon := map[string]func(*workflowFixture, *pb.ConfigurationChange){
		"without a UID": func(f *workflowFixture, change *pb.ConfigurationChange) {
			change.Uid = ""
			for range 2 {
				deletion, err := f.Delete(f.t.Context(), change)
				if err != nil || !deletion.Complete {
					f.t.Fatalf("deletion = %v, %v, want complete", deletion, err)
				}
			}
		},
		"with a UID": func(f *workflowFixture, change *pb.ConfigurationChange) {
			record, err := f.Resolve(f.t.Context(), change)
			if err != nil || record.Uid != change.Uid || record.Decision != "-operation.digest" {
				f.t.Fatalf("resolution = %v, %v, want the closed record", record, err)
			}
			if _, err := f.Resolve(f.t.Context(), change); status.Code(err) != codes.NotFound {
				f.t.Fatalf("repeated resolution = %v, want not found", err)
			}
		},
	}
	for name, abandon := range abandon {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newWorkflowFixture(t)
			write := f.stage()
			if _, err := f.stop(); status.Code(err) != codes.FailedPrecondition {
				t.Fatalf("removal with an unknown stage = %v, want a conflict", err)
			}
			abandon(f, write.Change)
			if stopped, err := f.stop(); err != nil || !stopped {
				t.Fatalf("removal after the stage was abandoned = %v, %v", stopped, err)
			}
		})
	}
}

// TestWorkflowStageRemovalIsScoped spares a stage of another creation or
// another workspace.
func TestWorkflowStageRemovalIsScoped(t *testing.T) {
	t.Parallel()
	f := newWorkflowFixture(t)
	f.stage()
	cases := map[string]*pb.ConfigurationChange{
		"another creation":  {Scope: agentScope("one"), ResourceId: "another"},
		"another workspace": {Scope: agentScope("two"), ResourceId: "resource"},
	}
	for name, change := range cases {
		change.Name = api.WorkflowDefinitionName("helper", "digest")
		if _, err := f.Delete(t.Context(), change); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if len(f.definitions()) != 1 {
			t.Fatalf("%s removed the stage", name)
		}
	}
}

// TestActivationBeatsStageRemoval activates a stage after its removal has read
// it. The removal must report failure and leave the active workflow alone.
func TestActivationBeatsStageRemoval(t *testing.T) {
	t.Parallel()
	f := newWorkflowFixture(t)
	write := f.stage()
	racing := workflowsOver(interceptor.NewClient(f.client, interceptor.Funcs{
		Delete: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
			if _, err := f.Publish(ctx, write); err != nil {
				t.Errorf("activation: %v", err)
			}
			return c.Delete(ctx, obj, opts...)
		},
	}))
	unbound := &pb.ConfigurationChange{
		Scope:      write.Change.Scope,
		Name:       write.Change.Name,
		ResourceId: write.Change.ResourceId,
	}
	if _, err := racing.Delete(t.Context(), unbound); !apierrors.IsConflict(err) {
		t.Fatalf("removal during the activation = %v, want a conflict", err)
	}
	if _, err := f.Delete(t.Context(), unbound); err != nil {
		t.Fatal(err)
	}
	live := f.definitions()
	if len(live) != 1 || configuration.Staged(&live[0]) || string(live[0].UID) != write.Change.Uid {
		t.Fatalf("definitions = %+v, want the active workflow", live)
	}
}
