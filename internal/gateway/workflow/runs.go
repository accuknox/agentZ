package workflow

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/big"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/client-go/util/retry"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"

	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	inputworkflow "github.com/accuknox/agentz/internal/workflow"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

const (
	workflowRunNameAlphabet  = "abcdefghijklmnopqrstuvwxyz0123456789"
	workflowRunNameSuffixLen = 10
	workflowRunDeletePoll    = 200 * time.Millisecond
)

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
	return fmt.Sprintf(
		"workflow run phase %q cannot transition to %q",
		e.Current,
		e.Target,
	)
}

// NodePhaseConflictError reports one invalid node phase transition.
type NodePhaseConflictError struct {
	Node    string
	Current agentzv1alpha1.WorkflowRunNodePhase
	Target  agentzv1alpha1.WorkflowRunNodePhase
}

// Error identifies the node and its rejected phase transition.
func (e *NodePhaseConflictError) Error() string {
	return fmt.Sprintf(
		"workflow run node %q phase %q cannot transition to %q",
		e.Node,
		e.Current,
		e.Target,
	)
}

// ValidateRunStatusMessage validates one terminal status message.
func ValidateRunStatusMessage(message string) []gatewayapi.FieldError {
	if len(message) <= 4096 {
		return nil
	}

	return []gatewayapi.FieldError{{
		Field:   "message",
		Message: "must be 4096 characters or fewer",
	}}
}

// ValidateRunTerminalPhase validates a terminal WorkflowRun patch phase.
func ValidateRunTerminalPhase(phase gatewayapi.WorkflowRunTerminalPhase) []gatewayapi.FieldError {
	switch phase {
	case gatewayapi.WorkflowRunTerminalPhaseSucceeded,
		gatewayapi.WorkflowRunTerminalPhaseFailed:
		return nil
	default:
		return []gatewayapi.FieldError{{
			Field:   "phase",
			Message: "must be Succeeded or Failed",
		}}
	}
}

// ValidateRunNodePatchPhase validates one node status patch phase.
func ValidateRunNodePatchPhase(phase gatewayapi.WorkflowRunNodePatchPhase) []gatewayapi.FieldError {
	switch phase {
	case gatewayapi.WorkflowRunNodePatchPhaseRunning,
		gatewayapi.WorkflowRunNodePatchPhaseSucceeded,
		gatewayapi.WorkflowRunNodePatchPhaseFailed,
		gatewayapi.WorkflowRunNodePatchPhaseSkipped:
		return nil
	default:
		return []gatewayapi.FieldError{{
			Field:   "phase",
			Message: "must be Running, Succeeded, Failed, or Skipped",
		}}
	}
}

// ValidateRunName validates one workflow run resource name.
func ValidateRunName(name string) []gatewayapi.FieldError {
	name = strings.TrimSpace(name)
	if name == "" {
		return []gatewayapi.FieldError{{
			Field:   "runName",
			Message: "required",
		}}
	}
	if errs := validation.IsDNS1123Subdomain(name); len(errs) > 0 {
		return []gatewayapi.FieldError{{
			Field:   "runName",
			Message: "must be a valid DNS subdomain",
		}}
	}
	return nil
}

// ValidateRunListStatus validates one workflow run phase filter.
func ValidateRunListStatus(status *gatewayapi.WorkflowRunStatus) []gatewayapi.FieldError {
	if status == nil {
		return nil
	}

	switch *status {
	case gatewayapi.WorkflowRunStatusPending,
		gatewayapi.WorkflowRunStatusRunning,
		gatewayapi.WorkflowRunStatusSucceeded,
		gatewayapi.WorkflowRunStatusFailed,
		gatewayapi.WorkflowRunStatusCanceled,
		gatewayapi.WorkflowRunStatusUnacked:
		return nil
	default:
		return []gatewayapi.FieldError{{
			Field:   "status",
			Message: "must be a valid workflow run status",
		}}
	}
}

