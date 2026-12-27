package gateway

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	agw "github.com/agentgateway/agentgateway/controller/api/v1alpha1/agentgateway"
	"github.com/go-chi/chi/v5"
	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"golang.org/x/sync/semaphore"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"

	dashboarddb "github.com/accuknox/agentz/internal/gateway/dashboard/db"

	"github.com/accuknox/agentz/internal/agentexec"
	"github.com/accuknox/agentz/internal/authorization"
	db "github.com/accuknox/agentz/internal/gateway/db"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/inference"
	api "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

type benchmarkKube struct {
	client.Client
	calls atomic.Int64
}

// Get counts a Kubernetes read.
func (k *benchmarkKube) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	k.calls.Add(1)
	return k.Client.Get(ctx, key, obj, opts...)
}

// List counts a Kubernetes list.
func (k *benchmarkKube) List(ctx context.Context, list client.ObjectList, opts ...client.ListOption) error {
	k.calls.Add(1)
	return k.Client.List(ctx, list, opts...)
}

type benchmarkQueries struct {
	delegationQueries
	calls  atomic.Int64
	agents []db.Agent
	shares []db.AgentShare
}

// GatewayGetDelegationAPIKeyGrant counts a read of the delegation fixture.
func (q *benchmarkQueries) GatewayGetDelegationAPIKeyGrant(ctx context.Context, hash string) (db.GatewayGetDelegationAPIKeyGrantRow, error) {
	q.calls.Add(1)
	return q.delegationQueries.GatewayGetDelegationAPIKeyGrant(ctx, hash)
}

// GatewayGetDelegationGrant counts a read of the delegation fixture.
func (q *benchmarkQueries) GatewayGetDelegationGrant(ctx context.Context, arg db.GatewayGetDelegationGrantParams) (db.GatewayGetDelegationGrantRow, error) {
	q.calls.Add(1)
	return q.delegationQueries.GatewayGetDelegationGrant(ctx, arg)
}

// GatewayResolvePermissions counts a read of the delegation fixture.
func (q *benchmarkQueries) GatewayResolvePermissions(ctx context.Context, arg db.GatewayResolvePermissionsParams) ([]db.GatewayResolvePermissionsRow, error) {
	q.calls.Add(1)
	return q.delegationQueries.GatewayResolvePermissions(ctx, arg)
}

// GatewayGetWorkspace counts a read of the delegation fixture.
func (q *benchmarkQueries) GatewayGetWorkspace(ctx context.Context, arg db.GatewayGetWorkspaceParams) (db.Workspace, error) {
	q.calls.Add(1)
	return q.delegationQueries.GatewayGetWorkspace(ctx, arg)
}

// GatewayIsActiveOrganizationMember counts a read and admits every member.
func (q *benchmarkQueries) GatewayIsActiveOrganizationMember(context.Context, db.GatewayIsActiveOrganizationMemberParams) (bool, error) {
	q.calls.Add(1)
	return true, nil
}

// GatewayListAgentRelationships counts a read and reports the fixture owner.
func (q *benchmarkQueries) GatewayListAgentRelationships(context.Context, db.GatewayListAgentRelationshipsParams) ([]db.GatewayListAgentRelationshipsRow, error) {
	q.calls.Add(1)
	return []db.GatewayListAgentRelationshipsRow{{AgentName: "coder", OwnerUserID: testUserID}}, nil
}

// GatewayListAgentsByName counts a read and returns the fixture Agents.
func (q *benchmarkQueries) GatewayListAgentsByName(context.Context, db.GatewayListAgentsByNameParams) ([]db.Agent, error) {
	q.calls.Add(1)
	return q.agents, nil
}

// GatewayListUsersByID counts a read of the delegation fixture.
func (q *benchmarkQueries) GatewayListUsersByID(ctx context.Context, ids []string) ([]db.GatewayListUsersByIDRow, error) {
	q.calls.Add(1)
	return q.delegationQueries.GatewayListUsersByID(ctx, ids)
}

// GatewayListAgentShares counts a read and returns the fixture shares.
func (q *benchmarkQueries) GatewayListAgentShares(context.Context, db.GatewayListAgentSharesParams) ([]db.AgentShare, error) {
	q.calls.Add(1)
	return q.shares, nil
}

