package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/accuknox/agentz/internal/authorization"
	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	pb "github.com/accuknox/agentz/internal/runtime/runtimepb"
)

func stepInspection(params gatewayapi.GetStepsParams) *pb.StepInspection {
	req := &pb.StepInspection{Detail: params.Detail != nil && *params.Detail}
	if params.Name != nil {
		req.Names = *params.Name
	}
	if params.StepId != nil {
		req.StepIds = *params.StepId
	}
	if params.Offset != nil && *params.Offset > 0 {
		req.Offset = uint64(*params.Offset)
	}
	if params.Limit != nil && *params.Limit > 0 {
		req.Limit = uint64(*params.Limit)
	}
	return req
}

func (s *Service) remoteSteps(ctx context.Context, agent string, scope gatewayapi.StepScope, id string, params gatewayapi.GetStepsParams) (gatewayapi.GetStepsResponse, *apiutil.APIError) {
	var view gatewayapi.GetStepsResponse
	auth, _ := requestAuthState(ctx)
	if auth.actorType != requestActorUser {
		return view, resourceForbidden(errors.New("only a participant may read remote steps"))
	}
	req := stepInspection(params)
	var access resourceAccess
	switch scope {
	case gatewayapi.StepScopeKindChat:
		ref, apiErr := s.conversationRef(ctx, agent, id)
		if apiErr != nil {
			return view, apiErr
		}
		req.Conversation = ref
	default:
		var apiErr *apiutil.APIError
		access, apiErr = s.resolveAgentAccess(ctx, agent, authorization.OperationUseSharedAgent)
		if apiErr != nil {
			return view, apiErr
		}
		ref, apiErr := s.agentRef(ctx, access, agent)
		if apiErr != nil {
			return view, apiErr
		}
		req.Conversation = &pb.ConversationRef{Agent: ref}
		req.WorkflowRun = id
	}
	conn, err := s.clusterConn(req.Conversation.Agent.Scope.InstallationId)
	if err != nil {
		return view, stepFileError(err)
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	stream, err := pb.NewStepExecutionClient(conn).Inspect(ctx, req)
	if err != nil {
		return view, stepFileError(err)
	}
	var raw []byte
	for {
		part, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return view, stepFileError(err)
		}
		if len(part.DeliveryJson) != 0 {
			visible, err := s.visibleRun(ctx, access, gatewaydb.WorkflowRun{
				AgentName: agent,
				RunName:   id,
				Delivery:  part.DeliveryJson,
			})
			if err != nil {
				return view, apiutil.RequestFailed(err)
			}
			if !visible {
				return view, runNotFound(id)
			}
		}
		if len(raw)+len(part.StatusJson) > 32<<20 {
			return view, apiutil.RequestFailed(errors.New("step status exceeds response limit"))
		}
		raw = append(raw, part.StatusJson...)
	}
	if err := json.Unmarshal(raw, &view); err != nil {
		return view, apiutil.RequestFailed(err)
	}
	return view, nil
}

func (s *Service) receiveStepResults(ctx context.Context, installation uuid.UUID, organizationID string) error {
	client := pb.NewStepExecutionClient(s.clusters.Conn(installation))
	stream, err := client.Pending(ctx, &pb.StepDestination{
		InstallationId: installation.String(),
		OrganizationId: organizationID,
	})
	if err != nil {
		return err
	}
	for {
		result, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		suppressed, err := s.enqueueWorkerSteps(ctx, installation, organizationID, result)
		if err == nil {
			_, err = client.Acknowledge(ctx, &pb.StepAcknowledgement{Receipt: result.Receipt, Suppressed: suppressed})
		}
		if err != nil {
			slog.WarnContext(
				ctx, "receive worker step results", "installation", installation,
				"delivery", result.GetReceipt().GetDeliveryId(), "error", err,
			)
		}
	}
}

// The connection identifies the installation, and the original CP input
// identifies the participant. Neither is chosen by a result report.
func (s *Service) enqueueWorkerSteps(ctx context.Context, installation uuid.UUID, organizationID string, result *pb.StepResult) (bool, error) {
	receipt := result.GetReceipt()
	conversation := receipt.GetConversation()
	agent := conversation.GetAgent()
	scope := agent.GetScope()
	workspace := scope.GetWorkspace()
	inputID, err := uuid.Parse(result.GetInputId())
	sameInstallation := scope.GetInstallationId() == installation.String() && workspace.GetInstallationId() == installation.String()
	valid := receipt.GetRunUid() != "" && len(result.StepIds) > 0 && workspace.GetOrganizationId() == organizationID
	if err != nil || !valid || !sameInstallation {
		return false, errors.New("invalid step result identity")
	}
	_, err = uuid.Parse(receipt.DeliveryId)
	if err != nil {
		return false, err
	}
	ws, err := s.db.queries.GatewayGetWorkspace(ctx, gatewaydb.GatewayGetWorkspaceParams{
		ID:             workspace.WorkspaceId,
		OrganizationID: organizationID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	placed := ws.InstallationID.Valid && ws.InstallationID.Bytes == installation
	sameWorker := ws.WorkerUid.Valid && ws.WorkerUid.String == workspace.Uid
	ready := !ws.DeletedAt.Valid && ws.State == gatewaydb.WorkspaceStateReady
	if !placed || !sameWorker || !ready {
		return true, nil
	}
	release, err := s.lockChatInputs(ctx, ws.ID, agent.Name, conversation.SessionId, "")
	if err != nil {
		return false, err
	}
	defer release()
	input, err := s.db.queries.GatewayStepInput(ctx, gatewaydb.GatewayStepInputParams{
		ID:          inputID,
		WorkspaceID: ws.ID,
		AgentName:   agent.Name,
		SessionID:   conversation.SessionId,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	sameChat := input.Generation == conversation.Generation && input.AgentUid == agent.Uid
	if !sameChat || input.AuthorID != result.ActorId || input.OrganizationID != organizationID {
		return true, nil
	}
	ctx = placedAgents(context.WithValue(ctx, authContextKey{}, chatInputAuthor(input)))
	access, apiErr := s.resolveAgentAccess(ctx, agent.Name, authorization.OperationUseSharedAgent)
	if apiErr != nil {
		if apiErr.Status == http.StatusNotFound || apiErr.Status == http.StatusForbidden {
			return true, nil
		}
		return false, apiErr
	}
	if access.installationID != installation.String() {
		return true, nil
	}
	current, apiErr := s.agentRef(ctx, access, agent.Name)
	if apiErr != nil {
		if apiErr.Status == http.StatusNotFound {
			return true, nil
		}
		return false, apiErr
	}
	if current.Uid != agent.Uid || current.ResourceId != agent.ResourceId {
		return true, nil
	}
	raw, err := stepResultContent(result.StepIds, result.Summary)
	if err != nil {
		return false, err
	}
	claimed, err := s.db.queries.GatewayEnqueueStepResults(ctx, gatewaydb.GatewayEnqueueStepResultsParams{
		RunUid:         installation.String() + "/" + receipt.RunUid,
		WorkspaceID:    ws.ID,
		AgentName:      agent.Name,
		SessionID:      conversation.SessionId,
		Generation:     input.Generation,
		StepIds:        result.StepIds,
		AuthorID:       input.AuthorID,
		AuthorName:     input.AuthorName,
		OrganizationID: organizationID,
		ID:             uuid.New(),
		WorkerContent:  raw,
	})
	if err == nil && len(claimed) > 0 {
		s.notifyChatInput(ctx, input)
	}
	return false, err
}
