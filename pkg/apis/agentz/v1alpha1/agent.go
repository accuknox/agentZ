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
	"time"

	corev1 "k8s.io/api/core/v1"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
)

// ConditionType identifies a high-level Agent condition.
type ConditionType string

// String returns the Kubernetes condition type string.
func (c ConditionType) String() string {
	return string(c)
}

const (
	// AgentUIDAnnotation binds a native pod to one incarnation of its Agent.
	AgentUIDAnnotation = "agentz.accuknox.com/agent-uid"

	// ConditionTypeReady indicates that the Agent service is ready.
	ConditionTypeReady ConditionType = "Ready"
	// ConditionTypeProgressing indicates that the Agent is being reconciled.
	ConditionTypeProgressing ConditionType = "Progressing"
	// ConditionTypeDegraded indicates that Agent reconciliation failed.
	ConditionTypeDegraded ConditionType = "Degraded"
)

// IsReservedAgentName protects tenant MCP credentials and the step executor's ServiceAccount.
func IsReservedAgentName(name string) bool {
	return name == "mcp-connection" || name == StepExecutorServiceAccount
}

const (
	AgentAppName     = "agent"
	SinjectorAppName = "sinjector"

	// AgentSkillsJobLabel selects immutable skill sync Jobs and their Pods.
	AgentSkillsJobLabel = "agentz.accuknox.com/agent-skills-job"
	// AgentHomeSuffix names the claim that holds an Agent's home.
	AgentHomeSuffix = "-nix"
	// AgentActivityLeaseLabel selects Agent activity Leases.
	AgentActivityLeaseLabel = "agentz.accuknox.com/agent-activity"
	// AgentActivityLeaseSuffix names the Agent-owned Lease whose renewTime
	// records the Agent's last activity. The Agent sleeps once renewTime is
	// older than its tier's idle timeout.
	AgentActivityLeaseSuffix = "-activity"
	// AgentWakeRetryAnnotation on an activity Lease asks to retry the failed
	// wake that AgentStatus.FailedWake identifies. Activity alone never does.
	AgentWakeRetryAnnotation = "agentz.accuknox.com/wake-retry"
	// AgentAsleepAnnotation on an activity Lease records that the controller
	// is stopping the Agent. The gateway renews the Lease before sending work
	// and sends none when it finds this, even if the Agent still looks ready.
	AgentAsleepAnnotation = "agentz.accuknox.com/asleep"
	// AgentActivityRenewInterval is the most often the gateway renews an
	// activity Lease, so the Lease may trail the last user call by this long.
	AgentActivityRenewInterval = time.Minute
	// AgentQuotaExceededCause marks an Agent create denied by its Tenant's
	// tier Agent count.
	AgentQuotaExceededCause metav1.CauseType = "AgentQuotaExceeded"

	// ReasonEnvironmentNotReady indicates the Sandbox has no environment the Agent can run on yet.
	ReasonEnvironmentNotReady = "EnvironmentNotReady"
	// ReasonSkillsSyncing indicates the immutable skill sync Job has not completed.
	ReasonSkillsSyncing = "SkillsSyncing"
	// ReasonSkillsSyncFailed indicates the immutable skill sync Job failed.
	ReasonSkillsSyncFailed = "SkillsSyncFailed"
	// ReasonHomeBinding indicates the Agent's new home has no volume yet.
	ReasonHomeBinding = "HomeBinding"
	// ReasonHomeUnavailable indicates the Agent's original home volume is
	// missing, replaced or being deleted.
	ReasonHomeUnavailable = "HomeUnavailable"
	// ReasonHomeRegressed indicates the home volume holds state from before the
	// Agent's last start.
	ReasonHomeRegressed = "HomeRegressed"
	// ReasonDeploymentCreating indicates the deployment is being created.
	ReasonDeploymentCreating = "DeploymentCreating"
	// ReasonDeploymentUpdating indicates the deployment is rolling out.
	ReasonDeploymentUpdating = "DeploymentUpdating"
	// ReasonDeploymentReady indicates the deployment has ready replicas.
	ReasonDeploymentReady = "DeploymentReady"
	// ReasonDeploymentNotReady indicates the deployment is not ready yet.
	ReasonDeploymentNotReady = "DeploymentNotReady"
	// ReasonAsleep indicates hibernation scaled the idle Agent to zero.
	ReasonAsleep = "Asleep"
	// ReasonWaking indicates a sleeping Agent was woken and its pods are not
	// ready yet. The Progressing reason tells how far the wake has come.
	ReasonWaking = "Waking"
	// ReasonScheduling indicates a waking Agent's pod waits for a node.
	ReasonScheduling = "Scheduling"
	// ReasonLoading indicates a waking Agent's pod prepares its containers.
	ReasonLoading = "Loading"
	// ReasonStarting indicates a waking Agent's containers are not ready yet.
	ReasonStarting = "Starting"
	// ReasonWakeFailed indicates a waking Agent's pod cannot become ready
	// without help.
	ReasonWakeFailed = "WakeFailed"
	// ReasonPodCreateFailed indicates the API server refuses an Agent or
	// sinjector pod, for example because its PriorityClass is missing.
	ReasonPodCreateFailed = "PodCreateFailed"
	// ReasonReconcileFailed indicates an unexpected reconcile failure.
	ReasonReconcileFailed = "ReconcileFailed"
)

