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
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
)

// WorkflowRunTokenWindow bounds how long after a run ends its
// OrchestratorTokens can still be recorded. The run's session usually settles
// within seconds of the run's outcome. The window outlasts a slow final model
// turn and controller retries, and bounds the work for one that never settles.
const WorkflowRunTokenWindow = 5 * time.Minute

// WorkflowRunSessionFinalizer retains execution until its session handoff and cleanup are complete.
const WorkflowRunSessionFinalizer = "agentz.accuknox.com/workflowrun-session"

const (
	// WorkflowRunPhaseUnknown is the zero value for WorkflowRun phase.
	WorkflowRunPhaseUnknown WorkflowRunPhase = ""
	// WorkflowRunPhasePending means the run has not started execution yet.
	WorkflowRunPhasePending WorkflowRunPhase = "Pending"
	// WorkflowRunPhaseRunning means the run has an active OpenCode session.
	WorkflowRunPhaseRunning WorkflowRunPhase = "Running"
	// WorkflowRunPhaseUnacked means the session completed without a terminal status update.
	WorkflowRunPhaseUnacked WorkflowRunPhase = "Unacked"
	// WorkflowRunPhaseSucceeded means the run completed successfully.
	WorkflowRunPhaseSucceeded WorkflowRunPhase = "Succeeded"
	// WorkflowRunPhaseFailed means the run completed unsuccessfully.
	WorkflowRunPhaseFailed WorkflowRunPhase = "Failed"
	// WorkflowRunPhaseCanceled means someone cancelled the run before it
	// finished.
	WorkflowRunPhaseCanceled WorkflowRunPhase = "Canceled"
)

const (
	// WorkflowRunNodePhaseSkipped means the agent did not take the node.
	WorkflowRunNodePhaseSkipped WorkflowRunNodePhase = "Skipped"
	// WorkflowRunNodePhaseRunning means the agent is executing the node.
	WorkflowRunNodePhaseRunning WorkflowRunNodePhase = "Running"
	// WorkflowRunNodePhaseUnacked means the agent advanced past the node
	// without first reporting a terminal status for it.
	WorkflowRunNodePhaseUnacked WorkflowRunNodePhase = "Unacked"
	// WorkflowRunNodePhaseSucceeded means the node completed successfully.
	WorkflowRunNodePhaseSucceeded WorkflowRunNodePhase = "Succeeded"
	// WorkflowRunNodePhaseFailed means the node completed unsuccessfully.
	WorkflowRunNodePhaseFailed WorkflowRunNodePhase = "Failed"
	// WorkflowRunNodePhaseCanceled means the run was canceled while the node ran.
	WorkflowRunNodePhaseCanceled WorkflowRunNodePhase = "Canceled"
)

const (
	// WorkflowRunConditionReady reflects whether the run reached a terminal state.
	WorkflowRunConditionReady = "Ready"
	// WorkflowRunConditionProgressing reflects whether the run is active.
	WorkflowRunConditionProgressing = "Progressing"
	// WorkflowRunConditionSessionAborted tracks cancellation independently of
	// execution status so failed abort requests can be retried after a restart.
	WorkflowRunConditionSessionAborted = "SessionAborted"
)

const (
	// WorkflowRunReasonPending indicates the run is queued for execution.
	WorkflowRunReasonPending = "Pending"
	// WorkflowRunReasonSessionRunning indicates the agent is executing the workflow.
	WorkflowRunReasonSessionRunning = "SessionRunning"
	// WorkflowRunReasonUnacked indicates the workflow completed without a terminal status update.
	WorkflowRunReasonUnacked = "Unacked"
	// WorkflowRunReasonSucceeded indicates the workflow finished successfully.
	WorkflowRunReasonSucceeded = "Succeeded"
	// WorkflowRunReasonCanceled indicates explicitly canceled work, which must not be restarted by recovery.
	WorkflowRunReasonCanceled = "Canceled"
	// WorkflowRunReasonFailed indicates the workflow finished unsuccessfully.
	WorkflowRunReasonFailed = "Failed"
	// WorkflowRunReasonTimedOut indicates the run exceeded its timeout.
	WorkflowRunReasonTimedOut = "TimedOut"
	// WorkflowRunReasonGatewayError indicates the gateway call failed.
	WorkflowRunReasonGatewayError = "GatewayError"
	// WorkflowRunReasonSkipped indicates a scheduled run that never started.
	WorkflowRunReasonSkipped = "Skipped"
)

