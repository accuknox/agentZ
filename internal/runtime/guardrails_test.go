package runtime

import (
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"io"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	kruntime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/accuknox/agentz/internal/custody"
	"github.com/accuknox/agentz/internal/custody/custodytest"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/networkpolicy"
	"github.com/accuknox/agentz/internal/runtime/configuration"
	pb "github.com/accuknox/agentz/internal/runtime/runtimepb"
	api "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

const (
	privateDetector = "http://detector.policy.svc.cluster.local:8080"
	otherDetector   = "http://other.policy.svc.cluster.local:8080"
)

type guardrailWorker struct {
	*guardrailServer
	credentials  guardrailCredentials
	kube         client.Client
	store        *custody.Store
	key          *pb.RecipientKey
	bao          *custodytest.OpenBao
	installation uuid.UUID
	scope        *pb.ConfigurationScope
	namespace    string
}

func newGuardrailWorker(t *testing.T) *guardrailWorker {
	t.Helper()
	org := api.ScopeNamespace(api.ResourceScopeOrganisation, "org-1")
	namespace := api.ScopeNamespace(api.ResourceScopeWorkspace, "ws-1")
	installation := uuid.New()
	tenant := &api.Tenant{
		ObjectMeta: metav1.ObjectMeta{Name: org, UID: "tenant-uid"},
		Spec:       api.TenantSpec{OrganizationID: "org-1"},
	}
	owner := *metav1.NewControllerRef(tenant, api.SchemeGroupVersion.WithKind("Tenant"))
	objects := []client.Object{
		tenant,
		&corev1.Namespace{
			ObjectMeta: metav1.ObjectMeta{
				Name:   org,
				Labels: map[string]string{api.TenantNameLabel: org},
			},
		},
		&corev1.Namespace{
			ObjectMeta: metav1.ObjectMeta{
				Name: namespace,
				Labels: map[string]string{
					api.WorkspaceNameLabel:        namespace,
					api.TenantOrganizationIDLabel: org,
				},
			},
		},
		&api.Installation{
			ObjectMeta: metav1.ObjectMeta{Name: api.InstallationName},
			Spec: api.InstallationSpec{
				Identity: &api.InstallationIdentity{
					OrganizationID: "org-1",
					InstallationID: installation.String(),
				},
			},
		},
		&api.Workspace{
			ObjectMeta: metav1.ObjectMeta{
				Name:            namespace,
				UID:             "ws-uid",
				OwnerReferences: []metav1.OwnerReference{owner},
			},
			Spec: api.WorkspaceSpec{
				WorkspaceID:    "ws-1",
				OrganizationID: "org-1",
				Type:           api.WorkspaceTypeGeneral,
			},
			Status: api.WorkspaceStatus{State: api.WorkspaceStateReady, Namespace: namespace},
		},
	}
	scheme := kruntime.NewScheme()
	for _, add := range []func(*kruntime.Scheme) error{corev1.AddToScheme, api.AddToScheme} {
		if err := add(scheme); err != nil {
			t.Fatal(err)
		}
	}
	kube := generationClient{uidClient{fake.NewClientBuilder().WithScheme(scheme).WithObjects(objects...).
		WithStatusSubresource(&api.Installation{}, &api.Sandbox{}).Build()}}
	bao, kv := custodytest.New(t)
	keys := custody.NewKeyring(kv)
	server := &guardrailServer{
		scopedTarget: scopedTarget{
			Target: configuration.Target{Reader: kube, Writer: kube},
			destinations: networkpolicy.Destinations{
				Private:             true,
				ProtectedNamespaces: []string{"openbao"},
			},
		},
	}
	recipient, err := (&credentialServer{client: kube, reader: kube, keys: keys}).Recipient(t.Context(), &pb.RecipientRequest{})
	if err != nil {
		t.Fatal(err)
	}
	return &guardrailWorker{
		guardrailServer: server,
		credentials:     guardrailCredentials{server},
		kube:            kube,
		bao:             bao,
		key:             recipient,
		store:           custody.NewStore(kv, keys),
		installation:    installation,
		namespace:       namespace,
		scope: &pb.ConfigurationScope{
			InstallationId: installation.String(),
			ActorId:        "user-1",
			Workspace: &pb.WorkspaceRef{
				OrganizationId: "org-1",
				WorkspaceId:    "ws-1",
				Uid:            "ws-uid",
				InstallationId: installation.String(),
			},
		},
	}
}

// generationClient counts spec writes like the API server, which the fake leaves out.
type generationClient struct{ uidClient }

func (c generationClient) Create(ctx context.Context, obj client.Object, opts ...client.CreateOption) error {
	obj.SetGeneration(1)
	return c.uidClient.Create(ctx, obj, opts...)
}

func (c generationClient) Update(ctx context.Context, obj client.Object, opts ...client.UpdateOption) error {
	stored := obj.DeepCopyObject().(client.Object)
	if err := c.Get(ctx, client.ObjectKeyFromObject(obj), stored); err != nil {
		return err
	}
	if specOf(stored) != specOf(obj) {
		obj.SetGeneration(stored.GetGeneration() + 1)
	}
	return c.uidClient.Update(ctx, obj, opts...)
}

func specOf(obj client.Object) string {
	var spec any
	switch item := obj.(type) {
	case *api.GuardrailConnection:
		spec = item.Spec
	case *api.GuardrailPolicy:
		spec = item.Spec
	}
	raw, err := json.Marshal(spec)
	if err != nil {
		panic(err)
	}
	return string(raw)
}

func (w *guardrailWorker) write(t *testing.T, kind pb.GuardrailKind, name string, spec any) *pb.GuardrailWrite {
	t.Helper()
	raw, err := json.Marshal(spec)
	if err != nil {
		t.Fatal(err)
	}
	return &pb.GuardrailWrite{
		Kind:     kind,
		SpecJson: raw,
		Change: &pb.ConfigurationChange{
			Scope:       w.scope,
			Name:        name,
			ResourceId:  uuid.NewString(),
			OperationId: uuid.NewString(),
			Digest:      "digest",
		},
	}
}

// edit returns a change against the current state of record.
func (w *guardrailWorker) edit(t *testing.T, kind pb.GuardrailKind, record *pb.GuardrailRecord, spec any) *pb.GuardrailWrite {
	t.Helper()
	req := w.write(t, kind, record.Name, spec)
	req.Change.ResourceId, req.Change.Uid = record.ResourceId, record.Uid
	req.Change.Generation, req.Change.Predecessor = record.Generation, record.Decision
	return req
}

func (w *guardrailWorker) stage(t *testing.T, req *pb.GuardrailWrite) *pb.GuardrailRecord {
	t.Helper()
	staged, err := w.Stage(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	req.Change.Uid, req.Change.Generation = staged.Uid, staged.Generation
	return staged
}

func (w *guardrailWorker) create(t *testing.T, kind pb.GuardrailKind, name string, spec any) *pb.GuardrailRecord {
	t.Helper()
	req := w.write(t, kind, name, spec)
	w.stage(t, req)
	record, err := w.Save(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	return record
}

func (w *guardrailWorker) connection(t *testing.T, name string) *api.GuardrailConnection {
	t.Helper()
	connection := &api.GuardrailConnection{}
	err := w.kube.Get(t.Context(), client.ObjectKey{Namespace: w.namespace, Name: name}, connection)
	if err != nil {
		t.Fatal(err)
	}
	return connection
}

func (w *guardrailWorker) seal(t *testing.T, connection *api.GuardrailConnection, endpoint, token string) sealed {
	t.Helper()
	id, err := uuid.Parse(connection.Annotations[configuration.ResourceID])
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := jsonv2.Marshal(GuardrailCredentialConfiguration{
		Name:        connection.Name,
		Provider:    connection.Spec.Provider,
		Endpoint:    endpoint,
		DisplayName: connection.Spec.DisplayName,
		Generation:  connection.Generation,
		New:         configuration.Staged(connection),
		Decision:    connection.Annotations[configuration.Decision],
	})
	if err != nil {
		t.Fatal(err)
	}
	s := sealed{
		Descriptor: custody.Descriptor{
			Configuration: cfg,
			Binding: custody.Binding{
				Operation:    uuid.New(),
				Actor:        "user-1",
				Organization: "org-1",
				Workspace:    "ws-1",
				Installation: w.installation,
				Kind:         custody.KindGuardrailConnection,
				Purpose:      custody.PurposeCreate,
				KeyID:        w.key.KeyId,
				Resource:     custody.Resource{ID: id, UID: connection.UID},
			},
		},
	}
	if connection.Spec.CredentialRevision != "" {
		s.Purpose = custody.PurposeReplace
		s.ExpectedRevision = uuid.MustParse(connection.Spec.CredentialRevision)
	}
	key, err := custody.PublicKey(w.key.PublicKey, w.key.KeyId)
	if err != nil {
		t.Fatal(err)
	}
	if s.raw, err = jsonv2.Marshal(s.Descriptor); err != nil {
		t.Fatal(err)
	}
	s.envelope, err = custody.Seal(key, s.raw, gatewayapi.GuardrailCredentials{ApiKey: &token})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func (w *guardrailWorker) prefix(t *testing.T, s sealed) string {
	t.Helper()
	prefix, err := w.credentials.prefix(s.Descriptor)
	if err != nil {
		t.Fatal(err)
	}
	return prefix
}

func (w *guardrailWorker) deliver(t *testing.T, s sealed) error {
	t.Helper()
	prefix := w.prefix(t, s)
	_, err := w.store.Accept(t.Context(), prefix, custody.Submission{Descriptor: s.raw, Envelope: s.envelope},
		func(value jsontext.Value) (map[string]any, error) {
			return w.credentials.record(t.Context(), s.Descriptor, value)
		})
	if err != nil {
		return err
	}
	return w.activateSealed(t, s)
}

func (w *guardrailWorker) activateSealed(t *testing.T, s sealed) error {
	t.Helper()
	return w.credentials.activate(t.Context(), s.Descriptor, func() error {
		return w.store.Usable(t.Context(), w.prefix(t, s), s.Operation)
	})
}

func webhook(endpoint string) api.GuardrailConnectionSpec {
	return api.GuardrailConnectionSpec{
		DisplayName: "Detector",
		Provider:    "Webhook",
		Endpoint:    endpoint,
	}
}

func policyUsing(ref api.ResourceReference) api.GuardrailPolicySpec {
	return api.GuardrailPolicySpec{
		DisplayName: "Screen prompts",
		Checks: []api.GuardrailCheck{{
			ID:          "screen",
			Name:        "Screen",
			Phase:       "input",
			Scopes:      []string{"instructions", "conversation"},
			Mode:        "enforce",
			FailureMode: "closed",
			Action:      "deny",
			Connection:  &ref,
		}},
	}
}

const (
	connectionKind = pb.GuardrailKind_GUARDRAIL_KIND_CONNECTION
	policyKind     = pb.GuardrailKind_GUARDRAIL_KIND_POLICY
)

func local(name string) api.ResourceReference {
	return api.ResourceReference{Scope: api.ResourceScopeWorkspace, Name: name}
}

// TestStagedGuardrailIsInert repeats a create whose replies were lost, and
// checks that nothing can use the connection before it is saved.
func TestStagedGuardrailIsInert(t *testing.T) {
	t.Parallel()
	w := newGuardrailWorker(t)
	req := w.write(t, connectionKind, "detector", webhook(privateDetector))
	staged, err := w.Stage(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	repeated, err := w.Stage(t.Context(), req)
	if err != nil || repeated.Uid != staged.Uid || !staged.Staged {
		t.Fatalf("repeated stage = %v, %v, want %s", repeated, err, staged.Uid)
	}
	taken := w.write(t, connectionKind, "detector", webhook(privateDetector))
	if _, err := w.Stage(t.Context(), taken); status.Code(err) != codes.AlreadyExists {
		t.Fatalf("second reservation of a name = %v", err)
	}
	page, err := w.List(t.Context(), &pb.ListGuardrailsRequest{Scope: w.scope, Kind: connectionKind})
	if err != nil || len(page.Items) != 0 {
		t.Fatalf("a staged connection was listed: %v, %v", page, err)
	}
	policy := w.write(t, policyKind, "screen", policyUsing(local("detector")))
	if _, err := w.Stage(t.Context(), policy); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("a policy used a staged connection: %v", err)
	}
	req.Change.Uid, req.Change.Generation = staged.Uid, staged.Generation
	for range 2 {
		saved, err := w.Save(t.Context(), req)
		if err != nil || saved.Staged {
			t.Fatalf("save = %v, %v", saved, err)
		}
	}
	if !w.connection(t, "detector").Spec.AllowPrivateEndpoint {
		t.Fatal("the private destination was not recorded")
	}
	if _, err := w.Stage(t.Context(), policy); err != nil {
		t.Fatal(err)
	}
}

type abandonedNameCase struct {
	kind  pb.GuardrailKind
	spec  any
	bound bool
}

// TestResolveFreesAnAbandonedName closes a creation after the reply to Stage or
// the request to Save was lost.
func TestResolveFreesAnAbandonedName(t *testing.T) {
	t.Parallel()
	regex := policyUsing(local("detector"))
	regex.Checks[0].Connection = nil
	regex.Checks[0].Regex = &api.GuardrailRegex{Patterns: []string{"forbidden"}}
	regex.Checks[0].Scopes = []string{"conversation"}
	cases := map[string]abandonedNameCase{
		"connection, stage reply lost":  {connectionKind, webhook(privateDetector), false},
		"connection, save request lost": {connectionKind, webhook(privateDetector), true},
		"policy, stage reply lost":      {policyKind, regex, false},
		"policy, save request lost":     {policyKind, regex, true},
	}
	for name, tt := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newGuardrailWorker(t)
			workspace := &api.Workspace{}
			key := client.ObjectKey{Name: w.namespace}
			if err := w.kube.Get(t.Context(), key, workspace); err != nil {
				t.Fatal(err)
			}
			// No evidence names a rejected creation when its workspace is removed.
			removed := func() (bool, error) { return removeOwnedResources(t.Context(), w.kube, w.kube, workspace, nil) }
			req := w.write(t, tt.kind, "abandoned", tt.spec)
			late := proto.CloneOf(req)
			staged := w.stage(t, late)
			if tt.bound {
				req = late
			}
			if _, err := removed(); status.Code(err) != codes.FailedPrecondition {
				t.Fatalf("workspace removal with a stage = %v, want a conflict", err)
			}

			other := w.write(t, tt.kind, "abandoned", tt.spec)
			for _, uid := range []string{"", staged.Uid} {
				other.Change.Uid, other.Change.Generation = uid, staged.Generation
				_, err := w.Resolve(t.Context(), &pb.GuardrailChange{Kind: tt.kind, Change: other.Change})
				if status.Code(err) != codes.Aborted {
					t.Fatalf("resolving another creation = %v", err)
				}
			}
			repeated, err := w.Stage(t.Context(), w.unbound(late))
			if err != nil || repeated.Uid != staged.Uid {
				t.Fatalf("another creation removed the stage: %v, %v", repeated, err)
			}

			for range 2 {
				_, err := w.Resolve(t.Context(), &pb.GuardrailChange{Kind: tt.kind, Change: req.Change})
				if status.Code(err) != codes.Aborted && status.Code(err) != codes.NotFound {
					t.Fatalf("resolve = %v, want a closed creation", err)
				}
			}
			if _, err := w.Save(t.Context(), late); err == nil {
				t.Fatal("a late save activated a closed creation")
			}
			if tt.kind == connectionKind {
				// The controller removes the finalizer once no credential is stored.
				connection := w.connection(t, "abandoned")
				if connection.DeletionTimestamp.IsZero() {
					t.Fatal("the closed connection was kept")
				}
				connection.Finalizers = nil
				err := w.kube.Update(t.Context(), connection)
				if client.IgnoreNotFound(err) != nil {
					t.Fatal(err)
				}
			}
			if empty, err := removed(); err != nil || !empty {
				t.Fatalf("workspace removal = %v, %v, want nothing left", empty, err)
			}
			w.create(t, tt.kind, "abandoned", tt.spec)
		})
	}
}

// unbound returns req as it was before the control plane learned the UID.
func (w *guardrailWorker) unbound(req *pb.GuardrailWrite) *pb.GuardrailWrite {
	req = proto.CloneOf(req)
	req.Change.Uid, req.Change.Generation = "", 0
	return req
}

// racingWriter runs before ahead of each deletion.
type racingWriter struct {
	client.Writer
	before func()
}

func (w racingWriter) Delete(ctx context.Context, obj client.Object, opts ...client.DeleteOption) error {
	w.before()
	return w.Writer.Delete(ctx, obj, opts...)
}

func TestLateSaveDiscardsClosedGuardrailStage(t *testing.T) {
	t.Parallel()
	w := newGuardrailWorker(t)
	req := w.write(t, connectionKind, "detector", webhook(privateDetector))
	w.stage(t, req)
	other := proto.CloneOf(req)
	other.Change.OperationId = uuid.NewString()
	if _, err := w.Save(t.Context(), other); status.Code(err) != codes.Aborted {
		t.Fatalf("unrelated save = %v, want aborted", err)
	}
	// Resolve closed the operation but stopped before deleting its stage.
	obj := w.connection(t, "detector")
	if !obj.DeletionTimestamp.IsZero() {
		t.Fatal("unrelated save removed the reservation")
	}
	err := configuration.Decide(t.Context(), w.Target, obj, req.Change, nil)
	if status.Code(err) != codes.Aborted {
		t.Fatalf("close = %v, want aborted", err)
	}
	if _, err := w.Save(t.Context(), req); status.Code(err) != codes.Aborted {
		t.Fatalf("late save = %v, want aborted", err)
	}
	if w.connection(t, "detector").DeletionTimestamp.IsZero() {
		t.Fatal("a late save left the closed connection behind")
	}
}

// TestResolveKeepsAConnectionSavedMeanwhile lets a save win while an unbound
// creation is being closed.
func TestResolveKeepsAConnectionSavedMeanwhile(t *testing.T) {
	t.Parallel()
	w := newGuardrailWorker(t)
	req := w.write(t, connectionKind, "detector", webhook(privateDetector))
	w.stage(t, req)
	closing := &guardrailServer{scopedTarget: w.scopedTarget}
	closing.Writer = racingWriter{w.kube, func() {
		if _, err := w.Save(t.Context(), req); err != nil {
			t.Error(err)
		}
	}}
	_, err := closing.Resolve(t.Context(), &pb.GuardrailChange{Kind: connectionKind, Change: w.unbound(req).Change})
	if err == nil || status.Code(err) == codes.Aborted {
		t.Fatalf("resolve = %v, want an undecided outcome", err)
	}
	live := w.connection(t, "detector")
	if !configuration.Live(live) {
		t.Fatalf("the saved connection was closed: %+v", live.ObjectMeta)
	}
}

func TestGuardrailRejectsInvalidReferencesAndDestinations(t *testing.T) {
	t.Parallel()
	w := newGuardrailWorker(t)
	endpoints := []string{
		"http://openbao.openbao.svc.cluster.local:8200", "https://kubernetes.default.svc.cluster.local", "http://detector.example.com",
	}
	for _, endpoint := range endpoints {
		req := w.write(t, connectionKind, "detector", webhook(endpoint))
		if _, err := w.Stage(t.Context(), req); status.Code(err) != codes.InvalidArgument {
			t.Errorf("Stage(%s) = %v", endpoint, err)
		}
	}
	unselected := api.ResourceReference{Scope: api.ResourceScopeOrganisation, Name: "shared"}
	for _, ref := range []api.ResourceReference{local("missing"), unselected} {
		req := w.write(t, policyKind, "screen", policyUsing(ref))
		if _, err := w.Stage(t.Context(), req); status.Code(err) != codes.InvalidArgument {
			t.Errorf("a policy referencing %v = %v", ref, err)
		}
	}
	foreign := w.write(t, connectionKind, "detector", webhook(privateDetector))
	foreign.Change.Scope = &pb.ConfigurationScope{
		InstallationId: uuid.NewString(),
		ActorId:        "user-1",
		Workspace:      w.scope.Workspace,
	}
	if _, err := w.Stage(t.Context(), foreign); status.Code(err) != codes.PermissionDenied {
		t.Errorf("another installation = %v", err)
	}
	plaintext := w.write(t, connectionKind, "detector", webhook(privateDetector))
	plaintext.HostedCredentialRevision = uuid.NewString()
	if _, err := w.Stage(t.Context(), plaintext); status.Code(err) != codes.InvalidArgument {
		t.Errorf("a control-plane credential was accepted: %v", err)
	}
	var list api.GuardrailConnectionList
	if err := w.kube.List(t.Context(), &list); err != nil || len(list.Items) != 0 {
		t.Fatalf("a refused request left %d connections, %v", len(list.Items), err)
	}
}

func TestSharedConnectionNeedsSelection(t *testing.T) {
	t.Parallel()
	w := newGuardrailWorker(t)
	org := api.ScopeNamespace(api.ResourceScopeOrganisation, "org-1")
	shared := &api.GuardrailConnection{
		ObjectMeta: metav1.ObjectMeta{Name: "shared", Namespace: org},
		Spec:       webhook("https://detector.example.com"),
	}
	if err := w.kube.Create(t.Context(), shared); err != nil {
		t.Fatal(err)
	}
	workspace := &api.Workspace{}
	if err := w.kube.Get(t.Context(), client.ObjectKey{Name: w.namespace}, workspace); err != nil {
		t.Fatal(err)
	}
	workspace.Spec.SelectedOrganizationResources.GuardrailConnections = []string{"shared"}
	if err := w.kube.Update(t.Context(), workspace); err != nil {
		t.Fatal(err)
	}
	ref := api.ResourceReference{Scope: api.ResourceScopeOrganisation, Name: "shared"}
	w.create(t, policyKind, "screen", policyUsing(ref))
	if err := w.checkUnused(t.Context(), shared); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("an inherited connection could be deleted: %v", err)
	}
}

