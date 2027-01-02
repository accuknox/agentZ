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

package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// WorkflowName names the published definition of an Agent's workflow.
// Neither name can contain a dot, so no two workflows share one.
func WorkflowName(agent, workflow string) string {
	return agent + "." + workflow
}

// WorkflowSpec identifies the revision used for new runs.
type WorkflowSpec struct {
	// AgentName identifies the Agent that runs the workflow.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=32
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="agentName is immutable"
	AgentName string `json:"agentName"`

	// WorkflowName identifies the workflow of the Agent.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=32
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="workflowName is immutable"
	WorkflowName string `json:"workflowName"`

	// Revision identifies an immutable definition in the cluster's revision store.
	// +kubebuilder:validation:Format=uuid
	Revision string `json:"revision"`

	// Title and Summary allow listing workflows without reading every graph.
	// +kubebuilder:validation:MaxLength=256
	Title string `json:"title,omitempty"`
	// +kubebuilder:validation:MaxLength=4096
	Summary string `json:"summary,omitempty"`
}

// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
// +kubebuilder:object:root=true
// +kubebuilder:resource:scope=Namespaced,shortName=azwf
// +kubebuilder:printcolumn:name="Agent",type=string,JSONPath=`.spec.agentName`,description="Target agent"
// +kubebuilder:printcolumn:name="Workflow",type=string,JSONPath=`.spec.workflowName`,description="Workflow name"
// +kubebuilder:printcolumn:name="Revision",type=string,JSONPath=`.spec.revision`,description="Active revision"
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`,description="Age of the Workflow"

// Workflow owns an agent’s schedules and runs on its execution cluster.
type Workflow struct {
	metav1.TypeMeta `json:",inline"`

	// metadata is a standard object metadata.
	// +optional
	metav1.ObjectMeta `json:"metadata,omitzero"`

	// spec is the active revision.
	// +required
	Spec WorkflowSpec `json:"spec"`
}

// +kubebuilder:object:root=true

// WorkflowList contains a list of Workflow.
type WorkflowList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitzero"`
	Items           []Workflow `json:"items"`
}

func init() {
	SchemeBuilder.Register(&Workflow{}, &WorkflowList{})
}
