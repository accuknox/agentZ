package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/url"
	"slices"

	baoapi "github.com/openbao/openbao/api/v2"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/guardrails"
	"github.com/accuknox/agentz/internal/guardrails/discovery"
	"github.com/accuknox/agentz/internal/networkpolicy"
	"github.com/accuknox/agentz/internal/runtime/configuration"
	pb "github.com/accuknox/agentz/internal/runtime/runtimepb"
	"github.com/accuknox/agentz/internal/scope"
	api "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

type guardrailServer struct {
	pb.UnimplementedGuardrailsServer
	scopedTarget
	openBao *baoapi.KVv2
}

// HostedGuardrails runs the same operations with a scope already verified by the local gateway.
func HostedGuardrails(target configuration.Target, openBao *baoapi.KVv2, namespace string, owner metav1.OwnerReference) pb.GuardrailsServer {
	return &guardrailServer{
		scopedTarget: hostedTarget(target, namespace, owner),
		openBao:      openBao,
	}
}

func guardrailObject(kind pb.GuardrailKind, meta metav1.ObjectMeta) (client.Object, error) {
	switch kind {
	case pb.GuardrailKind_GUARDRAIL_KIND_CONNECTION:
		return &api.GuardrailConnection{ObjectMeta: meta}, nil
	case pb.GuardrailKind_GUARDRAIL_KIND_POLICY:
		return &api.GuardrailPolicy{ObjectMeta: meta}, nil
	default:
		return nil, status.Error(codes.InvalidArgument, "Unknown guardrail resource")
	}
}

func guardrailRecord(obj client.Object) (*pb.GuardrailRecord, error) {
	var spec, observed any
	switch item := obj.(type) {
	case *api.GuardrailConnection:
		spec, observed = item.Spec, item.Status
	case *api.GuardrailPolicy:
		spec, observed = item.Spec, item.Status
	default:
		return nil, fmt.Errorf("unexpected guardrail resource %T", obj)
	}
	specJSON, statusJSON, err := recordJSON(spec, observed)
	if err != nil {
		return nil, err
	}
	return &pb.GuardrailRecord{
		Name:       obj.GetName(),
		ResourceId: obj.GetAnnotations()[configuration.ResourceID],
		Uid:        string(obj.GetUID()),
		Generation: obj.GetGeneration(),
		Decision:   obj.GetAnnotations()[configuration.Decision],
		CreatedAt:  timestamppb.New(obj.GetCreationTimestamp().Time),
		SpecJson:   specJSON,
		StatusJson: statusJSON,
		Staged:     configuration.Staged(obj),
	}, nil
}

// List serves live configuration of one kind.
func (g *guardrailServer) List(ctx context.Context, req *pb.ListGuardrailsRequest) (*pb.GuardrailPage, error) {
	meta, err := g.scope(ctx, req.GetScope())
	if err != nil {
		return nil, err
	}
	for limit := client.Limit(32); limit > 0; limit /= 2 {
		page, err := g.page(ctx, meta.Namespace, req, limit)
		if err != nil {
			return nil, err
		}
		if g.hosted != nil || proto.Size(page) <= 250<<10 {
			return page, nil
		}
		if len(page.Items) <= 1 {
			break
		}
	}
	return nil, status.Error(codes.ResourceExhausted, "The guardrail configuration is too large")
}

func (g *guardrailServer) page(ctx context.Context, namespace string, req *pb.ListGuardrailsRequest, limit client.Limit) (*pb.GuardrailPage, error) {
	var objects []client.Object
	page := &pb.GuardrailPage{}
	if req.GetName() != "" {
		obj, err := guardrailObject(req.Kind, metav1.ObjectMeta{})
		if err != nil {
			return nil, err
		}
		err = g.Get(ctx, client.ObjectKey{Namespace: namespace, Name: req.Name}, obj)
		if client.IgnoreNotFound(err) != nil {
			return nil, err
		}
		if err == nil {
			objects = append(objects, obj)
		}
	} else {
		options := []client.ListOption{client.InNamespace(namespace), limit, client.Continue(req.GetPageToken())}
		switch req.GetKind() {
		case pb.GuardrailKind_GUARDRAIL_KIND_CONNECTION:
			var list api.GuardrailConnectionList
			if err := g.Target.List(ctx, &list, options...); err != nil {
				return nil, err
			}
			page.NextPageToken = list.Continue
			for i := range list.Items {
				objects = append(objects, &list.Items[i])
			}
		case pb.GuardrailKind_GUARDRAIL_KIND_POLICY:
			var list api.GuardrailPolicyList
			if err := g.Target.List(ctx, &list, options...); err != nil {
				return nil, err
			}
			page.NextPageToken = list.Continue
			for i := range list.Items {
				objects = append(objects, &list.Items[i])
			}
		default:
			return nil, status.Error(codes.InvalidArgument, "Unknown guardrail resource")
		}
	}
	for _, obj := range objects {
		if !configuration.Live(obj) {
			continue
		}
		record, err := guardrailRecord(obj)
		if err != nil {
			return nil, err
		}
		page.Items = append(page.Items, record)
	}
	return page, nil
}