func TestGuardrailEditConflict(t *testing.T) {
	t.Parallel()
	w := newGuardrailWorker(t)
	record := w.create(t, connectionKind, "detector", webhook(privateDetector))
	renamed := webhook(privateDetector)
	renamed.DisplayName = "Winner"
	winner, loser := w.edit(t, connectionKind, record, renamed), w.edit(t, connectionKind, record, webhook(otherDetector))
	if _, err := w.Save(t.Context(), winner); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Save(t.Context(), loser); status.Code(err) != codes.Aborted {
		t.Fatalf("a stale edit = %v, want a conflict", err)
	}

	current, err := w.Resolve(t.Context(), &pb.GuardrailChange{Kind: connectionKind, Change: winner.Change})
	if err != nil {
		t.Fatal("a lost reply was not recovered", err)
	}
	late := w.edit(t, connectionKind, current, webhook(otherDetector))
	change := &pb.GuardrailChange{Kind: connectionKind, Change: late.Change}
	if _, err := w.Resolve(t.Context(), change); status.Code(err) != codes.Aborted {
		t.Fatalf("closing an undelivered edit = %v", err)
	}
	if _, err := w.Save(t.Context(), late); status.Code(err) != codes.Aborted {
		t.Fatalf("a closed edit was applied later: %v", err)
	}
	spec := w.connection(t, "detector").Spec
	if spec.DisplayName != "Winner" || spec.Endpoint != privateDetector {
		t.Fatalf("connection = %+v", spec)
	}
}

