package steps

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	wfv1 "github.com/argoproj/argo-workflows/v4/pkg/apis/workflow/v1alpha1"

	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
)

func mustPlan(t *testing.T, req gatewayapi.SubmitStepsRequest, earlier ...wfv1.Workflow) []Component {
	t.Helper()
	parts, fields, err := Plan(req, earlier, "")
	if err != nil || len(fields) != 0 {
		t.Fatalf("Plan(%s) = %v, %v", req.BatchKey, fields, err)
	}
	return parts
}

func plannedWorkflow(t *testing.T, part Component, earlier ...wfv1.Workflow) *wfv1.Workflow {
	t.Helper()
	if part.Existing != nil {
		t.Fatalf("expected new component, got %s", part.Existing.Name)
	}
	b, fields := part.Resolve(testStepRun(), testRun(), []string{"collect", "report"}, earlier, testTemplates())
	if len(fields) != 0 {
		t.Fatal(fields)
	}
	wf := compile(b)
	part.Stamp(wf)
	return wf
}

func rejectPlan(t *testing.T, req gatewayapi.SubmitStepsRequest, field string, earlier ...wfv1.Workflow) {
	t.Helper()
	parts, fields, err := Plan(req, earlier, "")
	if err != nil || len(parts) > 0 || len(fields) == 0 || fields[0].Field != field {
		t.Fatalf("expected rejection at %s, got %d components, %v, %v", field, len(parts), fields, err)
	}
}

func retryRequest(key string, names ...string) gatewayapi.SubmitStepsRequest {
	req := request()
	req.BatchKey = key
	for _, name := range names {
		req.Steps = append(req.Steps, gatewayapi.StepDefinition{Name: &name, Retry: new(true)})
	}
	return req
}

func logInput(name string) gatewayapi.StepInput {
	return gatewayapi.StepInput{
		Name: "log",
		From: gatewayapi.ArtifactRef{Step: &name, Log: new(true)},
	}
}

func TestPlanComponents(t *testing.T) {
	t.Parallel()
	a := script("a", "collect")
	b := script("b", "collect", "a")
	c := withFiles(script("c", "report"), []gatewayapi.StepInput{logInput("b")})
	solo := script("solo", "collect")
	req := request(c, solo, a, b)
	parts := mustPlan(t, req)
	grouped := len(parts) == 2 &&
		reflect.DeepEqual(parts[0].Request.Steps, []gatewayapi.StepDefinition{c, a, b}) &&
		reflect.DeepEqual(parts[1].Request.Steps, []gatewayapi.StepDefinition{solo})
	if !grouped {
		t.Fatalf("unexpected grouping: %+v", parts)
	}
	pipeline := plannedWorkflow(t, parts[0])
	independent := plannedWorkflow(t, parts[1])
	if pipeline.Name == independent.Name {
		t.Fatal("components share an identity")
	}
	same := request(a, b, c)
	same.BatchKey = "other"
	got := mustPlan(t, same, *pipeline, *independent)
	if len(got) != 1 || got[0].Existing.Name != pipeline.Name {
		t.Fatal("reordered component did not reuse the original")
	}
	rejectPlan(t, request(a, a), "steps.1.name")
	rejectPlan(t, request(b), "steps.0.depends_on.0")
	rejectPlan(t, request(c), "steps.0.inputs.0.from")
	rejectPlan(t, request(script("unrelated", "collect")), "batch_key", *pipeline)
}

func TestPlanPartialReplayFreezesInputsAndRetries(t *testing.T) {
	t.Parallel()
	first := request(script("extract", "collect"))
	original := finished(plannedWorkflow(t, mustPlan(t, first)[0]))
	id := stepID(&original, original.Spec.Templates[0].DAG.Tasks[0].Name)
	pair := retryRequest("repair", "extract")
	pair.Steps = append(pair.Steps, script("independent", "collect"))
	parts := mustPlan(t, pair, original)
	repaired := finished(plannedWorkflow(t, parts[0], original))
	repairID := stepID(&repaired, repaired.Spec.Templates[0].DAG.Tasks[0].Name)
	next := retryRequest("again", "extract")
	last := finished(plannedWorkflow(t, mustPlan(t, next, original, repaired)[0], original, repaired))

	replayed := mustPlan(t, pair, last, original, repaired)
	unchanged := len(replayed) == 2 &&
		replayed[0].Existing.Name == repaired.Name &&
		replayed[1].Existing == nil &&
		reflect.DeepEqual(parts[1].Request, replayed[1].Request)
	if !unchanged {
		t.Fatalf("partial replay changed components: %+v", replayed)
	}
	if got := mustPlan(t, first, last, repaired, original); got[0].Existing.Name != original.Name {
		t.Fatal("original operation followed a later retry")
	}
	for _, stale := range []string{id, repairID} {
		req := request(gatewayapi.StepDefinition{RetryOf: &stale})
		req.BatchKey = "fork"
		rejectPlan(t, req, "steps.0.retry_of", last, original, repaired)
	}

	req := request(script("other", "collect"), withFiles(script("read", "report", "extract"), []gatewayapi.StepInput{logInput("extract")}))
	req.BatchKey = "follow-up"
	initial := mustPlan(t, req, original)
	partial := finished(plannedWorkflow(t, initial[0], original))
	history := []wfv1.Workflow{last, partial, original, repaired}
	resumed := mustPlan(t, req, history...)
	if resumed[0].Existing.Name != partial.Name || !reflect.DeepEqual(initial[1].Request, resumed[1].Request) {
		t.Fatal("the missing component changed after a producer retry")
	}
	read := plannedWorkflow(t, resumed[1], history...)
	step := status(t, slices.Concat(history, []wfv1.Workflow{*read}), nil, nil)
	for _, s := range step.Steps {
		if s.Name == "read" && len(s.DependsOn) == 0 && (*s.Inputs)[0].From.StepId != nil && *(*s.Inputs)[0].From.StepId == id {
			return
		}
	}
	t.Fatalf("read did not use original %s: %+v", id, step.Steps)
}

