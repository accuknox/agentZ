package runtime

import (
	"testing"

	wfv1 "github.com/argoproj/argo-workflows/v4/pkg/apis/workflow/v1alpha1"
	"github.com/google/uuid"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/accuknox/agentz/internal/runtime/configuration"
	pb "github.com/accuknox/agentz/internal/runtime/runtimepb"
	"github.com/accuknox/agentz/internal/steps"
	api "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

func TestStepReceiptSurvivesLostReply(t *testing.T) {
	ctx := t.Context()
	ns := api.ScopeNamespace(api.ResourceScopeWorkspace, "one")
	agent := &api.Agent{
		ObjectMeta: metav1.ObjectMeta{
			Namespace:   ns,
			Name:        "helper",
			UID:         "agent-1",
			Annotations: map[string]string{configuration.ResourceID: "resource-1"},
		},
	}
	agent.OwnerReferences = []metav1.OwnerReference{{Controller: new(true), Kind: "Workspace", Name: ns, UID: "one"}}
	run := &api.StepRun{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: ns,
			Name:      steps.ChatRunName(agent.UID, "ses_1", 2),
			UID:       "run-1",
		},
		Spec: api.StepRunSpec{AgentName: agent.Name, SessionID: "ses_1", Generation: 2},
	}
	run.OwnerReferences = []metav1.OwnerReference{*metav1.NewControllerRef(agent, api.SchemeGroupVersion.WithKind("Agent"))}
	kinds := &wfv1.WorkflowTemplate{}
	kinds.Spec.Templates = []wfv1.Template{{Name: "script", Script: &wfv1.ScriptTemplate{}}}
	batch := steps.Batch{
		Key:   "collect",
		Steps: []steps.Step{{Name: "source", Kind: "script", Timeout: 30}},
	}
	wf := steps.Compile(run, "tenant", batch, kinds, "gateway")
	wf.UID = "batch"
	id := wf.Name + ".source"
	wf.Status.Phase = wfv1.WorkflowSucceeded
	wf.Status.Nodes = wfv1.Nodes{"source": {ID: "source", Name: id, Phase: wfv1.NodeSucceeded}}
	input := uuid.NewString()
	wf.Annotations[steps.AuthorAnnotation] = "alice"
	wf.Annotations[steps.InputAnnotation] = input
	run.Status.Receipts = map[string]api.ChatStepReceipt{
		id: {State: "Pending", Message: uuid.NewString()},
	}
	f := newAgentFixture(t, 2, agent, run, wf)
	service := stepExecution{cfg: Config{Client: f.client, APIReader: f.client}}
	req := &pb.StepDestination{
		InstallationId: testInstallation,
		OrganizationId: testOrganization,
	}
	claim := func() *pb.StepResult {
		t.Helper()
		if !pendingSteps(ctx, f.client) {
			t.Fatal("settled run lost pending handoff")
		}
		var current api.StepRun
		if err := f.client.Get(ctx, client.ObjectKeyFromObject(run), &current); err != nil {
			t.Fatal(err)
		}
		results, err := service.claim(ctx, req, &current)
		if err != nil || len(results) != 1 {
			t.Fatalf("claim = %v %v", results, err)
		}
		return results[0]
	}
	first := claim()
	if first.ActorId != "alice" || first.InputId != input || len(first.StepIds) != 1 || first.StepIds[0] != id || !proto.Equal(first, claim()) {
		t.Fatalf("unstable receipt: %v", first)
	}
	ack := &pb.StepAcknowledgement{Receipt: first.Receipt}
	ack.Receipt.RunUid = "replacement"
	if _, err := service.Acknowledge(ctx, ack); status.Code(err) != codes.NotFound {
		t.Fatalf("replacement ack: %v", err)
	}
	ack.Receipt.RunUid = string(run.UID)
	for range 2 {
		if _, err := service.Acknowledge(ctx, ack); err != nil {
			t.Fatal(err)
		}
	}
	if pendingSteps(ctx, f.client) {
		t.Fatal("acknowledged result remains pending")
	}
	conversation := conversations{reader: f.client, local: f.local}
	checkState := func(want string) {
		t.Helper()
		current, err := conversationStepRun(ctx, f.client, ack.Receipt.Conversation)
		if err != nil {
			t.Fatal(err)
		}
		if current == nil || current.Status.Receipts[id].State != want {
			t.Fatalf("want %s: %+v", want, current)
		}
	}
	checkState("Queued")
	for range 2 {
		err := conversation.confirmStepAdmission(ctx, ack.Receipt.Conversation, first.StepIds)
		if err != nil {
			t.Fatal(err)
		}
	}
	checkState("Received")

}
