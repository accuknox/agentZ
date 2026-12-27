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
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// WorkflowDefinitionName names the published definition of an Agent's workflow.
// Neither name can contain a dot, so no two workflows share one.
func WorkflowDefinitionName(agent, workflow string) string {
	return agent + "." + workflow
}

// WorkflowDefinitionSpec is one complete published revision. Publishing replaces
// it as a whole.
type WorkflowDefinitionSpec struct {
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

	// Revision identifies the publication that produced Definition.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=64
	Revision string `json:"revision"`

	// Definition is the workflow graph and input contract new runs freeze.
	// +required
	Definition apiextensionsv1.JSON `json:"definition"`
}

// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
// +kubebuilder:object:root=true
// +kubebuilder:resource:scope=Namespaced,shortName=wfd
// +kubebuilder:printcolumn:name="Agent",type=string,JSONPath=`.spec.agentName`,description="Target agent"
// +kubebuilder:printcolumn:name="Workflow",type=string,JSONPath=`.spec.workflowName`,description="Workflow name"
// +kubebuilder:printcolumn:name="Revision",type=string,JSONPath=`.spec.revision`,description="Active revision"
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`,description="Age of the WorkflowDefinition"

// WorkflowDefinition holds the active revision of a workflow on a customer
// cluster, where the control plane that authored it may be unreachable.
type WorkflowDefinition struct {
	metav1.TypeMeta `json:",inline"`

	// metadata is a standard object metadata.
	// +optional
	metav1.ObjectMeta `json:"metadata,omitzero"`

	// spec is the active revision.
	// +required
	Spec WorkflowDefinitionSpec `json:"spec"`
}

// +kubebuilder:object:root=true

// WorkflowDefinitionList contains a list of WorkflowDefinition.
type WorkflowDefinitionList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitzero"`
	Items           []WorkflowDefinition `json:"items"`
}

func init() {
	SchemeBuilder.Register(&WorkflowDefinition{}, &WorkflowDefinitionList{})
}
