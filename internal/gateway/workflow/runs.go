package workflow

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base32"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation/field"
	"k8s.io/client-go/util/retry"
	"k8s.io/utils/ptr"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"

	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	inputworkflow "github.com/accuknox/agentz/internal/workflow"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

const workflowRunDeletePoll = 200 * time.Millisecond

var (
	// ErrWorkflowRunTerminal reports an attempted update to a finished run.
	ErrWorkflowRunTerminal = errors.New("workflow run already has a terminal status")
	// ErrWorkflowRunNodeNotFound reports a node absent from the workflow graph.
	ErrWorkflowRunNodeNotFound = errors.New("workflow run node not found")
	// ErrWorkflowRunScopeMismatch reports a run outside the requested route scope.
	ErrWorkflowRunScopeMismatch = errors.New("workflow run does not match route scope")
)

// RunPhaseConflictError reports one invalid terminal phase transition.
type RunPhaseConflictError struct {
	Current agentzv1alpha1.WorkflowRunPhase
	Target  agentzv1alpha1.WorkflowRunPhase
}

// Error describes the rejected workflow run transition.
func (e *RunPhaseConflictError) Error() string {
	return fmt.Sprintf("workflow run phase %q cannot transition to %q", e.Current, e.Target)
}

// NodePhaseConflictError reports one invalid node phase transition.
type NodePhaseConflictError struct {
	Node    string
	Current agentzv1alpha1.WorkflowRunNodePhase
	Target  agentzv1alpha1.WorkflowRunNodePhase
}

// Error identifies the node and its rejected phase transition.
func (e *NodePhaseConflictError) Error() string {
	return fmt.Sprintf("workflow run node %q phase %q cannot transition to %q", e.Node, e.Current, e.Target)
}

// ValidateRunListFilters checks the filters that only apply to one trigger
// type. The API contract validates each filter alone.
func ValidateRunListFilters(params gatewayapi.ListWorkflowRunsParams) []gatewayapi.FieldError {
	var fields []gatewayapi.FieldError
	trigger := params.TriggerType
	if params.ScheduleName != nil && (trigger == nil || *trigger != gatewayapi.WorkflowRunTriggerTypeSchedule) {
		fields = append(fields, gatewayapi.FieldError{
			Field:   "schedule_name",
			Message: "requires trigger_type=Schedule",
		})
	}
	if params.WebhookApiKeyId != nil && (trigger == nil || *trigger != gatewayapi.WorkflowRunTriggerTypeWebhook) {
		fields = append(fields, gatewayapi.FieldError{
			Field:   "webhook_api_key_id",
			Message: "requires trigger_type=Webhook",
		})
	}
	return fields
}

// PatchRunStatus updates one running workflow run with a terminal phase.
// Only a succeeded scheduled run with a baseline to compare against can be
// quiet, so failures, first runs and runs someone started always reach their
// conversation.
func PatchRunStatus(ctx context.Context, k8sClient ctrlclient.Client, ns, agtName, wfName, runName string, req gatewayapi.PatchWorkflowRunStatusRequest, msg string) error {
	key := types.NamespacedName{Namespace: ns, Name: runName}
	phase := agentzv1alpha1.WorkflowRunPhase(req.Phase)

	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		current := &agentzv1alpha1.WorkflowRun{}
		if err := k8sClient.Get(ctx, key, current); err != nil {
			return err
		}
		if current.Spec.AgentName != agtName || current.Spec.WorkflowName != wfName {
			return ErrWorkflowRunScopeMismatch
		}
		compared := current.Spec.ScheduleRef != nil && current.Spec.Baseline != ""
		quiet := ptr.Deref(req.Quiet, false) && phase == agentzv1alpha1.WorkflowRunPhaseSucceeded && compared

		if current.Status.Phase.Terminal() {
			if current.Status.Phase != phase || current.Status.Message != msg || current.Status.Quiet != quiet {
				return ErrWorkflowRunTerminal
			}
			return nil
		}
		if current.Status.Phase != agentzv1alpha1.WorkflowRunPhaseRunning {
			return &RunPhaseConflictError{Current: current.Status.Phase, Target: phase}
		}

		patch := ctrlclient.MergeFromWithOptions(current.DeepCopy(), ctrlclient.MergeFromWithOptimisticLock{})
		now := metav1.Now()
		current.Status.Phase = phase
		current.Status.Message = msg
		current.Status.Observation = strings.TrimSpace(ptr.Deref(req.Observation, ""))
		current.Status.Quiet = quiet
		current.Status.CompletedAt = &now
		for i := range current.Status.Nodes {
			if current.Status.Nodes[i].Phase != agentzv1alpha1.WorkflowRunNodePhaseRunning {
				continue
			}
			current.Status.Nodes[i].Phase = agentzv1alpha1.WorkflowRunNodePhaseUnacked
			current.Status.Nodes[i].CompletedAt = &now
		}
		return k8sClient.Status().Patch(ctx, current, patch)
	})
}