// GatewayListAgentShareGrants counts a read and grants shared use on each share.
func (q *benchmarkQueries) GatewayListAgentShareGrants(_ context.Context, arg db.GatewayListAgentShareGrantsParams) ([]db.AgentShareGrant, error) {
	q.calls.Add(1)
	grants := make([]db.AgentShareGrant, len(arg.ShareIds))
	for i, id := range arg.ShareIds {
		grants[i] = db.AgentShareGrant{ShareID: id, Capability: db.AgentShareCapabilityUseShared}
	}
	return grants, nil
}

type benchmarkGateway struct {
	*Service
	kube *benchmarkKube
	sql  *benchmarkQueries
}

func (g *benchmarkGateway) reset(b *testing.B) {
	g.kube.calls.Store(0)
	g.sql.calls.Store(0)
	b.ResetTimer()
}

func (g *benchmarkGateway) report(b *testing.B) {
	b.StopTimer()
	b.ReportMetric(float64(g.kube.calls.Load())/float64(b.N), "k8s-calls/op")
	b.ReportMetric(float64(g.sql.calls.Load())/float64(b.N), "sql-calls/op")
}

func newBenchmarkGateway(b *testing.B, guarded bool) *benchmarkGateway {
	b.Helper()
	scheme := k8sruntime.NewScheme()
	installs := []func(*k8sruntime.Scheme) error{api.AddToScheme, corev1.AddToScheme, gwv1.Install, agw.Install}
	for _, install := range installs {
		if err := install(scheme); err != nil {
			b.Fatal(err)
		}
	}
	org := api.ScopeNamespace(api.ResourceScopeOrganisation, testOrganizationID)
	ns := api.ScopeNamespace(api.ResourceScopeWorkspace, testWorkspaceID)
	ready := metav1.Condition{Type: api.TenantConditionReady, Status: metav1.ConditionTrue}
	tenant := &api.Tenant{
		ObjectMeta: metav1.ObjectMeta{
			Name:   org,
			Labels: map[string]string{api.TenantOrganizationIDLabel: org},
		},
		Spec: api.TenantSpec{OrganizationID: testOrganizationID},
		Status: api.TenantStatus{
			Namespace:  org,
			Conditions: []metav1.Condition{ready},
		},
	}
	workspace := &api.Workspace{
		ObjectMeta: metav1.ObjectMeta{Name: ns},
		Spec: api.WorkspaceSpec{
			WorkspaceID:    testWorkspaceID,
			OrganizationID: testOrganizationID,
		},
		Status: api.WorkspaceStatus{Namespace: ns},
	}
	workspace.Spec.SelectedOrganizationResources.InferenceProviders = []string{"selected"}
	namespace := &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			Name: ns,
			Labels: map[string]string{
				api.WorkspaceNameLabel:        ns,
				api.TenantOrganizationIDLabel: org,
			},
		},
	}
	objects := []client.Object{tenant, workspace, namespace}
	if guarded {
		tenant.Spec.Guardrails.MandatoryPolicies = []string{"baseline"}
		check := api.GuardrailCheck{
			ID:          "mandatory",
			Name:        "Mandatory detector",
			Phase:       "input",
			Scopes:      []string{"instructions", "conversation"},
			Mode:        "enforce",
			FailureMode: "closed",
			Action:      "deny",
			Regex:       &api.GuardrailRegex{Patterns: []string{"forbidden"}},
		}
		objects = append(objects, &api.GuardrailPolicy{
			ObjectMeta: metav1.ObjectMeta{
				Name:       "baseline",
				Namespace:  org,
				UID:        "baseline-id",
				Generation: 1,
			},
			Spec: api.GuardrailPolicySpec{
				DisplayName: "Baseline",
				Checks:      []api.GuardrailCheck{check},
			},
		})
	}
	base := fake.NewClientBuilder().WithScheme(scheme).WithObjects(objects...).Build()
	kube := &benchmarkKube{Client: base}
	q := &benchmarkQueries{}
	q.workspace = db.Workspace{
		ID:             testWorkspaceID,
		OrganizationID: testOrganizationID,
		State:          db.WorkspaceStateReady,
		Namespace:      ns,
	}
	permission := func(resource db.PermissionResource, action db.PermissionAction) db.GatewayResolvePermissionsRow {
		return db.GatewayResolvePermissionsRow{
			Active:      true,
			WorkspaceID: pgtype.Text{String: testWorkspaceID, Valid: true},
			Resource:    db.NullPermissionResource{PermissionResource: resource, Valid: true},
			Action:      db.NullPermissionAction{PermissionAction: action, Valid: true},
		}
	}
	q.permissions = []db.GatewayResolvePermissionsRow{
		permission(db.PermissionResourceInferenceProvider, db.PermissionActionDelegate),
		permission(db.PermissionResourceAgent, db.PermissionActionRead),
	}
	s := &Service{
		db:   database{queries: q},
		kube: kubeClients{client: kube},
		ctx:  b.Context(),
	}
	s.cfg.ExternalJWTIssuer = "https://agentz.example"
	return &benchmarkGateway{Service: s, kube: kube, sql: q}
}