// WorkflowRunAnnotationTriggerFailure records a failed trigger before run execution is admitted.
const WorkflowRunAnnotationTriggerFailure = "agentz.accuknox.com/trigger-failure"

// WorkflowRunAnnotationSkipped records why a scheduled run never started. The
// run ends Failed with reason Skipped before it executes.
const WorkflowRunAnnotationSkipped = "agentz.accuknox.com/skipped"

// WorkflowRunAnnotationSkippedLater extends a skipped run's message with the
// later ticks of its streak, which get no notice of their own.
const WorkflowRunAnnotationSkippedLater = "agentz.accuknox.com/skipped-later"

// WorkflowRunAnnotationBaselineKey is the WorkKey of the run that recorded a
// scheduled run's baseline. Admission drops a baseline recorded by other work.
const WorkflowRunAnnotationBaselineKey = "agentz.accuknox.com/baseline-key"

// WorkflowRunAnnotationSkippedThrough is the newest tick, in RFC 3339, that a
// skipped run's streak covers.
const WorkflowRunAnnotationSkippedThrough = "agentz.accuknox.com/skipped-through"

// WorkflowRunAnnotationScheduleGeneration records the schedule generation a
// scheduled run was started under. An edit or a pause ends a streak of skips.
const WorkflowRunAnnotationScheduleGeneration = "agentz.accuknox.com/schedule-generation"

// WorkflowRunAnnotationKeyed identifies a run whose name doubles as a retry receipt.
const WorkflowRunAnnotationKeyed = "agentz.accuknox.com/keyed-run"

// WorkflowRunAnnotationContinues names the run whose work this run continues. It
// is checked and its inputs are copied when the run is started.
const WorkflowRunAnnotationContinues = "agentz.accuknox.com/continues-run"

// WorkflowRunAnnotationScheduledFor is the occurrence, in RFC 3339, a scheduled
// run or its skip record belongs to. Runs started by hand have none.
const WorkflowRunAnnotationScheduledFor = "agentz.accuknox.com/scheduled-for"

// WorkflowRunAnnotationWebhookAPIKeyID stores the Better Auth API key ID that
// created one webhook-triggered run.
const WorkflowRunAnnotationWebhookAPIKeyID = "agentz.accuknox.com/webhook-api-key-id"

// WorkflowRunLabelEvaluation stores the ID of the evaluation that created one run.
const WorkflowRunLabelEvaluation = "agentz.accuknox.com/evaluation"

// WorkflowRunPhase identifies the lifecycle state of a WorkflowRun.
type WorkflowRunPhase string

// WorkflowRunNodePhase identifies the lifecycle state of one workflow node.
type WorkflowRunNodePhase string

// Terminal returns true when the phase is terminal.
func (p WorkflowRunPhase) Terminal() bool {
	switch p {
	case WorkflowRunPhaseSucceeded, WorkflowRunPhaseFailed, WorkflowRunPhaseCanceled, WorkflowRunPhaseUnacked:
		return true
	}
	return false
}

// Terminal returns true when the node phase is terminal.
func (p WorkflowRunNodePhase) Terminal() bool {
	return p == WorkflowRunNodePhaseSucceeded || p == WorkflowRunNodePhaseFailed
}

// WorkflowRunModel selects a model without changing the agent default.
type WorkflowRunModel struct {
	// ProviderID identifies the configured provider.
	ProviderID string `json:"providerID"`
	// ModelID identifies the provider model.
	ModelID string `json:"modelID"`
	// Variant selects the reasoning configuration.
	// +optional
	Variant string `json:"variant,omitempty"`
}