// CancelRun fails one active workflow run as canceled, by userID when a person
// canceled it. Repeating it on a canceled run succeeds, so lost responses can
// be retried. A later run with the same name is not found.
func CancelRun(ctx context.Context, k8sClient ctrlclient.Client, run *agentzv1alpha1.WorkflowRun, userID, msg string) error {
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		current := &agentzv1alpha1.WorkflowRun{}
		err := k8sClient.Get(ctx, ctrlclient.ObjectKeyFromObject(run), current)
		if err != nil {
			return err
		}
		if current.UID != run.UID {
			return apierrors.NewNotFound(agentzv1alpha1.Resource("workflowruns"), run.Name)
		}
		if current.Status.Phase == agentzv1alpha1.WorkflowRunPhaseCanceled {
			*run = *current
			return nil
		}
		if current.Status.Phase.Terminal() {
			return ErrWorkflowRunTerminal
		}
		patch := ctrlclient.MergeFromWithOptions(current.DeepCopy(), ctrlclient.MergeFromWithOptimisticLock{})
		current.Status.Fail(current.Generation, agentzv1alpha1.WorkflowRunReasonCanceled, msg, metav1.Now())
		current.Status.CanceledBy = userID
		if err := k8sClient.Status().Patch(ctx, current, patch); err != nil {
			return err
		}
		*run = *current
		return nil
	})
}

// PatchRunNodeStatus updates one workflow run node phase.
func PatchRunNodeStatus(ctx context.Context, k8sClient ctrlclient.Client, ns, agtName, wfName, runName, nodeName string, req gatewayapi.PatchWorkflowRunNodeStatusRequest, msg string) error {
	key := types.NamespacedName{Namespace: ns, Name: runName}
	phase := agentzv1alpha1.WorkflowRunNodePhase(req.Phase)

	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		current := &agentzv1alpha1.WorkflowRun{}
		if err := k8sClient.Get(ctx, key, current); err != nil {
			return err
		}
		if current.Spec.AgentName != agtName || current.Spec.WorkflowName != wfName {
			return ErrWorkflowRunScopeMismatch
		}
		if current.Status.Phase.Terminal() {
			return ErrWorkflowRunTerminal
		}
		if current.Status.Phase != agentzv1alpha1.WorkflowRunPhaseRunning {
			return &RunPhaseConflictError{
				Current: current.Status.Phase,
				Target:  agentzv1alpha1.WorkflowRunPhaseRunning,
			}
		}

		patch := ctrlclient.MergeFromWithOptions(current.DeepCopy(), ctrlclient.MergeFromWithOptimisticLock{})
		target := slices.IndexFunc(current.Status.Nodes, func(node agentzv1alpha1.WorkflowRunNodeStatus) bool {
			return node.Name == nodeName
		})
		if target < 0 {
			if !slices.Contains(current.Spec.NodeNames, nodeName) {
				return ErrWorkflowRunNodeNotFound
			}
			target = len(current.Status.Nodes)
			current.Status.Nodes = append(current.Status.Nodes, agentzv1alpha1.WorkflowRunNodeStatus{Name: nodeName})
		}
		changed, err := applyNodeStatusPatch(current.Status.Nodes, target, phase, msg, metav1.Now())
		if err != nil || !changed {
			return err
		}
		return k8sClient.Status().Patch(ctx, current, patch)
	})
}

// applyNodeStatusPatch moves nodes[target] to phase in place and reports
// whether anything changed.
func applyNodeStatusPatch(nodes []agentzv1alpha1.WorkflowRunNodeStatus, target int, phase agentzv1alpha1.WorkflowRunNodePhase, msg string, now metav1.Time) (bool, error) {
	var changed bool
	if phase == agentzv1alpha1.WorkflowRunNodePhaseRunning {
		for i := range target {
			if nodes[i].Phase != agentzv1alpha1.WorkflowRunNodePhaseRunning {
				continue
			}
			nodes[i].Phase = agentzv1alpha1.WorkflowRunNodePhaseUnacked
			nodes[i].CompletedAt = &now
			changed = true
		}
	}

	node := &nodes[target]
	if node.Phase == phase && node.Message == msg {
		return changed, nil
	}

	// Nodes are stored in report order, and a node without a phase has not
	// been reported yet. A node reported after this one means the agent went
	// back, so any transition goes.
	if target == len(nodes)-1 {
		required := agentzv1alpha1.WorkflowRunNodePhaseRunning
		if phase == agentzv1alpha1.WorkflowRunNodePhaseSkipped || phase == agentzv1alpha1.WorkflowRunNodePhaseRunning {
			required = ""
		}
		if node.Phase != required {
			return false, &NodePhaseConflictError{Node: node.Name, Current: node.Phase, Target: phase}
		}
	}

	node.Phase = phase
	node.Message = msg
	node.CompletedAt = &now
	if phase == agentzv1alpha1.WorkflowRunNodePhaseRunning {
		node.StartedAt = &now
		node.CompletedAt = nil
	}
	return true, nil
}

