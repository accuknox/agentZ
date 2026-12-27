package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	wfv1 "github.com/argoproj/argo-workflows/v4/pkg/apis/workflow/v1alpha1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	coordinationv1 "k8s.io/api/coordination/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	kruntime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	kubefake "k8s.io/client-go/kubernetes/fake"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/accuknox/agentz/internal/agentexec"
	"github.com/accuknox/agentz/internal/runtime/configuration"
	pb "github.com/accuknox/agentz/internal/runtime/runtimepb"
	api "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

const testOrganization, testInstallation = "org", "installation"

type agentFixture struct {
	*agents
	client  client.WithWatch
	leases  *kubefake.Clientset
	deleted []types.UID
}

// newAgentFixture serves two workspaces of one organization with limit slots.
func newAgentFixture(t *testing.T, limit int32, objects ...client.Object) *agentFixture {
	t.Helper()
	scheme := kruntime.NewScheme()
	utilruntime.Must(corev1.AddToScheme(scheme))
	utilruntime.Must(api.AddToScheme(scheme))
	utilruntime.Must(wfv1.AddToScheme(scheme))
	tenant := &api.Tenant{
		ObjectMeta: metav1.ObjectMeta{
			Name: api.ScopeNamespace(api.ResourceScopeOrganisation, testOrganization),
			UID:  "tenant",
		},
		Spec: api.TenantSpec{
			OrganizationID: testOrganization,
			Tier:           api.TierCustom,
			TierSpec:       &api.TierSpec{Agents: api.AgentTier{Count: limit}},
		},
	}
	objects = append(objects, tenant, &api.Installation{
		ObjectMeta: metav1.ObjectMeta{Name: api.InstallationName},
		Spec: api.InstallationSpec{
			Identity: &api.InstallationIdentity{
				OrganizationID: testOrganization,
				InstallationID: testInstallation,
			},
		},
	})
	for _, id := range []string{"one", "two"} {
		name := api.ScopeNamespace(api.ResourceScopeWorkspace, id)
		objects = append(objects,
			&corev1.Namespace{
				ObjectMeta: metav1.ObjectMeta{
					Name: name,
					Labels: map[string]string{
						api.TenantOrganizationIDLabel: tenant.Name,
						api.WorkspaceNameLabel:        name,
					},
				},
			},
			&api.Workspace{
				ObjectMeta: metav1.ObjectMeta{
					Name:            name,
					UID:             types.UID(id),
					OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(tenant, api.SchemeGroupVersion.WithKind("Tenant"))},
				},
				Spec: api.WorkspaceSpec{
					Type:                api.WorkspaceTypeGeneral,
					WorkspaceID:         id,
					OrganizationID:      testOrganization,
					ProvisioningAttempt: 1,
				},
				Status: api.WorkspaceStatus{
					ObservedAttempt: 1,
					State:           api.WorkspaceStateReady,
					Namespace:       name,
				},
			},
		)
	}
	f := &agentFixture{leases: kubefake.NewClientset()}
	created := 0
	f.client = fake.NewClientBuilder().WithScheme(scheme).WithObjects(objects...).
		WithStatusSubresource(&api.StepRun{}).
		WithIndex(&api.StepRun{}, ActiveChatIndex, ActiveStepChats).
		WithInterceptorFuncs(interceptor.Funcs{
			Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
				created++
				obj.SetUID(types.UID(fmt.Sprintf("uid-%d", created)))
				obj.SetGeneration(1)
				return c.Create(ctx, obj, opts...)
			},
			Delete: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
				o := (&client.DeleteOptions{}).ApplyOptions(opts)
				if o.Preconditions == nil || o.Preconditions.UID == nil || *o.Preconditions.UID != obj.GetUID() {
					t.Errorf("delete %T without a matching UID precondition", obj)
				}
				agent, ok := obj.(*api.Agent)
				if ok && !configuration.Staged(agent) && (o.PropagationPolicy == nil || *o.PropagationPolicy != metav1.DeletePropagationForeground) {
					t.Error("deleting an agent must wait for what it owns")
				}
				f.deleted = append(f.deleted, obj.GetUID())
				return c.Delete(ctx, obj, opts...)
			},
		}).Build()
	f.agents = &agents{
		scopedTarget: scopedTarget{Target: configuration.Target{Reader: f.client, Writer: f.client}},
		local: agentexec.Local{
			Leases:    f.leases.CoordinationV1(),
			Resources: f.client,
			Activity:  &agentexec.Activity{},
		},
	}
	return f
}

