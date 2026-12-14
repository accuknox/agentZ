package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/accuknox/agentz/internal/authorization"
	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/scope"
	"github.com/accuknox/agentz/internal/steps"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

const stepInputAnnotation = "agentz.accuknox.com/step-input"

type stepTarget struct {
	run      *agentzv1alpha1.StepRun
	workflow *agentzv1alpha1.WorkflowRun
	input    uuid.UUID
}

// readSteps never allocates a StepRun. A browser reads as its user. An Agent
// reads a saved run's steps from that run's own session, and otherwise on
// behalf of the participant whose admitted input its root chat is answering.
func (s *Service) readSteps(ctx context.Context, agent string, kind gatewayapi.StepScope, id string, session *string, input *gatewayapi.StepInputHeader) (stepTarget, *apiutil.APIError) {
	auth, _ := requestAuthState(ctx)
	runAgent := auth.actorType == requestActorSystem && auth.actorName == agent && session != nil
	if auth.actorType != requestActorUser && !runAgent {
		return stepTarget{}, resourceForbidden(errors.New("caller is not the addressed Agent"))
	}
	access, apiErr := s.resolveAgentAccess(ctx, agent, authorization.OperationUseSharedAgent)
	if apiErr != nil {
		return stepTarget{}, apiErr
	}
	if auth.actorType == requestActorSystem {
		if kind == gatewayapi.StepScopeKindWorkflow && input == nil {
			return s.workflowSteps(ctx, access, agent, id, *session, false)
		}
		if input == nil || kind == gatewayapi.StepScopeKindChat && *session != id {
			return stepTarget{}, resourceForbidden(errors.New("expected a participant's input in this chat"))
		}
		ctx, access, apiErr = s.stepInputAuthor(ctx, access, agent, *session, *input, false)
		if apiErr != nil {
			return stepTarget{}, apiErr
		}
	}
	if kind == gatewayapi.StepScopeKindWorkflow {
		return s.workflowSteps(ctx, access, agent, id, "", false)
	}
	return s.chatSteps(ctx, access, agent, id, false)
}

// Hold the same lock as Stop until submission is durable. Release it before
// waiting on workers or cancellation cleanup.
func (s *Service) writeSteps(ctx context.Context, agent string, kind gatewayapi.StepScope, id, session string, input *gatewayapi.StepInputHeader, create bool) (stepTarget, func(), *apiutil.APIError) {
	auth, _ := requestAuthState(ctx)
	if auth.actorType != requestActorSystem || auth.actorName != agent || session == "" {
		cause := errors.New("expected Agent service account and runtime session")
		return stepTarget{}, nil, apiutil.Forbidden("only the run's Agent can reach its steps", cause)
	}
	access, apiErr := s.resolveAgentAccess(ctx, agent, authorization.OperationUseSharedAgent)
	if apiErr != nil {
		return stepTarget{}, nil, apiErr
	}
	if kind == gatewayapi.StepScopeKindWorkflow {
		_, release, err := lockGatewayResource(ctx, s.db.locks, "steps/"+access.namespace+"/"+id, false)
		if err != nil {
			return stepTarget{}, nil, apiutil.RequestFailed(err)
		}
		target, apiErr := s.workflowSteps(ctx, access, agent, id, session, create)
		if apiErr == nil && target.run == nil {
			apiErr = apiutil.Conflict("the workflow has no active steps", nil)
		}
		if apiErr != nil {
			release()
			return stepTarget{}, nil, apiErr
		}
		return target, release, nil
	}
	if kind != gatewayapi.StepScopeKindChat || session != id || input == nil {
		return stepTarget{}, nil, resourceForbidden(errors.New("expected the originating root chat and input"))
	}
	release, err := s.lockChatInputs(ctx, access.workspaceID, agent, id, "")
	if err != nil {
		return stepTarget{}, nil, mapGatewayStoreError("lock chat", err)
	}
	target, apiErr := s.chatStepMutation(ctx, access, agent, id, *input, create)
	if apiErr != nil {
		release()
		return stepTarget{}, nil, apiErr
	}
	return target, release, nil
}

