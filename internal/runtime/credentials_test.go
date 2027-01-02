package runtime

import (
	"context"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"net"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	baoapi "github.com/openbao/openbao/api/v2"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	kruntime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/accuknox/agentz/internal/custody"
	"github.com/accuknox/agentz/internal/custody/custodytest"
	"github.com/accuknox/agentz/internal/networkpolicy"
	"github.com/accuknox/agentz/internal/runtime/configuration"
	"github.com/accuknox/agentz/internal/runtime/runtimepb"
	secretstore "github.com/accuknox/agentz/internal/secret"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

const secretMarker = "synthetic-marker-91c2"

type worker struct {
	// login provisions website logins instead of static secrets.
	login bool
	runtimepb.CredentialsClient
	secrets        runtimepb.AgentSecretsClient
	kube           client.Client
	bao            *custodytest.OpenBao
	kv             *baoapi.KVv2
	installationID uuid.UUID
	namespace      string
	workspace      *runtimepb.WorkspaceRef
}

func newWorker(t *testing.T) *worker {
	t.Helper()
	w := &worker{
		installationID: uuid.New(),
		namespace:      agentzv1alpha1.ScopeNamespace(agentzv1alpha1.ResourceScopeWorkspace, "ws-1"),
		workspace: &runtimepb.WorkspaceRef{
			OrganizationId: "org-1",
			WorkspaceId:    "ws-1",
			Uid:            "ws-uid",
		},
	}
	tenantName := agentzv1alpha1.ScopeNamespace(agentzv1alpha1.ResourceScopeOrganisation, "org-1")
	tenant := &agentzv1alpha1.Tenant{
		ObjectMeta: metav1.ObjectMeta{Name: tenantName, UID: "tenant-uid"},
		Spec:       agentzv1alpha1.TenantSpec{OrganizationID: "org-1"},
	}
	objects := []client.Object{
		tenant,
		&agentzv1alpha1.Installation{
			ObjectMeta: metav1.ObjectMeta{Name: agentzv1alpha1.InstallationName},
			Spec: agentzv1alpha1.InstallationSpec{
				Identity: &agentzv1alpha1.InstallationIdentity{
					OrganizationID: "org-1",
					InstallationID: w.installationID.String(),
				},
			},
		},
		&agentzv1alpha1.Workspace{
			ObjectMeta: metav1.ObjectMeta{
				Name: w.namespace,
				UID:  "ws-uid",
				OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(
					tenant, agentzv1alpha1.SchemeGroupVersion.WithKind("Tenant"),
				)},
			},
			Spec: agentzv1alpha1.WorkspaceSpec{
				WorkspaceID:    "ws-1",
				OrganizationID: "org-1",
				Type:           agentzv1alpha1.WorkspaceTypeGeneral,
			},
			Status: agentzv1alpha1.WorkspaceStatus{
				State:     agentzv1alpha1.WorkspaceStateReady,
				Namespace: w.namespace,
			},
		},
		&agentzv1alpha1.Agent{
			ObjectMeta: metav1.ObjectMeta{Name: "researcher", Namespace: w.namespace, UID: "agent-uid"},
		},
	}
	scheme := kruntime.NewScheme()
	if err := agentzv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	w.kube = uidClient{fake.NewClientBuilder().WithScheme(scheme).WithObjects(objects...).
		WithStatusSubresource(&agentzv1alpha1.Installation{}, &agentzv1alpha1.Secret{}).Build()}
	bao, kv := custodytest.New(t)
	w.bao, w.kv = bao, kv

	server := grpc.NewServer()
	cfg := Config{Client: w.kube, APIReader: w.kube, OpenBao: kv}
	target := scopedTarget{
		Target:       configuration.Target{Reader: w.kube, Writer: w.kube},
		destinations: networkpolicy.Destinations{Private: true},
	}
	runtimepb.RegisterCredentialsServer(server, newCredentialServer(cfg, target))
	runtimepb.RegisterAgentSecretsServer(server, newAgentSecrets(cfg))
	listener := bufconn.Listen(1 << 20)
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(server.Stop)
	conn, err := grpc.NewClient(
		"passthrough:///worker",
		grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) {
			return listener.Dial()
		}),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	w.CredentialsClient = runtimepb.NewCredentialsClient(conn)
	w.secrets = runtimepb.NewAgentSecretsClient(conn)
	return w
}

