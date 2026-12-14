package steps

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"

	wfv1 "github.com/argoproj/argo-workflows/v4/pkg/apis/workflow/v1alpha1"

	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
)

const (
	operationAnnotation = "agentz.accuknox.com/operation"
	planAnnotation      = "agentz.accuknox.com/plan"
	definitionPrefix    = "definition.agentz.accuknox.com/"
)

// A Component identifies requested attempts in a Workflow or supplies one request to Resolve.
type Component struct {
	Request    gatewayapi.SubmitStepsRequest
	Existing   *wfv1.Workflow
	Reused     bool
	FrozenPlan string

	operation string
	originals map[string]*Step
	after     map[string][]string
}

// Stamp persists the whole call's bindings with each component. Even the first
// successful Create must suffice to recover the remaining components.
func (c Component) Stamp(wf *wfv1.Workflow) {
	wf.Annotations[operationAnnotation] = c.operation
	wf.Annotations[planAnnotation] = c.FrozenPlan
	for _, def := range c.Request.Steps {
		wf.Annotations[definitionPrefix+*def.Name] = c.definitionHash(wf, def)
	}
}

func digest(value any) string {
	raw, _ := json.Marshal(value)
	hash := sha256.Sum256(raw)
	return hex.EncodeToString(hash[:])
}

// Attempts lists the step attempts the component's Workflow holds for its
// requested steps.
func (c Component) Attempts() []gatewayapi.SubmittedStep {
	attempts := make([]gatewayapi.SubmittedStep, 0, len(c.Request.Steps))
	for _, def := range c.Request.Steps {
		attempts = append(attempts, gatewayapi.SubmittedStep{
			Name:    *def.Name,
			Id:      stepID(c.Existing, *def.Name),
			BatchId: c.Existing.Name,
			Reused:  c.Reused,
		})
	}
	return attempts
}

// HasSubmission reports whether a Workflow of earlier belongs to operation.
func HasSubmission(earlier []wfv1.Workflow, operation string) bool {
	for i := range earlier {
		if earlier[i].Annotations[operationAnnotation] == operation {
			return true
		}
	}
	return false
}

// SameSubmission checks the result of an uncertain Create against the
// intended component and the frozen operation it belongs to.
func SameSubmission(existing, intended *wfv1.Workflow) bool {
	if existing.Name != intended.Name {
		return false
	}
	for _, key := range []string{operationAnnotation, planAnnotation, batchKeyAnnotation} {
		if intended.Annotations[key] == "" || existing.Annotations[key] != intended.Annotations[key] {
			return false
		}
	}
	return true
}

type submission struct {
	Hash     string            `json:"hash"`
	Bindings map[string]string `json:"bindings"`
}

type planner struct {
	submission
	replay bool
	byID   map[string]*gatewayapi.RunStep
	latest map[string]*gatewayapi.RunStep
	byName map[string]int
	steps  []gatewayapi.StepDefinition
	reuse  map[string]*wfv1.Workflow
	errs   fieldErrors
}

// Plan splits a call under the StepRun submission lock. Resolve and validate
// every new component before creating any of them.
func Plan(req gatewayapi.SubmitStepsRequest, earlier []wfv1.Workflow, plan string) ([]Component, []gatewayapi.FieldError, error) {
	p := planner{
		submission: submission{Hash: digest(req.Steps), Bindings: map[string]string{}},
		byID:       map[string]*gatewayapi.RunStep{},
		latest:     map[string]*gatewayapi.RunStep{},
		byName:     map[string]int{},
		steps:      slices.Clone(req.Steps),
		reuse:      map[string]*wfv1.Workflow{},
	}
	workflows := map[string]*wfv1.Workflow{}
	accepted := map[string]*wfv1.Workflow{}
	for i := range earlier {
		wf := &earlier[i]
		workflows[wf.Name] = wf
		if wf.Annotations[operationAnnotation] == req.BatchKey {
			accepted[wf.Annotations[batchKeyAnnotation]] = wf
			plan = wf.Annotations[planAnnotation]
		}
	}
	if plan != "" {
		var saved submission
		if err := json.Unmarshal([]byte(plan), &saved); err != nil {
			return nil, nil, fmt.Errorf("read plan of operation %s: %w", req.BatchKey, err)
		}
		if saved.Hash != p.Hash {
			p.errs.fail("batch_key", "batch_key %q was already submitted with different steps. Choose a new batch_key", req.BatchKey)
			return nil, p.errs, nil
		}
		p.submission, p.replay = saved, true
	}

	var originals map[string]*Step
	retrying := slices.ContainsFunc(p.steps, func(def gatewayapi.StepDefinition) bool {
		return def.RetryOf != nil || (def.Retry != nil && *def.Retry)
	})
	if retrying {
		originals = make(map[string]*Step)
	}
	history, err := readStatus(earlier, nil, nil, "", originals)
	if err != nil {
		return nil, nil, err
	}
	for i := range history.Steps {
		step := &history.Steps[i]
		p.byID[step.Id] = step
		if step.RetriedBy == nil {
			if p.latest[step.Name] != nil {
				return nil, nil, fmt.Errorf("step %q has multiple latest attempts", step.Name)
			}
			p.latest[step.Name] = step
		}
	}
	for name, id := range p.Bindings {
		if step := p.byID[id]; step == nil || step.Name != name {
			return nil, nil, fmt.Errorf("submission %q refers to missing attempt %s", req.BatchKey, id)
		}
	}
	for i := range p.steps {
		p.attempt(i, workflows)
	}
	if len(p.errs) != 0 {
		return nil, p.errs, nil
	}
	parts := p.components(req, accepted, originals)
	if len(p.errs) != 0 {
		return nil, p.errs, nil
	}
	return parts, nil, nil
}

