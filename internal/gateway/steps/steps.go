// Package steps compiles WorkflowRun step batches into Argo Workflows and
// derives step status from Argo and Kueue.
package steps

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	wfv1 "github.com/argoproj/argo-workflows/v4/pkg/apis/workflow/v1alpha1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	kueue "sigs.k8s.io/kueue/apis/kueue/v1beta2"

	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// Step is a fully defined step of a batch.
type Step struct {
	Name      string
	Node      string
	Kind      gatewayapi.StepKind
	Script    gatewayapi.StepScript
	Subagent  gatewayapi.StepSubagent
	DependsOn []string
	Inputs    []Input
	Outputs   []gatewayapi.StepOutput
	Timeout   int
	RetryOf   string
}

// Input is a step input and the run's file it reads. An input of a sibling
// step in the same batch names that step, and Resolve completes its file once
// every step of the batch is known.
type Input struct {
	Name    string
	File    File
	Sibling *gatewayapi.ArtifactRef `json:",omitempty"`
}

// Batch is a validated batch of steps.
type Batch struct {
	Key       string
	Rationale string
	Steps     []Step
	// Request hashes the step definitions as requested, before Resolve
	// completed them from the run's state.
	Request string
}

// BatchName is the name of the Argo Workflow of a run's batch. It is derived
// from the run and batch key, so a resubmission collides with the first
// submission instead of starting duplicate work.
func BatchName(run types.UID, key string) string {
	hash := sha256.Sum256([]byte(string(run) + "\n" + key))
	return batchPrefix + hex.EncodeToString(hash[:batchHashBytes])
}

const (
	batchPrefix    = "steps-"
	batchHashBytes = 10
)

// PodBatch is the name of the batch whose Workflow created the named pod.
// Argo starts the name of each pod with its Workflow's name and a dash. It
// is empty for a pod of no batch.
func PodBatch(pod string) string {
	n := len(batchPrefix) + 2*batchHashBytes
	if len(pod) <= n || pod[n] != '-' || !strings.HasPrefix(pod, batchPrefix) {
		return ""
	}
	return pod[:n]
}