// Stage persists a validated but inert resource. Nothing resolves it before Save.
func (g *guardrailServer) Stage(ctx context.Context, req *pb.GuardrailWrite) (*pb.GuardrailRecord, error) {
	meta, err := g.scope(ctx, req.GetChange().GetScope())
	if err != nil {
		return nil, err
	}
	meta.Name = req.Change.GetName()
	obj, err := guardrailObject(req.GetKind(), meta)
	if err != nil {
		return nil, err
	}
	if req.Kind == pb.GuardrailKind_GUARDRAIL_KIND_CONNECTION {
		obj.SetFinalizers([]string{api.GuardrailConnectionFinalizer})
	}
	if err := g.apply(ctx, obj, req); err != nil {
		return nil, err
	}
	if err := configuration.Stage(ctx, g.Target, obj, req.Change); err != nil {
		return nil, guardrailError(err)
	}
	return guardrailRecord(obj)
}

// Save activates a bound stage or conditionally edits a live resource.
func (g *guardrailServer) Save(ctx context.Context, req *pb.GuardrailWrite) (*pb.GuardrailRecord, error) {
	return g.decide(ctx, req.GetKind(), req.GetChange(), req)
}

// Resolve closes an uncertain save without submitting its contents again.
func (g *guardrailServer) Resolve(ctx context.Context, req *pb.GuardrailChange) (*pb.GuardrailRecord, error) {
	return g.decide(ctx, req.GetKind(), req.GetChange(), nil)
}

func (g *guardrailServer) decide(ctx context.Context, kind pb.GuardrailKind, change *pb.ConfigurationChange, req *pb.GuardrailWrite) (*pb.GuardrailRecord, error) {
	meta, err := g.scope(ctx, change.GetScope())
	if err != nil {
		return nil, err
	}
	obj, err := guardrailObject(kind, metav1.ObjectMeta{Namespace: meta.Namespace, Name: change.GetName()})
	if err != nil {
		return nil, err
	}
	var apply func() error
	if req != nil {
		apply = func() error {
			if configuration.Staged(obj) {
				return nil
			}
			return g.apply(ctx, obj, req)
		}
	}
	if req == nil && change.Uid == "" {
		// The gateway never received the stage's identity, so no save was sent.
		err = status.Error(codes.Aborted, "The save did not take effect. Review your draft and try again.")
	} else {
		err = configuration.Decide(ctx, g.Target, obj, change, apply)
	}
	if status.Code(err) == codes.Aborted {
		if discardErr := configuration.DiscardStage(ctx, g.Target, obj, change); discardErr != nil {
			return nil, discardErr
		}
	}
	if err != nil {
		return nil, guardrailError(err)
	}
	return guardrailRecord(obj)
}

func (g *guardrailServer) apply(ctx context.Context, obj client.Object, req *pb.GuardrailWrite) error {
	actor := req.GetChange().GetScope().GetActorId()
	created := req.Change.GetUid() == ""
	switch item := obj.(type) {
	case *api.GuardrailConnection:
		if err := g.applyConnection(item, req, created); err != nil {
			return err
		}
		if created {
			item.Spec.CreatedByUserID = actor
		}
		item.Spec.LastModifiedByUserID = actor
		return nil
	case *api.GuardrailPolicy:
		var spec api.GuardrailPolicySpec
		if err := json.Unmarshal(req.GetSpecJson(), &spec); err != nil {
			return status.Error(codes.InvalidArgument, "Invalid guardrail policy")
		}
		spec.ResourceAudit = item.Spec.ResourceAudit
		if created {
			spec.CreatedByUserID = actor
		}
		spec.LastModifiedByUserID = actor
		item.Spec = spec
		return g.validatePolicy(ctx, item, created)
	default:
		return fmt.Errorf("unexpected guardrail resource %T", obj)
	}
}