// uidClient assigns UIDs on create, which the fake API server leaves out.
type uidClient struct{ client.Client }

func (c uidClient) Create(ctx context.Context, obj client.Object, opts ...client.CreateOption) error {
	obj.SetUID(types.UID(uuid.NewString()))
	return c.Client.Create(ctx, obj, opts...)
}

func (w *worker) reserve(t *testing.T, resource uuid.UUID) string {
	t.Helper()
	reserved, err := w.secrets.Reserve(t.Context(), &runtimepb.ReserveAgentSecretRequest{
		Workspace:  w.workspace,
		Agent:      "researcher",
		AgentUid:   "agent-uid",
		ResourceId: resource.String(),
		Key:        "API_KEY",
		Hosts:      []string{"api.example.com"},
		ActorId:    "user-1",
		Login:      w.login,
	})
	if err != nil {
		t.Fatal(err)
	}
	return reserved.Uid
}

type sealed struct {
	custody.Descriptor
	raw      []byte
	envelope string
}

func (s sealed) request() *runtimepb.CredentialRequest {
	return &runtimepb.CredentialRequest{
		Intent:         s.raw,
		EnvelopeSha256: custody.Digest([]byte(s.envelope)),
	}
}

func (w *worker) seal(t *testing.T, resource custody.Resource, previous uuid.UUID, value string) sealed {
	t.Helper()
	recipient, err := w.Recipient(t.Context(), &runtimepb.RecipientRequest{})
	if err != nil {
		t.Fatal(err)
	}
	key, err := custody.PublicKey(recipient.PublicKey, recipient.KeyId)
	if err != nil {
		t.Fatal(err)
	}
	configuration, err := jsonv2.Marshal(secretstore.Configuration{
		Agent:    "researcher",
		AgentUID: "agent-uid",
		Key:      "API_KEY",
		Hosts:    []string{"api.example.com"},
		Login:    w.login,
	})
	if err != nil {
		t.Fatal(err)
	}
	s := sealed{
		Descriptor: custody.Descriptor{
			Binding: custody.Binding{
				Operation:        uuid.New(),
				Actor:            "user-1",
				Organization:     "org-1",
				Workspace:        "ws-1",
				Installation:     w.installationID,
				Kind:             custody.KindAgentSecret,
				Purpose:          custody.PurposeCreate,
				Resource:         resource,
				ExpectedRevision: previous,
				KeyID:            key.KeyID,
			},
			Configuration: jsontext.Value(configuration),
		},
	}
	if previous != uuid.Nil {
		s.Purpose = custody.PurposeReplace
	}
	if s.raw, err = jsonv2.Marshal(s.Descriptor); err != nil {
		t.Fatal(err)
	}
	var credential any = secretstore.StaticCredential{Value: value}
	if w.login {
		credential = secretstore.LoginCredential{Username: "me@example.com", Password: value}
	}
	s.envelope, err = custody.Seal(key, s.raw, credential)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func (w *worker) accept(ctx context.Context, s sealed) (custody.Receipt, runtimepb.CredentialRefusal, error) {
	var receipt custody.Receipt
	stream, err := w.Accept(ctx)
	if err != nil {
		return receipt, 0, err
	}
	if err := stream.Send(&runtimepb.AcceptCredentialRequest{Intent: s.raw}); err != nil {
		return receipt, 0, err
	}
	for part := range slices.Chunk([]byte(s.envelope), 256) {
		if err := stream.Send(&runtimepb.AcceptCredentialRequest{Envelope: part}); err != nil {
			return receipt, 0, err
		}
	}
	decision, err := stream.CloseAndRecv()
	if err != nil || decision.Refusal != 0 {
		return receipt, decision.GetRefusal(), err
	}
	return receipt, 0, jsonv2.Unmarshal(decision.Receipt, &receipt)
}

func (w *worker) mustAccept(t *testing.T, s sealed) {
	t.Helper()
	receipt, refusal, err := w.accept(t.Context(), s)
	if err != nil || refusal != 0 || receipt.Outcome != custody.OutcomeAccepted {
		t.Fatalf("accept = %+v, %v, %v", receipt, refusal, err)
	}
}

func (w *worker) activate(t *testing.T, s sealed) runtimepb.CredentialRefusal {
	t.Helper()
	activation, err := w.Activate(t.Context(), s.request())
	if err != nil {
		t.Fatal(err)
	}
	return activation.Refusal
}

func (w *worker) secret(t *testing.T) *agentzv1alpha1.Secret {
	t.Helper()
	secret := &agentzv1alpha1.Secret{}
	key := client.ObjectKey{
		Namespace: w.namespace,
		Name:      secretstore.ObjectName("agent-uid", "API_KEY"),
	}
	if err := w.kube.Get(t.Context(), key, secret); err != nil {
		if client.IgnoreNotFound(err) == nil {
			return nil
		}
		t.Fatal(err)
	}
	return secret
}

func TestProvisionAgentSecret(t *testing.T) {
	t.Parallel()
	w := newWorker(t)
	id := uuid.New()
	uid := w.reserve(t, id)
	if uid == "" || w.reserve(t, id) != uid {
		t.Fatal("a repeated reservation returned another secret")
	}
	if w.reserve(t, uuid.New()) != "" {
		t.Fatal("a second secret took the same key")
	}
	s := w.seal(t, custody.Resource{ID: id, UID: types.UID(uid)}, uuid.Nil, secretMarker)
	if _, err := w.Activate(t.Context(), s.request()); err == nil {
		t.Fatal("a credential was activated before it was stored")
	}
	for range 2 {
		w.mustAccept(t, s)
	}
	if w.secret(t).Spec.Revision != "" {
		t.Fatal("accepting a credential activated it")
	}
	for range 2 {
		if refusal := w.activate(t, s); refusal != 0 {
			t.Fatalf("activate refused: %v", refusal)
		}
	}
	secret := w.secret(t)
	if secret.Spec.Revision != s.Operation.String() || len(secret.Spec.SupersededRevisions) != 0 {
		t.Fatalf("active revision = %+v", secret.Spec)
	}
	agent := &agentzv1alpha1.Agent{}
	key := client.ObjectKey{Namespace: w.namespace, Name: "researcher"}
	if err := w.kube.Get(t.Context(), key, agent); err != nil {
		t.Fatal(err)
	}
	placeholder := secretstore.PlaceholderPrefix + "API_KEY"
	if len(agent.Spec.Env) != 1 || agent.Spec.Env[0].Value != placeholder {
		t.Fatalf("agent environment = %v", agent.Spec.Env)
	}

	listed, err := w.secrets.List(t.Context(), &runtimepb.ListAgentSecretsRequest{Workspace: w.workspace, Agent: "researcher"})
	single := err == nil && len(listed.Secrets) == 1
	if !single || listed.Secrets[0].Revision != s.Operation.String() {
		t.Fatalf("list = %v, %v", listed, err)
	}
}

// TestProvisionLogin requires that a website login never reaches the Agent's
// environment, and that neither kind of secret accepts the other's value.
func TestProvisionLogin(t *testing.T) {
	t.Parallel()
	w := newWorker(t)
	w.login = true
	resource := custody.Resource{ID: uuid.New()}
	resource.UID = types.UID(w.reserve(t, resource.ID))
	first := w.seal(t, resource, uuid.Nil, "first")
	w.mustAccept(t, first)
	if refusal := w.activate(t, first); refusal != 0 {
		t.Fatalf("activate refused: %v", refusal)
	}

	w.login = false
	static := w.seal(t, resource, first.Operation, secretMarker)
	_, refusal, err := w.accept(t.Context(), static)
	if err != nil || refusal != runtimepb.CredentialRefusal_CREDENTIAL_REFUSAL_INVALID_CREDENTIAL {
		t.Fatalf("a login accepted a static value: %v, %v", refusal, err)
	}
	w.login = true
	second := w.seal(t, resource, first.Operation, "second")
	w.mustAccept(t, second)
	if refusal := w.activate(t, second); refusal != 0 {
		t.Fatalf("activate refused: %v", refusal)
	}
	secret := w.secret(t)
	if secret.Spec.Type != agentzv1alpha1.SecretTypeLogin || secret.Spec.Revision != second.Operation.String() {
		t.Fatalf("login = %+v", secret.Spec)
	}

	agent := &agentzv1alpha1.Agent{}
	key := client.ObjectKey{Namespace: w.namespace, Name: "researcher"}
	if err := w.kube.Get(t.Context(), key, agent); err != nil {
		t.Fatal(err)
	}
	if len(agent.Spec.Env) != 0 {
		t.Fatalf("agent environment = %v", agent.Spec.Env)
	}
	// An unrelated variable can have the same name.
	agent.Spec.Env = []corev1.EnvVar{{Name: "API_KEY", Value: "plain"}}
	if err := w.kube.Update(t.Context(), agent); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Remove(t.Context(), second.request()); err != nil {
		t.Fatal(err)
	}
	if err := w.kube.Get(t.Context(), key, agent); err != nil {
		t.Fatal(err)
	}
	if len(agent.Spec.Env) != 1 {
		t.Fatal("removing a login removed an unrelated variable")
	}
}

// TestReplaceAgentSecret keeps the working revision when a replacement is
// refused, and rejects one based on an outdated revision.
func TestReplaceAgentSecret(t *testing.T) {
	t.Parallel()
	w := newWorker(t)
	resource := custody.Resource{ID: uuid.New()}
	resource.UID = types.UID(w.reserve(t, resource.ID))
	first := w.seal(t, resource, uuid.Nil, "first")
	w.mustAccept(t, first)
	w.activate(t, first)

	invalid := w.seal(t, resource, first.Operation, "two\nlines")
	_, refusal, err := w.accept(t.Context(), invalid)
	if err != nil || refusal != runtimepb.CredentialRefusal_CREDENTIAL_REFUSAL_INVALID_CREDENTIAL {
		t.Fatalf("invalid value = %v, %v", refusal, err)
	}
	second := w.seal(t, resource, first.Operation, "second")
	stale := w.seal(t, resource, first.Operation, "stale")
	w.mustAccept(t, second)
	w.mustAccept(t, stale)
	if refusal := w.activate(t, second); refusal != 0 {
		t.Fatal(refusal)
	}
	conflict := runtimepb.CredentialRefusal_CREDENTIAL_REFUSAL_CONFLICT
	if refusal := w.activate(t, stale); refusal != conflict {
		t.Fatalf("a stale replacement = %v, want a conflict", refusal)
	}
	spec := w.secret(t).Spec
	superseded := slices.Equal(spec.SupersededRevisions, []string{first.Operation.String()})
	if spec.Revision != second.Operation.String() || !superseded {
		t.Fatalf("after rotation: %+v", spec)
	}
	if !strings.Contains(w.bao.Dump(), `"first"`) {
		t.Fatal("the replaced value was removed while an agent could still be using it")
	}
}

// TestCloseRacesActivate requires that a closed credential is never in use and
// an active one is never removed.
func TestCloseRacesActivate(t *testing.T) {
	t.Parallel()
	w := newWorker(t)
	resource := custody.Resource{ID: uuid.New()}
	resource.UID = types.UID(w.reserve(t, resource.ID))
	current := w.seal(t, resource, uuid.Nil, "initial")
	w.mustAccept(t, current)
	w.activate(t, current)

	for range 20 {
		next := w.seal(t, resource, current.Operation, secretMarker)
		w.mustAccept(t, next)
		var activation *runtimepb.CredentialActivation
		var closure *runtimepb.CredentialClosure
		var activateErr, closeErr error
		var race sync.WaitGroup
		race.Go(func() { activation, activateErr = w.Activate(t.Context(), next.request()) })
		race.Go(func() { closure, closeErr = w.Close(t.Context(), next.request()) })
		race.Wait()
		if activateErr != nil || closeErr != nil {
			t.Fatal(activateErr, closeErr)
		}
		inUse := w.secret(t).Spec.Revision == next.Operation.String()
		if closure.Active != inUse || (activation.Refusal == 0) != inUse {
			t.Fatalf("in use %v, close reported active %v, activation refusal %v", inUse, closure.Active, activation.Refusal)
		}
		if stored := strings.Contains(w.bao.Dump(), secretMarker); stored != inUse {
			t.Fatalf("in use %v, but stored %v", inUse, stored)
		}
		if inUse {
			// Start over from a value without the marker.
			reset := w.seal(t, resource, next.Operation, "reset")
			w.mustAccept(t, reset)
			w.activate(t, reset)
			err := custody.Retire(t.Context(), w.kv, secretstore.SecretPath(w.secret(t), next.Operation.String()))
			if err != nil {
				t.Fatal(err)
			}
			current = reset
		}
	}
}

func TestCancelReservedSecret(t *testing.T) {
	t.Parallel()
	w := newWorker(t)
	resource := custody.Resource{ID: uuid.New()}
	resource.UID = types.UID(w.reserve(t, resource.ID))
	s := w.seal(t, resource, uuid.Nil, secretMarker)
	for range 2 {
		closure, err := w.Close(t.Context(), s.request())
		if err != nil || closure.Active {
			t.Fatalf("close = %v, %v", closure, err)
		}
	}
	if w.reserve(t, uuid.New()) == "" {
		t.Fatal("a canceled reservation still holds the name")
	}
	receipt, _, err := w.accept(t.Context(), s)
	if err != nil || receipt.Outcome != custody.OutcomeClosed {
		t.Fatalf("late delivery = %+v, %v", receipt, err)
	}
	if strings.Contains(w.bao.Dump(), secretMarker) {
		t.Fatal("a cancelled credential was stored")
	}
}

// TestReplacedResourceKeepsItsOwnSecret deletes a secret and creates another
// with the same key while requests for the first are still in flight.
func TestReplacedResourceKeepsItsOwnSecret(t *testing.T) {
	t.Parallel()
	w := newWorker(t)
	old := custody.Resource{ID: uuid.New()}
	old.UID = types.UID(w.reserve(t, old.ID))
	first := w.seal(t, old, uuid.Nil, "first")
	w.mustAccept(t, first)
	w.activate(t, first)
	delayed := w.seal(t, old, first.Operation, secretMarker)

	removal, err := w.Remove(t.Context(), first.request())
	if err != nil || removal.Complete {
		t.Fatalf("remove before cleanup = %v, %v", removal, err)
	}
	secret := w.secret(t)
	if secret.DeletionTimestamp.IsZero() {
		t.Fatal("removal did not start")
	}
	secret.Finalizers = nil
	if err := w.kube.Update(t.Context(), secret); err != nil {
		t.Fatal(err)
	}
	if removal, err = w.Remove(t.Context(), first.request()); err != nil || !removal.Complete {
		t.Fatalf("remove after cleanup = %v, %v", removal, err)
	}

	replacement := custody.Resource{ID: uuid.New()}
	replacement.UID = types.UID(w.reserve(t, replacement.ID))
	next := w.seal(t, replacement, uuid.Nil, "next")
	w.mustAccept(t, next)
	w.activate(t, next)

	gone := runtimepb.CredentialRefusal_CREDENTIAL_REFUSAL_RESOURCE_GONE
	if _, refusal, err := w.accept(t.Context(), delayed); err != nil || refusal != gone {
		t.Fatalf("delayed delivery = %v, %v", refusal, err)
	}
	refusal := w.activate(t, first)
	if refusal != runtimepb.CredentialRefusal_CREDENTIAL_REFUSAL_RESOURCE_GONE {
		t.Fatalf("delayed activation = %v", refusal)
	}
	if removal, err = w.Remove(t.Context(), first.request()); err != nil || !removal.Complete {
		t.Fatalf("repeated remove = %v, %v", removal, err)
	}
	got := w.secret(t)
	replaced := got != nil && got.Spec.Revision == next.Operation.String()
	if !replaced || !got.DeletionTimestamp.IsZero() {
		t.Fatal("a delayed request changed the replacement")
	}
}

func TestCredentialForAnotherInstallation(t *testing.T) {
	t.Parallel()
	w := newWorker(t)
	s := w.seal(t, custody.Resource{ID: uuid.New(), UID: "uid"}, uuid.Nil, secretMarker)
	s.Installation = uuid.New()
	raw, err := jsonv2.Marshal(s.Descriptor)
	if err != nil {
		t.Fatal(err)
	}
	s.raw = raw
	if _, _, err := w.accept(t.Context(), s); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("accept = %v, want PermissionDenied", err)
	}
	installation := &agentzv1alpha1.Installation{}
	key := client.ObjectKey{Name: agentzv1alpha1.InstallationName}
	if err := w.kube.Get(t.Context(), key, installation); err != nil {
		t.Fatal(err)
	}
	if installation.Status.EncryptionKey != s.KeyID {
		t.Fatalf("published fingerprint = %q, want %q", installation.Status.EncryptionKey, s.KeyID)
	}
}