func (s *Service) workflowSteps(ctx context.Context, access resourceAccess, agent, id, session string, create bool) (stepTarget, *apiutil.APIError) {
	parent := &agentzv1alpha1.WorkflowRun{}
	err := s.kube.client.Get(ctx, client.ObjectKey{Namespace: access.namespace, Name: id}, parent)
	if err != nil {
		return stepTarget{}, mapKubeHTTPError("workflow run", err)
	}
	if parent.Spec.AgentName != agent {
		return stepTarget{}, apiutil.NotFound("workflow run not found", pgx.ErrNoRows)
	}
	if session != "" && parent.Status.SessionID != session {
		cause := errors.New("caller session is not the run session")
		return stepTarget{}, apiutil.Forbidden("only the run's own session can orchestrate its steps", cause)
	}
	if err := s.authorizeRunDelivery(ctx, agent, parent); err != nil {
		return stepTarget{}, mapGatewayStoreError("access workflow run", err)
	}
	run, err := s.workflowStepRun(ctx, parent, create && parent.Status.Phase == agentzv1alpha1.WorkflowRunPhaseRunning)
	if err != nil {
		return stepTarget{}, mapKubeHTTPError("step run", err)
	}
	return stepTarget{workflow: parent, run: run}, nil
}

func (s *Service) chatStepMutation(ctx context.Context, access resourceAccess, agent, session string, input uuid.UUID, create bool) (stepTarget, *apiutil.APIError) {
	ctx, access, apiErr := s.stepInputAuthor(ctx, access, agent, session, input, true)
	if apiErr != nil {
		return stepTarget{}, apiErr
	}
	target, apiErr := s.chatSteps(ctx, access, agent, session, create)
	if apiErr != nil {
		return stepTarget{}, apiErr
	}
	if target.run == nil {
		return stepTarget{}, apiutil.NotFound("no steps in this conversation", pgx.ErrNoRows)
	}
	target.input = input
	return target, nil
}

// stepInputAuthor restores the participant on whose authority an Agent acts:
// the author of an admitted input of the Agent's live root chat.
func (s *Service) stepInputAuthor(ctx context.Context, access resourceAccess, agent, session string, id uuid.UUID, mutate bool) (context.Context, resourceAccess, *apiutil.APIError) {
	row, err := s.db.queries.GatewayStepInput(ctx, gatewaydb.GatewayStepInputParams{
		ID:          id,
		WorkspaceID: access.workspaceID,
		AgentName:   agent,
		SessionID:   session,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, access, resourceForbidden(errors.New("this input cannot reach steps from this chat"))
	}
	if err != nil {
		return nil, access, mapGatewayStoreError("authorize step input", err)
	}
	if mutate && row.Origin == gatewaydb.ChatInputOriginUser {
		var content gatewayapi.ChatInputContent
		if err := json.Unmarshal(row.Content, &content); err != nil {
			return nil, access, apiutil.RequestFailed(err)
		}
		if content.Agent != nil && *content.Agent == "plan" {
			return nil, access, resourceForbidden(errors.New("cannot change steps in Plan mode"))
		}
	}
	author := context.WithValue(ctx, authContextKey{}, chatInputAuthor(row))
	access, apiErr := s.resolveAgentAccess(author, agent, authorization.OperationUseSharedAgent)
	return author, access, apiErr
}

func (s *Service) chatSteps(ctx context.Context, access resourceAccess, agent, session string, create bool) (stepTarget, *apiutil.APIError) {
	root, eligible, err := s.authorizeChat(ctx, access, agent, session)
	if err != nil {
		return stepTarget{}, mapGatewayStoreError("access chat", err)
	}
	if !eligible {
		return stepTarget{}, resourceForbidden(errors.New("only root conversations can run steps"))
	}
	if create {
		if err := s.guardThread(ctx, access, root, false); err != nil {
			return stepTarget{}, mapGatewayStoreError("submit steps", err)
		}
	}
	agt := &agentzv1alpha1.Agent{}
	key := client.ObjectKey{Namespace: access.namespace, Name: agent}
	if err := s.kube.live.Get(ctx, key, agt); err != nil {
		return stepTarget{}, mapKubeHTTPError("get Agent", err)
	}
	if !agt.DeletionTimestamp.IsZero() {
		return stepTarget{}, apiutil.Conflict("Agent is being deleted", nil)
	}
	digest := sha256.Sum256(fmt.Appendf(nil, "%s/%s/%d", agt.UID, session, root.Generation))
	key.Name = fmt.Sprintf("chat-%x", digest[:20])
	run := &agentzv1alpha1.StepRun{}
	err = s.kube.client.Get(ctx, key, run)
	switch {
	case apierrors.IsNotFound(err):
		if !create {
			return stepTarget{}, nil
		}
		sandbox, err := s.agentSandbox(ctx, agt)
		if err != nil {
			return stepTarget{}, mapKubeHTTPError("get Agent sandbox", err)
		}
		if sandbox.Status.Environment.Image == "" {
			return stepTarget{}, apiutil.Conflict("the Agent environment is not ready", nil)
		}
		run.ObjectMeta = metav1.ObjectMeta{
			Namespace: key.Namespace,
			Name:      key.Name,
			Labels:    map[string]string{agentzv1alpha1.AgentLabel: agent},
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: agentzv1alpha1.SchemeGroupVersion.String(),
				Kind:       "Agent",
				Name:       agent,
				UID:        agt.UID,
				Controller: new(true),
			}},
		}
		run.Spec = agentzv1alpha1.StepRunSpec{
			AgentName:   agent,
			SessionID:   session,
			Generation:  root.Generation,
			Environment: sandbox.Status.Environment,
		}
		if err := s.kube.client.Create(ctx, run); err != nil {
			return stepTarget{}, mapKubeHTTPError("create step run", err)
		}
	case err != nil:
		return stepTarget{}, mapKubeHTTPError("get step run", err)
	}
	bound := run.Spec.AgentName == agent && run.Spec.SessionID == session && run.Spec.Generation == root.Generation
	if !bound || !metav1.IsControlledBy(run, agt) || !run.DeletionTimestamp.IsZero() {
		return stepTarget{}, resourceForbidden(errors.New("step run is no longer bound to this conversation"))
	}
	return stepTarget{run: run}, nil
}