// A missing binding on replay means the name was new at submission time.
func (p *planner) previous(name string) *gatewayapi.RunStep {
	if p.replay {
		return p.byID[p.Bindings[name]]
	}
	step := p.latest[name]
	if step != nil {
		p.Bindings[name] = step.Id
	}
	return step
}

func (p *planner) attempt(i int, workflows map[string]*wfv1.Workflow) {
	def := &p.steps[i]
	field := fmt.Sprintf("steps.%d.", i)
	retry := def.Retry != nil && *def.Retry
	if def.RetryOf != nil {
		prev := p.byID[*def.RetryOf]
		switch {
		case retry:
			p.errs.fail(field+"retry", "give either retry or retry_of")
			return
		case prev == nil:
			p.errs.fail(field+"retry_of", "no step %q in this run", *def.RetryOf)
			return
		case def.Name != nil && *def.Name != prev.Name:
			p.errs.fail(field+"name", "retry_of %q belongs to step %q", prev.Id, prev.Name)
			return
		}
		def.Name = &prev.Name
	}
	if def.Name == nil || *def.Name == "" {
		p.errs.fail(field+"name", "required unless retry_of names an earlier step")
		return
	}
	name := *def.Name
	if _, ok := p.byName[name]; ok {
		p.errs.fail(field+"name", "duplicate step name %q", name)
		return
	}
	p.byName[name] = i
	prev := p.previous(name)
	switch {
	case !retry && def.RetryOf == nil:
		if prev != nil {
			p.reuse[name] = workflows[prev.BatchId]
		}
	case prev == nil:
		p.errs.fail(field+"retry", "no step named %q to retry", name)
	case def.RetryOf != nil && *def.RetryOf != prev.Id:
		p.errs.fail(field+"retry_of", "stale predecessor for %q. The latest attempt is %s", name, prev.Id)
	case !Finished(prev.Status):
		p.errs.fail(field+"retry_of", "step %s is %s. Wait for it to finish before retrying", prev.Id, prev.Status)
	default:
		def.RetryOf = &prev.Id
	}
	def.Retry = nil
}

// In a joint retry, inherited edges follow the producers retried in the
// call. Explicit input IDs and all other inherited files stay pinned.
func (p *planner) inherit(i int) {
	def := &p.steps[i]
	prev := p.byID[*def.RetryOf]
	retried := func(name string) bool {
		j, ok := p.byName[name]
		return ok && j != i && p.steps[j].RetryOf != nil
	}
	if def.DependsOn == nil {
		var deps []string
		for _, name := range prev.DependsOn {
			if retried(name) {
				deps = append(deps, name)
			}
		}
		if len(deps) > 0 {
			def.DependsOn = &deps
		}
	}
	if prev.Inputs == nil {
		return
	}
	inputs := slices.Clone(*prev.Inputs)
	for j := range inputs {
		from := &inputs[j].From
		if from.StepId == nil {
			continue
		}
		producer := p.byID[*from.StepId]
		switch {
		case producer == nil:
			p.errs.fail(fmt.Sprintf("steps.%d.inputs.%d.from", i, j), "missing input attempt %q", *from.StepId)
		case retried(producer.Name):
			from.Step, from.StepId = &producer.Name, nil
		}
	}
	def.Inputs = &inputs
}