func agentScope(workspace string) *pb.ConfigurationScope {
	return &pb.ConfigurationScope{
		InstallationId: testInstallation,
		ActorId:        "user",
		Workspace: &pb.WorkspaceRef{
			OrganizationId: testOrganization,
			WorkspaceId:    workspace,
			Uid:            workspace,
			InstallationId: testInstallation,
		},
	}
}

func agentCreate(workspace, name, id string) *pb.AgentWrite {
	return &pb.AgentWrite{
		Change: &pb.ConfigurationChange{
			Scope:       agentScope(workspace),
			Name:        name,
			ResourceId:  "resource-" + id,
			OperationId: "op-" + id,
			Digest:      "digest-" + id,
		},
		SettingsJson: []byte(`{"sandbox":{"scope":"workspace","name":"sandbox"},"opencode":{"instruction":"hello","override_base_instructions":true}}`),
	}
}

func (f *agentFixture) agent(t *testing.T, workspace, name string) *api.Agent {
	t.Helper()
	agt := &api.Agent{}
	key := client.ObjectKey{
		Namespace: api.ScopeNamespace(api.ResourceScopeWorkspace, workspace),
		Name:      name,
	}
	if err := f.client.Get(t.Context(), key, agt); err != nil {
		t.Fatal(err)
	}
	return agt
}

type stageResult struct {
	workspace string
	record    *pb.AgentRecord
	err       error
}

// TestStageCountsEverySlotOnce admits one of two workspaces to the last slot,
// and lets the winner repeat its request without taking another.
func TestStageCountsEverySlotOnce(t *testing.T) {
	t.Parallel()
	terminating := &api.Agent{
		ObjectMeta: metav1.ObjectMeta{
			Name:              "terminating",
			Namespace:         api.ScopeNamespace(api.ResourceScopeWorkspace, "two"),
			UID:               "old",
			Finalizers:        []string{"test"},
			DeletionTimestamp: new(metav1.Now()),
		},
	}
	f := newAgentFixture(t, 2, terminating)

	results := make(chan stageResult, 2)
	for _, workspace := range []string{"one", "two"} {
		go func() {
			record, err := f.Stage(t.Context(), agentCreate(workspace, "agent", workspace))
			results <- stageResult{workspace, record, err}
		}()
	}
	var won, lost stageResult
	for range 2 {
		r := <-results
		if r.err == nil {
			won = r
			continue
		}
		lost = r
	}
	if won.record == nil || !won.record.Staged || !SlotsExhausted(lost.err) {
		t.Fatalf("won %v, lost %v, want one winner and one refusal", won, lost.err)
	}
	if got := status.Convert(lost.err).Message(); got != AgentsFull(2) {
		t.Fatalf("refusal = %q, want %q", got, AgentsFull(2))
	}

	repeated, err := f.Stage(t.Context(), agentCreate(won.workspace, "agent", won.workspace))
	if err != nil || repeated.Uid != won.record.Uid {
		t.Fatalf("repeated stage = %v, %v, want UID %s", repeated, err, won.record.Uid)
	}
}

