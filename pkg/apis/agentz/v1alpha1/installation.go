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
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// InstallationName is the only name an Installation can have, so a cluster
// belongs to at most one installation.
const InstallationName = "agentz"

const (
	// InstallationConditionTierApplied indicates the Tenant uses the tier.
	InstallationConditionTierApplied = "TierApplied"
	// InstallationReasonApplied indicates the tier is in effect.
	InstallationReasonApplied = "Applied"
	// InstallationReasonNotJoined indicates the cluster has no identity yet.
	InstallationReasonNotJoined = "NotJoined"
	// InstallationReasonAgentLimitReduced indicates the tier allows fewer
	// Agents than the Tenant was already given.
	InstallationReasonAgentLimitReduced = "AgentLimitReduced"
	// InstallationReasonRejected indicates the Tenant refused the tier.
	InstallationReasonRejected = "Rejected"

	// InstallationConditionClaudeSubscription records the last organization decision received from the control plane.
	InstallationConditionClaudeSubscription = "ClaudeSubscriptionAllowed"

	// InstallationConditionUpToDate indicates no authorized update is pending.
	// It exists only on clusters with automatic updates.
	InstallationConditionUpToDate = "UpToDate"
	// InstallationReasonUpdateCurrent indicates there is nothing to update.
	InstallationReasonUpdateCurrent = "Current"
	// InstallationReasonUpdateDeferred indicates the update waits for running
	// work.
	InstallationReasonUpdateDeferred = "Deferred"
	// InstallationReasonUpdateActionRequired indicates the update cannot go on
	// without the cluster's administrator.
	InstallationReasonUpdateActionRequired = "ActionRequired"
)

// InstallationIdentity names the installation a cluster belongs to. It
// survives disconnecting and rejoining.
type InstallationIdentity struct {
	// OrganizationID is the organization that registered the installation.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=128
	OrganizationID string `json:"organizationID"`

	// InstallationID is the ID reserved in the control plane.
	// +kubebuilder:validation:Format=uuid
	// +kubebuilder:validation:MaxLength=36
	InstallationID string `json:"installationID"`
}

// InstallationSpec configures this cluster's installation.
// +kubebuilder:validation:XValidation:rule="!has(oldSelf.identity) || (has(self.identity) && self.identity == oldSelf.identity)",message="a cluster cannot move to another installation"
// +kubebuilder:validation:XValidation:rule="self.tier.agents.count >= oldSelf.tier.agents.count",message="the agent limit can only be increased"
type InstallationSpec struct {
	// Identity is set when the cluster first joins and never changes.
	// +optional
	Identity *InstallationIdentity `json:"identity,omitempty"`

	// Tier is the custom tier of the organization's Tenant on this cluster.
	Tier TierSpec `json:"tier"`
}

// InstallationStatus defines the observed state of Installation.
type InstallationStatus struct {
	// EncryptionKey is the fingerprint of the key that encrypts credentials
	// for this cluster. Compare it with the one AgentZ shows before approving.
	// +optional
	EncryptionKey string `json:"encryptionKey,omitempty"`

	// Conditions represent the current state of the Installation.
	// +listType=map
	// +listMapKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// SetCondition adds or updates a condition in the status.
func (s *InstallationStatus) SetCondition(cond metav1.Condition) {
	apimeta.SetStatusCondition(&s.Conditions, cond)
}

// Installation records which installation owns this cluster.
// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Cluster
// +kubebuilder:printcolumn:name="Installation",type=string,JSONPath=`.spec.identity.installationID`
// +kubebuilder:printcolumn:name="Agent Limit",type=integer,JSONPath=`.spec.tier.agents.count`
// +kubebuilder:printcolumn:name="Applied",type=string,JSONPath=`.status.conditions[?(@.type=="TierApplied")].status`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`
// +kubebuilder:validation:XValidation:rule="self.metadata.name == 'agentz'",message="the installation must be named agentz"
type Installation struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitzero"`

	Spec InstallationSpec `json:"spec"`

	// +optional
	Status InstallationStatus `json:"status,omitzero"`
}

// InstallationList contains a list of Installation.
// +kubebuilder:object:root=true
type InstallationList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitzero"`
	Items           []Installation `json:"items"`
}

func init() {
	SchemeBuilder.Register(&Installation{}, &InstallationList{})
}
