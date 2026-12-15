package sandboxutil

import (
	"context"
	"fmt"
	"slices"

	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/accuknox/agentz/internal/scope"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// AgentBySandboxIndex indexes Agents by their referenced Sandbox name.
const AgentBySandboxIndex = "spec.sandboxRef.name"

// IndexAgentsBySandbox registers the agent sandbox reference index.
func IndexAgentsBySandbox(ctx context.Context, idx client.FieldIndexer) error {
	return idx.IndexField(ctx, &agentzv1alpha1.Agent{}, AgentBySandboxIndex, func(obj client.Object) []string {
		agt := obj.(*agentzv1alpha1.Agent)
		ref := agt.Spec.SandboxRef
		if ref.Name == "" {
			return nil
		}
		return []string{ref.Name}
	})
}

// AgentReferences returns the scoped sandbox references used by agents in ns.
func AgentReferences(ctx context.Context, c client.Reader, ns string) (map[agentzv1alpha1.ResourceReference]bool, error) {
	refs := map[agentzv1alpha1.ResourceReference]bool{}
	agents := &agentzv1alpha1.AgentList{}
	if err := c.List(ctx, agents, client.InNamespace(ns)); err != nil {
		return nil, err
	}
	for _, agt := range agents.Items {
		ref := agt.Spec.SandboxRef
		if ref.Name == "" {
			continue
		}
		refs[ref] = true
	}
	return refs, nil
}

// ReferencingAgentNames resolves references without cache-only field selectors,
// so admission can check current consumers through the API reader.
func ReferencingAgentNames(ctx context.Context, c client.Reader, ns string, sandboxName string) ([]string, error) {
	agents := &agentzv1alpha1.AgentList{}
	err := c.List(ctx, agents)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, agt := range agents.Items {
		ref := agt.Spec.SandboxRef
		if ref.Name != sandboxName {
			continue
		}
		namespace, err := scope.Namespace(ctx, c, agt.Namespace, ref.Scope)
		if err != nil {
			return nil, fmt.Errorf("resolve Agent Sandbox scope: %w", err)
		}
		if namespace == ns {
			names = append(names, agt.Name)
		}
	}
	slices.Sort(names)
	return names, nil
}