// WorkflowDelivery binds scheduled execution to a subscribed conversation generation.
type WorkflowDelivery struct {
	// ActorID identifies the user who authorized delivery on a worker.
	// +optional
	ActorID string `json:"actorID,omitempty"`
	// WorkspaceUID and AgentUID bind the worker objects at subscription time.
	// +optional
	WorkspaceUID string `json:"workspaceUID,omitempty"`
	// +optional
	AgentUID string `json:"agentUID,omitempty"`
	// SessionCreatedAt is the original chat row's creation time in Unix microseconds.
	// +optional
	SessionCreatedAt int64 `json:"sessionCreatedAt,omitempty"`

	// SessionID is the subscribed conversation root.
	SessionID string `json:"sessionID"`
	// Generation prevents delivery after conversation deletion.
	Generation int64 `json:"generation"`
}

// WorkflowRunSpec defines the desired state of WorkflowRun.
type WorkflowRunSpec struct {
	// Delivery keeps this run bound to its original conversation.
	// +optional
	Delivery *WorkflowDelivery `json:"delivery,omitempty"`

	// Model overrides the model for this execution only.
	// +optional
	Model *WorkflowRunModel `json:"model,omitempty"`

	// Revision pins the immutable publication admitted for this run.
	// +kubebuilder:validation:Format=uuid
	Revision string `json:"revision"`

	// WorkflowUID distinguishes workflows recreated under the same name.
	WorkflowUID string `json:"workflowUID"`

	// NodeNames lets progress reports and step submissions validate node IDs locally.
	// +kubebuilder:validation:MaxItems=4096
	NodeNames []string `json:"nodeNames"`

	// WorkKey identifies the graph and inputs used for schedule comparisons.
	WorkKey string `json:"workKey,omitempty"`

	// AgentName identifies the target AgentZ Agent.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=32
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`
	AgentName string `json:"agentName"`

	// WorkflowName identifies the saved workflow definition for the Agent.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=32
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`
	WorkflowName string `json:"workflowName"`

	// Inputs contains execution inputs copied into this run.
	// +optional
	Inputs apiextensionsv1.JSON `json:"inputs,omitempty"`

	// TimeoutSeconds bounds total execution time for one run. 0 means no
	// timeout.
	// +kubebuilder:default=3600
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:validation:Maximum=604800
	// +optional
	TimeoutSeconds int32 `json:"timeoutSeconds"`

	// ScheduleRef points back to the owning WorkflowSchedule when created by cron.
	// +optional
	ScheduleRef *corev1.LocalObjectReference `json:"scheduleRef,omitempty"`

	// Baseline is the schedule's observation when this run was created, which
	// the run compares against.
	// +optional
	Baseline string `json:"baseline,omitempty"`
}