func (g *benchmarkGateway) seedProjection(b *testing.B, namespace, revision string) {
	b.Helper()
	const gateway = inference.GatewayName
	const name = "d-grant-1-model-0"
	meta := metav1.ObjectMeta{
		Name:       name,
		Namespace:  namespace,
		Generation: 1,
		Annotations: map[string]string{
			"agentz.accuknox.com/guardrail-workspace-id": testWorkspaceID,
			"agentz.accuknox.com/selection":              fmt.Sprintf("%x", sha256.Sum256(g.sql.grant.Selection)),
			"agentz.accuknox.com/guardrail-revision":     revision,
		},
	}
	conditions := []metav1.Condition{
		{Type: "Accepted", Status: metav1.ConditionTrue, ObservedGeneration: 1},
		{Type: "ResolvedRefs", Status: metav1.ConditionTrue, ObservedGeneration: 1},
		{Type: "Attached", Status: metav1.ConditionTrue, ObservedGeneration: 1},
	}
	parent := gwv1.ParentReference{Name: gwv1.ObjectName(gateway)}
	const controller = "agentgateway.dev/agentgateway"
	route := &gwv1.HTTPRoute{ObjectMeta: meta}
	route.Status.Parents = []gwv1.RouteParentStatus{{
		ParentRef:      parent,
		ControllerName: controller,
		Conditions:     conditions,
	}}
	backend := &agw.AgentgatewayBackend{ObjectMeta: meta}
	backend.Status.Conditions = conditions
	names := []string{gateway + "-delegation-tracing", name + "-telemetry"}
	objects := make([]client.Object, 0, 2+len(names))
	objects = append(objects, route, backend)
	for _, policyName := range names {
		policy := &agw.AgentgatewayPolicy{ObjectMeta: meta}
		policy.Name = policyName
		if revision != "" && policyName == name+"-telemetry" {
			policy.Spec.Backend = &agw.BackendFull{AI: &agw.BackendAI{PromptGuard: &agw.AIPromptGuard{}}}
		}
		policy.Status.Ancestors = []gwv1.PolicyAncestorStatus{{
			AncestorRef:    parent,
			ControllerName: controller,
			Conditions:     conditions,
		}}
		objects = append(objects, policy)
	}
	for _, obj := range objects {
		if err := g.kube.Create(b.Context(), obj); err != nil {
			b.Fatal(err)
		}
	}
}

type benchmarkUpstream struct{}

// RoundTrip drains the request and answers 200 like a provider.
func (benchmarkUpstream) RoundTrip(req *http.Request) (*http.Response, error) {
	defer req.Body.Close()
	if _, err := io.Copy(io.Discard, req.Body); err != nil {
		return nil, err
	}
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     make(http.Header),
		Body:       http.NoBody,
	}, nil
}

