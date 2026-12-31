// Package steps compiles step batches into Argo Workflows and
// derives step status from Argo and Kueue.
package steps

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	wfv1 "github.com/argoproj/argo-workflows/v4/pkg/apis/workflow/v1alpha1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	resourcehelper "k8s.io/component-helpers/resource"
	kueue "sigs.k8s.io/kueue/apis/kueue/v1beta2"

	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/resources"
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
	Sibling *gatewayapi.ArtifactRef
}

// Batch is a validated batch of steps.
type Batch struct {
	Key       string
	Rationale string
	Steps     []Step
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

// Resolve fills in retry defaults and validates the component against its
// run and the Agent's current templates. Plan has bound every dependency.
func (c Component) Resolve(run *agentzv1alpha1.StepRun, parent *agentzv1alpha1.WorkflowRun, nodes []string, earlier []wfv1.Workflow, kinds *wfv1.WorkflowTemplate) (Batch, []gatewayapi.FieldError) {
	req := c.Request
	index := make(map[string]int, len(req.Steps))
	var errs fieldErrors
	batch := Batch{
		Key:       req.BatchKey,
		Rationale: req.Rationale,
		Steps:     make([]Step, len(req.Steps)),
	}
	var running string
	var runningErr error
	if parent != nil {
		running, runningErr = runningNode(parent)
	}
	nodeless := false
	for i, def := range req.Steps {
		step := &batch.Steps[i]
		if def.RetryOf != nil {
			*step = *c.originals[*def.RetryOf]
			step.DependsOn = nil
			step.RetryOf = *def.RetryOf
		}
		step.Name = *def.Name
		index[step.Name] = i
		step.Node = running
		override(&step.Node, def.NodeName)
		if parent != nil && step.Node == "" && !nodeless {
			errs.fail(fmt.Sprintf("steps.%d.node_name", i), "%s", runningErr)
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
					step.Inputs = append(step.Inputs, Input{Name: input.Name, Sibling: &input.From})
					continue
				}
				file, err := Locate(input.From, earlier)
				if err == nil && input.From.StepId != nil && !succeeded(earlier, *input.From.StepId) {
					err = fmt.Errorf("step %s has not succeeded", *input.From.StepId)
				}
				if err != nil {
					errs.fail(fmt.Sprintf("steps.%d.inputs.%d.from", i, j), "%s", err)
					continue
				}
				step.Inputs = append(step.Inputs, Input{Name: input.Name, File: file})
			}
		}
		// A redo that changes the kind drops the copied definition of the old one.
		if def.Script != nil && step.Kind != agentzv1alpha1.StepKindScript {
			errs.fail(fmt.Sprintf("steps.%d.script", i), "a %s step takes no script", step.Kind)
		}
		if def.Subagent != nil && step.Kind != agentzv1alpha1.StepKindSubagent {
			errs.fail(fmt.Sprintf("steps.%d.subagent", i), "a %s step takes no subagent", step.Kind)
		}
		if step.Kind != agentzv1alpha1.StepKindScript {
			step.Script = gatewayapi.StepScript{}
		}
		if step.Kind != agentzv1alpha1.StepKindSubagent {
			step.Subagent = gatewayapi.StepSubagent{}
		}
		required := map[string]bool{
			"kind":            step.Kind == "",
			"timeout_seconds": step.Timeout == 0,
			"script":          step.Kind == agentzv1alpha1.StepKindScript && step.Script.Source == "",
			"subagent":        step.Kind == agentzv1alpha1.StepKindSubagent && step.Subagent.Prompt == "",
		}
		for field, missing := range required {
			if missing {
				errs.fail(fmt.Sprintf("steps.%d.%s", i, field), "required for a new step")
			}
		}
		tmpl := kinds.GetTemplateByName(string(step.Kind))
		switch {
		case step.Kind != "" && tmpl == nil:
			errs.fail(fmt.Sprintf("steps.%d.kind", i), "the Agent cannot run %s steps yet. Retry shortly", step.Kind)
		case step.Kind == agentzv1alpha1.StepKindSubagent:
			model, err := sandboxModel(tmpl, step.Subagent.Model)
			if err != nil {
				errs.fail(fmt.Sprintf("steps.%d.subagent.model", i), "%s", err)
			}
			step.Subagent.Model = &model
		}
	}
	if len(errs) > 0 {
		slices.SortFunc(errs, func(a, b gatewayapi.FieldError) int { return strings.Compare(a.Field, b.Field) })
		return Batch{}, errs
	}

	workflow := BatchName(run.UID, batch.Key)
	for i, step := range batch.Steps {
		switch {
		case parent == nil && step.Node != "":
			errs.fail(fmt.Sprintf("steps.%d.node_name", i), "only a saved workflow has nodes")
		case parent != nil && !slices.Contains(nodes, step.Node):
			known := strings.Join(nodes, ", ")
			errs.fail(fmt.Sprintf("steps.%d.node_name", i), "workflow has no node %q. Its nodes are %s", step.Node, known)
		}
		inputs := make([]string, len(step.Inputs))
		for j, input := range step.Inputs {
			inputs[j] = input.Name
		}
		outputs := make([]string, len(step.Outputs))
		for j, output := range step.Outputs {
			outputs[j] = output.Name
			switch output.Name {
			case "result", "result.json", "tokens.json", "log":
				errs.fail(fmt.Sprintf("steps.%d.outputs.%d.name", i, j), "%q is reserved for step results and logs", output.Name)
			}
		}
		errs.duplicates(fmt.Sprintf("steps.%d.inputs", i), "input", inputs)
		errs.duplicates(fmt.Sprintf("steps.%d.outputs", i), "output", outputs)
		j := slices.Index(outputs, agentzv1alpha1.StepTranscriptOutput)
		if j >= 0 && step.Kind == agentzv1alpha1.StepKindSubagent {
			errs.fail(
				fmt.Sprintf("steps.%d.outputs.%d.name", i, j),
				"a sub-agent stores its transcript as output %q. Choose another name",
				agentzv1alpha1.StepTranscriptOutput,
			)
		}
		for j := range step.Inputs {
			if step.Inputs[j].Sibling == nil {
				continue
			}
			if err := batch.readSibling(workflow, i, j, index); err != nil {
				errs.fail(fmt.Sprintf("steps.%d.inputs.%d.from.step", i, j), "%s", err)
			}
		}
	}
	if name, ok := cycle(batch.Steps, index); ok {
		errs.fail(fmt.Sprintf("steps.%d.depends_on", index[name]), "dependencies form a cycle through %s", name)
	}
	return batch, errs
}

