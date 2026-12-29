package runtime

import (
	"bytes"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"strings"
	"testing"

	"github.com/google/uuid"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/accuknox/agentz/internal/custody"
	"github.com/accuknox/agentz/internal/inference"
	"github.com/accuknox/agentz/internal/networkpolicy"
	"github.com/accuknox/agentz/internal/runtime/configuration"
	pb "github.com/accuknox/agentz/internal/runtime/runtimepb"
	api "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

func TestInferenceCredentialLifecycle(t *testing.T) {
	ctx := t.Context()
	w := newWorker(t)
	worker := &inferenceServer{
		scopedTarget: scopedTarget{
			Target:       configuration.Target{Reader: w.kube, Writer: w.kube},
			destinations: networkpolicy.Destinations{Private: true},
		},
	}
	w.workspace.InstallationId = w.installationID.String()
	scope := &pb.ConfigurationScope{
		Workspace:      w.workspace,
		ActorId:        "user-1",
		InstallationId: w.installationID.String(),
	}
	op, id := uuid.New(), uuid.New()
	change := &pb.ConfigurationChange{
		Scope:       scope,
		OperationId: op.String(),
		ResourceId:  id.String(),
		Name:        "private",
		Digest:      "provider-intent",
	}
	spec := api.InferenceProviderSpec{
		Kind:            api.InferenceProviderKindOpenAICompatible,
		DisplayName:     "Private",
		CatalogProvider: "custom",
		OpenAICompatible: &api.CompatibleProviderConfig{
			BaseURL:              "http://10.10.10.5:8080",
			AllowPrivateEndpoint: true,
			AuthMode:             api.CompatibleProviderAuthModeAPIKey,
			AuthHeader:           "authorization",
			AuthPrefix:           "Bearer ",
		},
		Models: []api.InferenceModel{},
	}
	raw, err := json.Marshal(spec)
	if err != nil {
		t.Fatal(err)
	}
	write := &pb.InferenceWrite{Change: change, Kind: providerKind, SpecJson: raw}
	stage, err := worker.Stage(ctx, write)
	if err != nil || !stage.Staged || stage.Uid == "" {
		t.Fatalf("stage: %v, %v", stage, err)
	}
	again, err := worker.Stage(ctx, write)
	if err != nil || again.Uid != stage.Uid {
		t.Fatalf("stage replay %v, %v", again, err)
	}
	query := &pb.InferenceQuery{Scope: scope, Kind: providerKind}
	if page, err := worker.List(ctx, query); err != nil || len(page.Items) != 0 {
		t.Fatalf("unbound stage visible: %v,%v", page, err)
	}
	var obj api.InferenceProvider
	key := client.ObjectKey{Namespace: w.namespace, Name: change.Name}
	if err := w.kube.Get(ctx, key, &obj); err != nil {
		t.Fatal(err)
	}
	// The fake Kubernetes client leaves generation unset.
	obj.Generation = 1
	if err := w.kube.Update(ctx, &obj); err != nil {
		t.Fatal(err)
	}
	change.Generation, change.Uid = 1, stage.Uid
	if _, err := worker.Save(ctx, write); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("unauthenticated save: %v", err)
	}
	recipient, err := w.Recipient(ctx, &pb.RecipientRequest{})
	if err != nil {
		t.Fatal(err)
	}
	public, err := custody.PublicKey(recipient.PublicKey, recipient.KeyId)
	if err != nil {
		t.Fatal(err)
	}
	config, err := jsonv2.Marshal(ProviderConfiguration{
		Name:       change.Name,
		Generation: 1,
		Digest:     change.Digest,
		Spec:       raw,
	})
	if err != nil {
		t.Fatal(err)
	}
	value := sealed{
		Descriptor: custody.Descriptor{
			Binding: custody.Binding{
				Operation:    op,
				Actor:        scope.ActorId,
				Organization: w.workspace.OrganizationId,
				Workspace:    w.workspace.WorkspaceId,
				Installation: w.installationID,
				Kind:         custody.KindInferenceProvider,
				Purpose:      custody.PurposeCreate,
				Resource:     custody.Resource{ID: id, UID: types.UID(stage.Uid)},
				KeyID:        public.KeyID,
			},
			Configuration: config,
		},
	}
	value.raw, err = jsonv2.Marshal(value.Descriptor)
	if err != nil {
		t.Fatal(err)
	}
	value.envelope, err = custody.Seal(public, value.raw, inference.CredentialValues{APIKey: secretMarker})
	if err != nil {
		t.Fatal(err)
	}
	plain := bytes.Contains(value.raw, []byte(secretMarker))
	if plain || strings.Contains(value.envelope, secretMarker) {
		t.Fatal("credential outside ciphertext")
	}
	w.mustAccept(t, value)
	w.mustAccept(t, value)
	if page, err := worker.List(ctx, query); err != nil || len(page.Items) != 0 {
		t.Fatalf("accepted stage visible: %v,%v", page, err)
	}
	for range 2 {
		if refusal := w.activate(t, value); refusal != 0 {
			t.Fatal(refusal)
		}
	}
	page, err := worker.List(ctx, query)
	listed := err == nil && len(page.Items) == 1 && page.Items[0].Uid == stage.Uid
	if !listed || strings.Contains(page.String(), secretMarker) {
		t.Fatalf("invalid public provider after activation: %v", err)
	}
	if err := w.kube.Get(ctx, key, &obj); err != nil || obj.Spec.CredentialRevision != op.String() {
		t.Fatalf("wrong credential: %v", err)
	}
	secret, err := w.kv.Get(ctx, inference.CredentialPath(w.namespace, change.Name, spec.Kind, op.String()))
	if err != nil || secret.Data["apiKey"] != secretMarker {
		t.Fatalf("missing local provider credential: %v", err)
	}
	scope.InstallationId = uuid.NewString()
	if _, err := worker.List(ctx, query); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("foreign target: %v", err)
	}
	scope.InstallationId = w.workspace.InstallationId
	change.Predecessor = page.Items[0].Decision
	saveModels := func(models []api.InferenceModel) {
		t.Helper()
		change.OperationId = uuid.NewString()
		change.Digest = uuid.NewString()
		spec.Models = models
		write.SpecJson, err = json.Marshal(spec)
		if err != nil {
			t.Fatal(err)
		}
		result, err := worker.Save(ctx, write)
		if err != nil {
			t.Fatal(err)
		}
		replay, err := worker.Resolve(ctx, &pb.InferenceChange{Kind: providerKind, Change: change})
		if err != nil || replay.Decision != result.Decision {
			t.Fatalf("replay: %v", err)
		}
		change.Predecessor = result.Decision
		change.Generation = result.Generation
		err = w.kube.Get(ctx, key, &obj)
		bound := len(obj.Spec.Models) == len(models) && obj.Spec.CredentialRevision == op.String()
		if err != nil || !bound {
			t.Fatalf("model selection changed binding: %v", err)
		}
	}
	text := []api.InferenceModelModality{api.InferenceModelModalityText}
	saveModels([]api.InferenceModel{{
		ID:          "chosen",
		DisplayName: "Chosen",
		Modalities:  api.InferenceModelModalities{Input: text, Output: text},
		Limits:      api.InferenceModelLimits{Context: 8192, Output: 512},
	}})
	deletion := &pb.InferenceChange{Kind: providerKind, Change: change}
	pool := &api.InferencePool{
		ObjectMeta: metav1.ObjectMeta{Namespace: w.namespace, Name: "using"},
		Spec: api.InferencePoolSpec{
			Members: []api.InferencePoolMember{{Provider: change.Name, Model: "chosen", Scope: api.ResourceScopeWorkspace}},
		},
	}
	if err := w.kube.Create(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if _, err := worker.Delete(ctx, deletion); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("in-use deletion: %v", err)
	}
	if err := w.kube.Delete(ctx, pool); err != nil {
		t.Fatal(err)
	}
	saveModels([]api.InferenceModel{})
	change.Uid = "different"
	if _, err := worker.Delete(ctx, deletion); status.Code(err) != codes.Aborted {
		t.Fatalf("wrong UID deletion: %v", err)
	}
	change.Uid = stage.Uid
	if result, err := worker.Delete(ctx, deletion); err != nil || result.Complete {
		t.Fatalf("delete before finalization: %v %v", result, err)
	}
	err = w.kube.Get(ctx, key, &obj)
	retained := len(obj.Finalizers) == 1 && obj.Finalizers[0] == api.InferenceProviderFinalizer
	if err != nil || obj.DeletionTimestamp.IsZero() || !retained {
		t.Fatalf("provider not retained for cleanup: %v", err)
	}
	obj.Finalizers = nil
	if err := w.kube.Update(ctx, &obj); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if result, err := worker.Delete(ctx, deletion); err != nil || !result.Complete {
			t.Fatalf("delete %v %v", result, err)
		}
	}
}