func (g *guardrailServer) applyConnection(item *api.GuardrailConnection, req *pb.GuardrailWrite, created bool) error {
	var spec api.GuardrailConnectionSpec
	if err := json.Unmarshal(req.GetSpecJson(), &spec); err != nil {
		return status.Error(codes.InvalidArgument, "Invalid guardrail provider")
	}
	if !created && spec.Provider != item.Spec.Provider {
		return status.Error(codes.InvalidArgument, "The provider service cannot be changed")
	}
	spec.ResourceAudit = item.Spec.ResourceAudit
	spec.SecretName = item.Spec.SecretName
	spec.CredentialRevision = item.Spec.CredentialRevision
	if g.hosted == nil {
		// The credential was encrypted for this destination. Sending it anywhere
		// else takes a new submission, which applies both together.
		moved := spec.Endpoint != item.Spec.Endpoint || spec.Region != item.Spec.Region
		if spec.CredentialRevision != "" && moved {
			return status.Error(codes.InvalidArgument, "Enter the credentials again to change where they are sent")
		}
		if req.GetHostedCredentialRevision() != "" {
			return status.Error(codes.InvalidArgument, "Credentials for this cluster must be encrypted")
		}
	} else if req.GetHostedCredentialRevision() != "" {
		useCredential(item, &spec, req.HostedCredentialRevision)
	}
	if err := validateDestination(&spec, g.destinations); err != nil {
		return err
	}
	if g.hosted != nil {
		if err := guardrails.CheckCredentials(spec); err != nil {
			return status.Error(codes.InvalidArgument, "This provider requires credentials")
		}
	}
	item.Spec = spec
	return nil
}

// validateDestination records whether an administrator chose a private
// destination, which only a customer cluster may reach.
func validateDestination(spec *api.GuardrailConnectionSpec, allowed networkpolicy.Destinations) error {
	if err := guardrails.ValidateConnection(*spec, allowed); err != nil {
		return status.Error(codes.InvalidArgument, err.Error())
	}
	endpoint, err := url.Parse(spec.Endpoint)
	spec.AllowPrivateEndpoint = err == nil && endpoint.Hostname() != "" && networkpolicy.IsPrivateHost(endpoint.Hostname())
	return nil
}

// useCredential selects revision and remembers the one it replaces until every
// copy of it is gone.
func useCredential(item *api.GuardrailConnection, spec *api.GuardrailConnectionSpec, revision string) {
	if spec.CredentialRevision != "" && spec.CredentialRevision != revision {
		guardrails.Supersede(item, spec.CredentialRevision)
	}
	spec.SecretName = guardrails.ConnectionRuntimeName(item)
	spec.CredentialRevision = revision
}

// validatePolicy rejects a change that would leave any sandbox here without a
// complete effective policy.
func (g *guardrailServer) validatePolicy(ctx context.Context, policy *api.GuardrailPolicy, created bool) error {
	reader := scope.Snapshot(g.Reader)
	if _, err := guardrails.CompilePolicy(ctx, reader, policy.Namespace, policy); err != nil {
		return effectiveError(ctx, err)
	}
	tenant, mandatory, err := g.baseline(ctx, reader, policy)
	if err != nil {
		return err
	}
	if created && !mandatory {
		return nil
	}
	if err := guardrails.ValidateConsumers(ctx, reader, tenant, policy); err != nil {
		return effectiveError(ctx, err)
	}
	return nil
}

func (g *guardrailServer) baseline(ctx context.Context, reader client.Reader, obj client.Object) (*api.Tenant, bool, error) {
	organization, err := scope.Namespace(ctx, reader, obj.GetNamespace(), api.ResourceScopeOrganisation)
	if err != nil {
		return nil, false, err
	}
	tenant := &api.Tenant{}
	if err := reader.Get(ctx, client.ObjectKey{Name: organization}, tenant); err != nil {
		return nil, false, err
	}
	mandatory := obj.GetNamespace() == organization && slices.Contains(tenant.Spec.Guardrails.MandatoryPolicies, obj.GetName())
	return tenant, mandatory, nil
}