// Resolve completes and validates a batch of run. A step with retry_of starts
// from a copy of that earlier step of the run, without its dependencies, and
// every field it gives replaces the copy's. A step without node_name belongs
// to the node the run is executing. Resolve then checks what the request
// schema cannot express: each step carries only its kind's definition and the
// Agent has a template for that kind, a sub-agent's model is one of the
// sandbox's, step, input and output names are unique, every node exists in
// the run's workflow, inputs name succeeded steps' files of earlier batches or
// declared files of steps in the batch, which they then depend on, and
// dependencies form a DAG inside the batch.
func Resolve(run *agentzv1alpha1.WorkflowRun, req gatewayapi.SubmitStepsRequest, nodes []string, earlier []wfv1.Workflow, kinds *wfv1.WorkflowTemplate) (Batch, []gatewayapi.FieldError, error) {
	var errs []gatewayapi.FieldError
	fail := func(field, format string, args ...any) {
		errs = append(errs, gatewayapi.FieldError{Field: field, Message: fmt.Sprintf(format, args...)})
	}
	request, err := requestHash(req)
	if err != nil {
		return Batch{}, nil, err
	}
	batch := Batch{
		Key:       req.BatchKey,
		Rationale: req.Rationale,
		Steps:     make([]Step, len(req.Steps)),
		Request:   request,
	}
	running, runningErr := runningNode(run)
	nodeless := false
	for i, def := range req.Steps {
		step := &batch.Steps[i]
		if def.RetryOf != nil {
			original, ok, err := lookup(earlier, *def.RetryOf)
			if err != nil {
				return Batch{}, nil, err
			}
			if !ok {
				fail(fmt.Sprintf("steps.%d.retry_of", i), "no step %q in this run", *def.RetryOf)
				continue
			}
			*step = original
			step.DependsOn = nil
			step.RetryOf = *def.RetryOf
		}
		override(&step.Name, def.Name)
		step.Node = running
		override(&step.Node, def.NodeName)
		if step.Node == "" && !nodeless {
			fail(fmt.Sprintf("steps.%d.node_name", i), "%s", runningErr)
			nodeless = true
		}
		override(&step.Kind, def.Kind)
		override(&step.Script, def.Script)
		override(&step.Subagent, def.Subagent)
		override(&step.DependsOn, def.DependsOn)
		override(&step.Outputs, def.Outputs)
		override(&step.Timeout, def.TimeoutSeconds)
		if def.Inputs != nil {
			step.Inputs = make([]Input, 0, len(*def.Inputs))
			for j, input := range *def.Inputs {
				if from := input.From; from.Step != nil {
					log := from.Log != nil && *from.Log
					if from.Upload != nil || from.StepId != nil || (from.Output != nil) == log {
						fail(fmt.Sprintf("steps.%d.inputs.%d.from", i, j), "%s", errRef)
						continue
					}
					step.Inputs = append(step.Inputs, Input{Name: input.Name, Sibling: &input.From})
					continue
				}
				file, err := Locate(input.From, earlier)
				if err == nil && input.From.StepId != nil && !succeeded(earlier, *input.From.StepId) {
					err = fmt.Errorf("step %s has not succeeded", *input.From.StepId)
				}
				if err != nil {
					fail(fmt.Sprintf("steps.%d.inputs.%d.from", i, j), "%s", err)
					continue
				}
				step.Inputs = append(step.Inputs, Input{Name: input.Name, File: file})
			}
		}
		// A redo that changes the kind drops the copied definition of the old one.
		if def.Script != nil && step.Kind != agentzv1alpha1.StepKindScript {
			fail(fmt.Sprintf("steps.%d.script", i), "a %s step takes no script", step.Kind)
		}
		if def.Subagent != nil && step.Kind != agentzv1alpha1.StepKindSubagent {
			fail(fmt.Sprintf("steps.%d.subagent", i), "a %s step takes no subagent", step.Kind)
		}
		if step.Kind != agentzv1alpha1.StepKindScript {
			step.Script = gatewayapi.StepScript{}
		}
		if step.Kind != agentzv1alpha1.StepKindSubagent {
			step.Subagent = gatewayapi.StepSubagent{}
		}
		required := map[string]bool{
			"name":            step.Name == "",
			"kind":            step.Kind == "",
			"timeout_seconds": step.Timeout == 0,
			"script":          step.Kind == agentzv1alpha1.StepKindScript && step.Script.Source == "",
			"subagent":        step.Kind == agentzv1alpha1.StepKindSubagent && step.Subagent.Prompt == "",
		}
		for field, missing := range required {
			if missing {
				fail(fmt.Sprintf("steps.%d.%s", i, field), "required unless retry_of names an earlier step")
			}
		}
		tmpl := kinds.GetTemplateByName(string(step.Kind))
		switch {
		case step.Kind != "" && tmpl == nil:
			fail(fmt.Sprintf("steps.%d.kind", i), "the Agent cannot run %s steps yet. Retry shortly", step.Kind)
		case step.Kind == agentzv1alpha1.StepKindSubagent:
			model, err := sandboxModel(tmpl, step.Subagent.Model)
			if err != nil {
				fail(fmt.Sprintf("steps.%d.subagent.model", i), "%s", err)
			}
			step.Subagent.Model = &model
		}
	}
	if len(errs) > 0 {
		slices.SortFunc(errs, func(a, b gatewayapi.FieldError) int { return strings.Compare(a.Field, b.Field) })
		return Batch{}, errs, nil
	}

	workflow := BatchName(run.UID, batch.Key)
	index := make(map[string]int, len(batch.Steps))
	for i, step := range batch.Steps {
		if _, ok := index[step.Name]; ok {
			fail(fmt.Sprintf("steps.%d.name", i), "duplicate step name %q", step.Name)
			continue
		}
		index[step.Name] = i
	}
	for i, step := range batch.Steps {
		if !slices.Contains(nodes, step.Node) {
			fail(fmt.Sprintf("steps.%d.node_name", i), "workflow has no node %q. Its nodes are %s", step.Node, strings.Join(nodes, ", "))
		}
		inputs := make([]string, len(step.Inputs))
		for j, input := range step.Inputs {
			inputs[j] = input.Name
		}
		outputs := make([]string, len(step.Outputs))
		for j, output := range step.Outputs {
			outputs[j] = output.Name
		}
		errs = append(errs, duplicates(fmt.Sprintf("steps.%d.inputs", i), "input", inputs)...)
		errs = append(errs, duplicates(fmt.Sprintf("steps.%d.outputs", i), "output", outputs)...)
		j := slices.Index(outputs, agentzv1alpha1.StepTranscriptOutput)
		if j >= 0 && step.Kind == agentzv1alpha1.StepKindSubagent {
			fail(
				fmt.Sprintf("steps.%d.outputs.%d.name", i, j),
				"a sub-agent stores its transcript as output %q. Choose another name",
				agentzv1alpha1.StepTranscriptOutput,
			)
		}
		for j, dep := range step.DependsOn {
			if _, ok := index[dep]; !ok {
				fail(fmt.Sprintf("steps.%d.depends_on.%d", i, j), "no step %q in this batch", dep)
			}
		}
		for j := range step.Inputs {
			if step.Inputs[j].Sibling == nil {
				continue
			}
			if err := batch.readSibling(workflow, i, j, index); err != nil {
				fail(fmt.Sprintf("steps.%d.inputs.%d.from.step", i, j), "%s", err)
			}
		}
	}
	if name, ok := cycle(batch.Steps, index); ok {
		fail(fmt.Sprintf("steps.%d.depends_on", index[name]), "dependencies form a cycle through %s", name)
	}
	return batch, errs, nil
}

