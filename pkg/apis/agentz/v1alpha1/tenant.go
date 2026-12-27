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
	corev1 "k8s.io/api/core/v1"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const (
	// TenantConditionReady indicates the tenant namespace is ready to use.
	TenantConditionReady = "Ready"
	// TenantConditionProgressing indicates the tenant is bootstrapping.
	TenantConditionProgressing = "Progressing"
	// TenantConditionDegraded indicates tenant bootstrap failed.
	TenantConditionDegraded = "Degraded"
	// TenantConditionQuotaSatisfied indicates Agent allocations fit within the
	// Tenant quota.
	TenantConditionQuotaSatisfied = "QuotaSatisfied"
)

const (
	// TenantReasonBootstrapping indicates bootstrap is still in progress.
	TenantReasonBootstrapping = "Bootstrapping"
	// TenantReasonNamespaceReady indicates the namespace and isolation policy
	// exist.
	TenantReasonNamespaceReady = "NamespaceReady"
	// TenantReasonBootstrapFailed indicates bootstrap failed.
	TenantReasonBootstrapFailed = "BootstrapFailed"
	// TenantReasonWithinQuota indicates Agent allocations fit within the Tenant
	// quota.
	TenantReasonWithinQuota = "WithinQuota"
	// TenantReasonAgentCountExceeded indicates more Agents exist than allowed.
	TenantReasonAgentCountExceeded = "AgentCountExceeded"
)

const (
	// TenantManagedByLabel marks resources managed by AgentZ.
	TenantManagedByLabel = "app.kubernetes.io/managed-by"
	// TenantManagedByValue is the AgentZ manager label value.
	TenantManagedByValue = "agentz"
	// TenantNameLabel marks resources that belong to a Tenant.
	TenantNameLabel = "agentz.accuknox.com/tenant"
	// TenantOrganizationIDLabel indexes Tenants by the deterministic,
	// label-safe hash of their Better Auth Organisation ID.
	TenantOrganizationIDLabel = "agentz.accuknox.com/organization-id-hash"
	// TenantOrganizationIDAnnotation stores the Better Auth organization ID.
	TenantOrganizationIDAnnotation = "agentz.accuknox.com/organization-id"
	// TenantIsolationPolicyName is the Cilium policy name used for tenant
	// isolation.
	TenantIsolationPolicyName = "tenant-isolation"
	// KubeArmorVisibilityAnnotation sets KubeArmor visibility on namespaces.
	KubeArmorVisibilityAnnotation = "kubearmor-visibility"
	// StepKindTaintKey is the taint on each step kind's Kueue ResourceFlavor.
	// No node carries it. Step pods tolerate their kind's value so Kueue
	// meters them against that kind's pod count.
	StepKindTaintKey = "agentz.accuknox.com/step-kind"
	// StepFlavorPrefix names the ResourceFlavor that meters a step kind's
	// pods: agentz-<kind>.
	StepFlavorPrefix = "agentz-"
	// StepComputeFlavor is the ResourceFlavor that meters every step's CPU
	// and memory.
	StepComputeFlavor = StepFlavorPrefix + "step"
)

// TenantExperiments controls opt-in features for one organization.
type TenantExperiments struct {
	// BYOC allows new cluster registrations and self-hosted General workspaces.
	// Turning it off preserves access to existing clusters and workspaces.
	// +optional
	BYOC bool `json:"byoc,omitempty"`
}

// TenantSpec defines the desired state of Tenant.
type TenantSpec struct {
	// Experimental enables features that are disabled by default.
	// +optional
	Experimental TenantExperiments `json:"experimental,omitzero"`

	// AllowClaudeSubscription permits subscription inference through external Claude Code and Desktop agents.
	// Disabled by default. Revocation applies to existing grants.
	// +optional
	AllowClaudeSubscription bool `json:"allowClaudeSubscription,omitempty"`

	// Guardrails configures the mandatory organization baseline and audit controls.
	// +optional
	Guardrails GuardrailSettings `json:"guardrails,omitempty"`

	// OrganizationID is the immutable Better Auth Organisation ID represented by
	// this Tenant.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=128
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="organizationID is immutable"
	OrganizationID string `json:"organizationID"`

	// Tier selects the free, pro or max entry of the manager's tier catalog,
	// or custom to use TierSpec.
	// +kubebuilder:default=free
	// +optional
	Tier Tier `json:"tier,omitempty"`

	// TierSpec defines the custom tier. It is required when Tier is custom and
	// rejected otherwise.
	// +optional
	TierSpec *TierSpec `json:"tierSpec,omitempty"`

	// DashboardQuota configures dashboard definition, ingestion, and query
	// limits for Agents in this Tenant.
	// +optional
	DashboardQuota *DashboardQuota `json:"dashboardQuota,omitempty"`
}