// TestSealedCredentialStaysWithItsDestination creates, redirects and rotates a
// credential without the control plane ever being able to move it.
func TestSealedCredentialStaysWithItsDestination(t *testing.T) {
	t.Parallel()
	w := newGuardrailWorker(t)
	req := w.write(t, connectionKind, "detector", webhook(privateDetector))
	w.stage(t, req)
	first := w.seal(t, w.connection(t, "detector"), privateDetector, "first-token")
	for range 2 {
		if err := w.deliver(t, first); err != nil {
			t.Fatal(err)
		}
	}
	live := w.connection(t, "detector")
	current := live.Spec.CredentialRevision == first.Operation.String()
	if configuration.Staged(live) || !current || live.Spec.SecretName == "" {
		t.Fatalf("after activation: %+v", live)
	}

	record, err := guardrailRecord(live)
	if err != nil {
		t.Fatal(err)
	}
	redirect := w.edit(t, connectionKind, record, webhook(otherDetector))
	if _, err := w.Save(t.Context(), redirect); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("a saved credential was redirected: %v", err)
	}
	second := w.seal(t, live, otherDetector, "second-token")
	stale := w.seal(t, live, privateDetector, "stale-token")
	if err := w.deliver(t, second); err != nil {
		t.Fatal(err)
	}
	if err := w.deliver(t, stale); err != errConflict {
		t.Fatalf("a stale rotation = %v, want a conflict", err)
	}
	live = w.connection(t, "detector")
	superseded := slices.Equal(custody.Superseded(live), []string{first.Operation.String()})
	if live.Spec.Endpoint != otherDetector || !superseded {
		t.Fatalf("after rotation: %+v", live)
	}
	dump := w.bao.Dump()
	if !strings.Contains(dump, "first-token") || strings.Contains(dump, "stale-token") {
		t.Fatal("rotation removed the previous credential too early or stored a refused one")
	}
}