// runningNode is the one node the run reports Running.
func runningNode(run *agentzv1alpha1.WorkflowRun) (string, error) {
	var running []string
	for _, node := range run.Status.Nodes {
		if node.Phase == agentzv1alpha1.WorkflowRunNodePhaseRunning {
			running = append(running, node.Name)
		}
	}
	switch len(running) {
	case 1:
		return running[0], nil
	case 0:
		return "", errors.New("no node of the run is Running. Mark the node you are executing Running with set_workflowrun_status first")
	}
	return "", fmt.Errorf("nodes %s are all Running. Mark the node you are executing Running with set_workflowrun_status first", strings.Join(running, ", "))
}

// readSibling completes input j of step i, which reads a file of another step
// of the batch compiled as Workflow workflow, and makes step i depend on it.
func (b *Batch) readSibling(workflow string, i, j int, index map[string]int) error {
	step := &b.Steps[i]
	input := &step.Inputs[j]
	name := *input.Sibling.Step
	k, ok := index[name]
	switch {
	case !ok:
		return fmt.Errorf("no step %q in this batch", name)
	case k == i:
		return errors.New("a step cannot read its own files")
	}
	prefix := workflow + "/" + name
	input.File = File{Key: prefix + "/" + logFile, Type: gatewayapi.StepOutputTypeFile}
	if input.Sibling.Output != nil {
		output := *input.Sibling.Output
		outputs := b.Steps[k].Outputs
		if b.Steps[k].Kind == agentzv1alpha1.StepKindSubagent {
			outputs = slices.Concat(outputs, []gatewayapi.StepOutput{transcript})
		}
		o := slices.IndexFunc(outputs, func(out gatewayapi.StepOutput) bool { return out.Name == output })
		if o < 0 {
			return fmt.Errorf("step %s declares no output %q", name, output)
		}
		input.File = File{Key: outputKey(prefix, output), Type: outputs[o].Type}
	}
	if !slices.Contains(step.DependsOn, name) {
		step.DependsOn = append(slices.Clone(step.DependsOn), name)
	}
	return nil
}

func duplicates(field, kind string, names []string) []gatewayapi.FieldError {
	var errs []gatewayapi.FieldError
	for j, name := range names {
		if slices.Contains(names[:j], name) {
			errs = append(errs, gatewayapi.FieldError{
				Field:   fmt.Sprintf("%s.%d.name", field, j),
				Message: fmt.Sprintf("duplicate %s %q", kind, name),
			})
		}
	}
	return errs
}

func override[T any](field, given *T) {
	if given != nil {
		*field = *given
	}
}

// lookup reads back the definition of a step the run already submitted.
func lookup(wfs []wfv1.Workflow, id string) (Step, bool, error) {
	for i := range wfs {
		defs, err := definitions(&wfs[i])
		if err != nil {
			return Step{}, false, err
		}
		for _, def := range defs {
			if stepID(&wfs[i], def.Name) == id {
				return def, true, nil
			}
		}
	}
	return Step{}, false, nil
}