// CreateScheduledRun creates one run from one workflow schedule. Repeating a
// non-empty key returns the run the first attempt created.
func CreateScheduledRun(ctx context.Context, k8sClient ctrlclient.Client, ns, agtName, wfName, schName, key string) (gatewayapi.WorkflowRunSummary, error) {
	schedule, err := getSchedule(ctx, k8sClient, ns, agtName, wfName, schName)
	if err != nil {
		return gatewayapi.WorkflowRunSummary{}, err
	}

	run := RequestedRun(schedule, key)
	existing := &agentzv1alpha1.WorkflowRun{}
	runKey := ctrlclient.ObjectKeyFromObject(run)
	// Look first: admission can refuse a repeated run once its workflow changed.
	err = k8sClient.Get(ctx, runKey, existing)
	if apierrors.IsNotFound(err) {
		summary, createErr := createRun(ctx, k8sClient, run)
		if !apierrors.IsAlreadyExists(createErr) {
			return summary, createErr
		}
		err = k8sClient.Get(ctx, runKey, existing)
	}
	if err != nil {
		return gatewayapi.WorkflowRunSummary{}, err
	}
	if !metav1.IsControlledBy(existing, schedule) {
		return gatewayapi.WorkflowRunSummary{}, apierrors.NewAlreadyExists(agentzv1alpha1.Resource("workflowrun"), run.Name)
	}
	return RunSummary(existing), nil
}

// CreateDirectRun creates a run that DirectRun built, or returns the one that
// already has its name. A non-empty continues names the failed run to continue.
func CreateDirectRun(ctx context.Context, k8sClient ctrlclient.Client, run *agentzv1alpha1.WorkflowRun, continues string) (gatewayapi.WorkflowRunSummary, error) {
	agent, workflow := run.Spec.AgentName, run.Spec.WorkflowName
	current, err := inputworkflow.ActiveDefinition(ctx, k8sClient, run.Namespace, agent, workflow)
	if err != nil {
		return gatewayapi.WorkflowRunSummary{}, err
	}
	owner := metav1.NewControllerRef(current, agentzv1alpha1.SchemeGroupVersion.WithKind("Workflow"))
	run.OwnerReferences = []metav1.OwnerReference{*owner}
	if continues != "" {
		if err := ContinueRun(ctx, k8sClient, run, continues); err != nil {
			return gatewayapi.WorkflowRunSummary{}, err
		}
	}
	summary, err := createRun(ctx, k8sClient, run)
	if !apierrors.IsAlreadyExists(err) {
		return summary, err
	}
	existing := &agentzv1alpha1.WorkflowRun{}
	if getErr := k8sClient.Get(ctx, ctrlclient.ObjectKeyFromObject(run), existing); getErr != nil {
		return gatewayapi.WorkflowRunSummary{}, getErr
	}
	if existing.Spec.AgentName != agent || existing.Spec.WorkflowName != workflow {
		return gatewayapi.WorkflowRunSummary{}, err
	}
	return RunSummary(existing), nil
}

// DirectRun builds a run outside any schedule, which its workflow does not own
// yet. apiKeyID names the webhook key that started it. Empty means a person
// started it. A non-empty key names the run, so a retry with the same key,
// inputs and timeout finds the run the first attempt created.
func DirectRun(ns, agtName, wfName string, inputs []byte, timeoutSeconds int32, apiKeyID, key string, delivery *agentzv1alpha1.WorkflowDelivery) *agentzv1alpha1.WorkflowRun {
	name := runName(wfName, rand.Text())
	if key != "" {
		name = keyedRunName(agtName, wfName, inputs, timeoutSeconds, key)
	}
	run := &agentzv1alpha1.WorkflowRun{
		TypeMeta: metav1.TypeMeta{
			APIVersion: agentzv1alpha1.SchemeGroupVersion.String(),
			Kind:       "WorkflowRun",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: ns,
		},
		Spec: agentzv1alpha1.WorkflowRunSpec{
			Delivery:       delivery,
			AgentName:      agtName,
			WorkflowName:   wfName,
			Inputs:         apiextensionsv1.JSON{Raw: inputs},
			TimeoutSeconds: timeoutSeconds,
		},
	}
	if apiKeyID != "" {
		run.Annotations = map[string]string{
			agentzv1alpha1.WorkflowRunAnnotationWebhookAPIKeyID: apiKeyID,
		}
	}
	return run
}