// StepQuota is the pool Kueue admits workflow step pods against. Steps queue
// when the pool is exhausted and are never preempted.
type StepQuota struct {
	// Resources is the aggregate CPU and memory requested by running steps.
	Resources ComputeResources `json:"resources"`

	// SubAgentSessions is the maximum number of running sub-agent steps.
	// +kubebuilder:validation:Minimum=0
	SubAgentSessions int32 `json:"subAgentSessions"`

	// ScriptPods is the maximum number of running script steps.
	// +kubebuilder:validation:Minimum=0
	ScriptPods int32 `json:"scriptPods"`
}

// DashboardQuota limits dashboard definitions, ingestion, and queries.
type DashboardQuota struct {
	// DashboardsPerAgent is the maximum number of dashboards owned by one Agent.
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=25
	DashboardsPerAgent int32 `json:"dashboardsPerAgent"`

	// WidgetsPerDashboard is the maximum number of widgets in one dashboard.
	// +kubebuilder:validation:Minimum=1
	WidgetsPerDashboard int32 `json:"widgetsPerDashboard"`

	// Publish limits dashboard data ingestion.
	Publish DashboardPublishQuota `json:"publish"`

	// Query limits dashboard reads.
	Query DashboardQueryQuota `json:"query"`
}

// DashboardPublishQuota limits dashboard data ingestion.
type DashboardPublishQuota struct {
	// RequestBytes is the maximum JSON request size.
	RequestBytes resource.Quantity `json:"requestBytes"`

	// RecordsPerRequest is the maximum number of records in one publish.
	// +kubebuilder:validation:Minimum=1
	RecordsPerRequest int32 `json:"recordsPerRequest"`

	// RequestsPerMinutePerAgent limits publish attempts by one Agent.
	// +kubebuilder:validation:Minimum=1
	RequestsPerMinutePerAgent int32 `json:"requestsPerMinutePerAgent"`

	// AcceptedBytesPerDay limits JSON bytes accepted from one Agent per day.
	AcceptedBytesPerDay resource.Quantity `json:"acceptedBytesPerDay"`

	// TemporalRecordsPerDay limits temporal records accepted from one Agent per day.
	// +kubebuilder:validation:Minimum=1
	TemporalRecordsPerDay int64 `json:"temporalRecordsPerDay"`

	// RetainedTemporalRecords limits temporal records retained in this Tenant.
	// +kubebuilder:validation:Minimum=1
	RetainedTemporalRecords int64 `json:"retainedTemporalRecords"`

	// LatestBytesPerAgent limits current latest-widget data owned by one Agent.
	LatestBytesPerAgent resource.Quantity `json:"latestBytesPerAgent"`
}

// DashboardQueryQuota limits dashboard reads.
type DashboardQueryQuota struct {
	// RequestsPerMinutePerUser limits query attempts by one user.
	// +kubebuilder:validation:Minimum=1
	RequestsPerMinutePerUser int32 `json:"requestsPerMinutePerUser"`

	// ReturnedCellsPerHour limits cells returned in this Tenant per hour.
	// +kubebuilder:validation:Minimum=1
	ReturnedCellsPerHour int64 `json:"returnedCellsPerHour"`

	// ConcurrentRequests limits active dashboard queries in this Tenant.
	// +kubebuilder:validation:Minimum=1
	ConcurrentRequests int32 `json:"concurrentRequests"`

	// CellsPerRequest limits cells returned by one query.
	// +kubebuilder:validation:Minimum=1
	CellsPerRequest int32 `json:"cellsPerRequest"`

	// ResponseBytes limits one encoded query response.
	ResponseBytes resource.Quantity `json:"responseBytes"`

	// PointsPerSeries limits returned points for one chart series.
	// +kubebuilder:validation:Minimum=1
	PointsPerSeries int32 `json:"pointsPerSeries"`

	// Timeout limits PostgreSQL execution time for one query.
	Timeout metav1.Duration `json:"timeout"`
}

// DashboardQuotaStatus reports the effective configured limits.
type DashboardQuotaStatus struct {
	Limits DashboardQuota `json:"limits"`
}

// Tier names a Tenant's plan.
// +kubebuilder:validation:Enum=free;pro;max;custom
type Tier string

const (
	// TierFree is the catalog's free tier, and the default.
	TierFree Tier = "free"
	// TierPro is the catalog's pro tier.
	TierPro Tier = "pro"
	// TierMax is the catalog's max tier.
	TierMax Tier = "max"
	// TierCustom uses the Tenant's own TierSpec.
	TierCustom Tier = "custom"
)

// TierSpec decides how many Agents a Tenant may have, how big each one is, how
// many workflow steps run at once and where they all run.
type TierSpec struct {
	Agents AgentTier `json:"agents"`

	Steps StepTier `json:"steps"`

	// Placement pins every pod the Tenant owns to matching nodes, with no
	// fallback to other nodes.
	// +optional
	Placement Placement `json:"placement,omitzero"`
}