func (g *benchmarkGateway) seedDelegation(b *testing.B, inherited, guarded bool) string {
	b.Helper()
	ns := g.sql.workspace.Namespace
	scope := gatewayapi.ResourceScopeWorkspace
	if inherited {
		ns = api.ScopeNamespace(api.ResourceScopeOrganisation, testOrganizationID)
		scope = gatewayapi.ResourceScopeOrganisation
	}
	provider := &api.InferenceProvider{
		ObjectMeta: metav1.ObjectMeta{Name: "selected", Namespace: ns, UID: "original"},
		Spec: api.InferenceProviderSpec{
			Kind:   api.InferenceProviderKindOpenAI,
			OpenAI: &api.OpenAIProviderConfig{},
			Models: []api.InferenceModel{{ID: "model"}},
		},
	}
	if err := g.kube.Create(b.Context(), provider); err != nil {
		b.Fatal(err)
	}
	model := gatewayapi.DelegationModel{
		Id:          delegationModelID(testWorkspaceID, provider.UID, "model"),
		WorkspaceId: testWorkspaceID,
		Provider:    provider.Name,
		Scope:       scope,
		Model:       "model",
	}
	selection, err := json.Marshal(gatewayapi.DelegationCatalog{Models: []gatewayapi.DelegationModel{model}})
	if err != nil {
		b.Fatal(err)
	}
	grant := db.DelegationGrant{
		ID:             "grant-1",
		ClientID:       "client-1",
		UserID:         testUserID,
		Selection:      selection,
		OrganizationID: pgtype.Text{String: testOrganizationID, Valid: true},
		Scopes:         []string{"inference:use"},
		Resources:      []string{g.cfg.ExternalJWTIssuer + "/api/inference/v1"},
	}
	g.sql.grant = grant
	g.sql.externalAgent = &db.ExternalAgent{
		ClientID:       grant.ClientID,
		UserID:         testUserID,
		OrganizationID: testOrganizationID,
		WorkspaceID:    testWorkspaceID,
	}
	g.sql.apiKeys = map[string]db.GatewayGetDelegationAPIKeyGrantRow{
		delegationAPIKeyHash("azk_benchmark"): {
			ID:       grant.ID,
			ClientID: grant.ClientID,
			UserID:   grant.UserID,
			Scopes:   grant.Scopes,
		},
	}
	g.cfg.DelegationNamespace = "private"
	g.delegation.transport = benchmarkUpstream{}
	g.delegation.bodies = semaphore.NewWeighted(128 << 20)
	var revision string
	if guarded {
		reader := g.Service.kube.client
		bundle, err := clientGuardrails(b.Context(), reader, testOrganizationID, testWorkspaceID, nil, false)
		if err != nil || bundle.Guard == nil || bundle.Revision == "" {
			b.Fatalf("expected compiled guardrails, err = %v", err)
		}
		revision = bundle.Revision
	}
	g.seedProjection(b, ns, revision)
	return model.Id
}

// admissionCase is one shape of delegated inference request.
type admissionCase struct {
	name       string
	inherited  bool
	guarded    bool
	chunked    bool
	compressed bool
	large      bool
}

// validationCase is one management request checked against the API contract.
type validationCase struct {
	name   string
	method string
	target string
	body   string
}

func BenchmarkExternalInferenceAdmission(b *testing.B) {
	cases := []admissionCase{
		{name: "Workspace"},
		{name: "2MiB", large: true},
		{name: "Workspace/Guardrails", guarded: true},
		{name: "Inherited", inherited: true},
		{name: "Inherited/Guardrails", inherited: true, guarded: true},
		{name: "Concurrent/Chunked", chunked: true},
		{name: "Concurrent/Gzip", compressed: true},
	}
	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			g := newBenchmarkGateway(b, tc.guarded)
			model := g.seedDelegation(b, tc.inherited, tc.guarded)
			body := fmt.Appendf(nil, `{"model":%q,"max_tokens":512,"messages":[{"role":"user","content":"Hello!"}]}`, model)
			if tc.large {
				body = bytes.Replace(body, []byte("Hello!"), bytes.Repeat([]byte("x"), 2<<20), 1)
			}
			template := httptest.NewRequestWithContext(b.Context(), http.MethodPost, "/api/inference/v1/messages", nil)
			template.Header.Set("Authorization", "Bearer azk_benchmark")
			template.Header.Set("Content-Type", "application/json")
			if tc.compressed {
				var buf bytes.Buffer
				w := gzip.NewWriter(&buf)
				if _, err := w.Write(body); err != nil {
					b.Fatal(err)
				}
				if err := w.Close(); err != nil {
					b.Fatal(err)
				}
				body = buf.Bytes()
				template.Header.Set("Content-Encoding", "gzip")
			}
			template.ContentLength = int64(len(body))
			if tc.chunked {
				template.ContentLength = -1
				template.TransferEncoding = []string{"chunked"}
			}
			run := func() {
				req := template.Clone(template.Context())
				req.Body = io.NopCloser(bytes.NewReader(body))
				rec := httptest.NewRecorder()
				g.handleDelegatedRequest(rec, req)
				if rec.Code != http.StatusOK {
					b.Errorf("admission returned %d: %s", rec.Code, rec.Body)
				}
			}
			workers := 1
			if tc.chunked || tc.compressed {
				// Four full 32 MiB reservations fit the production body budget.
				workers = 4
			}
			g.reset(b)
			var wg sync.WaitGroup
			for worker := range workers {
				wg.Go(func() {
					for i := worker; i < b.N; i += workers {
						run()
					}
				})
			}
			wg.Wait()
			g.report(b)
		})
	}
}

