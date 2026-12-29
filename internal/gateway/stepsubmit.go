package gateway

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"

	wfv1 "github.com/argoproj/argo-workflows/v4/pkg/apis/workflow/v1alpha1"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"
	kueue "sigs.k8s.io/kueue/apis/kueue/v1beta2"

	"github.com/accuknox/agentz/internal/agentexec"
	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/gateway/workflow"
	"github.com/accuknox/agentz/internal/steps"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// SubmitSteps handles POST /api/agent/{agentName}/steps/{scope}/{scopeId}/batches.
func (s *Service) SubmitSteps(w http.ResponseWriter, r *http.Request, agent string, scope gatewayapi.StepScope, id string, params gatewayapi.SubmitStepsParams) {
	var req gatewayapi.SubmitStepsRequest
	if err := apiutil.DecodeJSONBody(r, &req, false); err != nil {
		apiutil.WriteError(w, r, err)
		return
	}
	ctx := r.Context()
	target, release, apiErr := s.writeSteps(ctx, agent, scope, id, params.XAgentZSessionID, params.XAgentZInputID, true)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	defer release()
	response, apiErr := s.submitSteps(ctx, target, req)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	apiutil.WriteJSON(w, http.StatusOK, response)
}

// Resolve against a live snapshot under the owner's admission lock. A replay
// must find the original attempts even if the environment or quota changed.
func (s *Service) submitSteps(ctx context.Context, target stepTarget, req gatewayapi.SubmitStepsRequest) (gatewayapi.SubmitStepsResponse, *apiutil.APIError) {
	var receipt gatewayapi.SubmitStepsResponse
	run := target.run
	earlier, err := steps.Batches(ctx, s.kube.client, run)
	if err != nil {
		return receipt, apiutil.RequestFailed(err)
	}
	tenant, err := s.runTenant(ctx, run)
	if err != nil {
		return receipt, mapKubeHTTPError("step run", err)
	}
	key := steps.RunPrefix(tenant, run.Namespace, run.UID) + fmt.Sprintf("receipts/%x", sha256.Sum256([]byte(req.BatchKey)))
	var saved string
	if len(earlier) > 0 && !steps.HasSubmission(earlier, req.BatchKey) {
		saved, err = s.loadStepReceipt(ctx, key)
		if err != nil {
			return receipt, apiutil.RequestFailed(err)
		}
	}
	components, fields, err := steps.Plan(req, earlier, saved)
	if err != nil {
		return receipt, apiutil.RequestFailed(err)
	}
	if len(fields) > 0 {
		if fields[0].Field == "batch_key" {
			return receipt, apiutil.NewError(http.StatusConflict, "batch_key_conflict", fields[0].Message, errBadRequest)
		}
		return receipt, invalidSteps(fields)
	}
	if s.worker != nil && target.workflow == nil {
		for _, part := range components {
			wf := part.Existing
			if wf == nil {
				continue
			}
			otherTurn := steps.Held(wf) && wf.Annotations[steps.InputAnnotation] != target.input.ID.String()
			if wf.Annotations[steps.AuthorAnnotation] != target.input.AuthorID || otherTurn {
				return receipt, apiutil.Conflict("the earlier steps belong to a different participant or turn", nil)
			}
		}
	}
	var pending []*steps.Component
	for i := range components {
		part := &components[i]
		if part.Existing == nil {
			pending = append(pending, part)
		}
	}
	fresh, apiErr := s.compileSteps(ctx, target, pending, earlier, tenant)
	if apiErr != nil {
		return receipt, apiErr
	}
	if len(fresh) > 0 && target.workflow == nil {
		if err := s.activateSteps(ctx, run); err != nil {
			return receipt, mapKubeHTTPError("mark steps active", err)
		}
	}
	for i, wf := range fresh {
		err = s.kube.client.Create(ctx, wf)
		if err == nil {
			pending[i].Existing = wf
			continue
		}
		// Creation may have committed before the connection failed.
		var existing wfv1.Workflow
		if s.kube.client.Get(ctx, client.ObjectKeyFromObject(wf), &existing) != nil {
			break
		}
		same := metav1.IsControlledBy(&existing, run) && steps.SameSubmission(&existing, wf)
		sameInput := existing.Annotations[steps.InputAnnotation] == wf.Annotations[steps.InputAnnotation]
		if !same || !sameInput {
			break
		}
		pending[i].Existing = &existing
	}
	if apiErr := s.releaseSteps(ctx, target, components); apiErr != nil {
		return receipt, apiErr
	}
	var remaining []string
	reuseOnly := true
	for _, part := range components {
		if part.Existing == nil {
			for _, def := range part.Request.Steps {
				remaining = append(remaining, *def.Name)
			}
			continue
		}
		receipt.Steps = append(receipt.Steps, part.Attempts()...)
		reuseOnly = reuseOnly && part.Reused
	}
	if len(remaining) > 0 {
		if len(receipt.Steps) == 0 {
			return receipt, mapKubeHTTPError("submit steps", err)
		}
		receipt.Remaining = &remaining
		receipt.Error = new("Submission interrupted before all attempts could be confirmed.")
	}
	if reuseOnly && saved == "" {
		_, err := s.storage.files.PutObject(ctx, &s3.PutObjectInput{
			Bucket:      &s.cfg.SkillStore.Bucket,
			Key:         &key,
			Body:        strings.NewReader(components[0].FrozenPlan),
			IfNoneMatch: new("*"),
		})
		if err != nil {
			return receipt, apiutil.RequestFailed(err)
		}
	}
	return receipt, nil
}

