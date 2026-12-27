package runtime

import (
	"context"
	"encoding/json"
	"slices"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/accuknox/agentz/internal/guardrails"
	"github.com/accuknox/agentz/internal/runtime/configuration"
	pb "github.com/accuknox/agentz/internal/runtime/runtimepb"
	"github.com/accuknox/agentz/internal/sandboxutil"
	api "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

type sandboxes struct {
	pb.UnimplementedSandboxesServer
	scopedTarget
}

// HostedSandboxes runs the same operations with a scope already verified by the local gateway.
func HostedSandboxes(target configuration.Target, ns string, owner metav1.OwnerReference) pb.SandboxesServer {
	return &sandboxes{scopedTarget: hostedTarget(target, ns, owner)}
}

func sandboxRecord(obj *api.Sandbox, referenced bool) (*pb.SandboxRecord, error) {
	spec, observed, err := recordJSON(obj.Spec, obj.Status)
	if err != nil {
		return nil, err
	}
	return &pb.SandboxRecord{
		Name:       obj.Name,
		ResourceId: obj.Annotations[configuration.ResourceID],
		Uid:        string(obj.UID),
		Generation: obj.Generation,
		Decision:   obj.Annotations[configuration.Decision],
		CreatedAt:  timestamppb.New(obj.CreationTimestamp.Time),
		SpecJson:   spec,
		StatusJson: observed,
		Referenced: referenced,
		Staged:     configuration.Staged(obj),
	}, nil
}

// List serves live configuration. Kubernetes continuation tokens retain one list snapshot.
func (s *sandboxes) List(ctx context.Context, req *pb.ListSandboxRequest) (*pb.SandboxPage, error) {
	meta, err := s.scope(ctx, req.GetScope())
	if err != nil {
		return nil, err
	}
	refs, err := sandboxutil.AgentReferences(ctx, s.Reader, meta.Namespace)
	if err != nil {
		return nil, err
	}
	scope := requestScope(req.Scope)
	for limit := client.Limit(32); limit > 0; limit /= 2 {
		var list api.SandboxList
		if req.Name != "" {
			var obj api.Sandbox
			err = s.Get(ctx, client.ObjectKey{Namespace: meta.Namespace, Name: req.Name}, &obj)
			if err == nil {
				list.Items = []api.Sandbox{obj}
			}
			err = client.IgnoreNotFound(err)
		} else {
			err = s.Target.List(ctx, &list, client.InNamespace(meta.Namespace), limit, client.Continue(req.PageToken))
		}
		if err != nil {
			return nil, err
		}
		page := &pb.SandboxPage{NextPageToken: list.Continue}
		for i := range list.Items {
			obj := &list.Items[i]
			if !configuration.Live(obj) {
				continue
			}
			record, err := sandboxRecord(obj, refs[api.ResourceReference{Scope: scope, Name: obj.Name}])
			if err != nil {
				return nil, err
			}
			page.Items = append(page.Items, record)
		}
		if s.hosted != nil || proto.Size(page) <= 250<<10 {
			return page, nil
		}
		if len(list.Items) <= 1 {
			break
		}
	}
	return nil, status.Error(codes.ResourceExhausted, "Sandbox configuration is too large")
}

func (s *sandboxes) apply(ctx context.Context, obj *api.Sandbox, req *pb.SandboxWrite) error {
	actor := req.Change.Scope.ActorId
	if len(req.AddHosts) > 0 {
		for _, entry := range req.AddHosts {
			host, err := sandboxutil.ParseHost(entry, s.destinations)
			if err != nil {
				return status.Error(codes.InvalidArgument, "Invalid sandbox host")
			}
			if !slices.Contains(obj.Spec.AllowedHosts, host.Value) {
				obj.Spec.AllowedHosts = append(obj.Spec.AllowedHosts, host.Value)
			}
		}
	} else {
		var spec api.SandboxSpec
		if err := json.Unmarshal(req.SpecJson, &spec); err != nil {
			return status.Error(codes.InvalidArgument, "Invalid sandbox configuration")
		}
		if req.PreserveGuardrails {
			spec.Guardrails = obj.Spec.Guardrails
		}
		spec.ResourceAudit = obj.Spec.ResourceAudit
		obj.Spec = spec
	}
	if req.Change.Uid == "" {
		obj.Spec.CreatedByUserID = actor
	}
	obj.Spec.LastModifiedByUserID = actor
	_, err := guardrails.Resolve(ctx, s.Reader, obj.Namespace, obj.Spec.Guardrails)
	if err != nil {
		return effectiveError(ctx, err)
	}
	return nil
}

func sandboxError(err error) error {
	switch {
	case apierrors.IsInvalid(err), apierrors.IsBadRequest(err):
		return admissionError(err, "Sandbox configuration was not admitted. Check the models, tools, skills and hosts.")
	case apierrors.IsNotFound(err):
		return status.Error(codes.NotFound, "Sandbox not found")
	case apierrors.IsConflict(err):
		return status.Error(codes.Aborted, "Sandbox changed during the request")
	}
	return err
}

// Stage persists a validated but inert sandbox before any build or grant.
func (s *sandboxes) Stage(ctx context.Context, req *pb.SandboxWrite) (*pb.SandboxRecord, error) {
	meta, err := s.scope(ctx, req.GetChange().GetScope())
	if err != nil {
		return nil, err
	}
	meta.Name = req.Change.Name
	obj := &api.Sandbox{ObjectMeta: meta}
	if err := s.apply(ctx, obj, req); err != nil {
		return nil, err
	}
	if err := configuration.Stage(ctx, s.Target, obj, req.Change); err != nil {
		return nil, sandboxError(err)
	}
	return sandboxRecord(obj, false)
}

// Save activates a bound stage or conditionally edits a live sandbox.
func (s *sandboxes) Save(ctx context.Context, req *pb.SandboxWrite) (*pb.SandboxRecord, error) {
	return s.decide(ctx, req.GetChange(), req)
}

// Resolve closes an uncertain save without submitting its contents again.
func (s *sandboxes) Resolve(ctx context.Context, change *pb.ConfigurationChange) (*pb.SandboxRecord, error) {
	return s.decide(ctx, change, nil)
}

func (s *sandboxes) decide(ctx context.Context, change *pb.ConfigurationChange, req *pb.SandboxWrite) (*pb.SandboxRecord, error) {
	meta, err := s.scope(ctx, change.GetScope())
	if err != nil {
		return nil, err
	}
	obj := &api.Sandbox{
		ObjectMeta: metav1.ObjectMeta{Name: change.Name, Namespace: meta.Namespace},
	}
	var apply func() error
	if req != nil {
		apply = func() error {
			if configuration.Staged(obj) {
				return nil
			}
			return s.apply(ctx, obj, req)
		}
	}
	err = configuration.Decide(ctx, s.Target, obj, change, apply)
	if err != nil {
		return nil, sandboxError(err)
	}
	refs, err := sandboxutil.AgentReferences(ctx, s.Reader, obj.Namespace)
	if err != nil {
		return nil, err
	}
	return sandboxRecord(obj, refs[api.ResourceReference{Name: obj.Name, Scope: requestScope(change.Scope)}])
}

// Delete confirms removal of this UID, including finalizer cleanup, before name reuse.
func (s *sandboxes) Delete(ctx context.Context, change *pb.ConfigurationChange) (*pb.SandboxDeletion, error) {
	meta, err := s.scope(ctx, change.GetScope())
	if err != nil {
		return nil, err
	}
	obj := &api.Sandbox{
		ObjectMeta: metav1.ObjectMeta{Name: change.Name, Namespace: meta.Namespace},
	}
	unused := func() error {
		if configuration.Staged(obj) {
			return errConfigurationChanged
		}
		names, err := sandboxutil.ReferencingAgentNames(ctx, s.Reader, obj.Namespace, obj.Name)
		if err != nil {
			return err
		}
		if len(names) > 0 {
			return status.Error(codes.FailedPrecondition, "Sandbox is referenced by agent "+names[0])
		}
		return nil
	}
	complete, err := s.removeResource(ctx, obj, change, unused, sandboxError)
	if err != nil {
		return nil, err
	}
	return &pb.SandboxDeletion{Complete: complete}, nil
}