func benchmarkClaims() gatewayClaims {
	return gatewayClaims{
		OrganizationID: testOrganizationID,
		UserID:         testUserID,
		ScopeType:      gatewayScopeWorkspace,
		ScopeID:        testWorkspaceID,
		WorkspaceID:    testWorkspaceID,
	}
}

func BenchmarkManagementMiddleware(b *testing.B) {
	g := newBenchmarkGateway(b, false)
	ns := api.ScopeNamespace(api.ResourceScopeOrganisation, testOrganizationID)
	for i := range 50 {
		name := "agent-" + strconv.Itoa(i)
		agent := &api.Agent{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns}}
		if err := g.kube.Create(b.Context(), agent); err != nil {
			b.Fatal(err)
		}
		g.sql.agents = append(g.sql.agents, db.Agent{TenantNamespace: ns, AgentName: name})
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		b.Fatal(err)
	}
	g.cfg.ExternalJWTAudience = "gateway"
	var verify jwt.Keyfunc = func(*jwt.Token) (any, error) { return &key.PublicKey, nil }
	g.externalJWTKeyfunc = func(context.Context) jwt.Keyfunc { return verify }
	claims := benchmarkClaims()
	claims.RegisteredClaims = jwt.RegisteredClaims{
		Issuer:    g.cfg.ExternalJWTIssuer,
		Audience:  jwt.ClaimStrings{g.cfg.ExternalJWTAudience},
		ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour)),
	}
	token, err := jwt.NewWithClaims(jwt.SigningMethodES256, claims).SignedString(key)
	if err != nil {
		b.Fatal(err)
	}
	router := chi.NewRouter()
	router.With(requireTenantRequest(g.Service)).Get("/api/agent", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	req := httptest.NewRequestWithContext(b.Context(), http.MethodGet, "/api/agent", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	g.reset(b)
	for b.Loop() {
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusNoContent {
			b.Fatalf("middleware returned %d: %s", rec.Code, rec.Body)
		}
	}
	g.report(b)
}

func BenchmarkOpenCodeEventAuth(b *testing.B) {
	g := newBenchmarkGateway(b, false)
	claims := benchmarkClaims()
	ctx := context.WithValue(b.Context(), authContextKey{}, requestAuth{claims: &claims})
	g.reset(b)
	for b.Loop() {
		access, err := g.resolveAgentAccess(ctx, "coder", authorization.OperationUseSharedAgent)
		if err != nil || !access.authorized || access.namespace != g.sql.workspace.Namespace {
			b.Fatalf("event authorization failed: %v", err)
		}
	}
	g.report(b)
}

type benchmarkWatchWriter struct {
	*httptest.ResponseRecorder
	events chan int
}

// Flush reports each event without retaining the stream for the whole benchmark.
func (w *benchmarkWatchWriter) Flush() {
	w.ResponseRecorder.Flush()
	if bytes.Contains(w.Body.Bytes(), []byte("data: ")) {
		w.events <- w.Body.Len()
	}
	w.Body.Reset()
}

func BenchmarkAgentWatchFanout(b *testing.B) {
	const streams = 4
	g := newBenchmarkGateway(b, false)
	g.streams.resetAuthority(b.Context())
	ns := g.sql.workspace.Namespace
	g.sql.agents = []db.Agent{{TenantNamespace: ns, AgentName: "coder"}}
	agent := &api.Agent{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "coder"}}
	agent.Spec.CreatedByUserID = testUserID
	agent.Spec.LastModifiedByUserID = testUserID
	if err := g.Service.kube.client.Create(b.Context(), agent); err != nil {
		b.Fatal(err)
	}
	g.Service.kube.resolver = &resolver{cache: g.Service.kube.client}
	claims := benchmarkClaims()
	auth := requestAuth{claims: &claims, authority: g.streams.authority.Load()}
	ctx, stop := context.WithCancel(context.WithValue(b.Context(), authContextKey{}, auth))
	var wg sync.WaitGroup
	defer func() { stop(); wg.Wait() }()
	var events [streams]chan int
	for i := range events {
		events[i] = make(chan int, 1)
		w := &benchmarkWatchWriter{
			ResponseRecorder: httptest.NewRecorder(),
			events:           events[i],
		}
		req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/api/agent/watch", nil)
		wg.Go(func() {
			defer close(w.events)
			g.WatchAgents(w, req)
		})
	}
	timeout := time.NewTimer(time.Second)
	defer timeout.Stop()
	wait := func(b *testing.B) int {
		timeout.Reset(5 * time.Second)
		var size int
		for _, stream := range events {
			select {
			case n, ok := <-stream:
				if !ok {
					b.Fatal("watch ended early")
				}
				size += n
			case <-timeout.C:
				b.Fatal("missing watch event")
			}
		}
		return size
	}
	wait(b)
	b.Run("OtherWorkspace", func(b *testing.B) {
		other := &api.Agent{
			ObjectMeta: metav1.ObjectMeta{Name: "coder", Namespace: "other-workspace"},
		}
		g.reset(b)
		for b.Loop() {
			g.Service.kube.resolver.agents.publish(other, false)
		}
		g.report(b)
	})
	b.Run("MatchingWorkspace", func(b *testing.B) {
		var total int
		g.reset(b)
		for b.Loop() {
			g.Service.kube.resolver.agents.publish(agent, true)
			total += wait(b)
			g.Service.kube.resolver.agents.publish(agent, false)
			total += wait(b)
		}
		g.report(b)
		b.ReportMetric(float64(total)/float64(b.N), "SSE-B/op")
	})
}