// releaseSteps registers the submission's held batches on its open turn or run,
// then lets Argo run them. Once registered, the manager finishes a release that
// fails here.
func (s *Service) releaseSteps(ctx context.Context, target stepTarget, components []steps.Component) *apiutil.APIError {
	var held []*wfv1.Workflow
	for i := range components {
		if wf := components[i].Existing; wf != nil && steps.Held(wf) {
			held = append(held, wf)
		}
	}
	if len(held) == 0 {
		return nil
	}
	var err error
	switch {
	case target.workflow != nil:
		err = s.registerRunSteps(ctx, target.workflow, held)
	default:
		err = s.execution().Register(ctx, chatTarget(target.run.Namespace, target.input), target.input.DispatchID, held)
	}
	for _, wf := range held {
		if err != nil {
			break
		}
		err = steps.Release(ctx, s.kube.client, wf)
		if err != nil && !errors.Is(err, steps.ErrCanceled) {
			slog.WarnContext(ctx, "release step batch", "namespace", wf.Namespace, "batch", wf.Name, "error", err)
			err = nil
		}
	}
	switch {
	case err == nil:
		return nil
	case errors.Is(err, agentexec.ErrBacklog):
		return apiutil.Conflict("this conversation has too many unfinished step batches. Wait for some to finish", err)
	case !errors.Is(err, agentexec.ErrClosed) && !errors.Is(err, steps.ErrCanceled):
		return mapKubeHTTPError("register steps", err)
	}
	for _, wf := range held {
		cancelErr := steps.Cancel(ctx, s.kube.client, wf)
		if client.IgnoreNotFound(cancelErr) != nil {
			slog.WarnContext(ctx, "cancel step batch", "namespace", wf.Namespace, "batch", wf.Name, "error", cancelErr)
		}
	}
	return stepsStopped(err)
}

func stepsStopped(cause error) *apiutil.APIError {
	return apiutil.NewError(http.StatusConflict, "turn_stopped", "This turn was stopped. Its steps will not run", cause)
}

// registerRunSteps competes with the run's end for its status.
func (s *Service) registerRunSteps(ctx context.Context, parent *agentzv1alpha1.WorkflowRun, held []*wfv1.Workflow) error {
	return retry.RetryOnConflict(retry.DefaultBackoff, func() error {
		run := &agentzv1alpha1.WorkflowRun{}
		if err := s.kube.client.Get(ctx, client.ObjectKeyFromObject(parent), run); err != nil {
			return err
		}
		running := run.Status.Phase == agentzv1alpha1.WorkflowRunPhaseRunning
		if run.UID != parent.UID || !run.DeletionTimestamp.IsZero() || !running {
			return agentexec.ErrClosed
		}
		patch := client.MergeFromWithOptions(run.DeepCopy(), client.MergeFromWithOptimisticLock{})
		for _, wf := range held {
			if !slices.Contains(run.Status.Batches, wf.UID) {
				run.Status.Batches = append(run.Status.Batches, wf.UID)
			}
		}
		return s.kube.client.Status().Patch(ctx, run, patch)
	})
}