// WorkflowRunStatus defines the observed state of WorkflowRun.
type WorkflowRunStatus struct {
	// Phase is the lifecycle state tracked by controllers and the agent.
	// +kubebuilder:validation:Enum=Pending;Running;Unacked;Succeeded;Failed;Canceled
	// +optional
	Phase WorkflowRunPhase `json:"phase,omitempty"`

	// Conditions represent the current state of the WorkflowRun resource.
	// +listType=map
	// +listMapKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`

	// ObservedGeneration is the latest reconciled generation.
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`

	// Environment is the environment every step of the run uses. It is the one
	// its Sandbox wanted when the run was created. The run starts once Image is set.
	// +optional
	Environment SandboxEnvironment `json:"environment,omitzero"`

	// SessionID is the OpenCode session created for this run.
	// +optional
	SessionID string `json:"sessionID,omitempty"`

	// OrchestratorTokens is what the session and the native sub-agent
	// sessions it started used, recorded if they settle within five minutes
	// of the run's end. Zero means no usage was reported or the session is
	// gone.
	// +optional
	OrchestratorTokens *int64 `json:"orchestratorTokens,omitempty"`

	// StartedAt is when the controller started execution.
	// +optional
	StartedAt *metav1.Time `json:"startedAt,omitempty"`

	// CompletedAt is when the run reached a terminal state.
	// +optional
	CompletedAt *metav1.Time `json:"completedAt,omitempty"`

	// Batches are the UIDs of the step batches admitted while the run was
	// Running. No other batch of the run ever starts.
	// +listType=set
	// +optional
	Batches []types.UID `json:"batches,omitempty"`

	// Message contains the current error or completion summary.
	// +optional
	Message string `json:"message,omitempty"`

	// Observation is what a succeeded scheduled run found, for the schedule's
	// next run to compare against.
	// +optional
	Observation string `json:"observation,omitempty"`

	// Quiet marks a succeeded scheduled run that found nothing to report. Its
	// result is not delivered.
	// +optional
	Quiet bool `json:"quiet,omitempty"`

	// CanceledBy is the ID of the user who canceled the run.
	// +optional
	CanceledBy string `json:"canceledBy,omitempty"`

	// Nodes tracks execution status for each node in the workflow graph.
	// +listType=map
	// +listMapKey=name
	// +optional
	Nodes []WorkflowRunNodeStatus `json:"nodes,omitempty"`

	// Deliveries records how each finished step's result reached the
	// orchestrator, so each one reaches it exactly once.
	// +listType=map
	// +listMapKey=step
	// +optional
	Deliveries []StepDelivery `json:"deliveries,omitempty"`

	// Resumes holds the OpenCode message ids, oldest first, of the messages that
	// asked the agent to continue. Each was sent after the agent stopped without
	// reporting the run's outcome. Resending under one cannot duplicate it.
	// +listType=atomic
	// +kubebuilder:validation:MaxItems=3
	// +optional
	Resumes []string `json:"resumes,omitempty"`
}

// StepDeliveryState is how a finished step's result reaches the orchestrator.
type StepDeliveryState string

const (
	// StepDeliveryInline means a wait or cancel tool returned the result.
	StepDeliveryInline StepDeliveryState = "Inline"
	// StepDeliveryPending means the result is claimed for a notification
	// OpenCode has not accepted yet.
	StepDeliveryPending StepDeliveryState = "Pending"
	// StepDeliveryNotified means OpenCode accepted the notification.
	StepDeliveryNotified StepDeliveryState = "Notified"
)

// StepDelivery is one finished step's entry in the delivery ledger.
type StepDelivery struct {
	// Step is the step id.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=128
	Step string `json:"step"`

	// State is how the result reaches the orchestrator.
	// +kubebuilder:validation:Enum=Inline;Pending;Notified
	State StepDeliveryState `json:"state"`

	// Message is the notification's OpenCode message id. Steps notified
	// together share it, and resending under it cannot duplicate the message.
	// +optional
	Message string `json:"message,omitempty"`
}

// WorkflowRunNodeStatus defines the observed state of one WorkflowRun node.
type WorkflowRunNodeStatus struct {
	// Name identifies the workflow node.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=64
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`
	Name string `json:"name"`

	// Phase is the lifecycle state tracked by the executing agent.
	// +kubebuilder:validation:Enum=Skipped;Running;Unacked;Succeeded;Failed;Canceled
	Phase WorkflowRunNodePhase `json:"phase"`

	// Message contains current node context or failure details.
	// +optional
	Message string `json:"message,omitempty"`

	// StartedAt is when the agent started executing the node.
	// +optional
	StartedAt *metav1.Time `json:"startedAt,omitempty"`

	// CompletedAt is when the node reached a terminal state.
	// +optional
	CompletedAt *metav1.Time `json:"completedAt,omitempty"`
}

// OrchestratorTokensPending reports whether OrchestratorTokens can still be
// recorded.
func (s *WorkflowRunStatus) OrchestratorTokensPending(now time.Time) bool {
	if s.OrchestratorTokens != nil {
		return false
	}
	if s.CompletedAt == nil {
		return true
	}
	return s.SessionID != "" && now.Before(s.CompletedAt.Add(WorkflowRunTokenWindow))
}