func BenchmarkAgentSharesList(b *testing.B) {
	g := newBenchmarkGateway(b, false)
	query := agentShareQuery{
		access: resourceAccess{
			userID:         testUserID,
			organizationID: testOrganizationID,
			workspaceID:    testWorkspaceID,
		},
		agentName: "coder",
		limit:     50,
		manageAll: true,
	}
	for i := range query.limit {
		g.sql.shares = append(g.sql.shares, db.AgentShare{
			ID:             "share-" + strconv.Itoa(i),
			AgentName:      query.agentName,
			CreatedBy:      testUserID,
			OrganizationID: testOrganizationID,
			WorkspaceID:    testWorkspaceID,
			TargetUserID:   pgtype.Text{String: "recipient-" + strconv.Itoa(i), Valid: true},
		})
	}
	ctx := b.Context()
	g.reset(b)
	for b.Loop() {
		items, next, err := g.agentShares(ctx, query)
		listed := err == nil && len(items) == query.limit && next == ""
		if !listed || len(items[0].Capabilities) != 1 {
			b.Fatalf("shares = %d, next = %q, err = %v", len(items), next, err)
		}
	}
	g.report(b)
}

func BenchmarkManagementRequestValidation(b *testing.B) {
	spec, err := gatewayapi.GetSwagger()
	if err != nil {
		b.Fatal(err)
	}
	logger := slog.Default()
	slog.SetDefault(slog.New(slog.DiscardHandler))
	b.Cleanup(func() { slog.SetDefault(logger) })
	handler := (&Service{openAPI: spec}).routes()
	provider := `{"provider":{"kind":"OpenAICompatible","catalog_provider":"custom","display_name":"Custom",` +
		`"models":[{"id":"m","display_name":"M","capabilities":{"attachment":false,"reasoning":false,"temperature":true,"tool_call":true},` +
		`"modalities":{"input":["text"],"output":["text"]},"limits":{"context":1,"output":1}}],` +
		`"openai_compatible":{"base_url":"https://llm.example","auth_mode":"None","formats":[{"type":"Completions"}]},` +
		`"credentials":{}}}`
	cases := []validationCase{
		{
			name:   "GET",
			method: http.MethodGet,
			target: "/api/agent?limit=20",
		},
		{
			name:   "POST",
			method: http.MethodPost,
			target: "/api/inference/provider",
			body:   provider,
		},
	}
	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			for b.Loop() {
				req := httptest.NewRequestWithContext(b.Context(), tc.method, tc.target, strings.NewReader(tc.body))
				req.Header.Set("Content-Type", "application/json")
				rec := httptest.NewRecorder()
				handler.ServeHTTP(rec, req)
				if rec.Code != http.StatusUnauthorized {
					b.Fatalf("HTTP %d: %s", rec.Code, rec.Body)
				}
			}
		})
	}
}