// ContinueRun makes run, which its workflow already owns, continue the failed
// run called name with the same inputs. Both must belong to one workflow and
// report to one conversation, so a run never reveals another chat's work.
//
// The failed run names its continuation, so only one can ever be created and two
// requests cannot both repeat its effects. That continuation can be continued
// however it ended short, or a canceled one would leave no way to go on.
func ContinueRun(ctx context.Context, reader ctrlclient.Reader, run *agentzv1alpha1.WorkflowRun, name string) error {
	reject := func(path, reason string) error {
		fields := field.ErrorList{field.Invalid(field.NewPath("spec", path), name, reason)}
		return apierrors.NewInvalid(run.GroupVersionKind().GroupKind(), run.Name, fields)
	}
	inputs := string(run.Spec.Inputs.Raw)
	if inputs != "" && inputs != "null" {
		return reject("inputs", "must be omitted, because a continued run keeps its inputs")
	}
	failed := &agentzv1alpha1.WorkflowRun{}
	err := reader.Get(ctx, ctrlclient.ObjectKey{Namespace: run.Namespace, Name: name}, failed)
	if ctrlclient.IgnoreNotFound(err) != nil {
		return err
	}
	owner := metav1.GetControllerOf(run)
	sameWorkflow := err == nil && owner != nil && failed.Spec.WorkflowUID == string(owner.UID) &&
		failed.Spec.AgentName == run.Spec.AgentName && failed.Spec.WorkflowName == run.Spec.WorkflowName
	from := ptr.Deref(failed.Spec.Delivery, agentzv1alpha1.WorkflowDelivery{})
	to := ptr.Deref(run.Spec.Delivery, agentzv1alpha1.WorkflowDelivery{})
	if !sameWorkflow || from.SessionID != to.SessionID || from.Generation != to.Generation {
		return reject("continue_run", "must name a run of this workflow that reported to this conversation")
	}
	earlier := failed.Annotations[agentzv1alpha1.WorkflowRunAnnotationContinues]
	ended := false
	switch failed.Status.Phase {
	case agentzv1alpha1.WorkflowRunPhaseFailed, agentzv1alpha1.WorkflowRunPhaseUnacked:
		ended = true
	case agentzv1alpha1.WorkflowRunPhaseCanceled:
		ended = earlier != ""
	}
	record := failed.Name
	if failed.Status.SessionID == "" {
		// It never started, so the work is still where the earlier run left it.
		record = earlier
	}
	if !ended || record == "" || !failed.DeletionTimestamp.IsZero() {
		return reject("continue_run", "must name a run that started and then failed")
	}
	sum := sha256.Sum256(fmt.Appendf(nil, "continue\n%s", failed.UID))
	run.Name = runName(run.Spec.WorkflowName, base32.StdEncoding.EncodeToString(sum[:]))
	run.Spec.Inputs = *failed.Spec.Inputs.DeepCopy()
	metav1.SetMetaDataAnnotation(&run.ObjectMeta, agentzv1alpha1.WorkflowRunAnnotationContinues, record)
	return nil
}

// RequestedRun builds a manual schedule run, scoped to this schedule incarnation.
func RequestedRun(schedule *agentzv1alpha1.WorkflowSchedule, key string) *agentzv1alpha1.WorkflowRun {
	sum := sha256.Sum256(fmt.Appendf(nil, "%s\n%s", schedule.UID, cmp.Or(key, rand.Text())))
	run := inputworkflow.ScheduledRun(schedule, runName(schedule.Name, base32.StdEncoding.EncodeToString(sum[:])))
	if key != "" {
		run.Annotations[agentzv1alpha1.WorkflowRunAnnotationKeyed] = "true"
	}
	return run
}

// KeyedRun returns the run an earlier start with the same key, inputs and
// timeout created, or nil. A retry gets that run even after its workflow
// changed, because the run already froze what it executes.
func KeyedRun(ctx context.Context, k8sClient ctrlclient.Client, ns, agtName, wfName string, inputs []byte, timeoutSeconds int32, key string) (*gatewayapi.WorkflowRunSummary, error) {
	run := &agentzv1alpha1.WorkflowRun{}
	name := keyedRunName(agtName, wfName, inputs, timeoutSeconds, key)
	err := k8sClient.Get(ctx, ctrlclient.ObjectKey{Namespace: ns, Name: name}, run)
	if apierrors.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if run.Spec.AgentName != agtName || run.Spec.WorkflowName != wfName {
		return nil, nil
	}
	summary := RunSummary(run)
	return &summary, nil
}