// SetCondition adds or updates a WorkflowRun condition.
func (s *WorkflowRunStatus) SetCondition(cond metav1.Condition) {
	apimeta.SetStatusCondition(&s.Conditions, cond)
}

// Fail ends an active run. Reason Canceled ends it as Canceled, reason Unacked
// as Unacked, and any other reason as Failed. A started session stays marked for
// abort until the controller confirms it, so the cancellation survives restarts.
func (s *WorkflowRunStatus) Fail(generation int64, reason, message string, now metav1.Time) {
	if s.Phase.Terminal() {
		return
	}
	switch reason {
	case WorkflowRunReasonCanceled:
		s.Phase = WorkflowRunPhaseCanceled
	case WorkflowRunReasonUnacked:
		s.Phase = WorkflowRunPhaseUnacked
	default:
		s.Phase = WorkflowRunPhaseFailed
	}
	s.Message = message
	s.Finish(generation, reason, message, &now)
	if s.SessionID != "" {
		s.SetCondition(metav1.Condition{
			Type:               WorkflowRunConditionSessionAborted,
			Status:             metav1.ConditionFalse,
			ObservedGeneration: generation,
			Reason:             reason,
			Message:            "workflow session cancellation is pending",
		})
	}
}

// Finish records the terminal conditions and closes nodes left running. A
// canceled or failed run cut them short. Any other end left them unreported.
func (s *WorkflowRunStatus) Finish(generation int64, reason, message string, completedAt *metav1.Time) {
	s.ObservedGeneration = generation
	if s.CompletedAt == nil {
		s.CompletedAt = completedAt
	}
	closed := WorkflowRunNodePhaseUnacked
	switch s.Phase {
	case WorkflowRunPhaseCanceled:
		closed = WorkflowRunNodePhaseCanceled
	case WorkflowRunPhaseFailed:
		closed = WorkflowRunNodePhaseFailed
	}
	for i := range s.Nodes {
		if s.Nodes[i].Phase != WorkflowRunNodePhaseRunning {
			continue
		}
		s.Nodes[i].Phase = closed
		s.Nodes[i].CompletedAt = completedAt
	}
	s.SetCondition(metav1.Condition{
		Type:               WorkflowRunConditionReady,
		Status:             metav1.ConditionTrue,
		Reason:             reason,
		Message:            message,
		ObservedGeneration: generation,
	})
	s.SetCondition(metav1.Condition{
		Type:               WorkflowRunConditionProgressing,
		Status:             metav1.ConditionFalse,
		Reason:             reason,
		Message:            message,
		ObservedGeneration: generation,
	})
}

// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Namespaced,shortName=wfr
// +kubebuilder:printcolumn:name="Agent",type=string,JSONPath=`.spec.agentName`,description="Target agent"
// +kubebuilder:printcolumn:name="Workflow",type=string,JSONPath=`.spec.workflowName`,description="Workflow name"
// +kubebuilder:printcolumn:name="Phase",type=string,JSONPath=`.status.phase`,description="Execution phase"
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`,description="Age of the WorkflowRun"

// WorkflowRun is the Schema for the workflowruns API.
type WorkflowRun struct {
	metav1.TypeMeta `json:",inline"`

	// metadata is a standard object metadata.
	// +optional
	metav1.ObjectMeta `json:"metadata,omitzero"`

	// spec defines the desired state of WorkflowRun.
	// +required
	Spec WorkflowRunSpec `json:"spec"`

	// status defines the observed state of WorkflowRun.
	// +optional
	Status WorkflowRunStatus `json:"status,omitzero"`
}

// +kubebuilder:object:root=true

// WorkflowRunList contains a list of WorkflowRun.
type WorkflowRunList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitzero"`
	Items           []WorkflowRun `json:"items"`
}

func init() {
	SchemeBuilder.Register(&WorkflowRun{}, &WorkflowRunList{})
}
