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

	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// Agents returns every Agent in a Tenant's Organisation and Workspace
// namespaces, including terminating Agents.
func Agents(ctx context.Context, reader client.Reader, tenantName string) ([]agentzv1alpha1.Agent, error) {
	var namespaces corev1.NamespaceList
	err := reader.List(
		ctx,
		&namespaces,
		client.MatchingLabels{agentzv1alpha1.TenantOrganizationIDLabel: tenantName},
	)
	if err != nil {
		return nil, fmt.Errorf("list Tenant namespaces: %w", err)
	}
	var agents []agentzv1alpha1.Agent
	for i := range namespaces.Items {
		var list agentzv1alpha1.AgentList
		if err := reader.List(ctx, &list, client.InNamespace(namespaces.Items[i].Name)); err != nil {
			return nil, fmt.Errorf("list Agents: %w", err)
		}
		agents = append(agents, list.Items...)
	}
	return agents, nil
}