// Reuse-only submissions have no new Workflow. Their plans expire with the run's files.
func (s *Service) loadStepReceipt(ctx context.Context, key string) (string, error) {
	object, err := s.storage.files.GetObject(ctx, &s3.GetObjectInput{Bucket: &s.cfg.SkillStore.Bucket, Key: &key})
	if errors.As(err, new(*s3types.NoSuchKey)) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	defer object.Body.Close()
	body, err := io.ReadAll(object.Body)
	return string(body), err
}

func invalidSteps(fields []gatewayapi.FieldError) *apiutil.APIError {
	return apiutil.BadRequest("steps are invalid. Correct the listed fields and retry", errBadRequest, fields...)
}

func (s *Service) compileSteps(ctx context.Context, target stepTarget, parts []*steps.Component, earlier []wfv1.Workflow, tenant string) ([]*wfv1.Workflow, *apiutil.APIError) {
	if len(parts) == 0 {
		return nil, nil
	}
	run := target.run
	var nodes []string
	if parent := target.workflow; parent != nil {
		if parent.Status.Phase != agentzv1alpha1.WorkflowRunPhaseRunning {
			message := fmt.Sprintf("workflow run is %s. Steps can only be submitted while it is Running", parent.Status.Phase)
			return nil, apiutil.Conflict(message, nil)
		}
		definition, err := workflow.RunDefinition(parent)
		if err != nil {
			return nil, mapKubeHTTPError("get workflow definition", err)
		}
		for _, node := range definition.Nodes {
			nodes = append(nodes, node.Name)
		}
	}
	key := client.ObjectKey{Namespace: run.Namespace, Name: run.Spec.AgentName}
	template := &wfv1.WorkflowTemplate{}
	templateKey := client.ObjectKey{
		Namespace: run.Namespace,
		Name:      key.Name + agentzv1alpha1.StepTemplateSuffix,
	}
	if err := s.kube.client.Get(ctx, templateKey, template); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, apiutil.Conflict("the Agent is not ready to run steps yet. Retry shortly", err)
		}
		return nil, apiutil.RequestFailed(err)
	}
	auth, _ := requestAuthState(ctx)
	owned := auth.workerAgent != nil && metav1.IsControlledBy(template, auth.workerAgent) && template.DeletionTimestamp.IsZero()
	if s.worker != nil && !owned {
		return nil, apiutil.Conflict("the agent step environment changed", nil)
	}
	var batches []steps.Batch
	for _, part := range parts {
		batch, fields := part.Resolve(run, target.workflow, nodes, earlier, template)
		if len(fields) > 0 {
			return nil, invalidSteps(fields)
		}
		batches = append(batches, batch)
	}
	var local kueue.LocalQueue
	var queue kueue.ClusterQueue
	err := s.kube.client.Get(ctx, key, &local)
	if err == nil {
		err = s.kube.client.Get(ctx, client.ObjectKey{Name: string(local.Spec.ClusterQueue)}, &queue)
	}
	if apierrors.IsNotFound(err) {
		return nil, apiutil.NewError(http.StatusConflict, "no_quota", "no quota configured for this Organisation", err)
	}
	if err != nil {
		return nil, apiutil.RequestFailed(err)
	}
	for _, batch := range batches {
		if reason := steps.OverQuota(batch, template, &queue); reason != "" {
			return nil, apiutil.NewError(http.StatusConflict, "exceeds_quota", reason, nil)
		}
	}
	var fresh []*wfv1.Workflow
	for i, part := range parts {
		wf := steps.Compile(run, tenant, batches[i], template, s.cfg.InternalK8sTokenAudience)
		part.Stamp(wf)
		if target.workflow == nil {
			wf.Annotations[steps.InputAnnotation] = target.input.ID.String()
			if s.worker != nil {
				wf.Annotations[steps.AuthorAnnotation] = target.input.AuthorID
				wf.Annotations[steps.DispatchAnnotation] = strconv.FormatInt(target.input.DispatchID, 10)
			}
		}
		err := s.stageSkills(ctx, steps.RunPrefix(tenant, run.Namespace, run.UID), wf)
		if err != nil {
			return nil, apiutil.RequestFailed(err)
		}
		fresh = append(fresh, wf)
	}
	return fresh, nil
}