// ValidateRunListFilters validates workflow run trigger filters.
func ValidateRunListFilters(params gatewayapi.ListWorkflowRunsParams) []gatewayapi.FieldError {
	fields := ValidateRunListStatus(params.Status)

	if params.TriggerType != nil {
		switch *params.TriggerType {
		case gatewayapi.WorkflowRunTriggerTypeSchedule,
			gatewayapi.WorkflowRunTriggerTypeWebhook,
			gatewayapi.WorkflowRunTriggerTypeEvaluation,
			gatewayapi.WorkflowRunTriggerTypeManual:
		default:
			fields = append(
				fields,
				gatewayapi.FieldError{
					Field:   "trigger_type",
					Message: "must be a valid workflow run trigger type",
				},
			)
		}
	}

	if params.ScheduleName != nil {
		name := strings.TrimSpace(*params.ScheduleName)
		if name == "" {
			fields = append(
				fields,
				gatewayapi.FieldError{
					Field:   "schedule_name",
					Message: "required",
				},
			)
		}
		if errs := validation.IsDNS1123Subdomain(name); name != "" && len(errs) > 0 {
			fields = append(
				fields,
				gatewayapi.FieldError{
					Field:   "schedule_name",
					Message: "must be a valid DNS subdomain",
				},
			)
		}
		if params.TriggerType == nil || *params.TriggerType != gatewayapi.WorkflowRunTriggerTypeSchedule {
			fields = append(
				fields,
				gatewayapi.FieldError{
					Field:   "schedule_name",
					Message: "requires trigger_type=Schedule",
				},
			)
		}
	}

	if params.WebhookApiKeyId != nil {
		keyID := strings.TrimSpace(*params.WebhookApiKeyId)
		if keyID == "" {
			fields = append(
				fields,
				gatewayapi.FieldError{
					Field:   "webhook_api_key_id",
					Message: "required",
				},
			)
		}
		if params.TriggerType == nil || *params.TriggerType != gatewayapi.WorkflowRunTriggerTypeWebhook {
			fields = append(
				fields,
				gatewayapi.FieldError{
					Field:   "webhook_api_key_id",
					Message: "requires trigger_type=Webhook",
				},
			)
		}
	}

	return fields
}

// ValidateRunWatchNames validates run names used by one watch request.
func ValidateRunWatchNames(runNames *[]gatewayapi.WorkflowRunName) []gatewayapi.FieldError {
	if runNames == nil {
		return nil
	}

	fields := make([]gatewayapi.FieldError, 0, len(*runNames))
	for i, runName := range *runNames {
		if errs := ValidateRunName(runName); len(errs) > 0 {
			fields = append(
				fields,
				gatewayapi.FieldError{
					Field:   fmt.Sprintf("run_names.%d", i),
					Message: errs[0].Message,
				},
			)
		}
	}
	return fields
}

// PatchRunStatus updates one running workflow run with a terminal phase.
func PatchRunStatus(ctx context.Context, k8sClient ctrlclient.Client, ns string, agtName string, wfName string, runName string, req gatewayapi.PatchWorkflowRunStatusRequest, msg string) error {
	key := types.NamespacedName{Namespace: ns, Name: strings.TrimSpace(runName)}
	phase := agentzv1alpha1.WorkflowRunPhase(req.Phase)
	var resultErr error

	err := retry.RetryOnConflict(
		retry.DefaultRetry,
		func() error {
			current := &agentzv1alpha1.WorkflowRun{}
			if err := k8sClient.Get(ctx, key, current); err != nil {
				return err
			}
			if current.Spec.AgentName != strings.TrimSpace(agtName) {
				return ErrWorkflowRunScopeMismatch
			}
			if current.Spec.WorkflowName != strings.TrimSpace(wfName) {
				return ErrWorkflowRunScopeMismatch
			}

			if current.Status.Phase.Terminal() {
				resultErr = ErrWorkflowRunTerminal
				if current.Status.Phase == phase && current.Status.Message == msg {
					resultErr = nil
				}
				return nil
			}
			if current.Status.Phase != agentzv1alpha1.WorkflowRunPhaseRunning {
				resultErr = &RunPhaseConflictError{
					Current: current.Status.Phase,
					Target:  phase,
				}
				return nil
			}

			patch := ctrlclient.MergeFromWithOptions(current.DeepCopy(), ctrlclient.MergeFromWithOptimisticLock{})
			now := metav1.Now()
			current.Status.Phase = phase
			current.Status.Message = msg
			current.Status.CompletedAt = &now
			for i := range current.Status.Nodes {
				if current.Status.Nodes[i].Phase != agentzv1alpha1.WorkflowRunNodePhaseRunning {
					continue
				}
				current.Status.Nodes[i].Phase = agentzv1alpha1.WorkflowRunNodePhaseUnacked
				current.Status.Nodes[i].CompletedAt = &now
			}

			if err := k8sClient.Status().Patch(ctx, current, patch); err != nil {
				return err
			}

			resultErr = nil
			return nil
		},
	)
	if err != nil {
		return err
	}
	return resultErr
}