// Delete confirms removal of this UID and its credentials before name reuse.
func (g *guardrailServer) Delete(ctx context.Context, req *pb.GuardrailChange) (*pb.GuardrailDeletion, error) {
	change := req.GetChange()
	meta, err := g.scope(ctx, change.GetScope())
	if err != nil {
		return nil, err
	}
	obj, err := guardrailObject(req.GetKind(), metav1.ObjectMeta{Namespace: meta.Namespace, Name: change.GetName()})
	if err != nil {
		return nil, err
	}
	unused := func() error {
		if configuration.Staged(obj) {
			return errConfigurationChanged
		}
		return g.checkUnused(ctx, obj)
	}
	complete, err := g.removeResource(ctx, obj, change, unused, guardrailError)
	if err != nil {
		return nil, err
	}
	return &pb.GuardrailDeletion{Complete: complete}, nil
}

// checkUnused names the first consumer on this target that still needs obj.
func (g *guardrailServer) checkUnused(ctx context.Context, obj client.Object) error {
	reader := scope.Snapshot(g.Reader)
	inUse := func(format string, args ...any) error {
		return status.Error(codes.FailedPrecondition, fmt.Sprintf(format, args...))
	}
	tenant, mandatory, err := g.baseline(ctx, reader, obj)
	if err != nil {
		return err
	}
	policy, isPolicy := obj.(*api.GuardrailPolicy)
	namespaces := []string{obj.GetNamespace()}
	if obj.GetNamespace() == tenant.Name {
		kind := api.OrganizationResourceKindGuardrailConnection
		if isPolicy {
			kind = api.OrganizationResourceKindGuardrailPolicy
		}
		var workspaces api.WorkspaceList
		if err := reader.List(ctx, &workspaces); err != nil {
			return err
		}
		for _, workspace := range workspaces.Items {
			if workspace.Spec.OrganizationID != tenant.Spec.OrganizationID {
				continue
			}
			if slices.Contains(workspace.Spec.SelectedOrganizationResources.Names(kind), obj.GetName()) {
				return inUse("A workspace still inherits this resource")
			}
			namespaces = append(namespaces, workspace.Name)
		}
	}
	if isPolicy {
		if mandatory {
			return inUse("This policy is in the organization baseline")
		}
		return guardrails.EachSandbox(ctx, reader, tenant.Name, namespaces, func(sandbox *api.Sandbox) error {
			if guardrails.Uses(sandbox.Spec.Guardrails, sandbox.Namespace, tenant.Name, policy) {
				return inUse("This policy is assigned to sandbox %s", sandbox.Name)
			}
			return nil
		})
	}
	for _, namespace := range namespaces {
		var policies api.GuardrailPolicyList
		if err := reader.List(ctx, &policies, client.InNamespace(namespace)); err != nil {
			return err
		}
		for _, policy := range policies.Items {
			if !policy.DeletionTimestamp.IsZero() {
				continue
			}
			for _, check := range policy.Spec.Checks {
				if check.Connection == nil || check.Connection.Name != obj.GetName() {
					continue
				}
				source, err := scope.Namespace(ctx, reader, namespace, check.Connection.Scope)
				if apierrors.IsNotFound(err) {
					continue
				}
				if err != nil {
					return err
				}
				if source == obj.GetNamespace() {
					return inUse("This provider is used by policy %s", policy.Spec.DisplayName)
				}
			}
		}
	}
	return nil
}

// Effective resolves the policy that this cluster enforces, not the one the
// control plane last saw.
func (g *guardrailServer) Effective(ctx context.Context, req *pb.EffectiveGuardrailsRequest) (*pb.EffectiveGuardrails, error) {
	meta, err := g.scope(ctx, req.GetScope())
	if err != nil {
		return nil, err
	}
	reader := scope.Snapshot(g.Reader)
	namespace := meta.Namespace
	var assignment api.GuardrailAssignment
	var sandbox *api.Sandbox
	if req.GetSandbox() != "" {
		namespace, err = scope.SelectedNamespace(ctx, reader, meta.Namespace, scope.Selection{
			Scope: api.ResourceScope(req.GetSandboxScope()),
			Kind:  api.OrganizationResourceKindSandbox,
			Name:  req.Sandbox,
		})
		if err != nil {
			return nil, effectiveError(ctx, err)
		}
		sandbox = &api.Sandbox{}
		if err := reader.Get(ctx, client.ObjectKey{Namespace: namespace, Name: req.Sandbox}, sandbox); err != nil {
			return nil, effectiveError(ctx, err)
		}
		if !configuration.Live(sandbox) {
			return nil, status.Error(codes.NotFound, "Sandbox not found")
		}
		assignment = sandbox.Spec.Guardrails
	} else if len(req.GetAssignmentJson()) > 0 {
		if err := json.Unmarshal(req.AssignmentJson, &assignment); err != nil {
			return nil, status.Error(codes.InvalidArgument, "Invalid policy assignment")
		}
	}
	bundle, err := guardrails.Resolve(ctx, reader, namespace, assignment)
	if err != nil {
		return nil, effectiveError(ctx, err)
	}
	result := &pb.EffectiveGuardrails{
		Revision: bundle.Revision,
		Applied:  sandbox != nil && sandbox.Status.GuardrailRevision == bundle.Revision,
	}
	for _, resolved := range bundle.Checks {
		check, err := json.Marshal(resolved.Check)
		if err != nil {
			return nil, err
		}
		result.Checks = append(result.Checks, &pb.EffectiveGuardrailCheck{
			CheckJson:  check,
			Mandatory:  resolved.Mandatory,
			PolicyUid:  string(resolved.Policy.UID),
			PolicyName: resolved.Policy.Spec.DisplayName,
		})
	}
	return result, nil
}