func keyedRunName(agtName, wfName string, inputs []byte, timeoutSeconds int32, key string) string {
	sum := sha256.Sum256(fmt.Appendf(nil, "%s\n%s\n%d\n%s", agtName, key, timeoutSeconds, inputs))
	return runName(wfName, base32.StdEncoding.EncodeToString(sum[:]))
}

// ListWebhookTriggers lists distinct webhook trigger rows for one agent.
func ListWebhookTriggers(ctx context.Context, k8sClient ctrlclient.Client, ns, agtName, wfName string, limit, offset int) ([]gatewayapi.WorkflowWebhookTrigger, int, error) {
	list := &agentzv1alpha1.WorkflowRunList{}
	if err := k8sClient.List(ctx, list, ctrlclient.InNamespace(ns)); err != nil {
		return nil, 0, err
	}

	itemsByKey := make(map[string]gatewayapi.WorkflowWebhookTrigger, len(list.Items))
	for i := range list.Items {
		run := &list.Items[i]
		if run.Spec.AgentName != agtName || wfName != "" && run.Spec.WorkflowName != wfName {
			continue
		}
		if run.Spec.ScheduleRef != nil {
			continue
		}

		apiKeyID := run.Annotations[agentzv1alpha1.WorkflowRunAnnotationWebhookAPIKeyID]
		if apiKeyID == "" {
			continue
		}

		item := gatewayapi.WorkflowWebhookTrigger{
			ApiKeyId:        apiKeyID,
			LastTriggeredAt: run.CreationTimestamp.Time,
			WorkflowName:    run.Spec.WorkflowName,
		}
		key := item.WorkflowName + "\x00" + item.ApiKeyId
		current, ok := itemsByKey[key]
		if ok && !item.LastTriggeredAt.After(current.LastTriggeredAt) {
			continue
		}
		itemsByKey[key] = item
	}

	items := make([]gatewayapi.WorkflowWebhookTrigger, 0, len(itemsByKey))
	for _, item := range itemsByKey {
		items = append(items, item)
	}

	slices.SortFunc(items, func(a, b gatewayapi.WorkflowWebhookTrigger) int {
		return cmp.Or(
			b.LastTriggeredAt.Compare(a.LastTriggeredAt),
			strings.Compare(a.WorkflowName, b.WorkflowName),
			strings.Compare(a.ApiKeyId, b.ApiKeyId),
		)
	})

	page, next := paginate(items, limit, offset)
	return page, next, nil
}

// ListRuns lists one page of a workflow's runs, newest first, without those
// whose delivery the caller may not see.
func ListRuns(ctx context.Context, k8sClient ctrlclient.Client, ns, agtName, wfName string, params gatewayapi.ListWorkflowRunsParams, limit, offset int, visible func(*agentzv1alpha1.WorkflowDelivery) bool) ([]*agentzv1alpha1.WorkflowRun, int, error) {
	list := &agentzv1alpha1.WorkflowRunList{}
	if err := k8sClient.List(ctx, list, ctrlclient.InNamespace(ns)); err != nil {
		return nil, 0, err
	}

	runs := make([]*agentzv1alpha1.WorkflowRun, 0, len(list.Items))
	for i := range list.Items {
		run := &list.Items[i]
		sameWorkflow := run.Spec.AgentName == agtName && run.Spec.WorkflowName == wfName
		if !sameWorkflow || !visible(run.Spec.Delivery) {
			continue
		}
		if params.Status != nil && string(*params.Status) != string(run.Status.Phase) {
			continue
		}
		if params.TriggerType != nil && *params.TriggerType != workflowRunTriggerType(run) {
			continue
		}
		schedule := run.Spec.ScheduleRef
		if params.ScheduleName != nil && (schedule == nil || schedule.Name != *params.ScheduleName) {
			continue
		}
		apiKeyID := run.Annotations[agentzv1alpha1.WorkflowRunAnnotationWebhookAPIKeyID]
		if params.WebhookApiKeyId != nil && apiKeyID != *params.WebhookApiKeyId {
			continue
		}
		runs = append(runs, run)
	}
	slices.SortFunc(runs, newestFirst)

	page, next := paginate(runs, limit, offset)
	return page, next, nil
}

// paginate returns one page of items and the offset of the next, 0 on the last.
func paginate[T any](items []T, limit, offset int) ([]T, int) {
	start := min(offset, len(items))
	end := min(start+limit, len(items))
	if end == len(items) {
		return items[start:end], 0
	}
	return items[start:end], end
}

// Key names a workflow across agents.
type Key struct {
	AgentName    string
	WorkflowName string
}

