package runtime

import (
	"encoding/json"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/runtime/configuration"
	pb "github.com/accuknox/agentz/internal/runtime/runtimepb"
	api "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

type scheduleFixture struct {
	*workflowSchedules
	t      *testing.T
	client client.WithWatch
	scope  *pb.ConfigurationScope
	agent  *pb.AgentRef
	ns     string
}

// newScheduleFixture serves one ready workspace with a published workflow.
func newScheduleFixture(t *testing.T) *scheduleFixture {
	t.Helper()
	ns := api.ScopeNamespace(api.ResourceScopeWorkspace, "one")
	agent := &api.Agent{
		ObjectMeta: metav1.ObjectMeta{
			Name:        "helper",
			Namespace:   ns,
			UID:         "agent-uid",
			Annotations: map[string]string{configuration.ResourceID: "agent-id"},
		},
	}
	definition := &api.WorkflowDefinition{
		ObjectMeta: metav1.ObjectMeta{
			Name:            api.WorkflowDefinitionName("helper", "digest"),
			Namespace:       ns,
			UID:             "definition-uid",
			OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(agent, api.SchemeGroupVersion.WithKind("Agent"))},
		},
	}
	agents := newAgentFixture(t, 5, agent, definition)
	scope := &pb.ConfigurationScope{
		InstallationId: testInstallation,
		ActorId:        "user",
		Workspace: &pb.WorkspaceRef{
			OrganizationId: testOrganization,
			WorkspaceId:    "one",
			InstallationId: testInstallation,
			Uid:            "one",
		},
	}
	return &scheduleFixture{
		workflowSchedules: &workflowSchedules{
			scopedTarget: scopedTarget{
				Target: configuration.Target{Reader: agents.client, Writer: agents.client},
			},
		},
		t:      t,
		client: agents.client,
		scope:  scope,
		agent: &pb.AgentRef{
			Scope:      scope,
			Name:       "helper",
			Uid:        "agent-uid",
			ResourceId: "agent-id",
		},
		ns: ns,
	}
}

func (f *scheduleFixture) write(req gatewayapi.UpdateWorkflowScheduleRequest, change *pb.ConfigurationChange) *pb.ScheduleWrite {
	f.t.Helper()
	settings, err := json.Marshal(req)
	if err != nil {
		f.t.Fatal(err)
	}
	return &pb.ScheduleWrite{
		Change:       change,
		Agent:        f.agent,
		WorkflowName: "digest",
		SettingsJson: settings,
	}
}

func (f *scheduleFixture) stage(name, operation string) *pb.ScheduleRecord {
	f.t.Helper()
	change := &pb.ConfigurationChange{
		Scope:       f.scope,
		Name:        name,
		ResourceId:  name + "-id",
		OperationId: operation,
		Digest:      "d",
	}
	record, err := f.Stage(f.t.Context(), f.write(gatewayapi.UpdateWorkflowScheduleRequest{Schedule: new("0 9 * * *")}, change))
	if err != nil {
		f.t.Fatal(err)
	}
	return record
}

func (f *scheduleFixture) change(record *pb.ScheduleRecord, operation string) *pb.ConfigurationChange {
	return &pb.ConfigurationChange{
		Scope:       f.scope,
		Name:        record.Name,
		ResourceId:  record.ResourceId,
		Uid:         record.Uid,
		Generation:  record.Generation,
		Predecessor: record.Decision,
		OperationId: operation,
		Digest:      "d",
	}
}

// create stages and activates a schedule the controller has observed.
func (f *scheduleFixture) create(name string) *pb.ScheduleRecord {
	f.t.Helper()
	change := f.change(f.stage(name, "create-"+name), "create-"+name)
	record, err := f.Save(f.t.Context(), f.write(gatewayapi.UpdateWorkflowScheduleRequest{Schedule: new("0 9 * * *")}, change))
	if err != nil {
		f.t.Fatal(err)
	}
	return record
}

func (f *scheduleFixture) get(name string) *api.WorkflowSchedule {
	f.t.Helper()
	obj := &api.WorkflowSchedule{}
	err := f.client.Get(f.t.Context(), client.ObjectKey{Namespace: f.ns, Name: name}, obj)
	if err != nil {
		f.t.Fatal(err)
	}
	return obj
}

