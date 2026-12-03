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

// Package agentquota finds the Agents that count against a Tenant's Agent
// quota.
package agentquota

import (
	"context"
	"fmt"
	"slices"

	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/accuknox/agentz/internal/scope"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// Agents returns every Agent in a Tenant's Organisation and Workspace
// namespaces, including terminating Agents. One cluster-wide list serves any
// number of Workspaces.
func Agents(ctx context.Context, reader client.Reader, tenantName string) ([]agentzv1alpha1.Agent, error) {
	namespaces, err := scope.TenantNamespaces(ctx, reader, tenantName)
	if err != nil {
		return nil, err
	}
	var list agentzv1alpha1.AgentList
	if err := reader.List(ctx, &list); err != nil {
		return nil, fmt.Errorf("list Agents: %w", err)
	}
	return slices.DeleteFunc(list.Items, func(agt agentzv1alpha1.Agent) bool {
		return !slices.Contains(namespaces, agt.Namespace)
	}), nil
}
