/*
Copyright 2026 AccuKnox Inc.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

// Package scope maps explicit resource scope to stable namespaces.
package scope

import (
	"context"
	"errors"
	"fmt"
	"slices"

	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// ErrNotSelected means the verified Workspace excludes the requested Organisation resource.
var ErrNotSelected = errors.New("not selected by Workspace")

// ErrInvalidScope means the current namespace identity cannot resolve the requested scope.
var ErrInvalidScope = errors.New("invalid scope")

// Selection identifies one explicitly scoped Organisation resource.
type Selection struct {
	Scope agentzv1alpha1.ResourceScope
	Kind  agentzv1alpha1.OrganizationResourceKind
	Name  string
}

// Snapshot shares verified scope inputs within a single synchronous resolution.
func Snapshot(reader client.Reader) client.Reader {
	if _, ok := reader.(*snapshot); ok {
		return reader
	}
	return &snapshot{
		Reader:     reader,
		namespaces: map[string]*corev1.Namespace{},
		workspaces: map[string]*agentzv1alpha1.Workspace{},
	}
}

type snapshot struct {
	client.Reader
	namespaces map[string]*corev1.Namespace
	workspaces map[string]*agentzv1alpha1.Workspace
}

func getIdentity[T client.Object](ctx context.Context, c client.Reader, name string, objects map[string]T, object T) (T, error) {
	if cached, ok := objects[name]; ok {
		return cached, nil
	}
	if err := c.Get(ctx, client.ObjectKey{Name: name}, object); err != nil {
		return object, err
	}
	if objects != nil {
		objects[name] = object
	}
	return object, nil
}

// Namespace resolves scope from a verified Organisation or Workspace namespace.
func Namespace(ctx context.Context, c client.Reader, current string, scope agentzv1alpha1.ResourceScope) (string, error) {
	ns, _, err := resolveNamespace(ctx, c, current, scope)
	return ns, err
}

func resolveNamespace(ctx context.Context, c client.Reader, current string, scope agentzv1alpha1.ResourceScope) (string, *agentzv1alpha1.Workspace, error) {
	var identities snapshot
	if cache, ok := c.(*snapshot); ok {
		identities = *cache
	}
	ns, err := getIdentity(ctx, c, current, identities.namespaces, &corev1.Namespace{})
	if err != nil {
		return "", nil, fmt.Errorf("get current namespace: %w", err)
	}

	workspaceName := ns.Labels[agentzv1alpha1.WorkspaceNameLabel]
	if workspaceName == "" {
		if ns.Labels[agentzv1alpha1.TenantNameLabel] != current {
			return "", nil, fmt.Errorf("%w: current namespace has no AgentZ scope identity", ErrInvalidScope)
		}
		if scope != agentzv1alpha1.ResourceScopeOrganisation {
			return "", nil, fmt.Errorf("%w: organisation namespaces cannot resolve workspace resources", ErrInvalidScope)
		}
		return current, nil, nil
	}
	if workspaceName != current {
		return "", nil, fmt.Errorf("%w: current namespace has an invalid Workspace identity", ErrInvalidScope)
	}
	if scope == agentzv1alpha1.ResourceScopeWorkspace {
		return current, nil, nil
	}
	if scope != agentzv1alpha1.ResourceScopeOrganisation {
		return "", nil, fmt.Errorf("%w: resource scope is invalid", ErrInvalidScope)
	}

	workspace, err := getIdentity(ctx, c, workspaceName, identities.workspaces, &agentzv1alpha1.Workspace{})
	if err != nil {
		return "", nil, fmt.Errorf("get current Workspace identity: %w", err)
	}
	organizationNamespace := agentzv1alpha1.ScopeNamespace(agentzv1alpha1.ResourceScopeOrganisation, workspace.Spec.OrganizationID)
	if ns.Labels[agentzv1alpha1.TenantOrganizationIDLabel] != organizationNamespace {
		return "", nil, fmt.Errorf("%w: current namespace has an invalid Organisation identity", ErrInvalidScope)
	}
	return organizationNamespace, workspace, nil
}

// SelectedNamespace resolves a scoped resource reference and enforces the
// Workspace's explicit Organisation selection for the generated resource kind.
func SelectedNamespace(ctx context.Context, c client.Reader, current string, selection Selection) (string, error) {
	ns, workspace, err := resolveNamespace(ctx, c, current, selection.Scope)
	if err != nil || workspace == nil || ns == current {
		return ns, err
	}
	names := workspace.Spec.SelectedOrganizationResources.Names(selection.Kind)
	if !slices.Contains(names, selection.Name) {
		return "", fmt.Errorf("organisation resource %q is %w", selection.Name, ErrNotSelected)
	}
	return ns, nil
}

// TenantNamespaces returns the names of a Tenant's Organisation and Workspace
// namespaces.
func TenantNamespaces(ctx context.Context, c client.Reader, tenant string) ([]string, error) {
	var namespaces corev1.NamespaceList
	err := c.List(ctx, &namespaces, client.MatchingLabels{agentzv1alpha1.TenantOrganizationIDLabel: tenant})
	if err != nil {
		return nil, fmt.Errorf("list Tenant namespaces: %w", err)
	}
	names := make([]string, 0, len(namespaces.Items))
	for i := range namespaces.Items {
		names = append(names, namespaces.Items[i].Name)
	}
	return names, nil
}

// TenantAgents returns every Agent in a Tenant's Organisation and Workspace
// namespaces, including terminating Agents.
func TenantAgents(ctx context.Context, c client.Reader, tenant string) ([]agentzv1alpha1.Agent, error) {
	namespaces, err := TenantNamespaces(ctx, c, tenant)
	if err != nil {
		return nil, err
	}
	var list agentzv1alpha1.AgentList
	if err := c.List(ctx, &list); err != nil {
		return nil, fmt.Errorf("list Agents: %w", err)
	}
	return slices.DeleteFunc(list.Items, func(agt agentzv1alpha1.Agent) bool {
		return !slices.Contains(namespaces, agt.Namespace)
	}), nil
}