// CancelRun fails one active workflow run as canceled, by userID when a person
// canceled it. Repeating it on a canceled run succeeds, so lost responses can
// be retried.
func CancelRun(ctx context.Context, k8sClient ctrlclient.Client, ns string, runName string, userID string, msg string) error {
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		current := &agentzv1alpha1.WorkflowRun{}
		if err := k8sClient.Get(ctx, types.NamespacedName{Namespace: ns, Name: runName}, current); err != nil {
			return err
		}
		if current.Status.Phase == agentzv1alpha1.WorkflowRunPhaseCanceled {
			return nil
		}
		if current.Status.Phase.Terminal() {
			return ErrWorkflowRunTerminal
		}
		patch := ctrlclient.MergeFromWithOptions(current.DeepCopy(), ctrlclient.MergeFromWithOptimisticLock{})
		current.Status.Fail(current.Generation, agentzv1alpha1.WorkflowRunReasonCanceled, msg, metav1.Now())
		current.Status.CanceledBy = userID
		return k8sClient.Status().Patch(ctx, current, patch)
	})
}

// RunDefinition returns the workflow a run executes: its frozen copy, or the
// saved definition.
func RunDefinition(ctx context.Context, pool *pgxpool.Pool, run *agentzv1alpha1.WorkflowRun) (gatewayapi.Workflow, error) {
	if run.Spec.Definition == nil {
		return Get(ctx, pool, run.Namespace, run.Spec.AgentName, run.Spec.WorkflowName)
	}
	var definition gatewayapi.Workflow
	if err := json.Unmarshal(run.Spec.Definition.Raw, &definition); err != nil {
		return gatewayapi.Workflow{}, fmt.Errorf("decode frozen workflow: %w", err)
	}
	return definition, nil
}

// PatchRunNodeStatus updates one workflow run node phase.
func PatchRunNodeStatus(ctx context.Context, pool *pgxpool.Pool, k8sClient ctrlclient.Client, ns string, agtName string, wfName string, runName string, nodeName string, req gatewayapi.PatchWorkflowRunNodeStatusRequest, msg string) error {
	key := types.NamespacedName{Namespace: ns, Name: strings.TrimSpace(runName)}
	phase := agentzv1alpha1.WorkflowRunNodePhase(req.Phase)
	var resultErr error

	err := retry.RetryOnConflict(
		retry.DefaultRetry,
		func() error {
			current := &agentzv1alpha1.WorkflowRun{}
			if err := k8sClient.Get(ctx, key, current); err != nil {
				return err
			}
			if current.Spec.AgentName != strings.TrimSpace(agtName) {
				return ErrWorkflowRunScopeMismatch
			}
			if current.Spec.WorkflowName != strings.TrimSpace(wfName) {
				return ErrWorkflowRunScopeMismatch
			}
			if current.Status.Phase.Terminal() {
				resultErr = ErrWorkflowRunTerminal
				return nil
			}
			if current.Status.Phase != agentzv1alpha1.WorkflowRunPhaseRunning {
				resultErr = &RunPhaseConflictError{
					Current: current.Status.Phase,
					Target:  agentzv1alpha1.WorkflowRunPhaseRunning,
				}
				return nil
			}

			nodes := current.Status.Nodes
			known := slices.ContainsFunc(nodes, func(node agentzv1alpha1.WorkflowRunNodeStatus) bool {
				return node.Name == nodeName
			})
			if !known {
				definition, err := RunDefinition(ctx, pool, current)
				if err != nil {
					return err
				}
				defined := slices.ContainsFunc(definition.Nodes, func(node gatewayapi.WorkflowNode) bool {
					return node.Name == nodeName
				})
				if !defined {
					resultErr = ErrWorkflowRunNodeNotFound
					return nil
				}
				nodes = append(nodes, agentzv1alpha1.WorkflowRunNodeStatus{Name: nodeName})
			}
			now := metav1.Now()
			nodes, changed, err := applyNodeStatusPatch(
				nodes,
				nodeName,
				phase,
				msg,
				now,
			)
			if err != nil {
				resultErr = err
				return nil
			}
			if !changed {
				resultErr = nil
				return nil
			}

			patch := ctrlclient.MergeFromWithOptions(current.DeepCopy(), ctrlclient.MergeFromWithOptimisticLock{})
			current.Status.Nodes = nodes

			if err := k8sClient.Status().Patch(ctx, current, patch); err != nil {
				return err
			}

			resultErr = nil
			return nil
		},
	)
	if err != nil {
		return err
	}
	return resultErr
}