func TestCancelGuardrailCredential(t *testing.T) {
	t.Parallel()
	w := newGuardrailWorker(t)
	w.stage(t, w.write(t, connectionKind, "new", webhook(privateDetector)))
	first := w.seal(t, w.connection(t, "new"), privateDetector, "token")
	if active, err := w.credentials.fence(t.Context(), first.Descriptor); err != nil || active {
		t.Fatalf("fence = %v, %v", active, err)
	}
	connection := &api.GuardrailConnection{}
	key := client.ObjectKey{Namespace: w.namespace, Name: "new"}
	if w.kube.Get(t.Context(), key, connection) == nil && connection.DeletionTimestamp.IsZero() {
		t.Fatal("a cancelled create left its connection")
	}

	w.create(t, connectionKind, "live", webhook(privateDetector))
	added := w.seal(t, w.connection(t, "live"), privateDetector, "token")
	if _, err := w.credentials.fence(t.Context(), added.Descriptor); err != nil {
		t.Fatal(err)
	}
	if err := w.deliver(t, added); err != errConflict {
		t.Fatalf("a cancelled credential = %v, want a conflict", err)
	}
	live := w.connection(t, "live")
	if !live.DeletionTimestamp.IsZero() || live.Spec.CredentialRevision != "" {
		t.Fatal("cancelling a first credential changed a live connection")
	}
}

