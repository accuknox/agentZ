package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	kruntime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/accuknox/agentz/internal/runtime/configuration"
	pb "github.com/accuknox/agentz/internal/runtime/runtimepb"
	api "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

const (
	// inheritanceRevision records the last selection applied to a Workspace.
	inheritanceRevision = "agentz.accuknox.com/inheritance-revision"
	inheritedPageSize   = 50
)

type inheritedKind struct {
	kind   api.OrganizationResourceKind
	label  string
	object client.Object
	list   client.ObjectList
}

var inheritedKinds = []inheritedKind{
	{api.OrganizationResourceKindGuardrailConnection, "Guardrail provider", &api.GuardrailConnection{}, &api.GuardrailConnectionList{}},
	{api.OrganizationResourceKindGuardrailPolicy, "Guardrail policy", &api.GuardrailPolicy{}, &api.GuardrailPolicyList{}},
	{api.OrganizationResourceKindSkill, "Skill", &api.Skill{}, &api.SkillList{}},
	{api.OrganizationResourceKindSandbox, "Sandbox", &api.Sandbox{}, &api.SandboxList{}},
	{api.OrganizationResourceKindMCPConnection, "MCP connection", &api.MCPConnection{}, &api.MCPConnectionList{}},
	{api.OrganizationResourceKindInferenceProvider, "Inference provider", &api.InferenceProvider{}, &api.InferenceProviderList{}},
}

func lookupInheritedKind(name string) (inheritedKind, error) {
	i := slices.IndexFunc(inheritedKinds, func(item inheritedKind) bool { return string(item.kind) == name })
	if i < 0 {
		return inheritedKind{}, status.Errorf(codes.InvalidArgument, "%q cannot be inherited", name)
	}
	return inheritedKinds[i], nil
}

// ListInherited lists by name, so a page stays correct while resources change.
func (s *workspaces) ListInherited(ctx context.Context, req *pb.ListInheritedRequest) (*pb.InheritedPage, error) {
	kind, err := lookupInheritedKind(req.GetKind())
	if err != nil {
		return nil, err
	}
	ref := req.GetWorkspace()
	tenant, err := workerTenant(ctx, s.reader, ref)
	if err != nil {
		return nil, err
	}
	var consumers map[string][]*pb.InheritedConsumer
	if ref.WorkspaceId != "" {
		ws, err := s.selectingWorkspace(ctx, ref)
		if err != nil {
			return nil, err
		}
		consumers, err = InheritedConsumers(ctx, s.reader, ws.Name, kind.kind)
		if err != nil {
			return nil, err
		}
	}
	list := kind.list.DeepCopyObject().(client.ObjectList)
	if err := s.reader.List(ctx, list, client.InNamespace(tenant.Name)); err != nil {
		return nil, fmt.Errorf("list organization resources: %w", err)
	}
	objects, err := apimeta.ExtractList(list)
	if err != nil {
		return nil, err
	}

	page := &pb.InheritedPage{}
	for _, item := range objects {
		obj := item.(client.Object)
		if obj.GetName() <= req.After || !configuration.Live(obj) {
			continue
		}
		record, err := inheritedResource(obj)
		if err != nil {
			return nil, err
		}
		record.Consumers = consumers[obj.GetName()]
		page.Items = append(page.Items, record)
	}
	slices.SortFunc(page.Items, func(a, b *pb.InheritedResource) int { return strings.Compare(a.Name, b.Name) })
	if len(page.Items) > inheritedPageSize {
		page.Items = page.Items[:inheritedPageSize]
		page.Next = page.Items[inheritedPageSize-1].Name
	}
	return page, nil
}

func inheritedResource(obj client.Object) (*pb.InheritedResource, error) {
	fields, err := kruntime.DefaultUnstructuredConverter.ToUnstructured(obj)
	if err != nil {
		return nil, err
	}
	observed, _ := fields["status"].(map[string]any)
	// Tool schemas can exceed a message, and selection never shows them.
	delete(observed, "tools")
	data, err := json.Marshal(observed)
	if err != nil {
		return nil, err
	}
	return &pb.InheritedResource{
		Name:        obj.GetName(),
		DisplayName: displayName(obj),
		StatusJson:  data,
	}, nil
}