// Browse reads the credentials here, so they never leave this cluster.
func (g *guardrailServer) Browse(ctx context.Context, req *pb.BrowseGuardrailsRequest) (*pb.BrowseGuardrailsResponse, error) {
	meta, err := g.scope(ctx, req.GetScope())
	if err != nil {
		return nil, err
	}
	var input gatewayapi.GuardrailResourceDiscoveryInput
	if err := json.Unmarshal(req.GetInputJson(), &input); err != nil {
		return nil, status.Error(codes.InvalidArgument, "Invalid resource request")
	}
	namespace, err := scope.SelectedNamespace(ctx, g.Reader, meta.Namespace, scope.Selection{
		Scope: api.ResourceScope(input.Scope),
		Kind:  api.OrganizationResourceKindGuardrailConnection,
		Name:  req.GetConnection(),
	})
	if err != nil {
		return nil, effectiveError(ctx, err)
	}
	connection := &api.GuardrailConnection{}
	if err := g.Get(ctx, client.ObjectKey{Namespace: namespace, Name: req.Connection}, connection); err != nil {
		return nil, guardrailError(err)
	}
	if !configuration.Live(connection) {
		return nil, status.Error(codes.FailedPrecondition, "The provider is not available")
	}
	result, failure := discovery.Browse(ctx, g.openBao, connection, input)
	if failure != nil {
		return &pb.BrowseGuardrailsResponse{
			Failure: &pb.GuardrailBrowseFailure{
				HttpStatus: int32(failure.Status),
				Code:       failure.Code,
				Message:    failure.Message,
			},
		}, nil
	}
	raw, err := json.Marshal(result)
	if err != nil {
		return nil, err
	}
	return &pb.BrowseGuardrailsResponse{ResultJson: raw}, nil
}

// effectiveError separates a configuration people can fix from a cluster that
// could not answer, and keeps Kubernetes details in the cluster's log.
func effectiveError(ctx context.Context, err error) error {
	if _, ok := status.FromError(err); ok {
		return err
	}
	var answer apierrors.APIStatus
	if apierrors.IsNotFound(err) {
		if errors.As(err, &answer) {
			details := answer.Status().Details
			if details != nil && details.Kind == "guardrailpolicies" && details.Name != "" {
				return status.Errorf(codes.InvalidArgument, "Guardrail policy %q no longer exists. Select another policy.", details.Name)
			}
		}
		return status.Error(codes.InvalidArgument, "A policy, provider or sandbox this configuration needs no longer exists")
	}
	var transport net.Error
	if errors.As(err, &answer) || errors.As(err, &transport) || errors.Is(err, context.Canceled) {
		slog.ErrorContext(ctx, "resolve guardrails", slog.Any("err", err))
		return status.Error(codes.Unavailable, "The cluster could not check these guardrails")
	}
	return status.Error(codes.InvalidArgument, err.Error())
}

func guardrailError(err error) error {
	switch {
	case apierrors.IsInvalid(err), apierrors.IsBadRequest(err):
		return status.Error(codes.InvalidArgument, "This guardrail configuration was not admitted. Check its fields.")
	case apierrors.IsNotFound(err):
		return status.Error(codes.NotFound, "The guardrail resource no longer exists")
	case apierrors.IsConflict(err):
		return status.Error(codes.Aborted, "The configuration changed during the request")
	}
	return err
}