func TestAgentActivationAndEditAreConditional(t *testing.T) {
	t.Parallel()
	f := newAgentFixture(t, 5)
	write := agentCreate("one", "agent", "1")
	staged, err := f.Stage(t.Context(), write)
	if err != nil {
		t.Fatal(err)
	}
	ref := &pb.AgentRef{
		Scope:      agentScope("one"),
		Name:       "agent",
		Uid:        staged.Uid,
		ResourceId: "resource-1",
	}
	if _, err := BoundAgent(t.Context(), f.client, ref); status.Code(err) != codes.NotFound {
		t.Fatalf("a staged agent was usable: %v", err)
	}
	write.Change.Uid, write.Change.Generation = staged.Uid, staged.Generation
	for range 2 {
		saved, err := f.Save(t.Context(), write)
		if err != nil || saved.Staged || saved.Uid != staged.Uid || saved.Decision != "op-1.digest-1" {
			t.Fatalf("activation = %v, %v", saved, err)
		}
	}
	if _, err := BoundAgent(t.Context(), f.client, ref); err != nil {
		t.Fatal(err)
	}
	agt := f.agent(t, "one", "agent")
	if agt.Spec.CreatedByUserID != "user" || agt.Spec.Instruction != "hello" || !agt.Spec.OverrideBaseInstructions || !agt.Spec.Telemetry.Enabled {
		t.Fatalf("spec = %+v", agt.Spec)
	}

	edit := func(op, instruction string) *pb.AgentWrite {
		return &pb.AgentWrite{
			Change: &pb.ConfigurationChange{
				Scope:       agentScope("one"),
				Name:        "agent",
				ResourceId:  "resource-1",
				OperationId: op,
				Digest:      "digest",
				Uid:         staged.Uid,
				Generation:  agt.Generation,
				Predecessor: "op-1.digest-1",
			},
			SettingsJson: []byte(`{"opencode":{"instruction":"` + instruction + `"}}`),
		}
	}
	if _, err := f.Save(t.Context(), edit("op-2", "first")); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Save(t.Context(), edit("op-3", "late")); status.Code(err) != codes.Aborted {
		t.Fatalf("a conflicting edit was accepted: %v", err)
	}
	agt = f.agent(t, "one", "agent")
	if agt.Spec.Instruction != "first" || !agt.Spec.OverrideBaseInstructions || agt.Spec.SandboxRef.Name != "sandbox" {
		t.Fatalf("spec after edits = %+v", agt.Spec)
	}
}

