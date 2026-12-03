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

import metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

const (
	// SandboxConditionEnvironmentReady reports whether the environment for the
	// admitted packages is built. Its message carries the build error.
	SandboxConditionEnvironmentReady = "EnvironmentReady"
	// SandboxReasonEnvironmentBuilding means the environment is queued or building.
	SandboxReasonEnvironmentBuilding = "Building"
	// SandboxReasonEnvironmentBuilt means the environment image is in the registry.
	SandboxReasonEnvironmentBuilt = "Built"
	// SandboxReasonEnvironmentBuildFailed means the environment build failed.
	SandboxReasonEnvironmentBuildFailed = "BuildFailed"
)

// MCPConnectionRef references one MCPConnection and its exposed tools.
type MCPConnectionRef struct {
	ResourceReference `json:",inline"`

	// Tools lists the upstream MCP tools exposed through this sandbox
	// for the referenced connection.
	Tools []SandboxMCPTool `json:"tools"`
}

// SandboxMCPTool describes one upstream MCP tool exposed through a
// sandbox.
type SandboxMCPTool struct {
	// Name is the upstream MCP tool name exposed through this sandbox.
	Name string `json:"name"`

	// RequireConsent asks the interactive user to approve this tool before
	// OpenCode runs it.
	RequireConsent bool `json:"requireConsent"`
}