func displayName(obj client.Object) string {
	switch item := obj.(type) {
	case *api.GuardrailConnection:
		return item.Spec.DisplayName
	case *api.GuardrailPolicy:
		return item.Spec.DisplayName
	case *api.InferenceProvider:
		return item.Spec.DisplayName
	}
	return ""
}

// selectingWorkspace needs only the Workspace's identity. A selection must also
// apply while its infrastructure is being reconciled.
func (s *workspaces) selectingWorkspace(ctx context.Context, ref *pb.WorkspaceRef) (*api.Workspace, error) {
	if ref.GetUid() == "" {
		return nil, status.Error(codes.InvalidArgument, "workspace UID is required")
	}
	_, ws, err := workerWorkspace(ctx, s.reader, ref)
	if err != nil {
		return nil, err
	}
	if ws == nil || !ws.DeletionTimestamp.IsZero() || ws.Annotations[removingWorkspace] != "" {
		return nil, status.Error(codes.FailedPrecondition, "workspace is not available on this cluster")
	}
	return ws, nil
}

// SelectInherited applies a whole selection in one update. It refuses a resource
// this cluster does not have and the removal of one the Workspace still uses.
func (s *workspaces) SelectInherited(ctx context.Context, req *pb.SelectInheritedRequest) (*pb.SelectInheritedResponse, error) {
	if req.GetRevision() < 1 {
		return nil, status.Error(codes.InvalidArgument, "invalid selection revision")
	}
	var next api.SelectedOrganizationResources
	for _, selection := range req.Selections {
		kind, err := lookupInheritedKind(selection.Kind)
		if err != nil {
			return nil, err
		}
		names := slices.Clone(selection.Names)
		slices.Sort(names)
		if len(slices.Compact(slices.Clone(names))) != len(names) || slices.Contains(names, "") {
			return nil, status.Error(codes.InvalidArgument, "selected names must be unique")
		}
		next.Set(kind.kind, names)
	}

	var refused error
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		ws, err := s.selectingWorkspace(ctx, req.Workspace)
		if err != nil {
			return err
		}
		applied, err := appliedRevision(ws)
		if err != nil {
			return err
		}
		if applied > req.Revision {
			return status.Error(codes.Aborted, "a later selection has already been applied")
		}
		if applied == req.Revision {
			refused = nil
			if !ws.Spec.SelectedOrganizationResources.Equal(next) {
				refused = status.Error(codes.FailedPrecondition, "This change was refused. Review the selection and try again.")
			}
			return nil
		}
		refused = s.checkSelection(ctx, ws, next)
		code := status.Code(refused)
		if refused != nil && code != codes.NotFound && code != codes.FailedPrecondition {
			return refused
		}
		if ws.Annotations == nil {
			ws.Annotations = map[string]string{}
		}
		// Recording a refusal as well decides the revision once, whoever asks again.
		ws.Annotations[inheritanceRevision] = strconv.FormatInt(req.Revision, 10)
		if refused == nil {
			ws.Spec.SelectedOrganizationResources = next
		}
		return s.client.Update(ctx, ws)
	})
	if err == nil {
		err = refused
	}
	if err != nil {
		return nil, err
	}
	return &pb.SelectInheritedResponse{}, nil
}

func appliedRevision(ws *api.Workspace) (int64, error) {
	value := ws.Annotations[inheritanceRevision]
	if value == "" {
		return 0, nil
	}
	revision, err := strconv.ParseInt(value, 10, 64)
	if err != nil {
		return 0, errors.New("workspace has an invalid inheritance revision")
	}
	return revision, nil
}

func (s *workspaces) checkSelection(ctx context.Context, ws *api.Workspace, next api.SelectedOrganizationResources) error {
	namespace := api.ScopeNamespace(api.ResourceScopeOrganisation, ws.Spec.OrganizationID)
	for _, kind := range inheritedKinds {
		before, after := ws.Spec.SelectedOrganizationResources.Names(kind.kind), next.Names(kind.kind)
		for _, name := range after {
			if slices.Contains(before, name) {
				continue
			}
			obj := kind.object.DeepCopyObject().(client.Object)
			err := s.reader.Get(ctx, client.ObjectKey{Namespace: namespace, Name: name}, obj)
			if apierrors.IsNotFound(err) || err == nil && !configuration.Live(obj) {
				return status.Errorf(codes.NotFound, "%s %s was not found on this cluster", kind.label, name)
			}
			if err != nil {
				return err
			}
		}
		removed := slices.DeleteFunc(slices.Clone(before), func(name string) bool { return slices.Contains(after, name) })
		if len(removed) == 0 {
			continue
		}
		consumers, err := InheritedConsumers(ctx, s.reader, ws.Name, kind.kind)
		if err != nil {
			return err
		}
		for _, name := range removed {
			if used := consumers[name]; len(used) > 0 {
				return status.Errorf(codes.FailedPrecondition, "%s %s is used by %s %s", kind.label, name, used[0].Kind, used[0].Name)
			}
		}
	}
	return nil
}

