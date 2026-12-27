package gateway

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/accuknox/agentz/internal/agentexec"
	"github.com/accuknox/agentz/internal/authorization"
	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/scope"
	"github.com/accuknox/agentz/internal/steps"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

const stepInputAnnotation = steps.InputAnnotation

type stepTarget struct {
	run      *agentzv1alpha1.StepRun
	workflow *agentzv1alpha1.WorkflowRun
	input    gatewaydb.ChatInput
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
	if s.worker != nil {
		if !runAgent {
			return stepTarget{}, resourceForbidden(errors.New("expected the run session"))
		}
		return s.workerStepScope(ctx, auth, kind, id, *session, input, false, false)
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
		ctx, access, _, apiErr = s.stepInputAuthor(ctx, access, agent, *session, *input, false)
		if apiErr != nil {
			return stepTarget{}, apiErr
		}
	}
	if kind == gatewayapi.StepScopeKindWorkflow {
		return s.workflowSteps(ctx, access, agent, id, "", false)
	}
	return s.chatSteps(ctx, access, agent, id, false)
}

// Hold the admission lock until submission is durable, so replays plan against
// one snapshot. Stop does not depend on it. Release it before waiting on
// workers or cancellation cleanup.
func (s *Service) writeSteps(ctx context.Context, agent string, kind gatewayapi.StepScope, id, session string, input *gatewayapi.StepInputHeader, create bool) (stepTarget, func(), *apiutil.APIError) {
	auth, _ := requestAuthState(ctx)
	if auth.actorType != requestActorSystem || auth.actorName != agent || session == "" {
		cause := errors.New("expected Agent service account and runtime session")
		return stepTarget{}, nil, apiutil.Forbidden("only the run's Agent can reach its steps", cause)
	}
	if s.worker != nil {
		release, err := s.worker.lock(ctx, auth.tenantNamespace+"/"+agent+"/"+string(kind)+"/"+id)
		if err != nil {
			return stepTarget{}, nil, apiutil.RequestFailed(err)
		}
		target, apiErr := s.workerStepScope(ctx, auth, kind, id, session, input, true, create)
		if apiErr == nil && target.run == nil {
			apiErr = apiutil.NotFound("no steps in this session", nil)
		}
		if apiErr != nil {
			release()
			return stepTarget{}, nil, apiErr
		}
		return target, release, nil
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
	if s.worker != nil && create && parent.Status.Phase != agentzv1alpha1.WorkflowRunPhaseRunning {
		return stepTarget{}, apiutil.Conflict("this workflow is not running", nil)
	}
	run, err := s.workflowStepRun(ctx, parent, create && parent.Status.Phase == agentzv1alpha1.WorkflowRunPhaseRunning)
	if err != nil {
		return stepTarget{}, mapKubeHTTPError("step run", err)
	}
	return stepTarget{workflow: parent, run: run}, nil
}

func (s *Service) chatStepMutation(ctx context.Context, access resourceAccess, agent, session string, input uuid.UUID, create bool) (stepTarget, *apiutil.APIError) {
	ctx, access, row, apiErr := s.stepInputAuthor(ctx, access, agent, session, input, true)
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
	target.input = row
	return target, nil
}

// stepInputAuthor restores the participant on whose authority an Agent acts:
// the author of an admitted input of the Agent's live root chat.
func (s *Service) stepInputAuthor(ctx context.Context, access resourceAccess, agent, session string, id uuid.UUID, mutate bool) (context.Context, resourceAccess, gatewaydb.ChatInput, *apiutil.APIError) {
	row, err := s.db.queries.GatewayStepInput(ctx, gatewaydb.GatewayStepInputParams{
		ID:          id,
		WorkspaceID: access.workspaceID,
		AgentName:   agent,
		SessionID:   session,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, access, row, resourceForbidden(errors.New("this input cannot reach steps from this chat"))
	}
	if err != nil {
		return nil, access, row, mapGatewayStoreError("authorize step input", err)
	}
	if mutate && row.Origin == gatewaydb.ChatInputOriginUser {
		var content gatewayapi.ChatInputContent
		if err := json.Unmarshal(row.Content, &content); err != nil {
			return nil, access, row, apiutil.RequestFailed(err)
		}
		if content.Agent != nil && *content.Agent == "plan" {
			return nil, access, row, resourceForbidden(errors.New("cannot change steps in Plan mode"))
		}
	}
	author := context.WithValue(ctx, authContextKey{}, chatInputAuthor(row))
	access, apiErr := s.resolveAgentAccess(author, agent, authorization.OperationUseSharedAgent)
	return author, access, row, apiErr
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
	return s.chatStepRun(ctx, agt, session, root.Generation, create)
}

func (s *Service) chatStepRun(ctx context.Context, agt *agentzv1alpha1.Agent, session string, generation int64, create bool) (stepTarget, *apiutil.APIError) {
	agent := agt.Name
	key := client.ObjectKeyFromObject(agt)
	if !agt.DeletionTimestamp.IsZero() {
		return stepTarget{}, apiutil.Conflict("Agent is being deleted", nil)
	}
	key.Name = steps.ChatRunName(agt.UID, session, generation)
	run := &agentzv1alpha1.StepRun{}
	err := s.kube.client.Get(ctx, key, run)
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
			Generation:  generation,
			Environment: sandbox.Status.Environment,
		}
		if err := s.kube.client.Create(ctx, run); err != nil {
			return stepTarget{}, mapKubeHTTPError("create step run", err)
		}
	case err != nil:
		return stepTarget{}, mapKubeHTTPError("get step run", err)
	}
	bound := run.Spec.AgentName == agent && run.Spec.SessionID == session && run.Spec.Generation == generation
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

// deleteChatSteps deletes the StepRuns of a deleted conversation. The manager
// cancels their batches.
func (s *Service) deleteChatSteps(ctx context.Context, access resourceAccess, agent, session string) error {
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
		err := s.kube.client.Delete(ctx, run, client.Preconditions{UID: &run.UID})
		if client.IgnoreNotFound(err) != nil {
			return err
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

// One worker serves local tools. Serialize planning only within one StepRun.
// Durable registration, release and Stop still contend on resource versions.
func (w *workerTools) lock(ctx context.Context, key string) (func(), error) {
	done := make(chan struct{})
	for {
		other, loaded := w.submissions.LoadOrStore(key, done)
		if !loaded {
			return func() { w.submissions.Delete(key); close(done) }, nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-other.(chan struct{}):
		}
	}
}

func (s *Service) workerStepScope(ctx context.Context, auth requestAuth, kind gatewayapi.StepScope, id, session string, input *gatewayapi.StepInputHeader, write, create bool) (stepTarget, *apiutil.APIError) {
	agt := auth.workerAgent
	denied := resourceForbidden(errors.New("expected the originating session and input"))
	if agt == nil || session == "" || agt.Name != auth.actorName || agt.Namespace != auth.tenantNamespace {
		return stepTarget{}, denied
	}
	access := resourceAccess{namespace: agt.Namespace, workspaceID: auth.workspaceID}
	if kind == gatewayapi.StepScopeKindWorkflow && input == nil {
		return s.workflowSteps(ctx, access, agt.Name, id, session, create)
	}
	if input == nil || kind == gatewayapi.StepScopeKindChat && session != id || write && kind != gatewayapi.StepScopeKindChat {
		return stepTarget{}, denied
	}
	scope := agentexec.Target{
		Namespace:   agt.Namespace,
		WorkspaceID: auth.workspaceID,
		Agent:       agt.Name,
		AgentUID:    string(agt.UID),
		Session:     session,
	}
	in, err := s.execution().StepInput(ctx, scope, *input, write)
	if errors.Is(err, agentexec.ErrClosed) {
		return stepTarget{}, apiutil.NewError(409, "turn_stopped", "This turn was stopped. Its steps will not run", err)
	}
	if errors.Is(err, agentexec.ErrConflict) {
		return stepTarget{}, denied
	}
	if err != nil {
		return stepTarget{}, apiutil.RequestFailed(err)
	}
	if kind == gatewayapi.StepScopeKindWorkflow {
		return s.workflowSteps(ctx, access, agt.Name, id, "", false)
	}
	target, apiErr := s.chatStepRun(ctx, agt, session, in.Generation, create)
	target.input = gatewaydb.ChatInput{
		ID:             in.ID,
		AgentName:      in.Agent,
		AgentUid:       in.AgentUID,
		WorkspaceID:    in.WorkspaceID,
		SessionID:      in.Session,
		Generation:     in.Generation,
		DispatchID:     in.DispatchID,
		AuthorID:       in.Actor.Id,
		OrganizationID: auth.organizationID,
	}
	return target, apiErr
}