func applyNodeStatusPatch(nodes []agentzv1alpha1.WorkflowRunNodeStatus, nodeName string, phase agentzv1alpha1.WorkflowRunNodePhase, msg string, now metav1.Time) ([]agentzv1alpha1.WorkflowRunNodeStatus, bool, error) {
	target := slices.IndexFunc(
		nodes,
		func(node agentzv1alpha1.WorkflowRunNodeStatus) bool {
			return node.Name == nodeName
		},
	)
	if target < 0 {
		return nil, false, ErrWorkflowRunNodeNotFound
	}

	next := slices.Clone(nodes)
	var changed bool

	if phase == agentzv1alpha1.WorkflowRunNodePhaseRunning {
		for i := range target {
			if next[i].Phase != agentzv1alpha1.WorkflowRunNodePhaseRunning {
				continue
			}
			next[i].Phase = agentzv1alpha1.WorkflowRunNodePhaseUnacked
			next[i].CompletedAt = &now
			changed = true
		}
	}

	current := next[target]

	switch phase {
	case agentzv1alpha1.WorkflowRunNodePhaseSkipped,
		agentzv1alpha1.WorkflowRunNodePhaseRunning,
		agentzv1alpha1.WorkflowRunNodePhaseSucceeded,
		agentzv1alpha1.WorkflowRunNodePhaseFailed:
	default:
		return nil, false, &NodePhaseConflictError{
			Node:    nodeName,
			Current: current.Phase,
			Target:  phase,
		}
	}

	if current.Phase == phase && current.Message == msg {
		return next, changed, nil
	}

	// Nodes are stored in report order, and a node without a phase has not
	// been reported yet. A node reported after this one means the agent went
	// back, so any transition goes.
	if target == len(next)-1 {
		switch phase {
		case agentzv1alpha1.WorkflowRunNodePhaseSkipped,
			agentzv1alpha1.WorkflowRunNodePhaseRunning:
			if current.Phase != "" {
				return nil, false, &NodePhaseConflictError{
					Node:    nodeName,
					Current: current.Phase,
					Target:  phase,
				}
			}
		case agentzv1alpha1.WorkflowRunNodePhaseSucceeded,
			agentzv1alpha1.WorkflowRunNodePhaseFailed:
			if current.Phase != agentzv1alpha1.WorkflowRunNodePhaseRunning {
				return nil, false, &NodePhaseConflictError{
					Node:    nodeName,
					Current: current.Phase,
					Target:  phase,
				}
			}
		}
	}

	next[target].Phase = phase
	next[target].Message = msg
	next[target].CompletedAt = &now
	if phase == agentzv1alpha1.WorkflowRunNodePhaseRunning {
		next[target].StartedAt = &now
		next[target].CompletedAt = nil
	}

	return next, true, nil
}

// CreateScheduledRun creates one run from one workflow schedule.
func CreateScheduledRun(ctx context.Context, k8sClient ctrlclient.Client, ns string, agtName string, wfName string, schName string, stages Stages) (gatewayapi.WorkflowRunSummary, error) {
	schedule, err := getSchedule(ctx, k8sClient, ns, agtName, wfName, schName)
	if err != nil {
		return gatewayapi.WorkflowRunSummary{}, err
	}

	name, err := workflowRunName(schedule.Name)
	if err != nil {
		return gatewayapi.WorkflowRunSummary{}, err
	}

	return createRun(ctx, k8sClient, inputworkflow.ScheduledRun(schedule, name), stages)
}