// TestAbandonedStageGivesUpItsName covers a creation whose cleanup never ran.
func TestAbandonedStageGivesUpItsName(t *testing.T) {
	t.Parallel()
	f := newAgentFixture(t, 1)
	first, err := f.Stage(t.Context(), agentCreate("one", "agent", "1"))
	if err != nil {
		t.Fatal(err)
	}
	second, err := f.Stage(t.Context(), agentCreate("one", "agent", "2"))
	if err != nil || second.Uid == first.Uid || second.ResourceId != "resource-2" {
		t.Fatalf("second stage = %v, %v", second, err)
	}
	late := agentCreate("one", "agent", "1").Change
	late.Uid, late.Generation = first.Uid, first.Generation
	if _, err := f.Save(t.Context(), &pb.AgentWrite{Change: late}); status.Code(err) != codes.Aborted {
		t.Fatalf("an abandoned stage was activated: %v", err)
	}

	active := agentCreate("one", "agent", "2").Change
	active.Uid, active.Generation = second.Uid, second.Generation
	if _, err := f.Save(t.Context(), &pb.AgentWrite{Change: active}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Stage(t.Context(), agentCreate("one", "agent", "3")); status.Code(err) != codes.AlreadyExists {
		t.Fatalf("a stage replaced an active agent: %v", err)
	}
}

func ownedBy(uid types.UID) []metav1.OwnerReference {
	return []metav1.OwnerReference{{
		APIVersion: api.SchemeGroupVersion.String(),
		Kind:       "Agent",
		Name:       "agent",
		UID:        uid,
	}}
}

// TestDeleteWaitsForWhatTheAgentOwned removes an agent, its secrets and its
// home in turn, and is safe to repeat at every step.
func TestDeleteWaitsForWhatTheAgentOwned(t *testing.T) {
	t.Parallel()
	ns := api.ScopeNamespace(api.ResourceScopeWorkspace, "one")
	agt := &api.Agent{
		ObjectMeta: metav1.ObjectMeta{
			Name:       "agent",
			Namespace:  ns,
			UID:        "original",
			Finalizers: []string{"test"},
		},
	}
	secret := &api.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "key", Namespace: ns, UID: "secret"},
		Spec:       api.SecretSpec{AgentRef: api.SecretAgentRef{Name: "agent"}, Revision: "stored"},
	}
	home := &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{
			Name:            "agent" + api.AgentHomeSuffix,
			Namespace:       ns,
			UID:             "home",
			OwnerReferences: ownedBy("original"),
		},
	}
	run := &api.WorkflowRun{
		ObjectMeta: metav1.ObjectMeta{
			Name:            "run",
			Namespace:       ns,
			UID:             "run",
			OwnerReferences: ownedBy("original"),
		},
		Spec: api.WorkflowRunSpec{AgentName: "agent"},
	}
	f := newAgentFixture(t, 5, agt, secret, home, run)
	ref := &pb.AgentRef{Scope: agentScope("one"), Name: "agent", Uid: "original"}
	pending := func(step string, want ...types.UID) {
		t.Helper()
		for range 2 {
			deletion, err := f.Delete(t.Context(), ref)
			if err != nil || deletion.Complete || !slices.Equal(f.deleted, want) {
				t.Fatalf("%s: complete=%v err=%v deleted=%v, want %v", step, deletion.GetComplete(), err, f.deleted, want)
			}
		}
	}
	finalizers := func(obj client.Object, names ...string) {
		t.Helper()
		if err := f.client.Get(t.Context(), client.ObjectKeyFromObject(obj), obj); err != nil {
			t.Fatal(err)
		}
		obj.SetFinalizers(names)
		if err := f.client.Update(t.Context(), obj); err != nil {
			t.Fatal(err)
		}
	}
	remove := func(obj client.Object) {
		t.Helper()
		uid := obj.GetUID()
		deleted := f.deleted
		if err := f.client.Delete(t.Context(), obj, client.Preconditions{UID: &uid}); err != nil {
			t.Fatal(err)
		}
		f.deleted = deleted
	}

	if _, err := f.Delete(t.Context(), &pb.AgentRef{Scope: agentScope("one"), Name: "agent"}); err == nil {
		t.Fatal("deleted an agent without its identity")
	}
	pending("agent terminating", "original")
	finalizers(secret, api.SecretFinalizer)
	pending("secret cleanup", "original", "secret")
	finalizers(secret)
	finalizers(agt)
	pending("home still bound", "original", "secret")
	remove(home)
	pending("run still present", "original", "secret")
	remove(run)
	deletion, err := f.Delete(t.Context(), ref)
	if err != nil || !deletion.Complete {
		t.Fatalf("deletion = %v, %v, want complete", deletion, err)
	}
}

// TestDeleteSparesReplacement confirms the original is gone without touching
// an agent that took its name, or that agent's home and secrets.
func TestDeleteSparesReplacement(t *testing.T) {
	t.Parallel()
	ns := api.ScopeNamespace(api.ResourceScopeWorkspace, "one")
	meta := func(name string, uid types.UID, owned bool) metav1.ObjectMeta {
		m := metav1.ObjectMeta{Name: name, Namespace: ns, UID: uid}
		if owned {
			m.OwnerReferences = ownedBy("replacement")
		}
		return m
	}
	f := newAgentFixture(t, 5,
		&api.Agent{ObjectMeta: meta("agent", "replacement", false)},
		&api.Secret{
			ObjectMeta: meta("key", "secret", true),
			Spec:       api.SecretSpec{AgentRef: api.SecretAgentRef{Name: "agent"}},
		},
		&corev1.PersistentVolumeClaim{
			ObjectMeta: meta("agent"+api.AgentHomeSuffix, "home", true),
		},
		&api.WorkflowRun{
			ObjectMeta: meta("run", "run", true),
			Spec:       api.WorkflowRunSpec{AgentName: "agent"},
		},
	)
	ref := &pb.AgentRef{
		Scope:      agentScope("one"),
		Name:       "agent",
		Uid:        "original",
		ResourceId: "resource-1",
	}
	deletion, err := f.Delete(t.Context(), ref)
	if err != nil || !deletion.Complete || len(f.deleted) != 0 {
		t.Fatalf("deletion = %v, %v, deleted %v", deletion, err, f.deleted)
	}
	if _, err := f.Wake(t.Context(), &pb.WakeAgentRequest{Agent: ref}); status.Code(err) != codes.NotFound {
		t.Fatalf("woke a replacement: %v", err)
	}
}