func TestPlanRetryPipeline(t *testing.T) {
	t.Parallel()
	req := request(script("extract", "collect"), withFiles(script("read", "report"), []gatewayapi.StepInput{logInput("extract")}))
	first := plannedWorkflow(t, mustPlan(t, req)[0])
	retry := retryRequest("redo", "read", "extract")
	rejectPlan(t, retry, "steps.0.retry_of", *first)
	first.Status.Phase = wfv1.WorkflowFailed
	repair := mustPlan(t, retry, *first)
	if len(repair) != 1 {
		t.Fatal("retry separated the consumer from its producer")
	}
	wf := plannedWorkflow(t, repair[0], *first)
	got := status(t, []wfv1.Workflow{*first, *wf}, nil, nil)
	for _, step := range got.Steps {
		if step.BatchId != wf.Name || step.Name != "read" {
			continue
		}
		lineage := step.RetryOf != nil &&
			*step.RetryOf == first.Name+".read" &&
			slices.Equal(step.DependsOn, []string{"extract"}) &&
			*(*step.Inputs)[0].From.StepId == wf.Name+".extract"
		if !lineage {
			t.Fatalf("retry lineage: %+v", step)
		}
		return
	}
	t.Fatal("missing read retry")
}

func TestPlanReuseRequiresSameBindings(t *testing.T) {
	t.Parallel()
	digest := strings.Repeat("a", 64)
	upload := []gatewayapi.StepInput{{Name: "file", From: gatewayapi.ArtifactRef{Upload: &digest}}}
	first := request(withFiles(script("extract", "collect"), upload))
	base := mustPlan(t, first)[0]
	if base.Request.BatchKey != first.BatchKey {
		t.Fatal("single batch key changed")
	}
	producer := finished(plannedWorkflow(t, base))
	first.BatchKey = "repeat"
	if mustPlan(t, first, producer)[0].Existing.Name != producer.Name {
		t.Fatal("identical upload was not reused")
	}
	digest = strings.Repeat("b", 64)
	rejectPlan(t, first, "steps.0.name", producer)

	read := request(withFiles(script("read", "report"), []gatewayapi.StepInput{logInput("extract")}))
	read.BatchKey = "read"
	consumer := finished(plannedWorkflow(t, mustPlan(t, read, producer)[0], producer))
	retry := retryRequest("replace", "extract")
	newer := finished(plannedWorkflow(t, mustPlan(t, retry, producer)[0], producer))
	if mustPlan(t, read, producer, newer, consumer)[0].Existing.Name != consumer.Name {
		t.Fatal("replay did not preserve the original attempt")
	}
	read.BatchKey = "new-read"
	rejectPlan(t, read, "steps.0.name", producer, newer, consumer)
	ref := &(*read.Steps[0].Inputs)[0].From
	if ref.Step == nil || ref.StepId != nil {
		t.Fatal("planner mutated the caller's input")
	}
	ref.Step, ref.StepId = nil, new(producer.Name+".extract")
	if mustPlan(t, read, producer, newer, consumer)[0].Existing.Name != consumer.Name {
		t.Fatal("explicit reference failed to reuse its original binding")
	}
}

func TestPlanUncertainCreate(t *testing.T) {
	t.Parallel()
	req := request(script("a", "collect"), script("b", "collect"))
	first := plannedWorkflow(t, mustPlan(t, req)[0])
	req.Rationale = "reworded"
	if !SameSubmission(first, plannedWorkflow(t, mustPlan(t, req)[0])) {
		t.Fatal("lost response should recover the original operation")
	}
	req.Steps[1].Script.Source = "echo changed"
	rejectPlan(t, req, "batch_key", *first)
	if SameSubmission(first, plannedWorkflow(t, mustPlan(t, req)[0])) {
		t.Fatal("matching first component masked changed remaining work")
	}
}