// CreateDirectRun creates one workflow run outside any schedule. apiKeyID
// names the webhook key that started it; empty means a person started it.
// A non-empty key names the run, so retrying with the same key, inputs and
// timeout returns the run the first attempt created.
func CreateDirectRun(ctx context.Context, k8sClient ctrlclient.Client, ns string, agtName string, wfName string, inputs []byte, timeoutSeconds int32, apiKeyID string, key string, stages Stages) (gatewayapi.WorkflowRunSummary, error) {
	agent := &agentzv1alpha1.Agent{}
	agentKey := ctrlclient.ObjectKey{Name: agtName, Namespace: ns}
	if err := k8sClient.Get(ctx, agentKey, agent); err != nil {
		return gatewayapi.WorkflowRunSummary{}, fmt.Errorf(
			"get agent %q: %w",
			agtName,
			err,
		)
	}

	name, err := workflowRunName(wfName)
	if err != nil {
		return gatewayapi.WorkflowRunSummary{}, err
	}
	if key != "" {
		sum := sha256.Sum256(fmt.Appendf(nil, "%s\n%s\n%d\n%s", agtName, key, timeoutSeconds, inputs))
		suffix := make([]byte, workflowRunNameSuffixLen)
		for i := range suffix {
			suffix[i] = workflowRunNameAlphabet[int(sum[i])%len(workflowRunNameAlphabet)]
		}
		name = wfName + "-" + string(suffix)
	}

	run := &agentzv1alpha1.WorkflowRun{
		TypeMeta: metav1.TypeMeta{
			APIVersion: agentzv1alpha1.SchemeGroupVersion.String(),
			Kind:       "WorkflowRun",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: ns,
			OwnerReferences: []metav1.OwnerReference{
				*metav1.NewControllerRef(
					agent,
					agentzv1alpha1.SchemeGroupVersion.WithKind("Agent"),
				),
			},
		},
		Spec: agentzv1alpha1.WorkflowRunSpec{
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

	summary, err := createRun(ctx, k8sClient, run, stages)
	if key == "" || !apierrors.IsAlreadyExists(err) {
		return summary, err
	}
	existing := &agentzv1alpha1.WorkflowRun{}
	if err := k8sClient.Get(ctx, ctrlclient.ObjectKeyFromObject(run), existing); err != nil {
		return gatewayapi.WorkflowRunSummary{}, err
	}
	if existing.Spec.AgentName != agtName || existing.Spec.WorkflowName != wfName {
		return gatewayapi.WorkflowRunSummary{}, err
	}
	return runSummaryFromCRD(existing, stages), nil
}

// ListWebhookTriggers lists distinct webhook trigger rows for one agent.
func ListWebhookTriggers(ctx context.Context, k8sClient ctrlclient.Client, ns string, agtName string, wfName string, limit int, offset int) ([]gatewayapi.WorkflowWebhookTrigger, int, error) {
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

		apiKeyID := strings.TrimSpace(run.Annotations[agentzv1alpha1.WorkflowRunAnnotationWebhookAPIKeyID])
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

	slices.SortFunc(
		items,
		func(a, b gatewayapi.WorkflowWebhookTrigger) int {
			if cmp := b.LastTriggeredAt.Compare(a.LastTriggeredAt); cmp != 0 {
				return cmp
			}
			if cmp := strings.Compare(a.WorkflowName, b.WorkflowName); cmp != 0 {
				return cmp
			}
			return strings.Compare(a.ApiKeyId, b.ApiKeyId)
		},
	)

	start := min(offset, len(items))
	end := min(start+limit, len(items))
	nextOffset := 0
	if end < len(items) {
		nextOffset = end
	}
	return items[start:end], nextOffset, nil
}

// ListRuns lists non-evaluation runs for a workflow's trigger history.
func ListRuns(ctx context.Context, k8sClient ctrlclient.Client, ns string, agtName string, wfName string, params gatewayapi.ListWorkflowRunsParams, limit int, offset int, destinations map[string]int64, stages Stages) ([]gatewayapi.WorkflowRunSummary, int, error) {
	list := &agentzv1alpha1.WorkflowRunList{}
	if err := k8sClient.List(ctx, list, ctrlclient.InNamespace(ns)); err != nil {
		return nil, 0, err
	}

	var scheduleName string
	if params.ScheduleName != nil {
		scheduleName = strings.TrimSpace(*params.ScheduleName)
	}

	var webhookAPIKeyID string
	if params.WebhookApiKeyId != nil {
		webhookAPIKeyID = strings.TrimSpace(*params.WebhookApiKeyId)
	}

	items := make([]gatewayapi.WorkflowRunSummary, 0, len(list.Items))
	for i := range list.Items {
		run := &list.Items[i]
		if !delivered(run, destinations) {
			continue
		}
		if run.Spec.AgentName != agtName {
			continue
		}
		if run.Spec.WorkflowName != wfName {
			continue
		}
		if params.Status != nil && string(*params.Status) != string(run.Status.Phase) {
			continue
		}
		if params.TriggerType != nil && *params.TriggerType != workflowRunTriggerType(run) {
			continue
		}
		differentSchedule := scheduleName != "" &&
			(run.Spec.ScheduleRef == nil ||
				run.Spec.ScheduleRef.Name != scheduleName)
		if differentSchedule {
			continue
		}
		if webhookAPIKeyID != "" {
			apiKeyID := strings.TrimSpace(run.Annotations[agentzv1alpha1.WorkflowRunAnnotationWebhookAPIKeyID])
			if apiKeyID != webhookAPIKeyID {
				continue
			}
		}

		items = append(items, runSummaryFromCRD(run, stages))
	}

	slices.SortFunc(
		items,
		func(a, b gatewayapi.WorkflowRunSummary) int {
			if !a.CreatedAt.Equal(b.CreatedAt) {
				if a.CreatedAt.After(b.CreatedAt) {
					return -1
				}
				return 1
			}
			return strings.Compare(a.Name, b.Name)
		},
	)

	start := min(offset, len(items))
	end := min(start+limit, len(items))
	nextOffset := 0
	if end < len(items) {
		nextOffset = end
	}
	return items[start:end], nextOffset, nil
}

// WorkflowKey names a workflow across agents.
type WorkflowKey struct {
	AgentName    string
	WorkflowName string
}

// LatestRuns returns the newest run of each workflow, for the agents in destinations.
// destinations maps each agent to its chat sessions, as in ListRuns.
func LatestRuns(ctx context.Context, k8sClient ctrlclient.Client, ns string, destinations map[string]map[string]int64, stages Stages) (map[WorkflowKey]gatewayapi.WorkflowRunSummary, error) {
	list := &agentzv1alpha1.WorkflowRunList{}
	if err := k8sClient.List(ctx, list, ctrlclient.InNamespace(ns)); err != nil {
		return nil, err
	}
	latest := make(map[WorkflowKey]*agentzv1alpha1.WorkflowRun)
	for i := range list.Items {
		run := &list.Items[i]
		sessions, ok := destinations[run.Spec.AgentName]
		if !ok || !delivered(run, sessions) {
			continue
		}
		key := WorkflowKey{AgentName: run.Spec.AgentName, WorkflowName: run.Spec.WorkflowName}
		if newest := latest[key]; newest == nil || newer(run, newest) {
			latest[key] = run
		}
	}
	runs := make(map[WorkflowKey]gatewayapi.WorkflowRunSummary, len(latest))
	for key, run := range latest {
		runs[key] = runSummaryFromCRD(run, stages)
	}
	return runs, nil
}

// delivered hides runs whose delivery chat session is gone or was replaced.
func delivered(run *agentzv1alpha1.WorkflowRun, destinations map[string]int64) bool {
	delivery := run.Spec.Delivery
	if delivery == nil {
		return true
	}
	generation, ok := destinations[delivery.SessionID]
	return ok && generation == delivery.Generation
}

// newer orders runs as ListRuns does: newest first, then by name.
func newer(a, b *agentzv1alpha1.WorkflowRun) bool {
	if !a.CreationTimestamp.Equal(&b.CreationTimestamp) {
		return a.CreationTimestamp.After(b.CreationTimestamp.Time)
	}
	return a.Name < b.Name
}

// DeleteRun deletes one workflow run.
func DeleteRun(ctx context.Context, k8sClient ctrlclient.Client, ns string, agtName string, wfName string, runName string) error {
	run := &agentzv1alpha1.WorkflowRun{}
	key := types.NamespacedName{Namespace: ns, Name: strings.TrimSpace(runName)}
	if err := k8sClient.Get(ctx, key, run); err != nil {
		return err
	}
	if run.Spec.AgentName != strings.TrimSpace(agtName) {
		return ErrWorkflowRunScopeMismatch
	}
	if run.Spec.WorkflowName != strings.TrimSpace(wfName) {
		return ErrWorkflowRunScopeMismatch
	}

	if err := k8sClient.Delete(ctx, run); err != nil && !apierrors.IsNotFound(err) {
		return err
	}

	ticker := time.NewTicker(workflowRunDeletePoll)
	defer ticker.Stop()

	for {
		current := &agentzv1alpha1.WorkflowRun{}
		err := k8sClient.Get(ctx, key, current)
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

func createRun(ctx context.Context, k8sClient ctrlclient.Client, run *agentzv1alpha1.WorkflowRun, stages Stages) (gatewayapi.WorkflowRunSummary, error) {
	if err := k8sClient.Create(ctx, run); err != nil {
		return gatewayapi.WorkflowRunSummary{}, err
	}
	if err := k8sClient.Get(ctx, ctrlclient.ObjectKeyFromObject(run), run); err != nil {
		return gatewayapi.WorkflowRunSummary{}, err
	}
	return runSummaryFromCRD(run, stages), nil
}

func runSummaryFromCRD(run *agentzv1alpha1.WorkflowRun, stages Stages) gatewayapi.WorkflowRunSummary {
	summary := gatewayapi.WorkflowRunSummary{
		Name:           run.Name,
		WorkflowName:   run.Spec.WorkflowName,
		TriggerType:    workflowRunTriggerType(run),
		StageCounts:    stageCounts(run, stages),
		TimeoutSeconds: run.Spec.TimeoutSeconds,
		Status:         workflowRunStatus(run.Status.Phase),
		Reason:         workflowRunReason(run),
		Message:        workflowRunMessage(run),
		CreatedAt:      run.CreationTimestamp.Time,
	}
	if run.Spec.ScheduleRef != nil {
		summary.ScheduleName = &run.Spec.ScheduleRef.Name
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
func RunDetail(run *agentzv1alpha1.WorkflowRun, stages Stages) gatewayapi.WorkflowRunDetail {
	inputs := gatewayapi.JSONValue{}
	raw := run.Spec.Inputs.Raw
	if len(raw) == 0 {
		raw = []byte("null")
	}
	_ = inputs.UnmarshalJSON(raw)

	detail := gatewayapi.WorkflowRunDetail{
		Name:           run.Name,
		AgentName:      run.Spec.AgentName,
		WorkflowName:   run.Spec.WorkflowName,
		TriggerType:    workflowRunTriggerType(run),
		StageCounts:    stageCounts(run, stages),
		Inputs:         &inputs,
		TimeoutSeconds: run.Spec.TimeoutSeconds,
		Status:         workflowRunStatus(run.Status.Phase),
		Reason:         workflowRunReason(run),
		Message:        workflowRunMessage(run),
		CreatedAt:      run.CreationTimestamp.Time,
	}
	if run.Spec.ScheduleRef != nil {
		detail.ScheduleName = &run.Spec.ScheduleRef.Name
	}
	if keyID := run.Annotations[agentzv1alpha1.WorkflowRunAnnotationWebhookAPIKeyID]; keyID != "" {
		detail.WebhookApiKeyId = &keyID
	}
	if run.Status.SessionID != "" {
		detail.SessionId = &run.Status.SessionID
	}
	if run.Status.CanceledBy != "" {
		detail.CanceledBy = &gatewayapi.ResourceActor{Id: run.Status.CanceledBy}
	}
	if run.Status.StartedAt != nil {
		startedAt := run.Status.StartedAt.Time
		detail.StartedAt = &startedAt
	}
	if run.Status.CompletedAt != nil {
		completedAt := run.Status.CompletedAt.Time
		detail.CompletedAt = &completedAt
	}
	if run.Status.StartedAt != nil && run.Status.CompletedAt != nil {
		durationSeconds := int64(math.Ceil(run.Status.CompletedAt.Time.Sub(run.Status.StartedAt.Time).Seconds()))
		detail.DurationSeconds = &durationSeconds
	}
	detail.NodeStatuses = make([]gatewayapi.WorkflowRunNodeStatus, 0, len(run.Status.Nodes))
	for _, node := range run.Status.Nodes {
		item := gatewayapi.WorkflowRunNodeStatus{
			Name:    node.Name,
			Phase:   gatewayapi.WorkflowRunNodePhase(node.Phase),
			Message: node.Message,
		}
		if node.StartedAt != nil {
			startedAt := node.StartedAt.Time
			item.StartedAt = &startedAt
		}
		if node.CompletedAt != nil {
			completedAt := node.CompletedAt.Time
			item.CompletedAt = &completedAt
		}
		detail.NodeStatuses = append(detail.NodeStatuses, item)
	}
	return detail
}

func workflowRunStatus(phase agentzv1alpha1.WorkflowRunPhase) gatewayapi.WorkflowRunStatus {
	switch phase {
	case agentzv1alpha1.WorkflowRunPhasePending:
		return gatewayapi.WorkflowRunStatusPending
	case agentzv1alpha1.WorkflowRunPhaseRunning:
		return gatewayapi.WorkflowRunStatusRunning
	case agentzv1alpha1.WorkflowRunPhaseSucceeded:
		return gatewayapi.WorkflowRunStatusSucceeded
	case agentzv1alpha1.WorkflowRunPhaseFailed:
		return gatewayapi.WorkflowRunStatusFailed
	case agentzv1alpha1.WorkflowRunPhaseCanceled:
		return gatewayapi.WorkflowRunStatusCanceled
	case agentzv1alpha1.WorkflowRunPhaseUnacked:
		return gatewayapi.WorkflowRunStatusUnacked
	default:
		return gatewayapi.WorkflowRunStatusPending
	}
}

// workflowRunReason trusts the Ready condition only once it agrees with the
// phase: the agent's terminal report lands before the controller's conditions.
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
}

func workflowRunMessage(run *agentzv1alpha1.WorkflowRun) string {
	if run.Status.Phase.Terminal() {
		cond := apimeta.FindStatusCondition(
			run.Status.Conditions,
			agentzv1alpha1.WorkflowRunConditionReady,
		)
		if cond != nil && cond.Message != "" {
			return cond.Message
		}
		if run.Status.Message != "" {
			return run.Status.Message
		}
		return string(run.Status.Phase)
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

	cond := apimeta.FindStatusCondition(
		run.Status.Conditions,
		agentzv1alpha1.WorkflowRunConditionProgressing,
	)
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

// stageCounts counts the run's progress through the stages of the workflow it
// executes: its frozen copy, else the saved one plus the stages it reported
// that an edit has since dropped.
func stageCounts(run *agentzv1alpha1.WorkflowRun, saved Stages) gatewayapi.WorkflowRunStageCounts {
	stages := saved[WorkflowKey{AgentName: run.Spec.AgentName, WorkflowName: run.Spec.WorkflowName}]
	if run.Spec.Definition != nil {
		var frozen gatewayapi.Workflow
		_ = json.Unmarshal(run.Spec.Definition.Raw, &frozen)
		stages = make([]string, len(frozen.Nodes))
		for i, node := range frozen.Nodes {
			stages[i] = node.Name
		}
	}
	counts := gatewayapi.WorkflowRunStageCounts{Total: int32(len(stages))}
	for _, node := range run.Status.Nodes {
		if !slices.Contains(stages, node.Name) {
			counts.Total++
		}
		switch node.Phase {
		case agentzv1alpha1.WorkflowRunNodePhaseRunning:
			counts.Running++
		case agentzv1alpha1.WorkflowRunNodePhaseSucceeded:
			counts.Succeeded++
		case agentzv1alpha1.WorkflowRunNodePhaseFailed:
			counts.Failed++
		case agentzv1alpha1.WorkflowRunNodePhaseSkipped:
			counts.Skipped++
		}
	}
	return counts
}

func getSchedule(ctx context.Context, k8sClient ctrlclient.Client, ns string, agtName string, wfName string, schName string) (*agentzv1alpha1.WorkflowSchedule, error) {
	schedule := &agentzv1alpha1.WorkflowSchedule{}
	key := types.NamespacedName{Namespace: ns, Name: strings.TrimSpace(schName)}
	if err := k8sClient.Get(ctx, key, schedule); err != nil {
		return nil, err
	}
	if schedule.Spec.AgentName != strings.TrimSpace(agtName) {
		return nil, ErrWorkflowRunScopeMismatch
	}
	if schedule.Spec.WorkflowName != strings.TrimSpace(wfName) {
		return nil, ErrWorkflowRunScopeMismatch
	}
	return schedule, nil
}

func workflowRunName(prefix string) (string, error) {
	buf := make([]byte, workflowRunNameSuffixLen)
	max := big.NewInt(int64(len(workflowRunNameAlphabet)))
	for i := range buf {
		n, err := rand.Int(rand.Reader, max)
		if err != nil {
			return "", fmt.Errorf("generate workflow run suffix: %w", err)
		}
		buf[i] = workflowRunNameAlphabet[n.Int64()]
	}
	return prefix + "-" + string(buf), nil
}