// BrowserPort is the authenticated browser worker's internal control port.
const BrowserPort = int32(4098)

// BrowserSecretSuffix identifies the Agent-owned browser control credential.
const BrowserSecretSuffix = "-browser"

// BrowserGatewayTokenKey identifies the credential for human browser requests.
const BrowserGatewayTokenKey = "gateway-token"

// BrowserLoginTokenKey identifies the credential the browser presents to the
// sinjector for website logins.
const BrowserLoginTokenKey = "login-token"

// OpenCodeSecretSuffix identifies the Agent-owned OpenCode server credential.
const OpenCodeSecretSuffix = "-opencode"

// OpenCodePasswordKey holds the password for OpenCode's HTTP Basic auth.
// The username is always "opencode".
const OpenCodePasswordKey = "password"

// BrowserConfig enables the Agent's shared browser runtime.
type BrowserConfig struct {
	// Enabled starts a browser sidecar with persistent Agent-wide profiles.
	// +optional
	// +kubebuilder:default=false
	Enabled bool `json:"enabled,omitempty"`
}

// AgentSpec defines the desired state of Agent.
// +kubebuilder:validation:XValidation:rule="!has(self.skills) || self.skills.all(s, size(s.name) <= 63)",message="skill names must not exceed 63 characters"
// +kubebuilder:validation:XValidation:rule="!has(self.skills) || self.skills.all(s, s.name.matches('^[a-z0-9]+(-[a-z0-9]+)*$'))",message="skill names must use lowercase letters, digits, and single hyphens"
// +kubebuilder:validation:XValidation:rule="self.createdByUserID == oldSelf.createdByUserID",message="createdByUserID is immutable"
type AgentSpec struct {
	// AutoArchiveHours archives idle sessions after this many hours. Zero disables it.
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:validation:Maximum=8760
	// +optional
	AutoArchiveHours int32 `json:"autoArchiveHours,omitempty"`

	ResourceAudit `json:",inline"`

	// Appearance identifies the Agent across shared chat surfaces.
	// +optional
	Appearance *AgentAppearance `json:"appearance,omitempty"`

	// Image is the container image used for the Agent runtime. Empty uses the
	// platform base image.
	// +optional
	Image string `json:"image,omitempty"`

	// ImagePullPolicy defines when Kubernetes pulls the Agent image.
	// +kubebuilder:default=IfNotPresent
	// +optional
	ImagePullPolicy corev1.PullPolicy `json:"imagePullPolicy,omitempty"`

	// Resources defines compute resources allocated to the Agent pod.
	// +optional
	Resources corev1.ResourceRequirements `json:"resources,omitempty"`

	// Env defines environment variables injected into the Agent pod.
	// +optional
	Env []corev1.EnvVar `json:"env,omitempty"`

	// Instruction defines additional OpenCode instruction content.
	// +kubebuilder:validation:MaxLength=32000
	// +optional
	Instruction string `json:"instruction,omitempty"`

	// OverrideBaseInstructions replaces AgentZ's default behavioral
	// instructions with Instruction. Instructions the agent needs to work on
	// the platform remain.
	// +optional
	OverrideBaseInstructions bool `json:"overrideBaseInstructions,omitempty"`

	// Telemetry configures agent observability export.
	// +optional
	Telemetry TelemetryConfig `json:"telemetry,omitempty"`

	// Browser enables browser tools and the shared browser UI.
	// +optional
	Browser BrowserConfig `json:"browser,omitempty"`

	// Memory configures persistent, agent-curated memory.
	// +optional
	Memory MemoryConfig `json:"memory,omitempty"`

	// SandboxRef references reusable package, policy, and inference configuration.
	SandboxRef ResourceReference `json:"sandboxRef"`

	// Skills lists immutable Skill names attached directly to this Agent.
	// +optional
	// +listType=map
	// +listMapKey=scope
	// +listMapKey=name
	// +kubebuilder:validation:MaxItems=200
	Skills []ResourceReference `json:"skills,omitempty"`

	// Tools registers uploaded scripts as callable tools in this Agent runtime.
	// +optional
	// +listType=map
	// +listMapKey=name
	// +kubebuilder:validation:MaxItems=32
	Tools []AgentTool `json:"tools,omitempty"`

	// NixStoreSize sets the size of the Agent claim, which holds its home,
	// immutable skills and browser state. It defaults to the manager's
	// --agent-nix-store-size.
	// +optional
	NixStoreSize resource.Quantity `json:"nixStoreSize,omitempty"`
}