// definitions reads back the definitions of a batch's steps from their task
// parameters, the files of their templates and the batch's lineage.
func definitions(wf *wfv1.Workflow) ([]Step, error) {
	var retries map[string]string
	if lineage, ok := wf.Annotations[retryOfAnnotation]; ok {
		if err := json.Unmarshal([]byte(lineage), &retries); err != nil {
			return nil, fmt.Errorf("read lineage of batch %s: %w", wf.Name, err)
		}
	}
	tasks := wf.Spec.Templates[0].DAG.Tasks
	defs := make([]Step, len(tasks))
	for i, task := range tasks {
		param := func(name string) string { return task.Arguments.GetParameterByName(name).Value.String() }
		timeout, err := strconv.Atoi(param(agentzv1alpha1.StepParamTimeout))
		if err != nil {
			return nil, fmt.Errorf("read timeout of step %s: %w", stepID(wf, task.Name), err)
		}
		tmpl := wf.GetTemplateByName(task.Template)
		inputs := make([]Input, 0, len(tmpl.Inputs.Artifacts))
		for _, art := range tmpl.Inputs.Artifacts {
			// A sub-agent's skills come with its template.
			if !strings.HasPrefix(art.Plugin.Key, SkillsDir) {
				inputs = append(inputs, Input{Name: fileName(art), File: File{Key: art.Plugin.Key, Type: fileType(art)}})
			}
		}
		step := Step{
			Name:      task.Name,
			Node:      param(agentzv1alpha1.StepParamNode),
			Kind:      gatewayapi.StepKind(tmpl.Metadata.Labels[agentzv1alpha1.StepKindTaintKey]),
			DependsOn: append([]string{}, task.Dependencies...),
			Inputs:    inputs,
			Outputs:   []gatewayapi.StepOutput{},
			Timeout:   timeout,
			RetryOf:   retries[task.Name],
		}
		for _, art := range tmpl.Outputs.Artifacts {
			// Compile adds a sub-agent's transcript output itself.
			if step.Kind != agentzv1alpha1.StepKindSubagent || fileName(art) != agentzv1alpha1.StepTranscriptOutput {
				step.Outputs = append(step.Outputs, gatewayapi.StepOutput{Name: fileName(art), Type: fileType(art)})
			}
		}
		switch step.Kind {
		case agentzv1alpha1.StepKindScript:
			step.Script = gatewayapi.StepScript{
				Interpreter: param(agentzv1alpha1.StepParamInterpreter),
				Source:      param(agentzv1alpha1.StepParamSource),
			}
		case agentzv1alpha1.StepKindSubagent:
			step.Subagent = gatewayapi.StepSubagent{
				Prompt: param(agentzv1alpha1.StepParamPrompt),
				Model:  new(param(agentzv1alpha1.StepParamModel)),
			}
		}
		defs[i] = step
	}
	return defs, nil
}

// cycle returns a step on a dependency cycle, if there is one.
func cycle(steps []Step, index map[string]int) (string, bool) {
	const (
		visiting = 1
		done     = 2
	)
	state := make(map[string]int, len(steps))
	var visit func(name string) (string, bool)
	visit = func(name string) (string, bool) {
		state[name] = visiting
		for _, dep := range steps[index[name]].DependsOn {
			if _, ok := index[dep]; !ok {
				continue
			}
			switch state[dep] {
			case visiting:
				return dep, true
			case 0:
				if found, ok := visit(dep); ok {
					return found, true
				}
			}
		}
		state[name] = done
		return "", false
	}
	for _, step := range steps {
		if state[step.Name] == 0 {
			if found, ok := visit(step.Name); ok {
				return found, true
			}
		}
	}
	return "", false
}

const (
	specHashAnnotation  = "agentz.accuknox.com/spec-hash"
	requestAnnotation   = "agentz.accuknox.com/request-hash"
	batchKeyAnnotation  = "agentz.accuknox.com/batch-key"
	rationaleAnnotation = "agentz.accuknox.com/rationale"
	retryOfAnnotation   = "agentz.accuknox.com/retry-of"
	queueNameLabel      = "kueue.x-k8s.io/queue-name"
	entrypoint          = "steps"
)