func (p *planner) bind(i int, join func(int, int)) []string {
	def := &p.steps[i]
	name := *def.Name
	dependency := func(producer, field string) *gatewayapi.RunStep {
		if j, ok := p.byName[producer]; ok {
			if p.reuse[name] == p.reuse[producer] {
				join(i, j)
				return nil
			}
			if p.reuse[producer] == nil {
				p.errs.fail(field, "step %q already exists. Retry it to use the new attempt of %q", name, producer)
				return nil
			}
		}
		step := p.previous(producer)
		switch {
		case step == nil:
			p.errs.fail(field, "no step named %q in this run", producer)
		case p.reuse[name] != nil && p.reuse[name].Name == step.BatchId:
			return step
		case step.Status != gatewayapi.StepStatusSucceeded:
			p.errs.fail(field, "step %s is %s. An earlier step must have succeeded first", step.Id, step.Status)
		}
		return step
	}
	switch {
	case def.Inputs != nil:
		def.Inputs = new(slices.Clone(*def.Inputs))
	case def.RetryOf != nil:
		p.inherit(i)
	}
	if def.Inputs != nil {
		for j := range *def.Inputs {
			from := &(*def.Inputs)[j].From
			if from.Step == nil {
				continue
			}
			field := fmt.Sprintf("steps.%d.inputs.%d.from", i, j)
			if from.StepId != nil || from.Upload != nil || (from.Output != nil) == (from.Log != nil && *from.Log) {
				p.errs.fail(field, "%s", errRef)
				continue
			}
			if step := dependency(*from.Step, field); step != nil {
				from.Step, from.StepId = nil, &step.Id
			}
		}
	}
	var after []string
	if def.DependsOn != nil {
		local := []string{}
		for j, dep := range *def.DependsOn {
			step := dependency(dep, fmt.Sprintf("steps.%d.depends_on.%d", i, j))
			if step == nil {
				local = append(local, dep)
				continue
			}
			after = append(after, step.Id)
		}
		def.DependsOn = &local
	}
	return after
}

func (p *planner) components(req gatewayapi.SubmitStepsRequest, accepted map[string]*wfv1.Workflow, originals map[string]*Step) []Component {
	parent := make([]int, len(p.steps))
	for i := range parent {
		parent[i] = i
	}
	root := func(i int) int {
		for parent[i] != i {
			i = parent[i]
		}
		return i
	}
	join := func(i, j int) { parent[root(i)] = root(j) }
	after := make(map[string][]string, len(p.steps))
	for i, def := range p.steps {
		after[*def.Name] = p.bind(i, join)
	}
	if len(p.errs) != 0 {
		return nil
	}

	var parts []Component
	group := map[int]int{}
	for i, def := range p.steps {
		r := root(i)
		if _, ok := group[r]; !ok {
			group[r] = len(parts)
			parts = append(parts, Component{
				Request:   gatewayapi.SubmitStepsRequest{Rationale: req.Rationale},
				Existing:  p.reuse[*def.Name],
				operation: req.BatchKey,
				originals: originals,
				Reused:    p.reuse[*def.Name] != nil,
				after:     after,
			})
		}
		part := &parts[group[r]]
		part.Request.Steps = append(part.Request.Steps, def)
	}
	raw, _ := json.Marshal(p.submission)
	plan := string(raw)
	for i := range parts {
		c := &parts[i]
		c.FrozenPlan = plan
		c.Request.BatchKey = req.BatchKey
		if len(parts) > 1 {
			hash := sha256.Sum256([]byte(fmt.Sprintf("%s\n%d", req.BatchKey, i)))
			c.Request.BatchKey = hex.EncodeToString(hash[:])
		}
		if c.Existing == nil {
			c.Existing = accepted[c.Request.BatchKey]
		}
		for _, def := range c.Request.Steps {
			name := *def.Name
			if c.Existing != nil {
				if c.Existing.Annotations[definitionPrefix+name] != c.definitionHash(c.Existing, def) {
					p.errs.fail(
						fmt.Sprintf("steps.%d.name", p.byName[name]),
						"step %q already exists with a different definition or inputs. Set retry or choose a new name",
						name,
					)
				}
				continue
			}
			latest := p.latest[name]
			if latest != nil && (def.RetryOf == nil || *def.RetryOf != latest.Id) {
				field := fmt.Sprintf("steps.%d.retry_of", p.byName[name])
				p.errs.fail(field, "step %q changed since submission. The latest attempt is %s", name, latest.Id)
			}
		}
	}
	return parts
}

// A sibling in the original batch may be referenced by name or exact ID
// when only its consumer is resubmitted.
func (c Component) definitionHash(wf *wfv1.Workflow, def gatewayapi.StepDefinition) string {
	if def.Inputs != nil {
		inputs := slices.Clone(*def.Inputs)
		for i := range inputs {
			from := &inputs[i].From
			if from.Step != nil {
				from.StepId, from.Step = new(stepID(wf, *from.Step)), nil
			}
		}
		def.Inputs = &inputs
	}
	if def.DependsOn != nil {
		deps := slices.Clone(c.after[*def.Name])
		for _, name := range *def.DependsOn {
			deps = append(deps, stepID(wf, name))
		}
		slices.Sort(deps)
		def.DependsOn = &deps
	}
	return digest(def)
}