// runningNode is the one node the run reports Running.
func runningNode(run *agentzv1alpha1.WorkflowRun) (string, error) {
	var running []string
	for _, node := range run.Status.Nodes {
		if node.Phase == agentzv1alpha1.WorkflowRunNodePhaseRunning {
			running = append(running, node.Name)
		}
	}
	const mark = "Mark the node you are executing Running with set_workflowrun_status first"
	switch len(running) {
	case 1:
		return running[0], nil
	case 0:
		return "", errors.New("no node of the run is Running. " + mark)
	}
	return "", fmt.Errorf("nodes %s are all Running. %s", strings.Join(running, ", "), mark)
}

// readSibling completes input j of step i, which reads a file of another step
// of the batch compiled as Workflow workflow, and makes step i depend on it.
func (b *Batch) readSibling(workflow string, i, j int, index map[string]int) error {
	step := &b.Steps[i]
	input := &step.Inputs[j]
	name := *input.Sibling.Step
	k := index[name]
	if k == i {
		return errors.New("a step cannot read its own files")
	}
	prefix := workflow + "/" + name
	input.File = File{Key: prefix + "/" + logFile, Type: gatewayapi.StepOutputTypeFile}
	if input.Sibling.Output != nil {
		output := *input.Sibling.Output
		outputs := b.Steps[k].files()
		o := slices.IndexFunc(outputs, func(out gatewayapi.StepOutput) bool { return out.Name == output })
		if o < 0 {
			return fmt.Errorf("step %s declares no output %q", name, output)
		}
		input.File = File{Key: outputKey(prefix, output), Type: outputs[o].Type}
	}
	if !slices.Contains(step.DependsOn, name) {
		step.DependsOn = append(step.DependsOn, name)
	}
	return nil
}