// LatestRuns returns the newest run of each workflow, for the agents in destinations.
// destinations maps each agent to its chat sessions, as in ListRuns.
func LatestRuns(ctx context.Context, k8sClient ctrlclient.Client, ns string, destinations map[string]map[string]int64) (map[Key]gatewayapi.WorkflowRunSummary, error) {
	list := &agentzv1alpha1.WorkflowRunList{}
	if err := k8sClient.List(ctx, list, ctrlclient.InNamespace(ns)); err != nil {
		return nil, err
	}
	latest := make(map[Key]*agentzv1alpha1.WorkflowRun)
	for i := range list.Items {
		run := &list.Items[i]
		sessions, ok := destinations[run.Spec.AgentName]
		if !ok || !Delivered(run.Spec.Delivery, sessions) {
			continue
		}
		key := Key{AgentName: run.Spec.AgentName, WorkflowName: run.Spec.WorkflowName}
		if newest := latest[key]; newest == nil || newestFirst(run, newest) < 0 {
			latest[key] = run
		}
	}
	runs := make(map[Key]gatewayapi.WorkflowRunSummary, len(latest))
	for key, run := range latest {
		runs[key] = RunSummary(run)
	}
	return runs, nil
}

// Delivered hides runs and schedules whose delivery chat session is gone or was replaced.
func Delivered(delivery *agentzv1alpha1.WorkflowDelivery, destinations map[string]int64) bool {
	if delivery == nil {
		return true
	}
	generation, ok := destinations[delivery.SessionID]
	return ok && generation == delivery.Generation
}

// newestFirst orders runs by creation, newest first, then by name.
func newestFirst(a, b *agentzv1alpha1.WorkflowRun) int {
	return cmp.Or(b.CreationTimestamp.Compare(a.CreationTimestamp.Time), strings.Compare(a.Name, b.Name))
}

