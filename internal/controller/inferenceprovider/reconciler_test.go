package inferenceprovider

import (
	"strings"
	"testing"
	"time"

	agw "github.com/agentgateway/agentgateway/controller/api/v1alpha1/agentgateway"
	eso "github.com/external-secrets/external-secrets/apis/externalsecrets/v1"
	"github.com/google/uuid"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/tools/events"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/accuknox/agentz/internal/custody/custodytest"
	"github.com/accuknox/agentz/internal/inference"
	api "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

func TestPrivateProviderReadiness(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := api.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	p := &api.InferenceProvider{
		ObjectMeta: metav1.ObjectMeta{
			Name:       "private",
			Namespace:  "workspace",
			UID:        "provider",
			Generation: 3,
		},
		Spec: api.InferenceProviderSpec{
			Kind:               api.InferenceProviderKindOpenAICompatible,
			CatalogProvider:    "custom",
			CredentialRevision: "revision",
			OpenAICompatible: &api.CompatibleProviderConfig{
				BaseURL:              "http://model.lab.svc.cluster.local:8080",
				AllowPrivateEndpoint: true,
				AuthMode:             api.CompatibleProviderAuthModeAPIKey,
				AuthHeader:           "authorization",
			},
		},
	}
	resources, err := inference.RenderRuntime(p, "store", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	backend := resources.Backend
	backend.Generation = 3
	backend.Status.Conditions = []metav1.Condition{{
		Type:               "Accepted",
		ObservedGeneration: 2,
		Status:             metav1.ConditionTrue,
		Reason:             "Accepted",
	}}
	source := resources.ExternalSecret
	source.UID = "source"
	source.Generation = 2
	source.Status.SyncedResourceVersion = "1-stale"
	source.Status.Conditions = []eso.ExternalSecretStatusCondition{{Type: eso.ExternalSecretReady, Status: corev1.ConditionTrue}}
	target := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:            p.Name,
			Namespace:       p.Namespace,
			OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(source, eso.SchemeGroupVersion.WithKind(eso.ExtSecretKind))},
		},
		Data: map[string][]byte{resources.SecretKeys[0]: []byte("synthetic")},
	}
	r := &Reconciler{
		Client: fake.NewClientBuilder().WithScheme(scheme).WithObjects(p, target).WithStatusSubresource(p).Build(),
	}
	check := func(want api.InferenceProviderState) {
		t.Helper()
		if err := r.updateStatus(t.Context(), p, resources, nil); err != nil {
			t.Fatal(err)
		}
		var current api.InferenceProvider
		if err := r.Get(t.Context(), client.ObjectKeyFromObject(p), &current); err != nil {
			t.Fatal(err)
		}
		if current.Status.State != want || current.Status.ObservedGeneration != p.Generation {
			t.Fatalf("status %+v, want %s", current.Status, want)
		}
	}
	check(api.InferenceProviderStateAccepted)
	backend.Status.Conditions[0].ObservedGeneration = 3
	check(api.InferenceProviderStateAccepted)
	source.Status.SyncedResourceVersion = "2-current"
	check(api.InferenceProviderStateReady)
	target.OwnerReferences[0].UID = "other"
	if projectedCredentials(target, resources) {
		t.Fatal("accepted foreign target secret")
	}
}

func TestPrivateProviderCleanup(t *testing.T) {
	ctx := t.Context()
	scheme := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{corev1.AddToScheme, api.AddToScheme, agw.Install, eso.AddToScheme} {
		if err := add(scheme); err != nil {
			t.Fatal(err)
		}
	}
	now := metav1.Now()
	ns := api.ScopeNamespace(api.ResourceScopeWorkspace, "workspace")
	namespace := &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			Name:   ns,
			Labels: map[string]string{api.WorkspaceNameLabel: ns},
		},
	}
	provider := &api.InferenceProvider{
		ObjectMeta: metav1.ObjectMeta{
			Name:              "private",
			Namespace:         ns,
			UID:               "provider",
			DeletionTimestamp: &now,
			Finalizers:        []string{api.InferenceProviderFinalizer},
		},
		Spec: api.InferenceProviderSpec{
			Kind:               api.InferenceProviderKindOpenAI,
			CredentialRevision: uuid.NewString(),
		},
	}
	pool := &api.InferencePool{
		ObjectMeta: metav1.ObjectMeta{Name: "pool", Namespace: ns},
		Spec: api.InferencePoolSpec{
			Members: []api.InferencePoolMember{{Provider: provider.Name, Scope: api.ResourceScopeWorkspace, Model: "model"}},
		},
	}
	source := &eso.ExternalSecret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      provider.Name,
			Namespace: ns,
			UID:       "projection",
			OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(
				provider, api.SchemeGroupVersion.WithKind("InferenceProvider"),
			)},
		},
	}
	target := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: provider.Name, Namespace: ns, UID: "target"},
	}
	backend := &agw.AgentgatewayBackend{
		ObjectMeta: metav1.ObjectMeta{
			Name:            provider.Name,
			Namespace:       ns,
			UID:             "backend",
			OwnerReferences: source.OwnerReferences,
		},
	}
	bao, kv := custodytest.New(t)
	other := uuid.NewString()
	for _, revision := range []string{provider.Spec.CredentialRevision, other} {
		path := inference.CredentialPath(ns, provider.Name, provider.Spec.Kind, revision)
		if _, err := kv.Put(ctx, path, map[string]any{"key": revision}); err != nil {
			t.Fatal(err)
		}
	}
	r := &Reconciler{
		Client: fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(provider).
			WithIndex(&api.Sandbox{}, inference.SandboxByProviderIndex, func(client.Object) []string { return nil }).
			WithIndex(&api.InferencePool{}, inference.PoolByProviderIndex, func(client.Object) []string { return []string{provider.Name} }).
			WithObjects(namespace, provider, pool, source, target, backend).Build(),
		Bao:      bao.Client(t),
		Config:   ReconcilerConfig{OpenBaoSecretMountPath: custodytest.Mount},
		Recorder: events.NewFakeRecorder(4),
	}
	key := client.ObjectKeyFromObject(provider)
	reconcile := func() (ctrl.Result, error) {
		return r.Reconcile(ctx, ctrl.Request{NamespacedName: key})
	}
	if result, err := reconcile(); err != nil || result.RequeueAfter == 0 {
		t.Fatalf("expected deletion blocked by pool, got %+v %v", result, err)
	}
	if err := r.Delete(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if _, err := reconcile(); err == nil {
		t.Fatal("deleted a target belonging to another source")
	}
	if err := r.Get(ctx, key, target); err != nil || !strings.Contains(bao.Dump(), provider.Spec.CredentialRevision) {
		t.Fatal("cleanup removed the foreign target or its unconfirmed binding")
	}
	target.OwnerReferences = []metav1.OwnerReference{*metav1.NewControllerRef(source, eso.SchemeGroupVersion.WithKind(eso.ExtSecretKind))}
	if err := r.Update(ctx, target); err != nil {
		t.Fatal(err)
	}
	if _, err := reconcile(); err != nil {
		t.Fatal(err)
	}
	for _, obj := range []client.Object{provider, source, target, backend} {
		if err := r.Get(ctx, key, obj); !apierrors.IsNotFound(err) {
			t.Fatalf("lookup %T after cleanup: %v", obj, err)
		}
	}
	dump := bao.Dump()
	if strings.Contains(dump, provider.Spec.CredentialRevision) || !strings.Contains(dump, other) {
		t.Fatal("cleanup did not remove exactly the bound credential revision")
	}
}