func (f *scheduleFixture) restriction(record *pb.ScheduleRecord, action pb.ScheduleRestriction_Action, sequence int64) *pb.ScheduleRestriction {
	return &pb.ScheduleRestriction{
		Scope:      f.scope,
		Name:       record.Name,
		ResourceId: record.ResourceId,
		Uid:        record.Uid,
		Action:     action,
		Sequence:   sequence,
	}
}

func TestScheduleIsInertUntilSaved(t *testing.T) {
	f := newScheduleFixture(t)
	record := f.stage("nightly", "create")
	page, err := f.List(t.Context(), &pb.ListSchedulesRequest{Scope: f.scope})
	if err != nil || len(page.Items) != 0 {
		t.Fatalf("staged schedule is listed: %v, %v", page, err)
	}
	if !configuration.Staged(f.get("nightly")) {
		t.Fatal("schedule is live before it was saved")
	}
	change := f.change(record, "create")
	if _, err := f.Save(t.Context(), f.write(gatewayapi.UpdateWorkflowScheduleRequest{Schedule: new("0 9 * * *")}, change)); err != nil {
		t.Fatal(err)
	}
	obj := f.get("nightly")
	owner := metav1.GetControllerOf(obj)
	if configuration.Staged(obj) || owner == nil || owner.Kind != "WorkflowDefinition" || owner.UID != "definition-uid" {
		t.Fatalf("saved schedule = %+v", obj.ObjectMeta)
	}
	if _, err := f.Resolve(t.Context(), change); err != nil {
		t.Fatalf("resolve after a lost reply: %v", err)
	}
}

func TestScheduleNeedsPublishedWorkflow(t *testing.T) {
	f := newScheduleFixture(t)
	write := f.write(gatewayapi.UpdateWorkflowScheduleRequest{Schedule: new("0 9 * * *")},
		&pb.ConfigurationChange{
			Scope:       f.scope,
			Name:        "nightly",
			ResourceId:  "id",
			OperationId: "create",
			Digest:      "d",
		})
	write.WorkflowName = "unpublished"
	if _, err := f.Stage(t.Context(), write); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("err = %v", err)
	}
}

// An interrupted edit that never arrived must lose to a pause that did.
func TestPauseSupersedesAnEditInFlight(t *testing.T) {
	f := newScheduleFixture(t)
	record := f.create("nightly")
	edit := f.change(record, "edit")
	if _, err := f.Restrict(t.Context(), f.restriction(record, pb.ScheduleRestriction_SUSPEND, 1)); err != nil {
		t.Fatal(err)
	}
	// The fake client does not count generations, so do what the API server does.
	obj := f.get("nightly")
	obj.Generation++
	if err := f.client.Update(t.Context(), obj); err != nil {
		t.Fatal(err)
	}
	_, err := f.Save(t.Context(), f.write(gatewayapi.UpdateWorkflowScheduleRequest{
		Suspend:  new(false),
		Schedule: new("* * * * *"),
	}, edit))
	if status.Code(err) != codes.Aborted {
		t.Fatalf("late edit = %v, want it refused", err)
	}
	if obj := f.get("nightly"); !obj.Spec.Suspend || obj.Spec.Schedule != "0 9 * * *" {
		t.Fatalf("spec = %+v", obj.Spec)
	}
}

func TestRepeatedPauseKeepsALaterResume(t *testing.T) {
	f := newScheduleFixture(t)
	record := f.create("nightly")
	pause := f.restriction(record, pb.ScheduleRestriction_SUSPEND, 1)
	applied, err := f.Restrict(t.Context(), pause)
	if err != nil || !f.get("nightly").Spec.Suspend {
		t.Fatalf("pause = %v, %v", applied, err)
	}
	resume := f.change(applied.Schedule, "resume")
	if _, err := f.Save(t.Context(), f.write(gatewayapi.UpdateWorkflowScheduleRequest{Suspend: new(false)}, resume)); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Restrict(t.Context(), pause); err != nil {
		t.Fatal(err)
	}
	if f.get("nightly").Spec.Suspend {
		t.Fatal("a repeated pause undid the resume")
	}
	if _, err := f.Restrict(t.Context(), f.restriction(record, pb.ScheduleRestriction_SUSPEND, 2)); err != nil {
		t.Fatal(err)
	}
	if !f.get("nightly").Spec.Suspend {
		t.Fatal("a new pause had no effect")
	}
}