// DeleteRun deletes one workflow run and waits until it is gone.
func DeleteRun(ctx context.Context, k8sClient ctrlclient.Client, run *agentzv1alpha1.WorkflowRun) error {
	err := k8sClient.Delete(ctx, run, ctrlclient.Preconditions{UID: &run.UID})
	if err != nil && !apierrors.IsNotFound(err) {
		return err
	}

	ticker := time.NewTicker(workflowRunDeletePoll)
	defer ticker.Stop()
	for {
		err := k8sClient.Get(ctx, ctrlclient.ObjectKeyFromObject(run), &agentzv1alpha1.WorkflowRun{})
		if apierrors.IsNotFound(err) {
			return nil
		}
		if err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}

func createRun(ctx context.Context, k8sClient ctrlclient.Client, run *agentzv1alpha1.WorkflowRun) (gatewayapi.WorkflowRunSummary, error) {
	if err := k8sClient.Create(ctx, run); err != nil {
		return gatewayapi.WorkflowRunSummary{}, err
	}
	if err := k8sClient.Get(ctx, ctrlclient.ObjectKeyFromObject(run), run); err != nil {
		return gatewayapi.WorkflowRunSummary{}, err
	}
	return RunSummary(run), nil
}

// RunSummary projects one run for lists.
func RunSummary(run *agentzv1alpha1.WorkflowRun) gatewayapi.WorkflowRunSummary {
	summary := gatewayapi.WorkflowRunSummary{
		Name:           run.Name,
		WorkflowName:   run.Spec.WorkflowName,
		TriggerType:    workflowRunTriggerType(run),
		StageCounts:    stageCounts(run),
		TimeoutSeconds: run.Spec.TimeoutSeconds,
		Status:         RunStatus(run.Status.Phase),
		Reason:         workflowRunReason(run),
		Message:        workflowRunMessage(run),
		CreatedAt:      run.CreationTimestamp.Time,
	}
	if run.Spec.Revision != "" {
		summary.Revision = &run.Spec.Revision
	}
	if run.Spec.ScheduleRef != nil {
		summary.ScheduleName = &run.Spec.ScheduleRef.Name
	}
	at, err := time.Parse(time.RFC3339, run.Annotations[agentzv1alpha1.WorkflowRunAnnotationScheduledFor])
	if err == nil {
		summary.ScheduledFor = &at
	}
	if run.Status.Quiet {
		summary.Quiet = new(true)
	}
	if keyID := run.Annotations[agentzv1alpha1.WorkflowRunAnnotationWebhookAPIKeyID]; keyID != "" {
		summary.WebhookApiKeyId = &keyID
	}
	if run.Status.StartedAt != nil {
		summary.StartedAt = &run.Status.StartedAt.Time
	}
	if run.Status.CompletedAt != nil {
		summary.CompletedAt = &run.Status.CompletedAt.Time
	}
	if run.Status.StartedAt != nil && run.Status.CompletedAt != nil {
		durationSeconds := int64(math.Ceil(run.Status.CompletedAt.Time.Sub(run.Status.StartedAt.Time).Seconds()))
		summary.DurationSeconds = &durationSeconds
	}
	return summary
}

// RunDetail projects an already authorized run without fetching a second snapshot.
func RunDetail(run *agentzv1alpha1.WorkflowRun) gatewayapi.WorkflowRunDetail {
	inputs := gatewayapi.JSONValue{}
	raw := run.Spec.Inputs.Raw
	if len(raw) == 0 {
		raw = []byte("null")
	}
	_ = inputs.UnmarshalJSON(raw)

	summary := RunSummary(run)
	detail := gatewayapi.WorkflowRunDetail{
		Name:            summary.Name,
		AgentName:       run.Spec.AgentName,
		WorkflowName:    summary.WorkflowName,
		TriggerType:     summary.TriggerType,
		StageCounts:     summary.StageCounts,
		Inputs:          &inputs,
		TimeoutSeconds:  summary.TimeoutSeconds,
		Status:          summary.Status,
		Reason:          summary.Reason,
		Message:         summary.Message,
		Quiet:           summary.Quiet,
		Revision:        summary.Revision,
		ScheduleName:    summary.ScheduleName,
		ScheduledFor:    summary.ScheduledFor,
		WebhookApiKeyId: summary.WebhookApiKeyId,
		CreatedAt:       summary.CreatedAt,
		StartedAt:       summary.StartedAt,
		CompletedAt:     summary.CompletedAt,
		DurationSeconds: summary.DurationSeconds,
		NodeStatuses:    make([]gatewayapi.WorkflowRunNodeStatus, 0, len(run.Status.Nodes)),
	}
	if run.Status.SessionID != "" {
		detail.SessionId = &run.Status.SessionID
	}
	if run.Status.Observation != "" {
		detail.Observation = &run.Status.Observation
	}
	if tokens := run.Status.OrchestratorTokens; tokens != nil && *tokens > 0 {
		detail.OrchestratorTokens = tokens
	}
	if run.Status.OrchestratorTokensPending(time.Now()) {
		detail.OrchestratorTokensPending = new(true)
	}
	if run.Status.CanceledBy != "" {
		detail.CanceledBy = &gatewayapi.ResourceActor{Id: run.Status.CanceledBy}
	}
	for _, node := range run.Status.Nodes {
		item := gatewayapi.WorkflowRunNodeStatus{
			Name:    node.Name,
			Phase:   gatewayapi.WorkflowRunNodePhase(node.Phase),
			Message: node.Message,
		}
		if node.StartedAt != nil {
			item.StartedAt = &node.StartedAt.Time
		}
		if node.CompletedAt != nil {
			item.CompletedAt = &node.CompletedAt.Time
		}
		detail.NodeStatuses = append(detail.NodeStatuses, item)
	}
	return detail
}

// RunStatus reports a run the controller has not seen yet as Pending.
func RunStatus(phase agentzv1alpha1.WorkflowRunPhase) gatewayapi.WorkflowRunStatus {
	if phase == agentzv1alpha1.WorkflowRunPhaseUnknown {
		return gatewayapi.WorkflowRunStatusPending
	}
	return gatewayapi.WorkflowRunStatus(phase)
}

// workflowRunReason trusts the Ready condition only once it agrees with the
// phase. The agent's terminal report lands before the controller's conditions.
func workflowRunReason(run *agentzv1alpha1.WorkflowRun) gatewayapi.WorkflowRunReason {
	terminal := run.Status.Phase.Terminal()
	ready := apimeta.FindStatusCondition(run.Status.Conditions, agentzv1alpha1.WorkflowRunConditionReady)
	if ready != nil && (ready.Status == metav1.ConditionTrue) == terminal {
		if reason, ok := runReasons[ready.Reason]; ok {
			return reason
		}
	}
	switch run.Status.Phase {
	case agentzv1alpha1.WorkflowRunPhaseSucceeded:
		return gatewayapi.WorkflowRunReasonSucceeded
	case agentzv1alpha1.WorkflowRunPhaseFailed:
		return gatewayapi.WorkflowRunReasonFailed
	case agentzv1alpha1.WorkflowRunPhaseCanceled:
		return gatewayapi.WorkflowRunReasonCanceled
	case agentzv1alpha1.WorkflowRunPhaseUnacked:
		return gatewayapi.WorkflowRunReasonUnacked
	}
	return gatewayapi.WorkflowRunReasonPending
}

// runReasons maps the WorkflowRun Ready condition's reasons to the API's.
var runReasons = map[string]gatewayapi.WorkflowRunReason{
	agentzv1alpha1.WorkflowRunReasonPending:        gatewayapi.WorkflowRunReasonPending,
	agentzv1alpha1.WorkflowRunReasonSessionRunning: gatewayapi.WorkflowRunReasonSessionRunning,
	agentzv1alpha1.WorkflowRunReasonSucceeded:      gatewayapi.WorkflowRunReasonSucceeded,
	agentzv1alpha1.WorkflowRunReasonFailed:         gatewayapi.WorkflowRunReasonFailed,
	agentzv1alpha1.WorkflowRunReasonUnacked:        gatewayapi.WorkflowRunReasonUnacked,
	agentzv1alpha1.WorkflowRunReasonCanceled:       gatewayapi.WorkflowRunReasonCanceled,
	agentzv1alpha1.WorkflowRunReasonTimedOut:       gatewayapi.WorkflowRunReasonTimedOut,
	agentzv1alpha1.WorkflowRunReasonGatewayError:   gatewayapi.WorkflowRunReasonGatewayError,
	agentzv1alpha1.WorkflowRunReasonSkipped:        gatewayapi.WorkflowRunReasonSkipped,
}

func workflowRunMessage(run *agentzv1alpha1.WorkflowRun) string {
	// The terminal message is the run's report or failure. The Ready condition
	// copies it only once the controller catches up.
	if run.Status.Phase.Terminal() {
		return cmp.Or(run.Status.Message, string(run.Status.Phase))
	}

	for _, node := range run.Status.Nodes {
		switch node.Phase {
		case agentzv1alpha1.WorkflowRunNodePhaseFailed:
			if node.Message != "" {
				return fmt.Sprintf("node %s failed: %s", node.Name, node.Message)
			}
			return fmt.Sprintf("node %s failed", node.Name)
		case agentzv1alpha1.WorkflowRunNodePhaseRunning:
			if node.Message != "" {
				return fmt.Sprintf("node %s running: %s", node.Name, node.Message)
			}
			return fmt.Sprintf("node %s running", node.Name)
		}
	}

	cond := apimeta.FindStatusCondition(run.Status.Conditions, agentzv1alpha1.WorkflowRunConditionProgressing)
	if cond != nil && cond.Message != "" {
		return cond.Message
	}
	if run.Status.Phase != agentzv1alpha1.WorkflowRunPhaseUnknown {
		return string(run.Status.Phase)
	}
	return agentzv1alpha1.WorkflowRunReasonPending
}

func workflowRunTriggerType(run *agentzv1alpha1.WorkflowRun) gatewayapi.WorkflowRunTriggerType {
	if _, evaluation := run.Labels[agentzv1alpha1.WorkflowRunLabelEvaluation]; evaluation {
		return gatewayapi.WorkflowRunTriggerTypeEvaluation
	}
	if run.Spec.ScheduleRef != nil {
		return gatewayapi.WorkflowRunTriggerTypeSchedule
	}
	if run.Annotations[agentzv1alpha1.WorkflowRunAnnotationWebhookAPIKeyID] != "" {
		return gatewayapi.WorkflowRunTriggerTypeWebhook
	}
	return gatewayapi.WorkflowRunTriggerTypeManual
}

// stageCounts counts the run's progress through the stages of its frozen
// workflow.
func stageCounts(run *agentzv1alpha1.WorkflowRun) gatewayapi.WorkflowRunStageCounts {
	counts := gatewayapi.WorkflowRunStageCounts{Total: int32(len(run.Spec.NodeNames))}
	for _, node := range run.Status.Nodes {
		switch node.Phase {
		case agentzv1alpha1.WorkflowRunNodePhaseRunning:
			counts.Running++
		case agentzv1alpha1.WorkflowRunNodePhaseSucceeded:
			counts.Succeeded++
		case agentzv1alpha1.WorkflowRunNodePhaseFailed:
			counts.Failed++
		case agentzv1alpha1.WorkflowRunNodePhaseSkipped:
			counts.Skipped++
		case agentzv1alpha1.WorkflowRunNodePhaseUnacked:
			counts.Unacked++
		case agentzv1alpha1.WorkflowRunNodePhaseCanceled:
			counts.Canceled++
		}
	}
	return counts
}

func getSchedule(ctx context.Context, k8sClient ctrlclient.Client, ns, agtName, wfName, schName string) (*agentzv1alpha1.WorkflowSchedule, error) {
	schedule := &agentzv1alpha1.WorkflowSchedule{}
	key := types.NamespacedName{Namespace: ns, Name: schName}
	if err := k8sClient.Get(ctx, key, schedule); err != nil {
		return nil, err
	}
	if schedule.Spec.AgentName != agtName || schedule.Spec.WorkflowName != wfName {
		return nil, ErrWorkflowRunScopeMismatch
	}
	return schedule, nil
}

// runName names a run after prefix and the start of a base32 suffix.
func runName(prefix, suffix string) string {
	return prefix + "-" + strings.ToLower(suffix[:10])
}