// InheritedConsumers returns what in namespace uses each organization resource
// of kind. Add every new kind of reference here, or its target can be deselected
// while in use.
func InheritedConsumers(ctx context.Context, reader client.Reader, namespace string, kind api.OrganizationResourceKind) (map[string][]*pb.InheritedConsumer, error) {
	consumers := map[string][]*pb.InheritedConsumer{}
	add := func(scope api.ResourceScope, name, consumerKind, consumer string) {
		if scope != api.ResourceScopeOrganisation {
			return
		}
		seen := func(item *pb.InheritedConsumer) bool { return item.Kind == consumerKind && item.Name == consumer }
		if !slices.ContainsFunc(consumers[name], seen) {
			consumers[name] = append(consumers[name], &pb.InheritedConsumer{Kind: consumerKind, Name: consumer})
		}
	}
	in := client.InNamespace(namespace)
	const agent, sandbox = "Agent", "Sandbox"
	if kind == api.OrganizationResourceKindSandbox || kind == api.OrganizationResourceKindSkill {
		var agents api.AgentList
		if err := reader.List(ctx, &agents, in); err != nil {
			return nil, fmt.Errorf("list Agents that inherit resources: %w", err)
		}
		for _, item := range agents.Items {
			if kind == api.OrganizationResourceKindSandbox {
				add(item.Spec.SandboxRef.Scope, item.Spec.SandboxRef.Name, agent, item.Name)
				continue
			}
			for _, ref := range item.Spec.Skills {
				add(ref.Scope, ref.Name, agent, item.Name)
			}
		}
	}
	if kind == api.OrganizationResourceKindGuardrailConnection {
		var policies api.GuardrailPolicyList
		if err := reader.List(ctx, &policies, in); err != nil {
			return nil, fmt.Errorf("list Guardrail Policies that inherit resources: %w", err)
		}
		for _, item := range policies.Items {
			for _, check := range item.Spec.Checks {
				if check.Connection != nil {
					add(check.Connection.Scope, check.Connection.Name, "Guardrail Policy", item.Name)
				}
			}
		}
		return consumers, nil
	}
	if kind == api.OrganizationResourceKindInferenceProvider {
		var pools api.InferencePoolList
		if err := reader.List(ctx, &pools, in); err != nil {
			return nil, fmt.Errorf("list Inference Pools that inherit resources: %w", err)
		}
		for _, item := range pools.Items {
			for _, ref := range item.Spec.Members {
				add(ref.Scope, ref.Provider, "Inference Pool", item.Name)
			}
		}
	}
	if kind == api.OrganizationResourceKindSandbox {
		return consumers, nil
	}
	var sandboxes api.SandboxList
	if err := reader.List(ctx, &sandboxes, in); err != nil {
		return nil, fmt.Errorf("list Sandboxes that inherit resources: %w", err)
	}
	for _, item := range sandboxes.Items {
		switch kind {
		case api.OrganizationResourceKindGuardrailPolicy:
			for _, ref := range item.Spec.Guardrails.Policies {
				add(ref.Scope, ref.Name, sandbox, item.Name)
			}
		case api.OrganizationResourceKindSkill:
			for _, ref := range item.Spec.Skills {
				add(ref.Scope, ref.Name, sandbox, item.Name)
			}
		case api.OrganizationResourceKindMCPConnection:
			for _, ref := range item.Spec.MCPConnectionRefs {
				add(ref.Scope, ref.Name, sandbox, item.Name)
			}
		case api.OrganizationResourceKindInferenceProvider:
			for _, ref := range item.Spec.Inference.Models {
				add(ref.Scope, ref.Provider, sandbox, item.Name)
			}
		}
	}
	return consumers, nil
}
