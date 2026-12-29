package gateway

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/google/uuid"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/accuknox/agentz/internal/agentexec"
	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
	"github.com/accuknox/agentz/internal/runtime"
	"github.com/accuknox/agentz/internal/steps"
	api "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

func (s *Service) receiveLocalSteps(ctx context.Context, target stepTarget, ids []string, message, call string) ([]string, *apiutil.APIError) {
	run := target.run
	batches, err := steps.Batches(ctx, s.kube.live, run)
	if err != nil {
		return nil, apiutil.RequestFailed(err)
	}
	authors := map[string]string{}
	for _, wf := range batches {
		authors[wf.Name] = wf.Annotations[steps.AuthorAnnotation]
	}
	patch := client.MergeFromWithOptions(run.DeepCopy(), client.MergeFromWithOptimisticLock{})
	if run.Status.Receipts == nil {
		run.Status.Receipts = map[string]api.ChatStepReceipt{}
	}
	changed := false
	notified := []string{}
	for _, id := range ids {
		batch, _, _ := strings.Cut(id, ".")
		if authors[batch] != target.input.AuthorID {
			return nil, resourceForbidden(errors.New("step belongs to another participant"))
		}
		current := run.Status.Receipts[id]
		claim := api.ChatStepReceipt{State: api.ChatStepReceiving, Message: message, Call: call}
		switch {
		case current.State == "" || current.State == api.ChatStepPending:
			changed = true
			run.Status.Receipts[id] = claim
		case current != claim:
			notified = append(notified, id)
		}
	}
	if !changed {
		return notified, nil
	}
	run.Status.Active = true
	run.Status.IdleSince = nil
	if err := s.kube.client.Status().Patch(ctx, run, patch); err != nil {
		return nil, mapKubeHTTPError("receive steps", err)
	}
	return notified, nil
}

func (s *Service) deliverLocalSteps(ctx context.Context, cached *api.StepRun) error {
	run := &api.StepRun{}
	if err := s.kube.live.Get(ctx, client.ObjectKeyFromObject(cached), run); err != nil {
		return client.IgnoreNotFound(err)
	}
	if run.UID != cached.UID || !run.Status.Active || !run.DeletionTimestamp.IsZero() {
		return nil
	}
	batches, pods, err := steps.List(ctx, s.kube.live, run)
	if err != nil {
		return err
	}
	status, err := steps.Status(batches, pods, nil)
	if err != nil {
		return err
	}
	owner := metav1.GetControllerOf(run)
	if owner == nil || owner.Kind != "Agent" {
		return agentexec.ErrConflict
	}
	var ws api.Workspace
	if err := s.kube.live.Get(ctx, client.ObjectKey{Name: run.Namespace}, &ws); err != nil {
		return err
	}
	target := agentexec.Target{
		Namespace:   run.Namespace,
		WorkspaceID: ws.Spec.WorkspaceID,
		Agent:       run.Spec.AgentName,
		AgentUID:    string(owner.UID),
		Session:     run.Spec.SessionID,
		Generation:  run.Spec.Generation,
	}
	through, _, err := s.execution().Disposition(ctx, target)
	if err != nil {
		return err
	}
	before := run.DeepCopy()
	if run.Status.Receipts == nil {
		run.Status.Receipts = map[string]api.ChatStepReceipt{}
	}
	if err := s.confirmLocalReceipts(ctx, target, run); err != nil {
		return err
	}
	claims := map[string]gatewaydb.ChatStepDeliveryState{}
	for id, receipt := range run.Status.Receipts {
		claims[id] = gatewaydb.ChatStepDeliveryStateReceived
		if receipt.State == api.ChatStepReceiving {
			claims[id] = gatewaydb.ChatStepDeliveryStateReceiving
		}
	}
	var submitters []gatewaydb.GatewayStepSubmittersRow
	inputs := map[string]string{}
	for _, wf := range batches {
		id, err := uuid.Parse(wf.Annotations[steps.InputAnnotation])
		if err != nil {
			return err
		}
		dispatch, err := strconv.ParseInt(wf.Annotations[steps.DispatchAnnotation], 10, 64)
		if err != nil {
			return err
		}
		inputs[wf.Name] = id.String()
		submitters = append(submitters, gatewaydb.GatewayStepSubmittersRow{
			BatchID:  wf.Name,
			ID:       id,
			AuthorID: wf.Annotations[steps.AuthorAnnotation],
			Stopped:  dispatch <= through,
		})
	}
	plan := planHandOff(status.Steps, submitters, claims)
	for _, ids := range plan.suppressed {
		for _, id := range ids {
			run.Status.Receipts[id] = api.ChatStepReceipt{State: api.ChatStepSuppressed}
		}
	}
	for _, group := range plan.continued {
		deliveries := map[string]string{}
		for _, id := range group.steps {
			batch, _, _ := strings.Cut(id, ".")
			input := inputs[batch]
			if deliveries[input] == "" {
				deliveries[input] = uuid.NewString()
			}
			run.Status.Receipts[id] = api.ChatStepReceipt{State: api.ChatStepPending, Message: deliveries[input]}
		}
	}
	if !maps.Equal(before.Status.Receipts, run.Status.Receipts) {
		patch := client.MergeFromWithOptions(before, client.MergeFromWithOptimisticLock{})
		if err := s.kube.client.Status().Patch(ctx, run, patch); err != nil {
			return err
		}
	}
	for _, receipt := range run.Status.Receipts {
		if receipt.State == api.ChatStepReceiving {
			return nil
		}
	}
	// Only the final live list and deactivation need to exclude a new
	// submission. Receipt checks can wait on native I/O without holding it.
	key := cached.Namespace + "/" + cached.Spec.AgentName + "/chat/" + cached.Spec.SessionID
	release, err := s.worker.lock(ctx, key)
	if err != nil {
		return err
	}
	defer release()
	return s.settleSteps(ctx, run, batches)
}

func (s *Service) confirmLocalReceipts(ctx context.Context, target agentexec.Target, run *api.StepRun) error {
	calls := map[toolCall][]string{}
	for id, r := range run.Status.Receipts {
		if r.State == api.ChatStepReceiving {
			k := toolCall{message: r.Message, id: r.Call}
			calls[k] = append(calls[k], id)
		}
	}
	if len(calls) == 0 {
		return nil
	}
	native, err := runtime.OpenAgent(ctx, s.kube.live, target)
	if err != nil {
		return err
	}
	return confirmToolReceipts(ctx, native, target.Agent, target.Session, calls, func(_ toolCall, ids, received []string) error {
		for _, id := range ids {
			if !slices.Contains(received, id) {
				delete(run.Status.Receipts, id)
				continue
			}
			run.Status.Receipts[id] = api.ChatStepReceipt{State: api.ChatStepReceived}
		}
		return nil
	})
}