func TestPlanMissingRetryCannotFork(t *testing.T) {
	t.Parallel()
	req := request(script("a", "collect"))
	first := finished(plannedWorkflow(t, mustPlan(t, req)[0]))
	partial := request(script("b", "collect"), gatewayapi.StepDefinition{Name: new("a"), Retry: new(true)})
	partial.BatchKey = "partial"
	parts := mustPlan(t, partial, first)
	accepted := finished(plannedWorkflow(t, parts[0], first))
	next := retryRequest("other", "a")
	retried := finished(plannedWorkflow(t, mustPlan(t, next, first)[0], first))
	rejectPlan(t, partial, "steps.1.retry_of", accepted, first, retried)
}

func TestPlanRetryOf(t *testing.T) {
	t.Parallel()
	req := request(script("a", "collect"))
	first := finished(plannedWorkflow(t, mustPlan(t, req)[0]))
	id := stepID(&first, first.Spec.Templates[0].DAG.Tasks[0].Name)
	redo := request(gatewayapi.StepDefinition{RetryOf: &id})
	redo.BatchKey = "again"
	retried := finished(plannedWorkflow(t, mustPlan(t, redo, first)[0], first))
	got := mustPlan(t, redo, retried, first)[0].Existing
	if got == nil || got.Name != retried.Name {
		t.Fatal("explicit retry replay lost its receipt")
	}
	redo.BatchKey = "fork"
	redo.Steps[0].Name = new("b")
	rejectPlan(t, redo, "steps.0.name", first)
	redo.Steps[0].RetryOf = new("foreign.b")
	rejectPlan(t, redo, "steps.0.retry_of", first)
	rejectPlan(t, retryRequest("unknown", "absent"), "steps.0.retry", first)
}

func TestPlanReusedProducer(t *testing.T) {
	t.Parallel()
	producer := script("a", "collect")
	req := request(producer)
	first := plannedWorkflow(t, mustPlan(t, req)[0])
	more := request(producer, withFiles(script("b", "report"), []gatewayapi.StepInput{logInput("a")}), script("c", "report", "a"))
	more.BatchKey = "more"
	rejectPlan(t, more, "steps.1.inputs.0.from", *first)
	parts := mustPlan(t, more, finished(first))
	if len(parts) != 3 || parts[0].Existing == nil || parts[0].Existing.Name != first.Name {
		t.Fatalf("expected to reuse only the producer: %+v", parts)
	}
	b := finished(plannedWorkflow(t, parts[1], *first))
	c := finished(plannedWorkflow(t, parts[2], *first))
	later := retryRequest("again", "a")
	newer := finished(plannedWorkflow(t, mustPlan(t, later, *first)[0], *first))
	replay := mustPlan(t, more, *first, b, c, newer)
	for i, name := range []string{first.Name, b.Name, c.Name} {
		if replay[i].Existing == nil || replay[i].Existing.Name != name {
			t.Fatalf("replayed component %d did not return %s", i, name)
		}
	}
	after := request(script("c", "report", "a"))
	after.BatchKey = "renamed"
	rejectPlan(t, after, "steps.0.name", *first, c, newer)
}

func TestPlanJointRetryKeepsAfter(t *testing.T) {
	t.Parallel()
	req := request(script("a", "collect"), script("b", "report", "a"))
	first := finished(plannedWorkflow(t, mustPlan(t, req)[0]))
	both := retryRequest("both", "a", "b")
	parts := mustPlan(t, both, first)
	if len(parts) != 1 || !reflect.DeepEqual(parts[0].Request.Steps[1].DependsOn, &[]string{"a"}) {
		t.Fatal("joint retry lost its ordering constraint")
	}
	both.Steps[1].DependsOn = &[]string{}
	if len(mustPlan(t, both, first)) != 2 {
		t.Fatal("explicitly removed ordering constraint still grouped retries")
	}
}

func TestPlanReuseSubset(t *testing.T) {
	t.Parallel()
	a := script("a", "collect")
	b := withFiles(script("b", "report", "a"), []gatewayapi.StepInput{logInput("a")})
	req := request(a, b)
	original := plannedWorkflow(t, mustPlan(t, req)[0])
	for _, def := range req.Steps {
		subset := request(def)
		subset.BatchKey = "subset"
		got := mustPlan(t, subset, *original)[0].Attempts()
		if len(got) != 1 || !got[0].Reused || got[0].Id != original.Name+"."+*def.Name {
			t.Fatalf("reuse %s = %+v", *def.Name, got)
		}
	}
	subset := request(b)
	subset.BatchKey = "subset"
	ref := &(*b.Inputs)[0].From
	ref.StepId, ref.Step = new(original.Name+".a"), nil
	mustPlan(t, subset, *original)
	ref.StepId = new(original.Name + ".b")
	rejectPlan(t, subset, "steps.0.name", *original)
}