// TestDeleteLeavesForeignHome finishes deleting an agent that lost its home
// without touching the claim that took its name.
func TestDeleteLeavesForeignHome(t *testing.T) {
	t.Parallel()
	ns := api.ScopeNamespace(api.ResourceScopeWorkspace, "one")
	cases := map[string][]metav1.OwnerReference{
		"unowned":         nil,
		"another agent's": ownedBy("other"),
	}
	for name, owners := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newAgentFixture(t, 5,
				&api.Agent{
					ObjectMeta: metav1.ObjectMeta{Name: "agent", Namespace: ns, UID: "original"},
				},
				&corev1.PersistentVolumeClaim{
					ObjectMeta: metav1.ObjectMeta{
						Name:            "agent" + api.AgentHomeSuffix,
						Namespace:       ns,
						UID:             "home",
						OwnerReferences: owners,
					},
				},
			)
			ref := &pb.AgentRef{Scope: agentScope("one"), Name: "agent", Uid: "original"}
			if _, err := f.Delete(t.Context(), ref); err != nil {
				t.Fatal(err)
			}
			deletion, err := f.Delete(t.Context(), ref)
			if err != nil || !deletion.Complete || !slices.Equal(f.deleted, []types.UID{"original"}) {
				t.Fatalf("deletion = %v, %v, deleted %v, want only the agent", deletion, err, f.deleted)
			}
		})
	}
}

func TestDeleteUnboundStage(t *testing.T) {
	t.Parallel()
	f := newAgentFixture(t, 1)
	if _, err := f.Stage(t.Context(), agentCreate("one", "agent", "1")); err != nil {
		t.Fatal(err)
	}
	ref := &pb.AgentRef{Scope: agentScope("one"), Name: "agent", ResourceId: "another"}
	if _, err := f.Delete(t.Context(), ref); err != nil {
		t.Fatal(err)
	}
	f.agent(t, "one", "agent")
	ref.ResourceId = "resource-1"
	if _, err := f.Delete(t.Context(), ref); err != nil {
		t.Fatal(err)
	}
	deletion, err := f.Delete(t.Context(), ref)
	if err != nil || !deletion.Complete {
		t.Fatalf("deletion = %v, %v, want complete", deletion, err)
	}
}