// InferenceModelRef identifies one enabled model on one provider instance.
type InferenceModelRef struct {
	// Scope selects the current Organisation or Workspace namespace.
	Scope ResourceScope `json:"scope"`

	// Provider is the immutable InferenceProvider metadata name.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=63
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`
	Provider string `json:"provider"`

	// Model is the exact upstream model identifier.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=512
	Model string `json:"model"`
}

// SandboxInference defines the model policy inherited by referencing Agents.
// +kubebuilder:validation:XValidation:rule="self.models.exists(m, m.scope == self.defaultModel.scope && m.provider == self.defaultModel.provider && m.model == self.defaultModel.model)",message="default model must belong to the allowlist"
// +kubebuilder:validation:XValidation:rule="!has(self.smallModel) || self.models.exists(m, m.scope == self.smallModel.scope && m.provider == self.smallModel.provider && m.model == self.smallModel.model)",message="small model must belong to the allowlist"
// +kubebuilder:validation:XValidation:rule="!has(self.attachmentModel) || self.models.exists(m, m.scope == self.attachmentModel.scope && m.provider == self.attachmentModel.provider && m.model == self.attachmentModel.model)",message="attachment model must belong to the allowlist"
type SandboxInference struct {
	// Models is the hard provider/model allowlist.
	// +listType=map
	// +listMapKey=scope
	// +listMapKey=provider
	// +listMapKey=model
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=500
	Models []InferenceModelRef `json:"models"`

	// DefaultModel is the required primary OpenCode model.
	DefaultModel InferenceModelRef `json:"defaultModel"`

	// SmallModel is the optional OpenCode background-task model.
	// +optional
	SmallModel *InferenceModelRef `json:"smallModel,omitempty"`

	// AttachmentModel is the optional model used to inspect visual files.
	// +optional
	AttachmentModel *InferenceModelRef `json:"attachmentModel,omitempty"`
}

// SandboxSpec defines the desired state of Sandbox.
// +kubebuilder:validation:XValidation:rule="!has(self.skills) || self.skills.all(s, size(s.name) <= 63)",message="skill names must not exceed 63 characters"
// +kubebuilder:validation:XValidation:rule="!has(self.skills) || self.skills.all(s, s.name.matches('^[a-z0-9]+(-[a-z0-9]+)*$'))",message="skill names must use lowercase letters, digits, and single hyphens"
// +kubebuilder:validation:XValidation:rule="self.createdByUserID == oldSelf.createdByUserID",message="createdByUserID is immutable"
type SandboxSpec struct {
	// Guardrails adds policies after the mandatory organization baseline.
	// +optional
	Guardrails GuardrailAssignment `json:"guardrails,omitempty"`

	ResourceAudit `json:",inline"`

	// Inference defines the model policy inherited by referencing Agents.
	Inference SandboxInference `json:"inference"`

	// Packages lists nixpkgs attribute paths to install into referencing Agent
	// runtimes, such as "python3", "nodejs_22" or "python3Packages.requests".
	// +kubebuilder:validation:items:Pattern=`^[A-Za-z0-9_][A-Za-z0-9_+-]*(\.[A-Za-z0-9_][A-Za-z0-9_+-]*)*$`
	// +optional
	Packages []string `json:"packages,omitempty"`

	// AllowedHosts lists exact domains, leading wildcard domains with "*."
	// or "**.", and IPv4/IPv6 CIDRs the referencing Agent pods may reach.
	// +optional
	AllowedHosts []string `json:"allowedHosts,omitempty"`

	// MCPConnectionRefs lists external MCP connections exposed in this
	// sandbox in order.
	// +optional
	MCPConnectionRefs []MCPConnectionRef `json:"mcpConnectionRefs,omitempty"`

	// Skills lists immutable Skill names exposed through this sandbox.
	// +optional
	// +listType=map
	// +listMapKey=scope
	// +listMapKey=name
	// +kubebuilder:validation:MaxItems=200
	Skills []ResourceReference `json:"skills,omitempty"`
}

// SandboxEnvironment identifies the environment for the admitted packages.
type SandboxEnvironment struct {
	// Hash identifies the environment by builder image and admitted packages.
	Hash string `json:"hash"`

	// Image is the multi-arch environment image by index digest, set once
	// the environment for Hash is built.
	// +optional
	Image string `json:"image,omitempty"`
}

// SandboxStatus defines the observed state of Sandbox.
type SandboxStatus struct {
	// ModelCount is the number of allowed inference models.
	// +optional
	ModelCount int `json:"modelCount,omitempty"`

	// InferenceReady reports whether referenced providers and models are ready.
	// +optional
	InferenceReady bool `json:"inferenceReady,omitempty"`

	// PackageCount is the number of nix packages configured.
	PackageCount int `json:"packageCount"`

	// AllowedHostCount is the number of allowed hosts configured.
	AllowedHostCount int `json:"allowedHostCount"`

	// MCPRefCount is the number of MCP connection references configured.
	MCPRefCount int `json:"mcpRefCount"`

	// Environment identifies the environment for the admitted packages. The
	// EnvironmentReady condition reports its build.
	// +optional
	Environment SandboxEnvironment `json:"environment,omitzero"`

	// conditions represent the current state of the Sandbox resource.
	// Each condition has a unique type and reflects the status of a specific aspect of the resource.
	//
	// Standard condition types include:
	// - "Available": the resource is fully functional
	// - "Progressing": the resource is being created or updated
	// - "Degraded": the resource failed to reach or maintain its desired state
	//
	// The status of each condition is one of True, False, or Unknown.
	// +listType=map
	// +listMapKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +genclient
// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:path=sandboxes
// +kubebuilder:printcolumn:name="Packages",type=integer,JSONPath=`.status.packageCount`,description="Number of nix packages"
// +kubebuilder:printcolumn:name="Allowed Hosts",type=integer,JSONPath=`.status.allowedHostCount`,description="Number of allowed hosts"
// +kubebuilder:printcolumn:name="MCPs",type=integer,JSONPath=`.status.mcpRefCount`,description="Number of MCP connection references"
// +kubebuilder:printcolumn:name="Models",type=integer,JSONPath=`.status.modelCount`,description="Number of allowed inference models"
// +kubebuilder:printcolumn:name="Environment",type=string,JSONPath=`.status.conditions[?(@.type=="EnvironmentReady")].reason`,description="Environment build state"
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`,description="Age of the Sandbox"

// Sandbox is the Schema for the sandboxes API.
type Sandbox struct {
	metav1.TypeMeta `json:",inline"`

	// metadata is a standard object metadata
	// +optional
	metav1.ObjectMeta `json:"metadata,omitzero"`

	// spec defines the desired state of Sandbox
	// +required
	Spec SandboxSpec `json:"spec"`

	// status defines the observed state of Sandbox
	// +optional
	Status SandboxStatus `json:"status,omitzero"`
}

// +kubebuilder:object:root=true

// SandboxList contains a list of Sandbox.
type SandboxList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitzero"`
	Items           []Sandbox `json:"items"`
}

func init() {
	SchemeBuilder.Register(&Sandbox{}, &SandboxList{})
}