func TestDeleteGuardrailsInOrder(t *testing.T) {
	t.Parallel()
	w := newGuardrailWorker(t)
	connection := w.create(t, connectionKind, "detector", webhook(privateDetector))
	policy := w.create(t, policyKind, "screen", policyUsing(local("detector")))
	sandbox := &api.Sandbox{
		ObjectMeta: metav1.ObjectMeta{Name: "coding", Namespace: w.namespace},
	}
	sandbox.Spec.Guardrails.Policies = []api.ResourceReference{local("screen")}
	if err := w.kube.Create(t.Context(), sandbox); err != nil {
		t.Fatal(err)
	}
	remove := func(kind pb.GuardrailKind, record *pb.GuardrailRecord) (*pb.GuardrailDeletion, error) {
		return w.Delete(t.Context(), &pb.GuardrailChange{Kind: kind, Change: w.edit(t, kind, record, nil).Change})
	}
	if _, err := remove(connectionKind, connection); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("deleted a connection in use: %v", err)
	}
	if _, err := remove(policyKind, policy); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("deleted a policy in use: %v", err)
	}

	bundle, err := w.Effective(t.Context(), &pb.EffectiveGuardrailsRequest{
		Scope:        w.scope,
		Sandbox:      "coding",
		SandboxScope: "Workspace",
	})
	if err != nil || len(bundle.Checks) != 1 || bundle.Applied {
		t.Fatalf("effective before rollout = %v, %v", bundle, err)
	}
	sandbox.Status.GuardrailRevision = bundle.Revision
	if err := w.kube.Status().Update(t.Context(), sandbox); err != nil {
		t.Fatal(err)
	}
	bundle, err = w.Effective(t.Context(), &pb.EffectiveGuardrailsRequest{
		Scope:        w.scope,
		Sandbox:      "coding",
		SandboxScope: "Workspace",
	})
	if err != nil || !bundle.Applied {
		t.Fatalf("effective after rollout = %v, %v", bundle, err)
	}

	if err := w.kube.Delete(t.Context(), sandbox); err != nil {
		t.Fatal(err)
	}
	if done, err := remove(policyKind, policy); err != nil || !done.Complete {
		t.Fatalf("delete policy = %v, %v", done, err)
	}
	if done, err := remove(connectionKind, connection); err != nil || done.Complete {
		t.Fatalf("delete connection before its credentials are gone = %v, %v", done, err)
	}
	live := w.connection(t, "detector")
	live.Finalizers = nil
	if err := w.kube.Update(t.Context(), live); client.IgnoreNotFound(err) != nil {
		t.Fatal(err)
	}
	if done, err := remove(connectionKind, connection); err != nil || !done.Complete {
		t.Fatalf("delete connection = %v, %v", done, err)
	}
	replacement := w.create(t, connectionKind, "detector", webhook(privateDetector))
	if _, err := remove(connectionKind, connection); status.Code(err) != codes.Aborted {
		t.Fatalf("a repeated delete reached the replacement: %v", err)
	}
	got := w.connection(t, "detector")
	if got.UID != types.UID(replacement.Uid) || !got.DeletionTimestamp.IsZero() {
		t.Fatal("the replacement was deleted")
	}
}