// TestWakeNeedsNoSlot wakes a sleeping agent on a full cluster, and repeats a
// wake whose reply was lost without a second effect.
func TestWakeNeedsNoSlot(t *testing.T) {
	t.Parallel()
	ns := api.ScopeNamespace(api.ResourceScopeWorkspace, "one")
	f := newAgentFixture(t, 1, &api.Agent{
		ObjectMeta: metav1.ObjectMeta{Name: "agent", Namespace: ns, UID: "agent"},
	})
	lease := &coordinationv1.Lease{
		ObjectMeta: metav1.ObjectMeta{Name: "agent" + api.AgentActivityLeaseSuffix, Namespace: ns},
		Spec:       coordinationv1.LeaseSpec{RenewTime: &metav1.MicroTime{}},
	}
	leases := f.leases.CoordinationV1().Leases(ns)
	if _, err := leases.Create(t.Context(), lease, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	req := &pb.WakeAgentRequest{
		Agent:       &pb.AgentRef{Scope: agentScope("one"), Name: "agent", Uid: "agent"},
		RetryFailed: true,
	}
	var renewed metav1.MicroTime
	for i := range 2 {
		if _, err := f.Wake(t.Context(), req); err != nil {
			t.Fatal(err)
		}
		lease, err := leases.Get(t.Context(), lease.Name, metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			renewed = *lease.Spec.RenewTime
		}
		if renewed.IsZero() || !lease.Spec.RenewTime.Equal(&renewed) {
			t.Fatalf("wake %d renewed the lease at %v, want one renewal", i, lease.Spec.RenewTime)
		}
	}
	page, err := f.List(t.Context(), &pb.ListAgentsRequest{Scope: agentScope("one")})
	if err != nil || len(page.Items) != 1 {
		t.Fatalf("agents after wake = %v, %v, want the original", page, err)
	}
}

// TestListAgentsHidesScriptsAndEnvironment also bounds the reply.
func TestListAgentsHidesScriptsAndEnvironment(t *testing.T) {
	t.Parallel()
	const count = 12
	objects := make([]client.Object, 0, count)
	for i := range count {
		objects = append(objects, &api.Agent{
			ObjectMeta: metav1.ObjectMeta{
				Name:      fmt.Sprintf("agent-%02d", i),
				Namespace: api.ScopeNamespace(api.ResourceScopeWorkspace, "one"),
			},
			Spec: api.AgentSpec{
				Instruction: strings.Repeat("x", 32000),
				Env:         []corev1.EnvVar{{Name: "KEY", Value: "marker"}},
				Tools:       []api.AgentTool{{Name: "tool"}},
			},
		})
	}
	f := newAgentFixture(t, 50, objects...)
	page, err := f.List(t.Context(), &pb.ListAgentsRequest{Scope: agentScope("one")})
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range page.Items {
		var spec api.AgentSpec
		if err := json.Unmarshal(item.SpecJson, &spec); err != nil {
			t.Fatal(err)
		}
		if spec.Env != nil || spec.Tools != nil || len(spec.Instruction) != 32000 {
			t.Fatalf("listed env %v, tools %v, %d characters of instructions", spec.Env, spec.Tools, len(spec.Instruction))
		}
	}
	if _, err := f.List(t.Context(), &pb.ListAgentsRequest{Scope: agentScope("three")}); err == nil || apierrors.IsNotFound(err) {
		t.Fatalf("listed agents of an unknown workspace: %v", err)
	}
}

// TestModelsFollowTheAgentsSandbox names a private provider's model without
// exposing its configuration.
func TestModelsFollowTheAgentsSandbox(t *testing.T) {
	t.Parallel()
	ns := api.ScopeNamespace(api.ResourceScopeWorkspace, "one")
	model := api.InferenceModelRef{
		Scope:    api.ResourceScopeWorkspace,
		Provider: "private",
		Model:    "llama",
	}
	f := newAgentFixture(t, 5,
		&api.Agent{
			ObjectMeta: metav1.ObjectMeta{Name: "agent", Namespace: ns, UID: "agent"},
			Spec: api.AgentSpec{
				SandboxRef: api.ResourceReference{Scope: api.ResourceScopeWorkspace, Name: "sandbox"},
			},
		},
		&api.Sandbox{
			ObjectMeta: metav1.ObjectMeta{Name: "sandbox", Namespace: ns},
			Spec: api.SandboxSpec{
				Inference: api.SandboxInference{
					Models:       []api.InferenceModelRef{model},
					DefaultModel: model,
				},
			},
		},
		&api.InferenceProvider{
			ObjectMeta: metav1.ObjectMeta{Name: "private", Namespace: ns},
			Spec:       api.InferenceProviderSpec{CatalogProvider: "ollama"},
		},
	)
	models, err := f.Models(t.Context(), &pb.AgentRef{Scope: agentScope("one"), Name: "agent", Uid: "agent"})
	if err != nil {
		t.Fatal(err)
	}
	if len(models.Models) != 1 || models.Models[0].ModelId != "llama" || !slices.Equal(models.Models[0].Providers, []string{"ollama"}) {
		t.Fatalf("models = %v", models)
	}
}
