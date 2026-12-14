/*
Copyright 2026 AccuKnox Inc.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/accuknox/agentz/internal/authorization"
	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

const (
	testOrganizationID = "organization-1"
	testUserID         = "user-1"
	testOrgNamespace   = "org-namespace"
	testWorkspaceID    = "workspace-1"
	testWorkspaceNS    = "workspace-namespace"
)

type sandboxQueries struct {
	gatewaydb.Querier
	permissions []gatewaydb.GatewayResolvePermissionsRow
	workspace   gatewaydb.Workspace
	events      []gatewaydb.GatewayCreateEventTrailEventParams
}

type generatedSandboxListCase struct {
	name         string
	workspaceID  string
	permissionNS string
	wantSandbox  string
}

type sandboxEnvironmentCase struct {
	name      string
	condition *metav1.Condition
	stale     bool
	want      gatewayapi.SandboxEnvironment
}

type sandboxMutationAuthorizationCase struct {
	name       string
	userID     string
	operation  authorization.Operation
	action     gatewaydb.PermissionAction
	wantStatus int
}

// GatewayCreateEventTrailEvent captures audit records from sandbox mutations.
func (q *sandboxQueries) GatewayCreateEventTrailEvent(_ context.Context, arg gatewaydb.GatewayCreateEventTrailEventParams) (gatewaydb.EventTrailEvent, error) {
	q.events = append(q.events, arg)
	return gatewaydb.EventTrailEvent{}, nil
}

// GatewayResolvePermissions returns the fixture permissions.
func (q *sandboxQueries) GatewayResolvePermissions(context.Context, gatewaydb.GatewayResolvePermissionsParams) ([]gatewaydb.GatewayResolvePermissionsRow, error) {
	return q.permissions, nil
}

// GatewayGetWorkspace returns the fixture workspace only within its organization.
func (q *sandboxQueries) GatewayGetWorkspace(_ context.Context, arg gatewaydb.GatewayGetWorkspaceParams) (gatewaydb.Workspace, error) {
	if arg.ID == q.workspace.ID && arg.OrganizationID == q.workspace.OrganizationID {
		return q.workspace, nil
	}
	return gatewaydb.Workspace{}, pgx.ErrNoRows
}

// GatewayListWorkspaceInheritedResources returns no inherited resources for the fixture.
func (q *sandboxQueries) GatewayListWorkspaceInheritedResources(context.Context, gatewaydb.GatewayListWorkspaceInheritedResourcesParams) ([]gatewaydb.GatewayListWorkspaceInheritedResourcesRow, error) {
	return []gatewaydb.GatewayListWorkspaceInheritedResourcesRow{}, nil
}

// GatewayListUsersByID returns the authenticated fixture user.
func (q *sandboxQueries) GatewayListUsersByID(context.Context, []string) ([]gatewaydb.GatewayListUsersByIDRow, error) {
	return []gatewaydb.GatewayListUsersByIDRow{{ID: testUserID, Name: "Test User", Email: "test@example.com"}}, nil
}

func TestGeneratedSandboxListSelectsAuthorizedNamespace(t *testing.T) {
	t.Parallel()

	tests := []generatedSandboxListCase{
		{name: "Organisation", wantSandbox: "organization-sandbox"},
		{
			name:         "Workspace",
			workspaceID:  testWorkspaceID,
			permissionNS: testWorkspaceID,
			wantSandbox:  "workspace-sandbox",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			queries := &sandboxQueries{
				permissions: []gatewaydb.GatewayResolvePermissionsRow{{
					Active:      true,
					WorkspaceID: pgtype.Text{String: tt.permissionNS, Valid: tt.permissionNS != ""},
					Resource: gatewaydb.NullPermissionResource{
						PermissionResource: gatewaydb.PermissionResourceSandbox,
						Valid:              true,
					},
					Action: gatewaydb.NullPermissionAction{
						PermissionAction: gatewaydb.PermissionActionRead,
						Valid:            true,
					},
				}},
				workspace: gatewaydb.Workspace{
					ID:             testWorkspaceID,
					OrganizationID: testOrganizationID,
					Namespace:      testWorkspaceNS,
					State:          gatewaydb.WorkspaceStateReady,
				},
			}
			svc := sandboxTestService(t, queries)
			router := chi.NewRouter()
			gatewayapi.HandlerWithOptions(
				svc,
				gatewayapi.ChiServerOptions{
					BaseRouter:  router,
					Middlewares: []gatewayapi.MiddlewareFunc{sandboxTestAuth},
				},
			)

			req := httptest.NewRequest(http.MethodGet, "/api/sandbox", nil)
			if tt.workspaceID != "" {
				req.Header.Set("X-AgentZ-Workspace-ID", tt.workspaceID)
			}
			res := httptest.NewRecorder()
			router.ServeHTTP(res, req)
			if res.Code != http.StatusOK {
				t.Fatalf("status = %d, body = %s", res.Code, res.Body.String())
			}

			var body gatewayapi.ListSandboxesResponse
			if err := json.Unmarshal(res.Body.Bytes(), &body); err != nil {
				t.Fatalf("decode response: %v", err)
			}
			if len(body.Sandboxes) != 1 || body.Sandboxes[0].Name != tt.wantSandbox {
				t.Fatalf("sandboxes = %#v, want only %q", body.Sandboxes, tt.wantSandbox)
			}
		})
	}
}

// TestSandboxEnvironmentFollowsCurrentCondition reports the environment as
// building until the EnvironmentReady condition describes the current spec.
func TestSandboxEnvironmentFollowsCurrentCondition(t *testing.T) {
	t.Parallel()

	tests := []sandboxEnvironmentCase{
		{
			name: "NotReconciled",
			want: gatewayapi.SandboxEnvironment{State: gatewayapi.SandboxEnvironmentBuilding},
		},
		{
			name: "Building",
			condition: &metav1.Condition{
				Status:  metav1.ConditionFalse,
				Reason:  agentzv1alpha1.SandboxReasonEnvironmentBuilding,
				Message: "queued",
			},
			want: gatewayapi.SandboxEnvironment{
				State:   gatewayapi.SandboxEnvironmentBuilding,
				Message: "queued",
			},
		},
		{
			name: "Built",
			condition: &metav1.Condition{
				Status:  metav1.ConditionTrue,
				Reason:  agentzv1alpha1.SandboxReasonEnvironmentBuilt,
				Message: "built",
			},
			want: gatewayapi.SandboxEnvironment{
				State:   gatewayapi.SandboxEnvironmentReady,
				Message: "built",
			},
		},
		{
			name: "BuiltForEarlierSpec",
			condition: &metav1.Condition{
				Status:  metav1.ConditionTrue,
				Reason:  agentzv1alpha1.SandboxReasonEnvironmentBuilt,
				Message: "built",
			},
			stale: true,
			want:  gatewayapi.SandboxEnvironment{State: gatewayapi.SandboxEnvironmentBuilding},
		},
		{
			name: "BuildFailed",
			condition: &metav1.Condition{
				Status:  metav1.ConditionFalse,
				Reason:  agentzv1alpha1.SandboxReasonEnvironmentBuildFailed,
				Message: "attribute 'nope' missing",
			},
			want: gatewayapi.SandboxEnvironment{
				State:   gatewayapi.SandboxEnvironmentFailed,
				Message: "attribute 'nope' missing",
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			queries := &sandboxQueries{
				permissions: []gatewaydb.GatewayResolvePermissionsRow{{
					Active: true,
					Resource: gatewaydb.NullPermissionResource{
						PermissionResource: gatewaydb.PermissionResourceSandbox,
						Valid:              true,
					},
					Action: gatewaydb.NullPermissionAction{
						PermissionAction: gatewaydb.PermissionActionRead,
						Valid:            true,
					},
				}},
			}
			svc := sandboxTestService(t, queries)
			sandbox := &agentzv1alpha1.Sandbox{}
			key := ctrlclient.ObjectKey{Namespace: testOrgNamespace, Name: "organization-sandbox"}
			if err := svc.kube.client.Get(t.Context(), key, sandbox); err != nil {
				t.Fatal(err)
			}
			if tt.condition != nil {
				tt.condition.Type = agentzv1alpha1.SandboxConditionEnvironmentReady
				tt.condition.ObservedGeneration = sandbox.Generation
				if tt.stale {
					tt.condition.ObservedGeneration--
				}
				sandbox.Status.Conditions = []metav1.Condition{*tt.condition}
				if err := svc.kube.client.Update(t.Context(), sandbox); err != nil {
					t.Fatal(err)
				}
			}
			router := chi.NewRouter()
			gatewayapi.HandlerWithOptions(
				svc,
				gatewayapi.ChiServerOptions{
					BaseRouter:  router,
					Middlewares: []gatewayapi.MiddlewareFunc{sandboxTestAuth},
				},
			)

			res := httptest.NewRecorder()
			router.ServeHTTP(res, httptest.NewRequest(http.MethodGet, "/api/sandbox", nil))
			if res.Code != http.StatusOK {
				t.Fatalf("status = %d, body = %s", res.Code, res.Body.String())
			}
			var body gatewayapi.ListSandboxesResponse
			if err := json.Unmarshal(res.Body.Bytes(), &body); err != nil {
				t.Fatalf("decode response: %v", err)
			}
			if len(body.Sandboxes) != 1 || body.Sandboxes[0].Environment != tt.want {
				t.Fatalf("sandboxes = %#v, want environment %#v", body.Sandboxes, tt.want)
			}
		})
	}
}

func TestSandboxMutationAuthorizationIncludesCreatorPrivilege(t *testing.T) {
	t.Parallel()

	tests := []sandboxMutationAuthorizationCase{
		{
			name:      "creator with Create may modify",
			userID:    testUserID,
			operation: authorization.OperationUpdateSandbox,
			action:    gatewaydb.PermissionActionCreate,
		},
		{
			name:      "creator with Create may delete",
			userID:    testUserID,
			operation: authorization.OperationDeleteSandbox,
			action:    gatewaydb.PermissionActionCreate,
		},
		{
			name:       "non-creator with Create may not modify",
			userID:     "user-2",
			operation:  authorization.OperationUpdateSandbox,
			action:     gatewaydb.PermissionActionCreate,
			wantStatus: http.StatusForbidden,
		},
		{
			name:      "broad Modify allows a non-creator",
			userID:    "user-2",
			operation: authorization.OperationUpdateSandbox,
			action:    gatewaydb.PermissionActionModify,
		},
		{
			name:      "broad Delete allows a non-creator",
			userID:    "user-2",
			operation: authorization.OperationDeleteSandbox,
			action:    gatewaydb.PermissionActionDelete,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			queries := &sandboxQueries{
				permissions: []gatewaydb.GatewayResolvePermissionsRow{{
					Active: true,
					Resource: gatewaydb.NullPermissionResource{
						PermissionResource: gatewaydb.PermissionResourceSandbox,
						Valid:              true,
					},
					Action: gatewaydb.NullPermissionAction{
						PermissionAction: tt.action,
						Valid:            true,
					},
				}},
			}
			svc := sandboxTestService(t, queries)
			ctx := context.Background()
			ctx = context.WithValue(
				ctx,
				authContextKey{},
				requestAuth{
					claims: &gatewayClaims{OrganizationID: testOrganizationID, UserID: tt.userID},
				},
			)
			ctx = context.WithValue(
				ctx,
				tenantContextKey{},
				tenantRequest{
					tenant: &agentzv1alpha1.Tenant{
						Spec:   agentzv1alpha1.TenantSpec{OrganizationID: testOrganizationID},
						Status: agentzv1alpha1.TenantStatus{Namespace: testOrgNamespace},
					},
				},
			)
			scope, ok := tt.operation.BearerScope()
			if !ok {
				t.Fatalf("operation %q is not mapped", tt.operation)
			}
			// The generated context key is a string constant owned by oapi-codegen.
			ctx = context.WithValue(ctx, gatewayapi.GatewayBearerScopes, []string{scope}) //nolint:staticcheck

			_, apiErr := svc.resolveScopedAccess(ctx, "", "organization-sandbox", tt.operation)
			if tt.wantStatus == 0 && apiErr != nil {
				t.Fatalf("error = %#v, want authorized", apiErr)
			}
			if tt.wantStatus != 0 && (apiErr == nil || apiErr.Status != tt.wantStatus) {
				t.Fatalf("error = %#v, want status %d", apiErr, tt.wantStatus)
			}
		})
	}
}

func TestValidateSandboxDependenciesAllowsWorkspaceReadForInheritedResources(t *testing.T) {
	t.Parallel()

	read := func(resource gatewaydb.PermissionResource) gatewaydb.GatewayResolvePermissionsRow {
		return gatewaydb.GatewayResolvePermissionsRow{
			Active:      true,
			WorkspaceID: pgtype.Text{String: testWorkspaceID, Valid: true},
			Resource: gatewaydb.NullPermissionResource{
				PermissionResource: resource,
				Valid:              true,
			},
			Action: gatewaydb.NullPermissionAction{
				PermissionAction: gatewaydb.PermissionActionRead,
				Valid:            true,
			},
		}
	}
	queries := &sandboxQueries{
		permissions: []gatewaydb.GatewayResolvePermissionsRow{
			read(gatewaydb.PermissionResourceSkill),
			read(gatewaydb.PermissionResourceMcpConnection),
			read(gatewaydb.PermissionResourceInferenceProvider),
		},
	}
	effective, err := authorization.New(queries).Resolve(
		context.Background(),
		authorization.Subject{
			UserID:         testUserID,
			OrganizationID: testOrganizationID,
		},
	)
	if err != nil {
		t.Fatalf("resolve permissions: %v", err)
	}

	svc := sandboxTestService(t, queries)
	ctx := context.Background()
	sandbox := &agentzv1alpha1.Sandbox{
		Spec: agentzv1alpha1.SandboxSpec{
			Skills: []agentzv1alpha1.ResourceReference{{
				Scope: agentzv1alpha1.ResourceScopeOrganisation,
				Name:  "skill",
			}},
			MCPConnectionRefs: []agentzv1alpha1.MCPConnectionRef{{
				ResourceReference: agentzv1alpha1.ResourceReference{
					Scope: agentzv1alpha1.ResourceScopeOrganisation,
					Name:  "mcp",
				},
			}},
			Inference: agentzv1alpha1.SandboxInference{
				Models: []agentzv1alpha1.InferenceModelRef{{
					Scope:    agentzv1alpha1.ResourceScopeOrganisation,
					Provider: "provider",
					Model:    "model",
				}},
			},
		},
	}
	access := resourceAccess{
		userID:         testUserID,
		organizationID: testOrganizationID,
		effective:      effective,
		namespace:      testWorkspaceNS,
		workspaceID:    testWorkspaceID,
	}
	fields, err := svc.validateSandboxDependencies(ctx, access, sandbox)
	if err != nil {
		t.Fatalf("validate Sandbox dependencies: %v", err)
	}
	if len(fields) != 0 {
		t.Fatalf("dependency errors = %#v, want none", fields)
	}
}

func TestUpdateSecretSandboxHostsAllowsInheritedSandbox(t *testing.T) {
	t.Parallel()

	organizationNamespace := agentzv1alpha1.ScopeNamespace(agentzv1alpha1.ResourceScopeOrganisation, testOrganizationID)
	agt := &agentzv1alpha1.Agent{
		ObjectMeta: metav1.ObjectMeta{Name: "agent", Namespace: testWorkspaceNS},
		Spec: agentzv1alpha1.AgentSpec{
			SandboxRef: agentzv1alpha1.ResourceReference{
				Scope: agentzv1alpha1.ResourceScopeOrganisation,
				Name:  "organization-sandbox",
			},
		},
	}
	sandbox := &agentzv1alpha1.Sandbox{
		ObjectMeta: metav1.ObjectMeta{
			Name:      agt.Spec.SandboxRef.Name,
			Namespace: organizationNamespace,
		},
		Spec: agentzv1alpha1.SandboxSpec{
			ResourceAudit: agentzv1alpha1.ResourceAudit{
				CreatedByUserID:      testUserID,
				LastModifiedByUserID: testUserID,
			},
		},
	}
	scheme := runtime.NewScheme()
	if err := agentzv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	var sandboxWrites atomic.Int32
	client := interceptor.NewClient(fake.NewClientBuilder().WithScheme(scheme).WithObjects(agt, sandbox).Build(), interceptor.Funcs{
		Update: func(ctx context.Context, c ctrlclient.WithWatch, obj ctrlclient.Object, opts ...ctrlclient.UpdateOption) error {
			if _, ok := obj.(*agentzv1alpha1.Sandbox); ok {
				sandboxWrites.Add(1)
			}
			return c.Update(ctx, obj, opts...)
		},
	})
	svc := &Service{kube: kubeClients{client: client}}

	warning, apiErr := svc.updateSecretSandboxHosts(context.Background(), testWorkspaceNS, agt.Name, gatewayClaims{UserID: "user-2"}, []string{"api.example.com"})
	if apiErr != nil {
		t.Fatalf("updateSecretSandboxHosts() error = %v, want inherited sandbox unchanged", apiErr)
	}
	if warning == nil || warning.Code != gatewayapi.InheritedSandboxNotUpdated {
		t.Fatalf("updateSecretSandboxHosts() warning = %#v, want inherited sandbox warning", warning)
	}
	if n := sandboxWrites.Load(); n != 0 {
		t.Fatalf("inherited sandbox was written %d times, want none", n)
	}
}

// TestUpdateSecretSandboxHostsRequiresSandboxUpdate widens a shared Sandbox
// only for a caller who may update that Sandbox.
func TestUpdateSecretSandboxHostsRequiresSandboxUpdate(t *testing.T) {
	t.Parallel()

	tests := []sandboxMutationAuthorizationCase{
		{name: "secret writer without Sandbox permission", userID: "user-2", wantStatus: http.StatusForbidden},
		{name: "non-creator with Create", userID: "user-2", action: gatewaydb.PermissionActionCreate, wantStatus: http.StatusForbidden},
		{name: "creator with Create", userID: testUserID, action: gatewaydb.PermissionActionCreate},
		{name: "broad Modify", userID: "user-2", action: gatewaydb.PermissionActionModify},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			queries := &sandboxQueries{workspace: gatewaydb.Workspace{
				ID:             testWorkspaceID,
				OrganizationID: testOrganizationID,
				Namespace:      testWorkspaceNS,
				State:          gatewaydb.WorkspaceStateReady,
			}}
			if tt.action != "" {
				queries.permissions = []gatewaydb.GatewayResolvePermissionsRow{{
					Active:      true,
					WorkspaceID: pgtype.Text{String: testWorkspaceID, Valid: true},
					Resource:    gatewaydb.NullPermissionResource{PermissionResource: gatewaydb.PermissionResourceSandbox, Valid: true},
					Action:      gatewaydb.NullPermissionAction{PermissionAction: tt.action, Valid: true},
				}}
			}
			svc := sandboxTestService(t, queries)
			agt := &agentzv1alpha1.Agent{
				ObjectMeta: metav1.ObjectMeta{Name: "agent", Namespace: testWorkspaceNS},
				Spec: agentzv1alpha1.AgentSpec{SandboxRef: agentzv1alpha1.ResourceReference{
					Scope: agentzv1alpha1.ResourceScopeWorkspace,
					Name:  "workspace-sandbox",
				}},
			}
			if err := svc.kube.client.Create(context.Background(), agt); err != nil {
				t.Fatal(err)
			}
			claims := gatewayClaims{OrganizationID: testOrganizationID, WorkspaceID: testWorkspaceID, UserID: tt.userID}
			ctx := context.WithValue(context.Background(), authContextKey{}, requestAuth{claims: &claims})
			ctx = context.WithValue(ctx, tenantContextKey{}, tenantRequest{tenant: &agentzv1alpha1.Tenant{
				Spec:   agentzv1alpha1.TenantSpec{OrganizationID: testOrganizationID},
				Status: agentzv1alpha1.TenantStatus{Namespace: testOrgNamespace},
			}})

			_, apiErr := svc.updateSecretSandboxHosts(ctx, testWorkspaceNS, agt.Name, claims, []string{"api.example.com"})
			if tt.wantStatus == 0 && apiErr != nil {
				t.Fatalf("error = %#v, want authorized", apiErr)
			}
			if tt.wantStatus != 0 && (apiErr == nil || apiErr.Status != tt.wantStatus) {
				t.Fatalf("error = %#v, want status %d", apiErr, tt.wantStatus)
			}
			sandbox := &agentzv1alpha1.Sandbox{}
			key := ctrlclient.ObjectKey{Namespace: testWorkspaceNS, Name: "workspace-sandbox"}
			if err := svc.kube.client.Get(context.Background(), key, sandbox); err != nil {
				t.Fatal(err)
			}
			if widened := slices.Contains(sandbox.Spec.AllowedHosts, "api.example.com"); widened != (tt.wantStatus == 0) {
				t.Fatalf("sandbox hosts = %v, widened %v", sandbox.Spec.AllowedHosts, widened)
			}
			denied := len(queries.events) == 1 &&
				queries.events[0].Action == "sandbox.modify" &&
				queries.events[0].TargetID == "workspace-sandbox" &&
				queries.events[0].Result == gatewaydb.EventTrailResultDenied
			if denied != (tt.wantStatus != 0) {
				t.Fatalf("events = %+v, want denial recorded %v", queries.events, tt.wantStatus != 0)
			}
		})
	}
}

func TestUpdateSecretSandboxHostsRejectsMetadata(t *testing.T) {
	t.Parallel()
	svc := sandboxTestService(t, &sandboxQueries{})
	agt := &agentzv1alpha1.Agent{
		ObjectMeta: metav1.ObjectMeta{Name: "agent", Namespace: testWorkspaceNS},
		Spec: agentzv1alpha1.AgentSpec{SandboxRef: agentzv1alpha1.ResourceReference{
			Scope: agentzv1alpha1.ResourceScopeWorkspace,
			Name:  "workspace-sandbox",
		}},
	}
	if err := svc.kube.client.Create(context.Background(), agt); err != nil {
		t.Fatal(err)
	}
	_, apiErr := svc.updateSecretSandboxHosts(context.Background(), testWorkspaceNS, agt.Name, gatewayClaims{}, []string{"169.254.169.254"})
	if apiErr == nil || apiErr.Status != http.StatusBadRequest {
		t.Fatalf("error = %#v, want a bad request", apiErr)
	}
}

func sandboxTestService(t *testing.T, queries gatewaydb.Querier) *Service {
	t.Helper()

	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatalf("add core scheme: %v", err)
	}
	if err := agentzv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatalf("add AgentZ scheme: %v", err)
	}
	organizationNamespace := agentzv1alpha1.ScopeNamespace(agentzv1alpha1.ResourceScopeOrganisation, testOrganizationID)
	objects := []ctrlclient.Object{
		&agentzv1alpha1.Tenant{
			ObjectMeta: metav1.ObjectMeta{Name: organizationNamespace},
			Spec:       agentzv1alpha1.TenantSpec{OrganizationID: testOrganizationID},
			Status:     agentzv1alpha1.TenantStatus{Namespace: organizationNamespace},
		},
		&corev1.Namespace{
			ObjectMeta: metav1.ObjectMeta{
				Name:   organizationNamespace,
				Labels: map[string]string{agentzv1alpha1.TenantNameLabel: organizationNamespace},
			},
		},
		&corev1.Namespace{
			ObjectMeta: metav1.ObjectMeta{
				Name: testWorkspaceNS,
				Labels: map[string]string{
					agentzv1alpha1.WorkspaceNameLabel:        testWorkspaceNS,
					agentzv1alpha1.TenantOrganizationIDLabel: organizationNamespace,
				},
			},
		},
		&agentzv1alpha1.Sandbox{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "organization-sandbox",
				Namespace: testOrgNamespace,
			},
			Spec: agentzv1alpha1.SandboxSpec{
				ResourceAudit: agentzv1alpha1.ResourceAudit{
					CreatedByUserID:      testUserID,
					LastModifiedByUserID: testUserID,
				},
			},
		},
		&agentzv1alpha1.Sandbox{
			ObjectMeta: metav1.ObjectMeta{Name: "workspace-sandbox", Namespace: testWorkspaceNS},
			Spec: agentzv1alpha1.SandboxSpec{
				ResourceAudit: agentzv1alpha1.ResourceAudit{
					CreatedByUserID:      testUserID,
					LastModifiedByUserID: testUserID,
				},
			},
		},
		&agentzv1alpha1.Workspace{
			ObjectMeta: metav1.ObjectMeta{Name: testWorkspaceNS},
			Spec: agentzv1alpha1.WorkspaceSpec{
				WorkspaceID:    testWorkspaceID,
				OrganizationID: testOrganizationID,
				SelectedOrganizationResources: agentzv1alpha1.SelectedOrganizationResources{
					InferenceProviders: []string{"provider"},
				},
			},
			Status: agentzv1alpha1.WorkspaceStatus{Namespace: testWorkspaceNS},
		},
		&agentzv1alpha1.InferenceProvider{
			ObjectMeta: metav1.ObjectMeta{Name: "provider", Namespace: organizationNamespace},
			Spec: agentzv1alpha1.InferenceProviderSpec{
				Models: []agentzv1alpha1.InferenceModel{{ID: "model"}},
			},
		},
	}
	return &Service{
		db:   database{queries: queries},
		kube: kubeClients{client: fake.NewClientBuilder().WithScheme(scheme).WithObjects(objects...).Build()},
	}
}

func sandboxTestAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		workspaceID := r.Header.Get("X-AgentZ-Workspace-ID")
		ctx := context.WithValue(
			r.Context(),
			authContextKey{},
			requestAuth{
				claims: &gatewayClaims{
					OrganizationID: testOrganizationID,
					WorkspaceID:    workspaceID,
					UserID:         testUserID,
				},
			},
		)
		ctx = context.WithValue(
			ctx,
			tenantContextKey{},
			tenantRequest{
				tenant: &agentzv1alpha1.Tenant{
					Spec:   agentzv1alpha1.TenantSpec{OrganizationID: testOrganizationID},
					Status: agentzv1alpha1.TenantStatus{Namespace: testOrgNamespace},
				},
			},
		)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// TestSandboxPackageNames admits nixpkgs attribute paths only: the package
// builder splices each name into a Nix expression.
func TestSandboxPackageNames(t *testing.T) {
	t.Parallel()
	spec, err := gatewayapi.GetSwagger()
	if err != nil {
		t.Fatal(err)
	}
	valid := []string{"python3", "nodejs_22", "yq-go", "python3Packages.requests", "gst_all_1.gstreamer", "_1password-cli"}
	invalid := []string{"", " python3", "a b", `x"; builtins.abort "pwned"; y="`, "a${b}", `a\b`, "a,b", "a..b", ".a", "a.", "nixpkgs#hello"}
	for _, request := range []string{"CreateSandboxRequest", "UpdateSandboxRequest"} {
		name := spec.Components.Schemas[request].Value.Properties["packages"].Value.Items.Value
		for _, valid := range valid {
			if err := name.VisitJSON(valid); err != nil {
				t.Errorf("%s rejects %q: %v", request, valid, err)
			}
		}
		for _, invalid := range invalid {
			if name.VisitJSON(invalid) == nil {
				t.Errorf("%s admits %q", request, invalid)
			}
		}
	}
}

func TestSandboxAllowedHostsReportsEveryInvalidEntryByName(t *testing.T) {
	_, apiErr := sandboxAllowedHosts([]string{"localhost", "api.example.com", " 0.0.0.0/0 "})
	if apiErr == nil {
		t.Fatal("sandboxAllowedHosts() error = nil")
	}
	messages := make([]string, 0, len(apiErr.Fields))
	for _, field := range apiErr.Fields {
		messages = append(messages, field.Message)
	}
	want := []string{
		"localhost: must not be localhost",
		"0.0.0.0/0: must not reach loopback, unspecified, link-local, metadata, multicast or translated addresses",
	}
	if !slices.Equal(messages, want) {
		t.Fatalf("messages = %q, want %q", messages, want)
	}
}