func TestEffectiveErrorHidesClusterDetails(t *testing.T) {
	t.Parallel()
	gone := apierrors.NewNotFound(api.SchemeGroupVersion.WithResource("guardrailpolicies").GroupResource(), "screen")
	missing := status.Convert(effectiveError(t.Context(), gone))
	named := strings.Contains(missing.Message(), "screen")
	leaked := strings.Contains(missing.Message(), "guardrailpolicies")
	if missing.Code() != codes.InvalidArgument || !named || leaked {
		t.Errorf("missing policy = %v", missing)
	}
	unavailable := status.Convert(effectiveError(t.Context(), apierrors.NewInternalError(io.ErrUnexpectedEOF)))
	if unavailable.Code() != codes.Unavailable || strings.Contains(unavailable.Message(), "EOF") {
		t.Errorf("temporary failure = %v", unavailable)
	}
}

// pagingReader pages lists like the API server, which the fake leaves out.
type pagingReader struct{ client.Reader }

func (r pagingReader) List(ctx context.Context, list client.ObjectList, opts ...client.ListOption) error {
	if err := r.Reader.List(ctx, list, opts...); err != nil {
		return err
	}
	options := (&client.ListOptions{}).ApplyOptions(opts)
	items, err := apimeta.ExtractList(list)
	if err != nil {
		return err
	}
	var start int
	if options.Continue != "" {
		if start, err = strconv.Atoi(options.Continue); err != nil {
			return err
		}
	}
	end := len(items)
	if options.Limit > 0 && start+int(options.Limit) < end {
		end = start + int(options.Limit)
		list.SetContinue(strconv.Itoa(end))
	}
	return apimeta.SetList(list, items[start:end])
}