func BenchmarkManagementRouterStartup(b *testing.B) {
	for b.Loop() {
		spec, err := gatewayapi.GetSwagger()
		if err != nil {
			b.Fatal(err)
		}
		(&Service{openAPI: spec}).routes()
	}
}

type benchmarkChat struct {
	db.Querier
	httpCalls, sqlCalls atomic.Int64
}

// Do answers an Agent API call after a millisecond of simulated latency.
func (c *benchmarkChat) Do(r *http.Request) (*http.Response, error) {
	c.httpCalls.Add(1)
	time.Sleep(time.Millisecond)
	data := "{}"
	if strings.Contains(r.URL.Path, "permission") || strings.Contains(r.URL.Path, "form") {
		data = "[]"
	}
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": {"application/json"}},
		Body:       io.NopCloser(strings.NewReader(`{"data":` + data + "}")),
	}, nil
}

// GatewayUnprocessedSteps reports no pending steps.
func (*benchmarkChat) GatewayUnprocessedSteps(context.Context, uuid.UUID) ([]string, error) {
	return nil, nil
}

// GatewayUpdateChatInput counts a chat input write.
func (c *benchmarkChat) GatewayUpdateChatInput(_ context.Context, arg db.GatewayUpdateChatInputParams) (db.GatewayUpdateChatInputRow, error) {
	c.sqlCalls.Add(1)
	return db.GatewayUpdateChatInputRow{State: arg.State}, nil
}

// GatewayNotifyChatInputs counts a chat input notification.
func (c *benchmarkChat) GatewayNotifyChatInputs(context.Context, db.GatewayNotifyChatInputsParams) error {
	c.sqlCalls.Add(1)
	return nil
}

