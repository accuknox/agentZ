package runtime

import (
	"context"
	"encoding/json"
	"log/slog"
	"slices"
	"time"

	"github.com/google/uuid"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/wait"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	"github.com/accuknox/agentz/internal/custody"
	"github.com/accuknox/agentz/internal/inference"
	"github.com/accuknox/agentz/internal/runtime/configuration"
	pb "github.com/accuknox/agentz/internal/runtime/runtimepb"
	api "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

const (
	providerKind = pb.InferenceKind_INFERENCE_KIND_PROVIDER
	poolKind     = pb.InferenceKind_INFERENCE_KIND_POOL
	// InferenceUpdatedAt records edits without counting status changes.
	InferenceUpdatedAt = "agentz.accuknox.com/inference-updated-at"
)

type inferenceServer struct {
	pb.UnimplementedInferenceServer
	scopedTarget
	// Only Hosted may prepare a local credential during a normal save.
	prepare func(context.Context, *api.InferenceProvider) error
	// authorizations holds subscription sign-ins until their provider is saved.
	authorizations *Authorizations
}

// HostedInference runs the same operations in the gateway's verified local scope.
func HostedInference(target configuration.Target, namespace string, owner metav1.OwnerReference, prepare func(context.Context, *api.InferenceProvider) error, authorizations *Authorizations) pb.InferenceServer {
	return &inferenceServer{
		scopedTarget:   hostedTarget(target, namespace, owner),
		prepare:        prepare,
		authorizations: authorizations,
	}
}

// inferenceObject returns an object of kind in scope.
func inferenceObject(scope *pb.ConfigurationScope, kind pb.InferenceKind, meta metav1.ObjectMeta) (client.Object, error) {
	switch kind {
	case providerKind:
		return &api.InferenceProvider{ObjectMeta: meta}, nil
	case poolKind:
		if scope.GetWorkspace().GetWorkspaceId() == "" {
			return nil, status.Error(codes.PermissionDenied, "Pools require a workspace")
		}
		return &api.InferencePool{ObjectMeta: meta}, nil
	default:
		return nil, status.Error(codes.InvalidArgument, "Unknown inference resource")
	}
}

func inferenceRecord(obj client.Object) (*pb.InferenceRecord, error) {
	a := obj.GetAnnotations()
	item := &pb.InferenceRecord{
		Name:       obj.GetName(),
		ResourceId: a[configuration.ResourceID],
		Uid:        string(obj.GetUID()),
		Generation: obj.GetGeneration(),
		Decision:   a[configuration.Decision],
		CreatedAt:  timestamppb.New(obj.GetCreationTimestamp().Time),
		UpdatedAt:  a[InferenceUpdatedAt],
		Staged:     configuration.Staged(obj),
	}
	var spec, observed any
	switch v := obj.(type) {
	case *api.InferenceProvider:
		view := v.Status
		view.Discovery = nil
		if view.ObservedGeneration != v.Generation {
			view = api.InferenceProviderStatus{}
		}
		spec, observed = v.Spec, view
	case *api.InferencePool:
		view := v.Status
		if view.ObservedGeneration != v.Generation {
			view = api.InferencePoolStatus{}
		}
		spec, observed = v.Spec, view
	}
	var err error
	item.SpecJson, item.StatusJson, err = recordJSON(spec, observed)
	return item, err
}

// List serves live providers or pools with what uses each of them.
func (s *inferenceServer) List(ctx context.Context, q *pb.InferenceQuery) (*pb.InferencePage, error) {
	if _, err := inferenceObject(q.GetScope(), q.GetKind(), metav1.ObjectMeta{}); err != nil {
		return nil, err
	}
	meta, err := s.scope(ctx, q.GetScope())
	if err != nil {
		return nil, err
	}
	return fitPage(s.hosted != nil, func(limit client.Limit) (*pb.InferencePage, int, error) {
		obj, _ := inferenceObject(q.Scope, q.Kind, metav1.ObjectMeta{})
		var list client.ObjectList = &api.InferenceProviderList{}
		if q.Kind == poolKind {
			list = &api.InferencePoolList{}
		}
		err := s.listNamed(ctx, list, obj, meta.Namespace, q.Name, q.PageToken, limit)
		if err != nil {
			return nil, 0, err
		}
		items, err := apimeta.ExtractList(list)
		if err != nil || len(items) == 0 {
			return &pb.InferencePage{NextPageToken: list.GetContinue()}, 0, err
		}
		usage, err := s.usage(ctx, q.Scope, q.Kind, meta.Namespace)
		if err != nil {
			return nil, 0, err
		}
		page := &pb.InferencePage{NextPageToken: list.GetContinue()}
		for _, item := range items {
			obj := item.(client.Object)
			if !configuration.Live(obj) {
				continue
			}
			record, err := inferenceRecord(obj)
			if err != nil {
				return nil, 0, err
			}
			refs := usage[record.Name]
			record.Pools, record.Sandboxes = refs.pools, refs.sandboxes
			page.Items = append(page.Items, record)
		}
		return page, len(items), nil
	})
}

type inferenceUsage struct {
	pools, sandboxes []string
}

func (s *inferenceServer) usage(ctx context.Context, scope *pb.ConfigurationScope, kind pb.InferenceKind, ns string) (map[string]inferenceUsage, error) {
	var boxes api.SandboxList
	if err := s.Reader.List(ctx, &boxes, client.InNamespace(ns)); err != nil {
		return nil, err
	}
	refs := map[string]inferenceUsage{}
	if kind == poolKind {
		for _, box := range boxes.Items {
			for _, model := range box.Spec.Inference.Models {
				if model.Provider != api.InferencePoolProvider {
					continue
				}
				ref := refs[model.Model]
				ref.sandboxes = append(ref.sandboxes, box.Name)
				refs[model.Model] = ref
			}
		}
		return refs, nil
	}
	var pools api.InferencePoolList
	if err := s.Reader.List(ctx, &pools, client.InNamespace(ns)); err != nil {
		return nil, err
	}
	return providerUsages(requestScope(scope), pools.Items, boxes.Items), nil
}

// providerUsages counts each sandbox once per provider in the selected scope,
// even when the sandbox uses that provider both directly and through a pool.
func providerUsages(scope api.ResourceScope, pools []api.InferencePool, sandboxes []api.Sandbox) map[string]inferenceUsage {
	usages := map[string]inferenceUsage{}
	poolProviders := make(map[string][]string, len(pools))
	for i := range pools {
		pool := &pools[i]
		providers := poolProviders[pool.Name]
		for _, member := range pool.Spec.Members {
			if member.Scope != scope {
				continue
			}
			if slices.Contains(providers, member.Provider) {
				continue
			}
			providers = append(providers, member.Provider)
			usage := usages[member.Provider]
			usage.pools = append(usage.pools, pool.Name)
			usages[member.Provider] = usage
		}
		poolProviders[pool.Name] = providers
	}
	for i := range sandboxes {
		sandbox := &sandboxes[i]
		var providers []string
		for _, model := range sandbox.Spec.Inference.Models {
			if model.Scope != scope {
				continue
			}
			if model.Provider == api.InferencePoolProvider {
				providers = append(providers, poolProviders[model.Model]...)
				continue
			}
			providers = append(providers, model.Provider)
		}
		slices.Sort(providers)
		for _, provider := range slices.Compact(providers) {
			usage := usages[provider]
			usage.sandboxes = append(usage.sandboxes, sandbox.Name)
			usages[provider] = usage
		}
	}
	return usages
}

const inferenceRefused = "The inference configuration was not admitted. Check the endpoint and referenced models."

func inferenceIssues(issues []inference.Issue) error {
	if len(issues) == 0 {
		return nil
	}
	return status.Error(codes.InvalidArgument, issues[0].Field+": "+issues[0].Message)
}

// apply sets the configuration that w submits. Only an edit of a live object
// takes a credential or records an update.
func (s *inferenceServer) apply(ctx context.Context, obj client.Object, w *pb.InferenceWrite, stage bool) error {
	var err error
	switch v := obj.(type) {
	case *api.InferenceProvider:
		err = s.applyProvider(ctx, v, w, stage)
	case *api.InferencePool:
		err = s.applyPool(ctx, v, w, stage)
	}
	if err != nil || stage {
		return err
	}
	delete(obj.GetAnnotations(), inference.DiscoveryRequest)
	obj.GetAnnotations()[InferenceUpdatedAt] = time.Now().UTC().Format(time.RFC3339Nano)
	return nil
}

func (s *inferenceServer) applyProvider(ctx context.Context, provider *api.InferenceProvider, w *pb.InferenceWrite, stage bool) error {
	actor := w.Change.Scope.ActorId
	var spec api.InferenceProviderSpec
	if json.Unmarshal(w.SpecJson, &spec) != nil || spec.CredentialRevision != "" {
		return status.Error(codes.InvalidArgument, "Invalid public provider settings")
	}
	spec.CreatedByUserID = provider.Spec.CreatedByUserID
	if stage {
		spec.CreatedByUserID = actor
	}
	spec.LastModifiedByUserID = actor
	issues := inference.ValidateProviderOnTarget(spec, s.destinations)
	if err := inferenceIssues(issues); err != nil {
		return err
	}
	if spec.Kind.IsSubscription() && s.authorizations == nil {
		return status.Error(codes.FailedPrecondition, "Subscription authorization is unavailable on this cluster")
	}
	old := provider.Spec
	if stage {
		provider.Spec = spec
		return nil
	}
	if old.Kind != spec.Kind || old.CatalogProvider != spec.CatalogProvider {
		return status.Error(codes.InvalidArgument, "Provider kind and catalog are immutable")
	}
	if w.AuthorizationId != "" && spec.Kind.IsSubscription() {
		if err := s.authorizations.claimSubscription(ctx, provider, w); err != nil {
			return err
		}
	}
	spec.CredentialRevision = provider.Spec.CredentialRevision
	compatible := inference.Compatible(spec)
	keyless := compatible != nil && compatible.AuthMode == api.CompatibleProviderAuthModeNone
	if keyless {
		spec.CredentialRevision = ""
	}
	provider.Spec = spec
	if s.prepare != nil {
		if err := s.prepare(ctx, provider); err != nil {
			return err
		}
	}
	// A delete can arrive before the controller sees the first active revision.
	controllerutil.AddFinalizer(provider, api.InferenceProviderFinalizer)
	rotation := old.CredentialRevision != provider.Spec.CredentialRevision
	if !rotation {
		azure := old.Azure != nil && old.Azure.AuthMode != spec.Azure.AuthMode
		bedrock := old.Bedrock != nil && old.Bedrock.AuthMode != spec.Bedrock.AuthMode
		if azure || bedrock {
			return status.Error(codes.InvalidArgument, "Changing authentication mode requires a complete credential")
		}
	}
	if !keyless && provider.Spec.CredentialRevision == "" {
		return status.Error(codes.InvalidArgument, "A credential is required for this provider")
	}
	if rotation && old.CredentialRevision != "" {
		custody.Supersede(provider, old.CredentialRevision)
	}
	return nil
}

func (s *inferenceServer) applyPool(ctx context.Context, pool *api.InferencePool, w *pb.InferenceWrite, stage bool) error {
	var spec api.InferencePoolSpec
	if json.Unmarshal(w.SpecJson, &spec) != nil {
		return status.Error(codes.InvalidArgument, "Invalid pool configuration")
	}
	spec.CreatorUserID = pool.Spec.CreatorUserID
	if stage {
		spec.CreatorUserID = w.Change.Scope.ActorId
	}
	pool.Spec = spec
	if !stage {
		controllerutil.AddFinalizer(pool, api.InferencePoolFinalizer)
	}
	_, issues, err := inference.ResolvePool(ctx, s.Reader, pool)
	if err != nil {
		return err
	}
	return inferenceIssues(issues)
}

// Stage persists an inert provider or pool.
func (s *inferenceServer) Stage(ctx context.Context, w *pb.InferenceWrite) (*pb.InferenceRecord, error) {
	c := w.GetChange()
	meta, err := s.scope(ctx, c.GetScope())
	if err != nil {
		return nil, err
	}
	meta.Name = c.Name
	obj, err := inferenceObject(c.Scope, w.GetKind(), meta)
	if err != nil {
		return nil, err
	}
	if err := s.apply(ctx, obj, w, true); err != nil {
		return nil, err
	}
	if err := configuration.Stage(ctx, s.Target, obj, c); err != nil {
		return nil, apiError(err, inferenceRefused)
	}
	return inferenceRecord(obj)
}

// Save activates a bound stage or conditionally edits a live resource.
func (s *inferenceServer) Save(ctx context.Context, w *pb.InferenceWrite) (*pb.InferenceRecord, error) {
	c := w.GetChange()
	obj, err := inferenceObject(c.GetScope(), w.GetKind(), metav1.ObjectMeta{})
	if err != nil {
		return nil, err
	}
	apply := func() error { return s.apply(ctx, obj, w, false) }
	err = s.decide(ctx, obj, c, apply)
	if err != nil {
		s.discardRejected(ctx, obj, c, err)
		return nil, apiError(err, inferenceRefused)
	}
	return inferenceRecord(obj)
}

// discardRejected drops the credentials of a change that can no longer
// take effect. After any other error the change may have been saved.
func (s *inferenceServer) discardRejected(ctx context.Context, obj client.Object, c *pb.ConfigurationChange, err error) {
	provider, ok := obj.(*api.InferenceProvider)
	final := status.Code(err) == codes.Aborted || status.Code(err) == codes.InvalidArgument || apierrors.IsInvalid(err)
	if !ok || !final {
		return
	}
	// The rejected edit may still be in obj, so read what the cluster uses.
	var current api.InferenceProvider
	if s.Get(ctx, client.ObjectKeyFromObject(provider), &current) != nil {
		return
	}
	replaced := string(current.UID) != c.Uid || current.Annotations[configuration.ResourceID] != c.ResourceId
	if replaced {
		return
	}
	if current.Spec.Kind.IsSubscription() {
		s.authorizations.discardSubscription(ctx, &current, c.OperationId)
		return
	}
	// A customer cluster keeps its credentials in custody, which discards them.
	local := s.hosted != nil && s.authorizations != nil && s.authorizations.OpenBao != nil
	if !local || current.Spec.CredentialRevision == c.OperationId {
		return
	}
	id, parseErr := uuid.Parse(c.OperationId)
	if parseErr != nil || id.String() != c.OperationId {
		return
	}
	path := inference.CredentialPath(current.Namespace, current.Name, current.Spec.Kind, c.OperationId)
	if err := custody.Remover(s.authorizations.OpenBao, false)(ctx, path); err != nil {
		slog.ErrorContext(ctx, "discard rejected Hosted provider revision", slog.Any("err", err))
	}
}

// Resolve closes an uncertain save without submitting its contents again.
func (s *inferenceServer) Resolve(ctx context.Context, r *pb.InferenceChange) (*pb.InferenceRecord, error) {
	c := r.GetChange()
	obj, err := inferenceObject(c.GetScope(), r.GetKind(), metav1.ObjectMeta{})
	if err != nil {
		return nil, err
	}
	if err := s.locate(ctx, obj, c); err != nil {
		return nil, err
	}
	err = configuration.Decide(ctx, s.Target, obj, c, nil)
	s.discardRejected(ctx, obj, c, err)
	if status.Code(err) == codes.Aborted {
		if err := configuration.DiscardStage(ctx, s.Target, obj, c); err != nil {
			return nil, err
		}
	}
	if err != nil {
		return nil, apiError(err, inferenceRefused)
	}
	return inferenceRecord(obj)
}

// Delete confirms removal of a resource that no pool or sandbox uses.
func (s *inferenceServer) Delete(ctx context.Context, r *pb.InferenceChange) (*pb.InferenceDeletion, error) {
	c := r.GetChange()
	obj, err := inferenceObject(c.GetScope(), r.GetKind(), metav1.ObjectMeta{})
	if err != nil {
		return nil, err
	}
	complete, err := s.removeResource(ctx, obj, c, func() error {
		refs, err := s.usage(ctx, c.Scope, r.Kind, obj.GetNamespace())
		if err != nil {
			return err
		}
		if used := refs[c.Name]; len(used.pools)+len(used.sandboxes) != 0 {
			return status.Error(codes.FailedPrecondition, "Remove references from pools and sandboxes before deleting this resource.")
		}
		return nil
	})
	return &pb.InferenceDeletion{Complete: complete}, err
}

// Discover asks the controller for a provider's models. It joins a request
// that another call started less than 10 seconds ago.
func (s *inferenceServer) Discover(ctx context.Context, r *pb.DiscoverModelsRequest) (*pb.DiscoveredModels, error) {
	meta, err := s.scope(ctx, r.GetScope())
	if err != nil {
		return nil, err
	}
	key := client.ObjectKey{Namespace: meta.Namespace, Name: r.GetName()}
	p := &api.InferenceProvider{}
	id := uuid.NewString()
	var result *api.InferenceDiscovery
	err = wait.PollUntilContextTimeout(ctx, 300*time.Millisecond, 12*time.Second, true, func(ctx context.Context) (bool, error) {
		if err := s.Get(ctx, key, p); err != nil {
			return false, apiError(err, inferenceRefused)
		}
		if configuration.Revision(p) != r.Revision || !configuration.Live(p) {
			return false, status.Error(codes.Aborted, "The provider changed")
		}
		if inference.Compatible(p.Spec) == nil {
			return false, status.Error(codes.InvalidArgument, "This provider does not support model discovery")
		}
		current := p.Annotations[inference.DiscoveryRequest]
		found := p.Status.Discovery
		answered := found != nil && found.Request == current
		if current == id && answered && found.Generation == p.Generation {
			result = found
			return true, nil
		}
		started, parseErr := uuid.Parse(current)
		if current != id && !answered && parseErr == nil && started.Version() == 7 {
			sec, _ := started.Time().UnixTime()
			if time.Since(time.Unix(sec, 0)) < 10*time.Second {
				id = current
				return false, nil
			}
		}
		if current == id {
			return false, nil
		}
		next, err := uuid.NewV7()
		if err != nil {
			return false, err
		}
		id = next.String()
		p.Annotations[inference.DiscoveryRequest] = id
		if err := s.Update(ctx, p); err != nil && !apierrors.IsConflict(err) {
			return false, err
		}
		return false, nil
	})
	if err != nil {
		return nil, err
	}
	if result.Error != "" {
		return nil, status.Error(codes.Unavailable, "Model discovery failed")
	}
	return &pb.DiscoveredModels{ModelIds: result.Models}, nil
}
