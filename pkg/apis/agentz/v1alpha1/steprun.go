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

// StepRunSpec fixes the Agent session and environment a StepRun executes in.
// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="the execution scope and environment are immutable"
type StepRunSpec struct {
	AgentName   string             `json:"agentName"`
	SessionID   string             `json:"sessionID"`
	Generation  int64              `json:"generation,omitempty"`
	Environment SandboxEnvironment `json:"environment"`
}

// ChatStepReceiptState is how far a finished attempt has reached its chat.
type ChatStepReceiptState string

const (
	// ChatStepReceiving means an inline tool call claimed the attempt.
	ChatStepReceiving ChatStepReceiptState = "Receiving"
	// ChatStepReceived means the native session admitted the attempt.
	ChatStepReceived ChatStepReceiptState = "Received"
	// ChatStepPending means a continuing input still has to claim the attempt.
	ChatStepPending ChatStepReceiptState = "Pending"
	// ChatStepSending means a continuation awaits the control plane's reply.
	ChatStepSending ChatStepReceiptState = "Sending"
	// ChatStepQueued means the control plane queued the continuation.
	ChatStepQueued ChatStepReceiptState = "Queued"
	// ChatStepSuppressed means the attempt must not reach the chat.
	ChatStepSuppressed ChatStepReceiptState = "Suppressed"
)

// ChatStepReceipt tracks an inline tool receipt or the continuing input
// that owns a finished attempt on a worker.
type ChatStepReceipt struct {
	// +kubebuilder:validation:Enum=Receiving;Received;Pending;Sending;Queued;Suppressed
	State   ChatStepReceiptState `json:"state"`
	Message string               `json:"message,omitempty"`
	Call    string               `json:"call,omitempty"`
}

// StepRunStatus reports whether a StepRun still has batches running.
type StepRunStatus struct {
	Receipts  map[string]ChatStepReceipt `json:"receipts,omitempty"`
	Active    bool                       `json:"active,omitempty"`
	IdleSince *metav1.Time               `json:"idleSince,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Namespaced
// +kubebuilder:printcolumn:name="Agent",type=string,JSONPath=`.spec.agentName`
// +kubebuilder:printcolumn:name="Active",type=boolean,JSONPath=`.status.active`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`

// StepRun owns the Argo batches of a root conversation or a WorkflowRun.
type StepRun struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitzero"`
	Spec              StepRunSpec   `json:"spec"`
	Status            StepRunStatus `json:"status,omitzero"`
}

// +kubebuilder:object:root=true

// StepRunList contains a list of StepRun.
type StepRunList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitzero"`
	Items           []StepRun `json:"items"`
}

func init() {
	SchemeBuilder.Register(&StepRun{}, &StepRunList{})
}
