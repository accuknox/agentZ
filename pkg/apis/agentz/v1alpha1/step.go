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

// StepKind is what a step runs. Each kind has its own template in an Agent's
// WorkflowTemplate and its own Kueue ResourceFlavor, and is the value of
// StepKindTaintKey on that flavor.
type StepKind string

const (
	// StepKindScript runs a script in the Agent's sandbox.
	StepKindScript StepKind = "script"
	// StepKindSubagent runs a headless sub-agent session.
	StepKindSubagent StepKind = "subagent"
)

// The gateway compiles each batch of WorkflowRun steps into an Argo Workflow
// whose tasks reference templates the manager keeps in a per-Agent
// WorkflowTemplate. These names are the contract between the two.
const (
	// ArgoInstanceIDLabel scopes Workflows and WorkflowTemplates to the
	// AgentZ Argo controller.
	ArgoInstanceIDLabel = "workflows.argoproj.io/controller-instanceid"
	// ArgoInstanceID is the AgentZ Argo controller instance.
	ArgoInstanceID = "agentz"
	// ArgoWorkflowLabel names the Workflow on each pod Argo runs for it.
	ArgoWorkflowLabel = "workflows.argoproj.io/workflow"
	// ArgoNodeIDAnnotation names the ID of the Workflow node a pod runs.
	ArgoNodeIDAnnotation = "workflows.argoproj.io/node-id"
	// ArgoNodeNameAnnotation names the Workflow node a pod runs.
	ArgoNodeNameAnnotation = "workflows.argoproj.io/node-name"

	// StepTemplateSuffix names an Agent's WorkflowTemplate: <agent>-steps.
	// It holds one template per step kind, named after the kind.
	StepTemplateSuffix = "-steps"
	// EnvironmentVolume is the image volume that mounts the environment at
	// /nix. The gateway points each step's volume at its run's environment.
	EnvironmentVolume = "environment"
	// StepExecutorServiceAccount is the only identity Argo's executor
	// containers receive in a Workspace namespace.
	StepExecutorServiceAccount = "step-executor"
	// Argo looks up the executor's token Secret by this name.
	StepExecutorTokenSecret = StepExecutorServiceAccount + ".service-account-token"
	// StepPolicyName is the Workspace network policy for step pods.
	StepPolicyName = "steps"
	// StepWorkerSuffix names the ServiceAccount saved workflow steps run as:
	// <agent>.worker. It holds no Agent verbs, so the gateway token mounted
	// into a step's artifact plugin cannot act as the Agent. Agent names are
	// DNS labels, so a dotted worker name is never any Agent's name.
	StepWorkerSuffix = ".worker"
	// ChatWorkerSuffix names the ServiceAccount and config of steps started
	// from chat: <agent>.chat-worker. Chat workers have their own network
	// identity. Only saved workers may use MCP.
	ChatWorkerSuffix = ".chat-worker"
	// StepConfigVolume mounts a sub-agent step's worker config. The gateway
	// points it at the chat or saved worker's ConfigMap.
	StepConfigVolume = "step-config"
	// StepArtifactPlugin is the Argo artifact driver name the
	// workflow-controller configuration registers for the AgentZ plugin.
	StepArtifactPlugin = "agentz"
	// StepInputsDir holds a step's inputs, one entry per input name.
	StepInputsDir = "/agentz/inputs"
	// StepOutputsDir is where a step writes its declared outputs.
	StepOutputsDir = "/agentz/outputs"
	// StepResultFile is where a step writes its full result, which object
	// storage keeps.
	StepResultFile = StepOutputsDir + "/result"
	// StepPreviewFile holds the bounded result preview that Argo reports as
	// the step's status parameter.
	StepPreviewFile = StepOutputsDir + "/result.json"
	// StepPreviewBytes bounds StepPreviewFile.
	StepPreviewBytes = 8 << 10
	// StepTranscriptOutput is the output a sub-agent step stores its
	// transcript as, at StepOutputsDir/transcript.
	StepTranscriptOutput = "transcript"
	// StepTokensFile is where a sub-agent step records the tokens it used.
	// Output names cannot contain a dot, so it never clashes with one.
	StepTokensFile = StepOutputsDir + "/tokens.json"

	// StepParamName carries the step name into its template.
	StepParamName = "step"
	// StepParamNode carries the workflow node the step belongs to.
	StepParamNode = "node"
	// StepParamInterpreter is the executable that runs a script.
	StepParamInterpreter = "interpreter"
	// StepParamSource is a script's inline body.
	StepParamSource = "source"
	// StepParamTimeout is how many seconds a step's command may run.
	StepParamTimeout = "timeout"
	// StepParamPrompt is a sub-agent's task.
	StepParamPrompt = "prompt"
	// StepParamModel is a sub-agent's model, provider/model. Its template
	// parameter lists the sandbox's models as its enum and defaults to the
	// sandbox's default model.
	StepParamModel = "model"

	// StepStartupSeconds is how long a step may take to start its command
	// once its pod starts: pulling images, staging packages and loading
	// inputs. Its pod's deadline is its timeout plus this and
	// StepStopGraceSeconds.
	StepStartupSeconds = 15 * 60
	// StepStopGraceSeconds is how long a step that ran out of time has to
	// exit after SIGTERM before it is killed.
	StepStopGraceSeconds = 10
	// StepTimedOutExitCode is the exit code of a step stopped for its
	// timeout that exited within the grace period.
	StepTimedOutExitCode = 124

	// StepLabel names the step on its pod.
	StepLabel = "agentz.accuknox.com/step"
	// StepRunUIDLabel binds batches and their pods to a StepRun.
	StepRunUIDLabel = "agentz.accuknox.com/step-run-uid"
	// AgentLabel names the Agent that owns a resource.
	AgentLabel = "agentz.accuknox.com/agent"
)