func BenchmarkChatInputDelivery(b *testing.B) {
	c := &benchmarkChat{}
	client, err := gatewayapi.NewClientWithResponses("http://agent.invalid", gatewayapi.WithHTTPClient(c))
	if err != nil {
		b.Fatal(err)
	}
	s := &Service{db: database{queries: c}}
	row := db.ChatInput{
		AgentName: "agent",
		SessionID: "ses_1",
		Delivery:  "queue",
		Origin:    db.ChatInputOriginUser,
	}
	ctx := b.Context()
	for b.Loop() {
		ready, err := agentexec.Ready(ctx, client, row.AgentName, row.SessionID, true, true)
		if err != nil || !ready {
			b.Fatalf("preflight: %v, %v", ready, err)
		}
		row.State = string(gatewayapi.ChatInputStateSending)
		if _, err := s.saveChatInput(ctx, row); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportMetric(float64(c.sqlCalls.Load())/float64(b.N), "sql-calls/op")
	b.ReportMetric(float64(c.httpCalls.Load())/float64(b.N), "http-calls/op")
}

type benchmarkCharts struct {
	dashboarddb.Querier
	calls  int
	points []dashboarddb.DashboardBucketTimeSeriesRow
}

// DashboardCountInvalidRecords counts a read and reports no invalid records.
func (q *benchmarkCharts) DashboardCountInvalidRecords(context.Context, dashboarddb.DashboardCountInvalidRecordsParams) ([]dashboarddb.DashboardCountInvalidRecordsRow, error) {
	q.calls++
	return nil, nil
}

// DashboardBucketTimeSeries counts a read and returns the fixture points.
func (q *benchmarkCharts) DashboardBucketTimeSeries(_ context.Context, arg dashboarddb.DashboardBucketTimeSeriesParams) ([]dashboarddb.DashboardBucketTimeSeriesRow, error) {
	q.calls++
	return q.points, nil
}

func BenchmarkDashboardQuery(b *testing.B) {
	q := &benchmarkCharts{}
	req := gatewayapi.QueryDashboardRequest{From: time.Unix(0, 0), To: time.Unix(3600, 0)}
	widgets := make([]dashboarddb.DashboardWidget, 20)
	for i := range widgets {
		widgets[i].Revision = uuid.UUID{byte(i + 1)}
		widgets[i].Name = "widget-" + strconv.Itoa(i)
		widgets[i].Kind = string(gatewayapi.Line)
		for j := range 60 {
			q.points = append(q.points, dashboarddb.DashboardBucketTimeSeriesRow{
				Revision: widgets[i].Revision,
				Bucket:   req.From.Add(time.Duration(j) * time.Minute),
				Values:   []float64{1, 2},
			})
		}
	}
	for b.Loop() {
		results, cells, err := queryDashboardWidgets(b.Context(), q, requestAuth{tenantNamespace: "tenant"}, widgets, req, 60)
		if err != nil || len(results) != 20 || cells != 3600 {
			b.Fatalf("results %d, cells %d, err %v", len(results), cells, err)
		}
		response := gatewayapi.QueryDashboardResponse{From: req.From, To: req.To, Widgets: results}
		if _, err := json.Marshal(response); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportMetric(float64(q.calls)/float64(b.N), "sql-calls/op")
}

type mixedCharts struct {
	benchmarkCharts
}

// DashboardCountInvalidRecords marks the second widget invalid.
func (q *mixedCharts) DashboardCountInvalidRecords(_ context.Context, arg dashboarddb.DashboardCountInvalidRecordsParams) ([]dashboarddb.DashboardCountInvalidRecordsRow, error) {
	return []dashboarddb.DashboardCountInvalidRecordsRow{{Revision: arg.WidgetRevisions[1], InvalidCount: 1}}, nil
}

// DashboardReadRecords returns one record for the single expected widget.
func (q *mixedCharts) DashboardReadRecords(_ context.Context, arg dashboarddb.DashboardReadRecordsParams) ([]dashboarddb.DashboardReadRecordsRow, error) {
	if len(arg.WidgetRevisions) != 1 || arg.TenantNamespace != "tenant" {
		return nil, fmt.Errorf("unexpected scope: %+v", arg)
	}
	record := dashboarddb.DashboardReadRecordsRow{
		Revision: arg.WidgetRevisions[0],
		Payload:  []byte(`{"values":[12]}`),
	}
	return []dashboarddb.DashboardReadRecordsRow{record}, nil
}

func TestDashboardBatchesPreserveOrderAndSkipInvalidWidgets(t *testing.T) {
	widgets := []dashboarddb.DashboardWidget{
		{Revision: uuid.UUID{1}, Kind: "gauge"},
		{Revision: uuid.UUID{2}, Kind: "gauge"},
		{Revision: uuid.UUID{3}, Kind: "line"},
		{Revision: uuid.UUID{4}, Kind: "area"},
	}
	q := new(mixedCharts)
	q.points = []dashboarddb.DashboardBucketTimeSeriesRow{{Revision: widgets[3].Revision, Values: []float64{2, 3}}}
	req := gatewayapi.QueryDashboardRequest{From: time.Unix(0, 0), To: time.Unix(3600, 0)}
	results, cells, err := queryDashboardWidgets(t.Context(), q, requestAuth{tenantNamespace: "tenant"}, widgets, req, 60)
	if err != nil || cells != 4 || len(results) != 4 || q.calls != 1 {
		t.Fatalf("results %v cells %d series reads %d err %v", results, cells, q.calls, err)
	}
	ordered := *results[0].Value == 12 && results[1].Status == gatewayapi.InvalidData
	ordered = ordered && results[2].Status == gatewayapi.Empty && len(results[3].Points) == 1
	if !ordered {
		t.Fatalf("wrong widget order or data %+v", results)
	}
}