// AgentTier counts and sizes a Tenant's Agents.
type AgentTier struct {
	// Count is the maximum number of Agents across the Organisation.
	// +kubebuilder:validation:Minimum=1
	Count int32 `json:"count"`

	// Request is each Agent pod's CPU and memory request.
	Request ComputeResources `json:"request"`

	// Limit is each Agent pod's memory limit. Agents get no CPU limit.
	Limit MemoryLimit `json:"limit"`

	// PriorityClassName is set on Agent pods. Empty leaves it unset.
	// +optional
	PriorityClassName string `json:"priorityClassName,omitempty"`

	// IdleTimeout is how long an idle Agent stays awake, at least 2m. Empty
	// means always on.
	// +optional
	IdleTimeout metav1.Duration `json:"idleTimeout,omitzero"`
}

// StepTier pools and sizes a Tenant's workflow step pods.
type StepTier struct {
	Quota StepQuota `json:"quota"`

	// Request is each step pod's CPU and memory request.
	Request ComputeResources `json:"request"`

	// Limit is each step pod's memory limit. Steps get no CPU limit.
	Limit MemoryLimit `json:"limit"`

	// PriorityClassName is set on step pods. Empty leaves it unset.
	// +optional
	PriorityClassName string `json:"priorityClassName,omitempty"`
}

// ComputeResources is a CPU and memory allocation.
type ComputeResources struct {
	// CPU is measured in Kubernetes CPU units.
	CPU resource.Quantity `json:"cpu"`

	// Memory is measured in bytes using Kubernetes quantity syntax.
	Memory resource.Quantity `json:"memory"`
}

// MemoryLimit is a memory limit.
type MemoryLimit struct {
	Memory resource.Quantity `json:"memory"`
}

// Placement selects the nodes a Tenant's pods run on.
type Placement struct {
	// +optional
	NodeSelector map[string]string `json:"nodeSelector,omitempty"`

	// +optional
	Tolerations []corev1.Toleration `json:"tolerations,omitempty"`
}

// QuotaCount reports Agent count consumption.
type QuotaCount struct {
	Limit     int32 `json:"limit"`
	Allocated int32 `json:"allocated"`
	Available int32 `json:"available"`
}

// AgentQuotaStatus reports current Organisation-wide Agent consumption.
type AgentQuotaStatus struct {
	Count QuotaCount `json:"count"`
}

// TenantStatus defines the observed state of Tenant.
type TenantStatus struct {
	// Namespace is the isolated Kubernetes namespace for this tenant.
	// +optional
	Namespace string `json:"namespace,omitempty"`

	// ObservedGeneration is the latest reconciled generation.
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`

	// AgentQuota reports current Agent quota consumption.
	// +optional
	AgentQuota *AgentQuotaStatus `json:"agentQuota,omitempty"`

	// DashboardQuota reports the effective dashboard limits.
	// +optional
	DashboardQuota *DashboardQuotaStatus `json:"dashboardQuota,omitempty"`

	// Conditions represent the current state of the Tenant resource.
	// +listType=map
	// +listMapKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// SetCondition adds or updates a condition in the status.
func (s *TenantStatus) SetCondition(cond metav1.Condition) {
	apimeta.SetStatusCondition(&s.Conditions, cond)
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Cluster,shortName=tenant
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].status`,description="Whether the Tenant is ready"
// +kubebuilder:printcolumn:name="Namespace",type=string,JSONPath=`.status.namespace`,description="Tenant namespace"
// +kubebuilder:printcolumn:name="Agents",type=integer,JSONPath=`.status.agentQuota.count.allocated`,description="Allocated Agents"
// +kubebuilder:printcolumn:name="Agent Limit",type=integer,JSONPath=`.status.agentQuota.count.limit`,description="Agent count limit"
// +kubebuilder:printcolumn:name="Tier",type=string,JSONPath=`.spec.tier`,description="Tenant tier"
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`,description="Age of the Tenant"

// Tenant is the Schema for the tenants API.
type Tenant struct {
	metav1.TypeMeta `json:",inline"`

	// metadata is a standard object metadata.
	// +optional
	metav1.ObjectMeta `json:"metadata,omitzero"`

	// spec defines the desired state of Tenant.
	// +required
	Spec TenantSpec `json:"spec"`

	// status defines the observed state of Tenant.
	// +optional
	Status TenantStatus `json:"status,omitzero"`
}

// +kubebuilder:object:root=true

// TenantList contains a list of Tenant.
type TenantList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitzero"`
	Items           []Tenant `json:"items"`
}

func init() {
	SchemeBuilder.Register(&Tenant{}, &TenantList{})
}