type fieldErrors []gatewayapi.FieldError

func (e *fieldErrors) fail(field, format string, args ...any) {
	*e = append(*e, gatewayapi.FieldError{Field: field, Message: fmt.Sprintf(format, args...)})
}

func (e *fieldErrors) duplicates(field, kind string, names []string) {
	for j, name := range names {
		if slices.Contains(names[:j], name) {
			e.fail(fmt.Sprintf("%s.%d.name", field, j), "duplicate %s %q", kind, name)
		}
	}
}

func override[T any](field, given *T) {
	if given != nil {
		*field = *given
	}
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
			if art.Name == resultParam {
				continue
			}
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
	batchKeyAnnotation  = "agentz.accuknox.com/batch-key"
	rationaleAnnotation = "agentz.accuknox.com/rationale"
	retryOfAnnotation   = "agentz.accuknox.com/retry-of"
	queueNameLabel      = "kueue.x-k8s.io/queue-name"
	entrypoint          = "steps"
)

// Compile turns a resolved batch into the Argo Workflow that runs it, named
// by BatchName. Each step runs a copy of the Agent's template for its kind on
// the run's environment, so a package edit never reaches a running run. The
// Workflow is held: suspended, and assigned to no Argo controller.
func Compile(run *agentzv1alpha1.StepRun, tenant string, batch Batch, kinds *wfv1.WorkflowTemplate, audience string) *wfv1.Workflow {
	agent := run.Spec.AgentName
	worker := agent + agentzv1alpha1.ChatWorkerSuffix
	if owner := metav1.GetControllerOf(run); owner != nil && owner.Kind == "WorkflowRun" {
		worker = agent + agentzv1alpha1.StepWorkerSuffix
	}
	name := BatchName(run.UID, batch.Key)
	annotations := map[string]string{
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
			switch tmpl.Volumes[j].Name {
			case agentzv1alpha1.StepConfigVolume:
				tmpl.Volumes[j].ConfigMap.Name = worker
			case agentzv1alpha1.EnvironmentVolume:
				tmpl.Volumes[j].Image.Reference = run.Spec.Environment.Image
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
		lineage, _ := json.Marshal(retries)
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
				agentzv1alpha1.TenantNameLabel: tenant,
				agentzv1alpha1.AgentLabel:      agent,
				agentzv1alpha1.StepRunUIDLabel: string(run.UID),
			},
			Annotations: annotations,
			// Not blocking owner deletion: the gateway may not update StepRun finalizers.
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: agentzv1alpha1.SchemeGroupVersion.String(),
				Kind:       "StepRun",
				Name:       run.Name,
				UID:        run.UID,
				Controller: new(true),
			}},
		},
		Spec: wfv1.WorkflowSpec{
			Suspend:    new(true),
			Entrypoint: entrypoint,
			// Step containers get no Kubernetes credential. Only Argo's
			// executor containers get the executor's narrow token, and only
			// the artifact plugin gets a token of the verb-less worker account.
			ServiceAccountName:           worker,
			AutomountServiceAccountToken: new(false),
			Executor: &wfv1.ExecutorConfig{
				ServiceAccountName: agentzv1alpha1.StepExecutorServiceAccount,
			},
			ImagePullSecrets: kinds.Spec.ImagePullSecrets,
			PodMetadata: &wfv1.Metadata{
				Labels: map[string]string{
					queueNameLabel:                    agent,
					agentzv1alpha1.TenantNameLabel:    tenant,
					agentzv1alpha1.AgentLabel:         agent,
					agentzv1alpha1.WorkspaceNameLabel: run.Namespace,
					agentzv1alpha1.StepRunUIDLabel:    string(run.UID),
				},
			},
			Templates: templates,
		},
	}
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