// MascotBreed selects an animated character.
// +kubebuilder:validation:Enum=mochi;ziglet;slinky;mallow;pip;pi
type MascotBreed string

// MascotColor selects a palette with matching light and dark shades.
// +kubebuilder:validation:Enum=cream;lilac;peach;rose;coral;amber;lime;mint;sky;slate
type MascotColor string

// AgentAppearance stores the shared visual identity without changing runtime configuration.
type AgentAppearance struct {
	// Breed selects the character and its animation poses.
	Breed MascotBreed `json:"breed"`
	// Color selects the character's theme-aware palette.
	Color MascotColor `json:"color"`
}

// MemoryConfig defines persistent memory settings for an Agent.
type MemoryConfig struct {
	// Enabled makes curated memory available across Agent sessions.
	// +optional
	Enabled bool `json:"enabled,omitempty"`
}

// TelemetryConfig defines agent telemetry export settings.
type TelemetryConfig struct {
	// Enabled turns on OpenTelemetry trace export.
	// +optional
	Enabled bool `json:"enabled,omitempty"`

	// TraceEndpoint overrides the platform's OTLP/gRPC trace endpoint, in host:port form.
	// +optional
	TraceEndpoint string `json:"traceEndpoint,omitempty"`
}

// AgentHome identifies the volume an Agent was provisioned with. It outlives
// the claim, so a missing home is never mistaken for a new Agent.
// +kubebuilder:validation:XValidation:rule="self.volumeName == oldSelf.volumeName && self.volumeUID == oldSelf.volumeUID",message="the home volume is immutable"
type AgentHome struct {
	// VolumeName names the original PersistentVolume.
	VolumeName string `json:"volumeName"`
	// VolumeUID identifies the original PersistentVolume.
	VolumeUID types.UID `json:"volumeUID"`
	// LastStart is the UID of the last pod that found the home intact. The
	// volume records it too, which older state restored to it does not.
	// +optional
	LastStart types.UID `json:"lastStart,omitempty"`
	// LastStartTime is when LastStart was recorded.
	// +optional
	LastStartTime *metav1.Time `json:"lastStartTime,omitempty"`
}

// AgentStatus defines the observed state of Agent.
// +kubebuilder:validation:XValidation:rule="!has(oldSelf.home) || has(self.home)",message="the home volume cannot be cleared"
type AgentStatus struct {
	// Home binds the Agent to its original volume.
	// +optional
	Home *AgentHome `json:"home,omitempty"`

	// Conditions represent the current state of the Agent resource.
	// +listType=map
	// +listMapKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`

	// ServiceName is the service exposing the Agent API.
	// +optional
	ServiceName string `json:"serviceName,omitempty"`

	// URL is the in-cluster URL of the Agent API service.
	// +optional
	URL string `json:"url,omitempty"`

	// ObservedGeneration is the latest reconciled generation.
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`
}

// SetCondition adds or updates a condition in the status.
func (s *AgentStatus) SetCondition(cond metav1.Condition) {
	apimeta.SetStatusCondition(&s.Conditions, cond)
}

// FailedWake identifies the Agent's failed wake by when it failed, or returns
// "" when no wake failed. A regressed home fails a wake too.
func (s *AgentStatus) FailedWake() string {
	degraded := apimeta.FindStatusCondition(s.Conditions, ConditionTypeDegraded.String())
	if degraded == nil || degraded.Status != metav1.ConditionTrue {
		return ""
	}
	if degraded.Reason != ReasonWakeFailed && degraded.Reason != ReasonHomeRegressed {
		return ""
	}
	return degraded.LastTransitionTime.UTC().Format(time.RFC3339)
}

// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Namespaced,shortName=agent
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].status`,description="Whether the Agent is ready"
// +kubebuilder:printcolumn:name="Service",type=string,JSONPath=`.status.serviceName`,description="Service exposing the Agent API"
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`,description="Age of the Agent"

// Agent is the Schema for the agents API.
type Agent struct {
	metav1.TypeMeta `json:",inline"`

	// metadata is a standard object metadata.
	// +optional
	metav1.ObjectMeta `json:"metadata,omitzero"`

	// spec defines the desired state of Agent.
	// +required
	Spec AgentSpec `json:"spec"`

	// status defines the observed state of Agent.
	// +optional
	Status AgentStatus `json:"status,omitzero"`
}

// +kubebuilder:object:root=true

// AgentList contains a list of Agent.
type AgentList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitzero"`
	Items           []Agent `json:"items"`
}

func init() {
	SchemeBuilder.Register(&Agent{}, &AgentList{})
}