// Compile turns a resolved batch into the Argo Workflow that runs it, named
// by BatchName. Each step runs a copy of the Agent's template for its kind on
// the run's environment, so a package edit never reaches a running run.
func Compile(run *agentzv1alpha1.WorkflowRun, tenant string, batch Batch, kinds *wfv1.WorkflowTemplate, audience string) (*wfv1.Workflow, error) {
	agent := run.Spec.AgentName
	name := BatchName(run.UID, batch.Key)
	steps, err := json.Marshal(batch.Steps)
	if err != nil {
		return nil, err
	}
	spec := sha256.Sum256(steps)
	annotations := map[string]string{
		specHashAnnotation:  hex.EncodeToString(spec[:]),
		requestAnnotation:   batch.Request,
		batchKeyAnnotation:  batch.Key,
		rationaleAnnotation: batch.Rationale,
	}

	tasks := make([]wfv1.DAGTask, len(batch.Steps))
	templates := make([]wfv1.Template, 1, len(batch.Steps)+1)
	retries := map[string]string{}
	for i, step := range batch.Steps {
		tmpl := kinds.GetTemplateByName(string(step.Kind)).DeepCopy()
		tmpl.Name = templatePrefix + step.Name
		for j := range tmpl.Volumes {
			if tmpl.Volumes[j].Name == agentzv1alpha1.EnvironmentVolume {
				tmpl.Volumes[j].Image.Reference = run.Status.Environment.Image
			}
		}
		addFiles(tmpl, step, name+"/"+step.Name, audience)
		templates = append(templates, *tmpl)
		param := func(name, value string) wfv1.Parameter {
			return wfv1.Parameter{Name: name, Value: wfv1.AnyStringPtr(value)}
		}
		params := []wfv1.Parameter{
			param(agentzv1alpha1.StepParamName, step.Name),
			param(agentzv1alpha1.StepParamNode, step.Node),
			param(agentzv1alpha1.StepParamTimeout, strconv.Itoa(step.Timeout)),
		}
		switch step.Kind {
		case agentzv1alpha1.StepKindScript:
			params = append(params,
				param(agentzv1alpha1.StepParamInterpreter, step.Script.Interpreter),
				param(agentzv1alpha1.StepParamSource, step.Script.Source))
		case agentzv1alpha1.StepKindSubagent:
			params = append(params,
				param(agentzv1alpha1.StepParamPrompt, step.Subagent.Prompt),
				param(agentzv1alpha1.StepParamModel, *step.Subagent.Model))
		}
		tasks[i] = wfv1.DAGTask{
			Name:         step.Name,
			Template:     tmpl.Name,
			Dependencies: step.DependsOn,
			Arguments:    wfv1.Arguments{Parameters: params},
		}
		if step.RetryOf != "" {
			retries[step.Name] = step.RetryOf
		}
	}
	if len(retries) > 0 {
		lineage, err := json.Marshal(retries)
		if err != nil {
			return nil, err
		}
		annotations[retryOfAnnotation] = string(lineage)
	}
	templates[0] = wfv1.Template{
		Name: entrypoint,
		DAG:  &wfv1.DAGTemplate{FailFast: new(false), Tasks: tasks},
	}

	return &wfv1.Workflow{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: run.Namespace,
			Labels: map[string]string{
				agentzv1alpha1.ArgoInstanceIDLabel: agentzv1alpha1.ArgoInstanceID,
				agentzv1alpha1.TenantNameLabel:     tenant,
				agentzv1alpha1.AgentLabel:          agent,
				agentzv1alpha1.WorkflowRunUIDLabel: string(run.UID),
			},
			Annotations: annotations,
			// Not blocking owner deletion: the gateway may not update WorkflowRun finalizers.
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: agentzv1alpha1.SchemeGroupVersion.String(),
				Kind:       "WorkflowRun",
				Name:       run.Name,
				UID:        run.UID,
				Controller: new(true),
			}},
		},
		Spec: wfv1.WorkflowSpec{
			Entrypoint: entrypoint,
			// Step containers get no Kubernetes credential. Only Argo's
			// executor containers get the executor's narrow token, and only
			// the artifact plugin gets a token of the verb-less worker account.
			ServiceAccountName:           agent + agentzv1alpha1.StepWorkerSuffix,
			AutomountServiceAccountToken: new(false),
			Executor: &wfv1.ExecutorConfig{
				ServiceAccountName: agentzv1alpha1.StepExecutorServiceAccount,
			},
			ImagePullSecrets: kinds.Spec.ImagePullSecrets,
			PodMetadata: &wfv1.Metadata{
				Labels: map[string]string{
					queueNameLabel:                     agent,
					agentzv1alpha1.TenantNameLabel:     tenant,
					agentzv1alpha1.AgentLabel:          agent,
					agentzv1alpha1.WorkspaceNameLabel:  run.Namespace,
					agentzv1alpha1.WorkflowRunUIDLabel: string(run.UID),
				},
			},
			Templates: templates,
		},
	}, nil
}

