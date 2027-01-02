package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"io"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/emptypb"

	"github.com/accuknox/agentz/internal/agentexec"
	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	workflowdb "github.com/accuknox/agentz/internal/gateway/workflow/db"
	"github.com/accuknox/agentz/internal/runtime"
	"github.com/accuknox/agentz/internal/runtime/configuration"
	pb "github.com/accuknox/agentz/internal/runtime/runtimepb"
)

type evaluationTarget struct {
	agent     *pb.AgentRef
	check     func(context.Context, *pb.EvaluationCheck) (*emptypb.Empty, error)
	candidate func(context.Context, *pb.EvaluationCandidate) (*gatewayapi.EvaluationExecution, string, error)
	remove    func(context.Context, *pb.EvaluationCleanup) (*pb.EvaluationRemoval, error)
	judge     func(context.Context) (gatewayapi.ClientWithResponsesInterface, error)
}

func (s *Service) evaluationTarget(ctx context.Context, access resourceAccess, name string) (evaluationTarget, *apiutil.APIError) {
	ref, apiErr := s.agentRef(ctx, access, name)
	if apiErr != nil {
		return evaluationTarget{}, apiErr
	}
	if access.installationID == "" {
		target := configuration.Target{Reader: s.kube.authorityReader(), Writer: s.kube.client}
		local := runtime.HostedEvaluations(target, access.namespace, s.execution())
		return evaluationTarget{
			agent:     ref,
			check:     local.Check,
			candidate: local.Advance,
			remove:    local.Remove,
			judge: func(ctx context.Context) (gatewayapi.ClientWithResponsesInterface, error) {
				if err := s.wakeAgent(ctx, access.namespace, name); err != nil {
					return nil, err
				}
				return s.openChatAgent(ctx, agentexec.Target{Namespace: access.namespace, Agent: name, AgentUID: ref.Uid})
			},
		}, nil
	}
	conn, err := s.clusterConn(access.installationID)
	if err != nil {
		return evaluationTarget{}, configurationError(err)
	}
	remote := pb.NewEvaluationsClient(conn)
	return evaluationTarget{
		agent:  ref,
		check:  remoteCall(remote.Check),
		remove: remoteCall(remote.Remove),
		candidate: func(ctx context.Context, req *pb.EvaluationCandidate) (*gatewayapi.EvaluationExecution, string, error) {
			stream, err := remote.Candidate(ctx, req)
			if err != nil {
				return nil, "", err
			}
			var raw []byte
			var uid string
			for {
				chunk, err := stream.Recv()
				if errors.Is(err, io.EOF) {
					break
				}
				if err != nil {
					return nil, "", err
				}
				if uid != "" && uid != chunk.Uid {
					return nil, "", errors.New("candidate changed while reading evidence")
				}
				uid = chunk.Uid
				raw = append(raw, chunk.ExecutionJson...)
			}
			var execution gatewayapi.EvaluationExecution
			if err := json.Unmarshal(raw, &execution); err != nil {
				return nil, "", err
			}
			return &execution, uid, nil
		},
		judge: func(ctx context.Context) (gatewayapi.ClientWithResponsesInterface, error) {
			_, err := pb.NewAgentLifecycleClient(conn).Wake(ctx, &pb.WakeAgentRequest{Agent: ref})
			if err != nil {
				return nil, err
			}
			return (&nativeEndpoint{s: s, ref: ref}).client(name)
		},
	}, nil
}

func (t evaluationTarget) validate(ctx context.Context, definition *gatewayapi.Workflow, models []gatewayapi.EvaluationModel, judge gatewayapi.EvaluationModel, inputs []byte) *apiutil.APIError {
	req := &pb.EvaluationCheck{Agent: t.agent}
	var err error
	if definition != nil {
		if definition.Publication == nil || definition.Publication.ActiveRevision == nil {
			return apiutil.Conflict("Publish the workflow before evaluating it", nil)
		}
		req.WorkflowName = definition.WorkflowName
		req.Revision = definition.Publication.ActiveRevision.String()
	}
	for _, model := range models {
		raw, err := json.Marshal(model)
		if err != nil {
			return apiutil.RequestFailed(err)
		}
		req.ModelsJson = append(req.ModelsJson, raw)
	}
	if req.JudgeJson, err = json.Marshal(judge); err != nil {
		return apiutil.RequestFailed(err)
	}
	if t.agent.Scope.InstallationId != "" && proto.Size(req)+len(inputs) > maxWorkflowMessage {
		return apiutil.BadRequest("The evaluation settings and inputs are too large for this cluster", nil)
	}
	if _, err := t.check(ctx, req); err != nil {
		return workflowError(err)
	}
	return nil
}

// evaluationWork is scoped to a single database claim. Only its holder can
// reserve a billed effect, and only once per candidate or native message ID.
type evaluationWork struct {
	*Service
	evaluationTarget
	access resourceAccess
	job    workflowdb.WorkflowRunEvaluation
	uids   map[string]string
	issue  func(context.Context, workflowdb.RunEvaluationIssueParams) (int64, error)
}

func (s *Service) evaluationWork(ctx context.Context, claim workflowdb.RunEvaluationClaimRow) (*evaluationWork, error) {
	job := claim.WorkflowRunEvaluation
	a := resourceAccess{
		userID:         job.OwnerID,
		organizationID: job.OrganizationID,
		workspaceID:    job.WorkspaceID,
		namespace:      job.TenantNamespace,
	}
	row, apiErr := s.configurationPlacement(ctx, &a)
	if apiErr != nil {
		return nil, apiErr
	}
	if row.Namespace != job.TenantNamespace {
		return nil, errors.New("evaluation workspace changed")
	}
	target, apiErr := s.evaluationTarget(ctx, a, job.AgentName)
	if apiErr != nil {
		return nil, apiErr
	}
	if target.agent.Uid != claim.AgentUid {
		return nil, errors.New("evaluation agent changed")
	}
	w := &evaluationWork{
		Service:          s,
		evaluationTarget: target,
		access:           a,
		job:              job,
		issue:            workflowdb.New(s.db.pool).RunEvaluationIssue,
	}
	if err := json.Unmarshal(job.RunUids, &w.uids); err != nil {
		return nil, err
	}
	return w, nil
}

func (w *evaluationWork) reserve(ctx context.Context, effect string) error {
	if err := w.applyScheduleRestrictions(ctx, w.access, w.job.AgentName); err != nil {
		return err
	}
	n, err := w.issue(ctx, workflowdb.RunEvaluationIssueParams{
		ID:         w.job.ID,
		LeaseToken: w.job.LeaseToken,
		Effect:     effect,
	})
	if err != nil {
		return err
	}
	if n == 0 {
		return errors.New("evaluation dispatch already reserved or claim lost")
	}
	w.job.Issued = append(w.job.Issued, effect)
	return nil
}

func (w *evaluationWork) unissued(ctx context.Context, effect string, cause error) error {
	err := workflowdb.New(w.db.pool).RunEvaluationUndelivered(ctx, workflowdb.RunEvaluationUndeliveredParams{
		ID:         w.job.ID,
		LeaseToken: w.job.LeaseToken,
		Effect:     effect,
	})
	return errors.Join(cause, err)
}