func TestInferenceHostedDiscardBoundRevision(t *testing.T) {
	ctx := t.Context()
	w := newWorker(t)
	target := configuration.Target{Reader: w.kube, Writer: w.kube}
	owner := metav1.OwnerReference{}
	server := &inferenceServer{
		scopedTarget:   hostedTarget(target, w.namespace, owner),
		authorizations: HostedAuthorizations(target, w.namespace, owner, AuthorizationStore{OpenBao: w.kv}),
	}
	id, saved, rejected := uuid.NewString(), uuid.NewString(), uuid.NewString()
	current := &api.InferenceProvider{
		ObjectMeta: metav1.ObjectMeta{
			Name:        "private",
			Namespace:   w.namespace,
			Annotations: map[string]string{configuration.ResourceID: id},
		},
		Spec: api.InferenceProviderSpec{
			Kind:               api.InferenceProviderKindOpenAI,
			CredentialRevision: saved,
		},
	}
	if err := w.kube.Create(ctx, current); err != nil {
		t.Fatal(err)
	}
	for _, rev := range []string{saved, rejected} {
		path := inference.CredentialPath(w.namespace, current.Name, current.Spec.Kind, rev)
		if _, err := w.kv.Put(ctx, path, map[string]any{"key": rev}); err != nil {
			t.Fatal(err)
		}
	}
	change := &pb.ConfigurationChange{ResourceId: id, Uid: "replaced", OperationId: rejected}
	final := status.Error(codes.Aborted, "rejected")
	server.discardRejected(ctx, current, change, final)
	change.Uid = string(current.UID)
	server.discardRejected(ctx, current, change, status.Error(codes.Unavailable, "unknown"))
	change.OperationId = saved
	server.discardRejected(ctx, current, change, final)
	if dump := w.bao.Dump(); !strings.Contains(dump, saved) || !strings.Contains(dump, rejected) {
		t.Fatal("removed a live, unconfirmed or unrelated revision")
	}
	change.OperationId = rejected
	server.discardRejected(ctx, current, change, final)
	if dump := w.bao.Dump(); !strings.Contains(dump, saved) || strings.Contains(dump, rejected) {
		t.Fatal("failed to remove only the rejected revision")
	}
}
