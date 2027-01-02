package gateway

import (
	"context"
	"net/http"
	"slices"
	"testing"

	"github.com/google/uuid"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/resources"
	pb "github.com/accuknox/agentz/internal/runtime/runtimepb"
	"github.com/accuknox/agentz/internal/skill"
	agentwebhook "github.com/accuknox/agentz/internal/webhook/v1alpha1/agent"
	api "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

func TestWorkerReferenceErrors(t *testing.T) {
	t.Parallel()
	id := uuid.New()
	ns := api.ScopeNamespace(api.ResourceScopeWorkspace, testWorkspaceID)
	ws := &api.Workspace{
		ObjectMeta: metav1.ObjectMeta{Name: ns, UID: "ws"},
		Spec: api.WorkspaceSpec{
			WorkspaceID:    testWorkspaceID,
			OrganizationID: testOrganizationID,
			Type:           api.WorkspaceTypeGeneral,
		},
		Status: api.WorkspaceStatus{State: api.WorkspaceStateReady, Namespace: ns},
	}
	namespace := &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			Name: ns,
			Labels: map[string]string{
				api.WorkspaceNameLabel:        ns,
				api.TenantOrganizationIDLabel: api.ScopeNamespace(api.ResourceScopeOrganisation, testOrganizationID),
			},
		},
	}
	agent := &api.Agent{
		ObjectMeta: metav1.ObjectMeta{Name: "helper", Namespace: ns, UID: "agent"},
	}
	interceptors := interceptor.Funcs{
		Create: func(ctx context.Context, c client.WithWatch, obj client.Object, _ ...client.CreateOption) error {
			box := obj.(*api.Sandbox)
			fields := skill.ValidateReferences(ctx, c, ns, box.Spec.Skills)
			return apierrors.NewInvalid(box.GroupVersionKind().GroupKind(), box.Name, fields)
		},
		Update: func(ctx context.Context, c client.WithWatch, obj client.Object, _ ...client.UpdateOption) error {
			_, err := agentwebhook.NewValidator(c, resources.Tiers{}).ValidateUpdate(ctx, agent, obj.(*api.Agent))
			return err
		},
	}
	cluster := newTestCluster(t, testOrganizationID, id, interceptors, ws, namespace, agent)
	scope := resourceAccess{
		organizationID: testOrganizationID,
		workspaceID:    testWorkspaceID,
		userID:         testUserID,
		installationID: id.String(),
		owner:          metav1.OwnerReference{UID: ws.UID},
	}
	change := &pb.ConfigurationChange{
		Scope:       scope.configurationScope(),
		Name:        "box",
		ResourceId:  "box",
		OperationId: "op",
		Digest:      "digest",
	}
	const skills = `"skills":[{"scope":"Workspace","name":"missing"},{"scope":"Organisation","name":"unselected"}]`
	want := []gatewayapi.FieldError{
		{Field: "skills[0].name", Message: "skill not found"},
		{
			Field:   "skills[1].scope",
			Message: "scope is not available from the selected Sandbox scope",
		},
	}
	check := func(err error, expected []gatewayapi.FieldError) {
		t.Helper()
		if err == nil {
			t.Fatal("write accepted with invalid references")
		}
		got := configurationError(err)
		invalid := got.Status == http.StatusBadRequest && got.Code == "invalid_request"
		if !invalid || !slices.Equal(got.Fields, expected) {
			t.Fatalf("got %d %s %v (%v), want 400 invalid_request %v", got.Status, got.Code, got.Fields, err, expected)
		}
	}
	_, err := pb.NewSandboxesClient(cluster).Stage(t.Context(), &pb.SandboxWrite{Change: change, SpecJson: []byte(`{` + skills + `}`)})
	check(err, want)

	change.Name, change.Uid, change.ResourceId = agent.Name, string(agent.UID), ""
	missing := map[string]gatewayapi.FieldError{
		"Workspace": {Field: "sandbox", Message: "sandbox not found"},
		"Organisation": {
			Field:   "sandbox.scope",
			Message: "scope cannot be resolved from the active Workspace",
		},
	}
	for scope, field := range missing {
		settings := []byte(`{"sandbox":{"scope":"` + scope + `","name":"missing"},` + skills + `}`)
		_, err := pb.NewAgentLifecycleClient(cluster).Save(t.Context(), &pb.AgentWrite{Change: change, SettingsJson: settings})
		check(err, append([]gatewayapi.FieldError{field}, want...))
	}
}