// stepID equals the Argo node name of the step's task.
func stepID(wf *wfv1.Workflow, task string) string {
	return wf.Name + "." + task
}

// OverQuota explains why Kueue could never admit a step of the batch, because
// its kind's pod in kinds requests more than the Organisation's whole quota. It
// is empty when every step fits.
func OverQuota(batch Batch, kinds *wfv1.WorkflowTemplate, queue *kueue.ClusterQueue) string {
	for _, step := range batch.Steps {
		template := kinds.GetTemplateByName(string(step.Kind))
		pod := &corev1.Pod{
			Spec: corev1.PodSpec{Containers: []corev1.Container{template.Script.Container}},
		}
		for _, init := range template.InitContainers {
			pod.Spec.InitContainers = append(pod.Spec.InitContainers, init.Container)
		}
		cause := overQuota(fmt.Sprintf("step %q", step.Name), string(step.Kind), podRequests(pod), queue)
		if cause != "" {
			return cause
		}
	}
	return ""
}

const thisStep = "this step"

// Inadmissible explains why Kueue can never admit a step's pod.
func Inadmissible(pod *corev1.Pod, queue *kueue.ClusterQueue) string {
	requests := podRequests(pod)
	cause := overQuota(thisStep, pod.Labels[agentzv1alpha1.StepKindTaintKey], requests, queue)
	if cause != "" {
		return cause
	}
	return fmt.Sprintf(
		"The organization's step limits do not allow this step. Requested %s and %s. Ask an administrator to check them.",
		resources.Amount(corev1.ResourceCPU, requests),
		resources.Amount(corev1.ResourceMemory, requests),
	)
}

// Unschedulable explains why no node takes a step's pod, or returns "" when the
// scheduler has not said so.
func Unschedulable(pod *corev1.Pod) string {
	return resources.Unschedulable(thisStep, pod, podRequests(pod))
}

func podRequests(pod *corev1.Pod) corev1.ResourceList {
	return resourcehelper.PodRequests(pod, resourcehelper.PodResourcesOptions{})
}

func overQuota(subject, kind string, requests corev1.ResourceList, queue *kueue.ClusterQueue) string {
	quota := func(name corev1.ResourceName) (total resource.Quantity) {
		for _, group := range queue.Spec.ResourceGroups {
			for _, flavor := range group.Flavors {
				shared := flavor.Name == agentzv1alpha1.StepComputeFlavor
				if !shared && string(flavor.Name) != agentzv1alpha1.StepFlavorPrefix+kind {
					continue
				}
				for _, limit := range flavor.Resources {
					if limit.Name == name && limit.NominalQuota.Cmp(total) > 0 {
						total = limit.NominalQuota
					}
				}
			}
		}
		return total
	}
	if pods := quota(corev1.ResourcePods); pods.IsZero() {
		if kind == string(agentzv1alpha1.StepKindSubagent) {
			kind = "sub-agent"
		}
		return fmt.Sprintf("This organization does not allow %s steps. Ask an administrator to raise the limit.", kind)
	}
	limits := corev1.ResourceList{}
	var short []corev1.ResourceName
	var amounts []string
	for _, name := range []corev1.ResourceName{corev1.ResourceCPU, corev1.ResourceMemory} {
		limits[name] = quota(name)
		if request := requests[name]; request.Cmp(limits[name]) > 0 {
			short = append(short, name)
			amounts = append(amounts, resources.Amount(name, limits))
		}
	}
	if len(short) == 0 {
		return ""
	}
	return fmt.Sprintf(
		"%s All steps together can use %s. Ask an administrator to raise the limit.",
		resources.Insufficient(subject, requests, short...),
		strings.Join(amounts, " and "),
	)
}

// Worker chat batches retain their dispatch and participant after the turn advances.
const (
	InputAnnotation    = "agentz.accuknox.com/step-input"
	AuthorAnnotation   = "agentz.accuknox.com/step-author"
	DispatchAnnotation = "agentz.accuknox.com/step-dispatch"
)
