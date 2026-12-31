package runtime

import (
	"context"
	"encoding/json"
	"slices"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"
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
	return fitPage(s.hosted != nil, func(limit client.Limit) (*pb.SandboxPage, int, error) {
		var list api.SandboxList
		err := s.listNamed(ctx, &list, &api.Sandbox{}, meta.Namespace, req.Name, req.PageToken, limit)
		if err != nil {
			return nil, 0, err
		}
		page := &pb.SandboxPage{NextPageToken: list.Continue}
		for i := range list.Items {
			obj := &list.Items[i]
			if !configuration.Live(obj) {
				continue
			}
			record, err := sandboxRecord(obj, refs[api.ResourceReference{Scope: scope, Name: obj.Name}])
			if err != nil {
				return nil, 0, err
			}
			page.Items = append(page.Items, record)
		}
		return page, len(list.Items), nil
	})
}

const sandboxRefused = "Sandbox configuration was not admitted. Check the models, tools, skills and hosts."

func (s *sandboxes) apply(ctx context.Context, obj *api.Sandbox, req *pb.SandboxWrite) error {
	actor := req.Change.Scope.ActorId
	for _, entry := range req.AddHosts {
		host, err := sandboxutil.ParseHost(entry, s.destinations)
		if err != nil {
			return status.Error(codes.InvalidArgument, "Invalid sandbox host")
		}
		if !slices.Contains(obj.Spec.AllowedHosts, host.Value) {
			obj.Spec.AllowedHosts = append(obj.Spec.AllowedHosts, host.Value)
		}
	}
	if len(req.AddHosts) == 0 {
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
	if _, err := guardrails.Resolve(ctx, s.Reader, obj.Namespace, obj.Spec.Guardrails); err != nil {
		return effectiveError(ctx, err)
	}
	return nil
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
		return nil, apiError(err, sandboxRefused)
	}
	return sandboxRecord(obj, false)
}

// Save activates a bound stage or conditionally edits a live sandbox.
func (s *sandboxes) Save(ctx context.Context, req *pb.SandboxWrite) (*pb.SandboxRecord, error) {
	return s.commit(ctx, req.GetChange(), req)
}

// Resolve closes an uncertain save without submitting its contents again.
func (s *sandboxes) Resolve(ctx context.Context, change *pb.ConfigurationChange) (*pb.SandboxRecord, error) {
	return s.commit(ctx, change, nil)
}

func (s *sandboxes) commit(ctx context.Context, change *pb.ConfigurationChange, req *pb.SandboxWrite) (*pb.SandboxRecord, error) {
	obj := &api.Sandbox{}
	var apply func() error
	if req != nil {
		apply = func() error {
			if configuration.Staged(obj) {
				return nil
			}
			return s.apply(ctx, obj, req)
		}
	}
	if err := s.decide(ctx, obj, change, apply); err != nil {
		return nil, apiError(err, sandboxRefused)
	}
	refs, err := sandboxutil.AgentReferences(ctx, s.Reader, obj.Namespace)
	if err != nil {
		return nil, err
	}
	return sandboxRecord(obj, refs[api.ResourceReference{Name: obj.Name, Scope: requestScope(change.Scope)}])
}

// Delete confirms removal of this UID, including finalizer cleanup, before name reuse.
func (s *sandboxes) Delete(ctx context.Context, change *pb.ConfigurationChange) (*pb.SandboxDeletion, error) {
	obj := &api.Sandbox{}
	complete, err := s.removeResource(ctx, obj, change, func() error {
		names, err := sandboxutil.ReferencingAgentNames(ctx, s.Reader, obj.Namespace, obj.Name)
		if err != nil {
			return err
		}
		if len(names) > 0 {
			return status.Error(codes.FailedPrecondition, "Sandbox is referenced by agent "+names[0])
		}
		return nil
	})
	return &pb.SandboxDeletion{Complete: complete}, err
}