// sandboxModel resolves a sub-agent's model against the sandbox's models,
// which the Agent's subagent template lists.
func sandboxModel(tmpl *wfv1.Template, requested *string) (string, error) {
	param := tmpl.Inputs.GetParameterByName(agentzv1alpha1.StepParamModel)
	model := param.Default.String()
	if requested != nil {
		model = *requested
	}
	allowed := make([]string, len(param.Enum))
	for i, m := range param.Enum {
		allowed[i] = m.String()
	}
	if !slices.Contains(allowed, model) {
		return "", fmt.Errorf("the sandbox has no model %q. Choose one of %s", model, strings.Join(allowed, ", "))
	}
	return model, nil
}

// SameSubmission reports whether two batches have the same request or resolved steps.
func SameSubmission(a, b *wfv1.Workflow) bool {
	request := a.Annotations[requestAnnotation]
	if request != "" && request == b.Annotations[requestAnnotation] {
		return true
	}
	return a.Annotations[specHashAnnotation] == b.Annotations[specHashAnnotation]
}

// Resubmits reports whether req repeats the request that submitted wf. A
// batch submitted before requests were recorded matches no request.
func Resubmits(wf *wfv1.Workflow, req gatewayapi.SubmitStepsRequest) (bool, error) {
	request, err := requestHash(req)
	if err != nil {
		return false, err
	}
	return wf.Annotations[requestAnnotation] == request, nil
}

func requestHash(req gatewayapi.SubmitStepsRequest) (string, error) {
	raw, err := json.Marshal(req.Steps)
	if err != nil {
		return "", err
	}
	hash := sha256.Sum256(raw)
	return hex.EncodeToString(hash[:]), nil
}

// Submitted lists the ids of a batch's steps.
func Submitted(wf *wfv1.Workflow) gatewayapi.SubmitStepsResponse {
	tasks := wf.Spec.Templates[0].DAG.Tasks
	steps := make([]gatewayapi.SubmittedStep, len(tasks))
	for i, task := range tasks {
		steps[i] = gatewayapi.SubmittedStep{Id: stepID(wf, task.Name), Name: task.Name}
	}
	return gatewayapi.SubmitStepsResponse{BatchId: wf.Name, Steps: steps}
}

// stepID equals the Argo node name of the step's task.
func stepID(wf *wfv1.Workflow, task string) string {
	return wf.Name + "." + task
}

// OverQuota explains why Kueue could never admit a step of the batch, because
// it requests more than the Organisation's whole quota. It is empty when every
// step fits.
func OverQuota(batch Batch, queue *kueue.ClusterQueue) string {
	requests := corev1.ResourceList{
		corev1.ResourceCPU:    resource.MustParse(agentzv1alpha1.StepCPURequest),
		corev1.ResourceMemory: resource.MustParse(agentzv1alpha1.StepMemoryRequest),
		corev1.ResourcePods:   resource.MustParse("1"),
	}
	for _, step := range batch.Steps {
		flavors := []kueue.ResourceFlavorReference{
			agentzv1alpha1.StepComputeFlavor,
			kueue.ResourceFlavorReference(agentzv1alpha1.StepFlavorPrefix + string(step.Kind)),
		}
		for _, name := range slices.Sorted(maps.Keys(requests)) {
			request := requests[name]
			var capacity resource.Quantity
			for _, group := range queue.Spec.ResourceGroups {
				for _, flavor := range group.Flavors {
					if !slices.Contains(flavors, flavor.Name) {
						continue
					}
					for _, quota := range flavor.Resources {
						if quota.Name == name && quota.NominalQuota.Cmp(capacity) > 0 {
							capacity = quota.NominalQuota
						}
					}
				}
			}
			if request.Cmp(capacity) > 0 {
				return fmt.Sprintf("%s steps need %s %s each, but this Organisation's whole step quota allows %s. Ask an administrator to raise it",
					step.Kind, request.String(), name, capacity.String())
			}
		}
	}
	return ""
}