func TestGuardrailPagesFitTheConnection(t *testing.T) {
	t.Parallel()
	w := newGuardrailWorker(t)
	w.Reader = pagingReader{w.kube}
	want := make([]string, 40)
	create := func(obj client.Object) {
		t.Helper()
		if err := w.kube.Create(t.Context(), obj); err != nil {
			t.Fatal(err)
		}
	}
	large := strings.Repeat("a", 12<<10)
	for i := range want {
		want[i] = "item-" + strconv.Itoa(100+i)
		meta := metav1.ObjectMeta{Name: want[i], Namespace: w.namespace}
		create(&api.GuardrailPolicy{
			ObjectMeta: meta,
			Spec:       api.GuardrailPolicySpec{Description: large},
		})
		create(&api.GuardrailConnection{
			ObjectMeta: meta,
			Spec:       api.GuardrailConnectionSpec{DisplayName: large},
		})
	}
	for _, kind := range []pb.GuardrailKind{connectionKind, policyKind} {
		req := &pb.ListGuardrailsRequest{Scope: w.scope, Kind: kind}
		var got []string
		for {
			page, err := w.List(t.Context(), req)
			if err != nil {
				t.Fatalf("list %v after %d: %v", kind, len(got), err)
			}
			if size := proto.Size(page); size > 250<<10 {
				t.Fatalf("%v page is %d bytes", kind, size)
			}
			for _, item := range page.Items {
				got = append(got, item.Name)
			}
			if page.NextPageToken == "" {
				break
			}
			req.PageToken = page.NextPageToken
		}
		if !slices.Equal(got, want) {
			t.Fatalf("listed %v %v, want %v", kind, got, want)
		}
	}

	hosted := HostedGuardrails(w.Target, nil, w.namespace, metav1.OwnerReference{})
	page, err := hosted.List(t.Context(), &pb.ListGuardrailsRequest{
		Scope: &pb.ConfigurationScope{ActorId: "user-1"},
		Kind:  policyKind,
	})
	if err != nil || len(page.Items) != 32 {
		t.Fatalf("hosted page = %d policies, %v, want 32", len(page.GetItems()), err)
	}

	create(&api.GuardrailPolicy{
		ObjectMeta: metav1.ObjectMeta{Name: "huge", Namespace: w.namespace},
		Spec:       api.GuardrailPolicySpec{Description: strings.Repeat("a", 260<<10)},
	})
	req := &pb.ListGuardrailsRequest{Scope: w.scope, Kind: policyKind, Name: "huge"}
	if _, err := w.List(t.Context(), req); status.Code(err) != codes.ResourceExhausted {
		t.Fatalf("a policy larger than one message = %v", err)
	}
}

// tenantReader fails a read that reaches another organization's resources.
type tenantReader struct {
	client.Reader
	t       *testing.T
	foreign string
}

func (r tenantReader) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	if key.Name == r.foreign || key.Namespace == r.foreign {
		r.t.Errorf("read %T %s of another organization", obj, key)
	}
	return r.Reader.Get(ctx, key, obj, opts...)
}

func (r tenantReader) List(ctx context.Context, list client.ObjectList, opts ...client.ListOption) error {
	namespace := (&client.ListOptions{}).ApplyOptions(opts).Namespace
	_, workspaces := list.(*api.WorkspaceList)
	if !workspaces && (namespace == "" || namespace == r.foreign) {
		r.t.Errorf("listed %T in namespace %q", list, namespace)
	}
	return r.Reader.List(ctx, list, opts...)
}