// A pause counts as applied only once the schedule controller has seen it.
func TestPauseWaitsForTheController(t *testing.T) {
	f := newScheduleFixture(t)
	record := f.create("nightly")
	obj := f.get("nightly")
	obj.Generation = 5
	if err := f.client.Update(t.Context(), obj); err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	applied, err := f.Restrict(t.Context(), f.restriction(record, pb.ScheduleRestriction_SUSPEND, 1))
	if err != nil || applied.Complete || time.Since(started) < restrictionWait {
		t.Fatalf("unobserved pause = %v, %v", applied, err)
	}
	obj = f.get("nightly")
	obj.Status.ObservedGeneration = obj.Generation
	if err := f.client.Update(t.Context(), obj); err != nil {
		t.Fatal(err)
	}
	applied, err = f.Restrict(t.Context(), f.restriction(record, pb.ScheduleRestriction_SUSPEND, 1))
	if err != nil || !applied.Complete {
		t.Fatalf("observed pause = %v, %v", applied, err)
	}
}

func TestDeletionSparesOtherSchedules(t *testing.T) {
	f := newScheduleFixture(t)
	record := f.create("nightly")
	f.create("weekly")
	deletion := f.restriction(record, pb.ScheduleRestriction_DELETE, 1)
	for range 2 {
		if applied, err := f.Restrict(t.Context(), deletion); err != nil || !applied.Complete {
			t.Fatalf("deletion = %v, %v", applied, err)
		}
	}
	f.get("weekly")

	// The same name later belongs to another schedule.
	replacement := f.get("weekly").DeepCopy()
	replacement.ObjectMeta = metav1.ObjectMeta{
		Name:        "nightly",
		Namespace:   f.ns,
		Annotations: map[string]string{configuration.ResourceID: "other"},
	}
	if err := f.client.Create(t.Context(), replacement); err != nil {
		t.Fatal(err)
	}
	if applied, err := f.Restrict(t.Context(), deletion); err != nil || !applied.Complete {
		t.Fatalf("repeated deletion = %v, %v", applied, err)
	}
	if got := f.get("nightly").UID; got != replacement.UID || string(got) == record.Uid {
		t.Fatalf("schedule = %s, want the replacement %s untouched", got, replacement.UID)
	}
	_, err := f.Restrict(t.Context(), f.restriction(record, pb.ScheduleRestriction_SUSPEND, 2))
	if status.Code(err) != codes.NotFound {
		t.Fatalf("pausing a replaced schedule = %v", err)
	}
}

func TestScheduleScopeIsEnforced(t *testing.T) {
	f := newScheduleFixture(t)
	record := f.create("nightly")
	other := &pb.ConfigurationScope{
		InstallationId: testInstallation,
		ActorId:        "user",
		Workspace: &pb.WorkspaceRef{
			OrganizationId: testOrganization,
			WorkspaceId:    "two",
			InstallationId: testInstallation,
			Uid:            "two",
		},
	}
	deletion := f.restriction(record, pb.ScheduleRestriction_DELETE, 1)
	deletion.Scope = other
	if _, err := f.Restrict(t.Context(), deletion); err != nil {
		t.Fatal(err)
	}
	f.get("nightly")
	write := f.write(gatewayapi.UpdateWorkflowScheduleRequest{Schedule: new("0 9 * * *")},
		&pb.ConfigurationChange{
			Scope:       other,
			Name:        "stolen",
			ResourceId:  "id",
			OperationId: "create",
			Digest:      "d",
		})
	if _, err := f.Stage(t.Context(), write); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("staging for another workspace's agent = %v", err)
	}
	deletion.Scope = &pb.ConfigurationScope{
		InstallationId: "another",
		ActorId:        "user",
		Workspace: &pb.WorkspaceRef{
			OrganizationId: testOrganization,
			WorkspaceId:    "one",
			InstallationId: "another",
			Uid:            "one",
		},
	}
	if _, err := f.Restrict(t.Context(), deletion); err == nil {
		t.Fatal("another installation deleted the schedule")
	}
	f.get("nightly")
}