func (s *Service) agentSandbox(ctx context.Context, agt *agentzv1alpha1.Agent) (*agentzv1alpha1.Sandbox, error) {
	ref := agt.Spec.SandboxRef
	ns, err := scope.SelectedNamespace(ctx, s.kube.client, agt.Namespace, scope.Selection{
		Scope: ref.Scope,
		Kind:  agentzv1alpha1.OrganizationResourceKindSandbox,
		Name:  ref.Name,
	})
	if err != nil {
		return nil, err
	}
	var sandbox agentzv1alpha1.Sandbox
	err = s.kube.client.Get(ctx, client.ObjectKey{Namespace: ns, Name: ref.Name}, &sandbox)
	return &sandbox, err
}

func (s *Service) stopChatSteps(ctx context.Context, access resourceAccess, agent, session string, deleting bool) error {
	var runs agentzv1alpha1.StepRunList
	labels := client.MatchingLabels{agentzv1alpha1.AgentLabel: agent}
	err := s.kube.client.List(ctx, &runs, client.InNamespace(access.namespace), labels)
	if err != nil {
		return err
	}
	for i := range runs.Items {
		run := &runs.Items[i]
		owner := metav1.GetControllerOf(run)
		if owner == nil || owner.Kind != "Agent" || owner.Name != agent || run.Spec.SessionID != session {
			continue
		}
		if deleting {
			err := s.kube.client.Delete(ctx, run, client.Preconditions{UID: &run.UID})
			if client.IgnoreNotFound(err) != nil {
				return err
			}
			continue
		}
		batches, err := steps.Batches(ctx, s.kube.client, run)
		if err != nil {
			return err
		}
		for j := range batches {
			wf := &batches[j]
			if steps.Settled(wf) || steps.Canceling(wf) {
				continue
			}
			if err := steps.Cancel(ctx, s.kube.client, wf); client.IgnoreNotFound(err) != nil {
				return err
			}
		}
	}
	return nil
}

func (s *Service) workflowStepRun(ctx context.Context, parent *agentzv1alpha1.WorkflowRun, create bool) (*agentzv1alpha1.StepRun, error) {
	run, err := steps.ForWorkflow(ctx, s.kube.client, parent)
	if err != nil || run != nil || !create {
		return run, err
	}
	run = steps.WorkflowOwner(parent)
	err = s.kube.client.Create(ctx, run)
	if apierrors.IsAlreadyExists(err) {
		return steps.ForWorkflow(ctx, s.kube.client, parent)
	}
	return run, err
}