type guardrailConsumer struct {
	target, consumer client.Object
}

func TestGuardrailConsumersStayInOrganization(t *testing.T) {
	t.Parallel()
	w := newGuardrailWorker(t)
	org := api.ScopeNamespace(api.ResourceScopeOrganisation, "org-1")
	foreign := api.ScopeNamespace(api.ResourceScopeWorkspace, "ws-2")
	w.Reader = tenantReader{Reader: w.kube, t: t, foreign: foreign}
	shared := api.ResourceReference{Scope: api.ResourceScopeOrganisation, Name: "shared"}
	policy := func(namespace, name string, spec api.GuardrailPolicySpec) *api.GuardrailPolicy {
		return &api.GuardrailPolicy{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace},
			Spec:       spec,
		}
	}
	connection := func(namespace string) *api.GuardrailConnection {
		return &api.GuardrailConnection{
			ObjectMeta: metav1.ObjectMeta{Name: "shared", Namespace: namespace},
			Spec:       webhook(privateDetector),
		}
	}
	sandbox := func(namespace string, refs ...api.ResourceReference) *api.Sandbox {
		return &api.Sandbox{
			ObjectMeta: metav1.ObjectMeta{Name: "coding", Namespace: namespace},
			Spec:       api.SandboxSpec{Guardrails: api.GuardrailAssignment{Policies: refs}},
		}
	}
	create := func(objects ...client.Object) {
		t.Helper()
		for _, obj := range objects {
			if err := w.kube.Create(t.Context(), obj); err != nil {
				t.Fatal(err)
			}
		}
	}
	regex := api.GuardrailPolicySpec{
		DisplayName: "Screen prompts",
		Checks: []api.GuardrailCheck{{
			ID:          "screen",
			Name:        "Screen",
			Phase:       "input",
			Scopes:      []string{"conversation"},
			Mode:        "enforce",
			FailureMode: "closed",
			Action:      "deny",
			Regex:       &api.GuardrailRegex{Patterns: []string{"forbidden"}},
		}},
	}
	orgPolicy, workspacePolicy := policy(org, "shared", regex), policy(w.namespace, "shared", regex)
	orgConnection, workspaceConnection := connection(org), connection(w.namespace)
	create(
		// This namespace has lost its organization label.
		&corev1.Namespace{
			ObjectMeta: metav1.ObjectMeta{
				Name:   foreign,
				Labels: map[string]string{api.WorkspaceNameLabel: foreign},
			},
		},
		&api.Workspace{
			ObjectMeta: metav1.ObjectMeta{Name: foreign},
			Spec:       api.WorkspaceSpec{WorkspaceID: "ws-2", OrganizationID: "org-2"},
		},
		sandbox(foreign, shared, local("shared")), policy(foreign, "uses", policyUsing(shared)),
		orgPolicy, workspacePolicy, orgConnection, workspaceConnection,
	)
	for _, obj := range []client.Object{orgPolicy, workspacePolicy, orgConnection, workspaceConnection} {
		if err := w.checkUnused(t.Context(), obj); err != nil {
			t.Fatalf("delete unused %T in %s = %v", obj, obj.GetNamespace(), err)
		}
	}
	for _, item := range []*api.GuardrailPolicy{orgPolicy, workspacePolicy} {
		if err := w.validatePolicy(t.Context(), item, false); err != nil {
			t.Fatalf("edit policy in %s = %v", item.Namespace, err)
		}
	}

	consumers := []guardrailConsumer{
		{orgPolicy, sandbox(org, shared)},
		{orgPolicy, sandbox(w.namespace, shared)},
		{workspacePolicy, sandbox(w.namespace, local("shared"))},
		{orgConnection, policy(org, "uses", policyUsing(shared))},
		{orgConnection, policy(w.namespace, "uses", policyUsing(shared))},
		{workspaceConnection, policy(w.namespace, "uses", policyUsing(local("shared")))},
	}
	for _, tt := range consumers {
		create(tt.consumer)
		err := w.checkUnused(t.Context(), tt.target)
		if status.Code(err) != codes.FailedPrecondition {
			t.Errorf("delete %T in %s used from %s = %v", tt.target, tt.target.GetNamespace(), tt.consumer.GetNamespace(), err)
		}
		if err := w.kube.Delete(t.Context(), tt.consumer); err != nil {
			t.Fatal(err)
		}
	}

	create(sandbox(w.namespace))
	var namespace corev1.Namespace
	if err := w.kube.Get(t.Context(), client.ObjectKey{Name: w.namespace}, &namespace); err != nil {
		t.Fatal(err)
	}
	delete(namespace.Labels, api.TenantOrganizationIDLabel)
	if err := w.kube.Update(t.Context(), &namespace); err != nil {
		t.Fatal(err)
	}
	if err := w.checkUnused(t.Context(), orgPolicy); err == nil {
		t.Error("a workspace whose organization cannot be verified was skipped")
	}
}
