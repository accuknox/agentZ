package gateway

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/accuknox/agentz/internal/authorization"
	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/link"
	"github.com/accuknox/agentz/internal/runtime"
	pb "github.com/accuknox/agentz/internal/runtime/runtimepb"
)

const (
	// transferRecheck bounds how long a transfer outlives a revoked grant.
	transferRecheck = 15 * time.Second
	transferLimit   = 2 * time.Hour
)

// whileAuthorized returns a context that ends once authorize refuses the
// caller, or their login session or credential ends. The caller has already
// passed authorize. An interrupted reader can resume from where it stopped.
func (s *Service) whileAuthorized(ctx context.Context, authorize func(context.Context) *apiutil.APIError) (context.Context, context.CancelFunc) {
	auth, _ := requestAuthState(ctx)
	deadline := time.Now().Add(transferLimit)
	expiry := auth.apiKeyExpiry
	browser := auth.claims != nil && auth.claims.BrowserSessionID != ""
	if auth.claims != nil && auth.claims.ExpiresAt != nil && !browser {
		expiry = auth.claims.ExpiresAt.Time
	}
	if !expiry.IsZero() && expiry.Before(deadline) {
		deadline = expiry
	}
	ctx, cancel := context.WithDeadline(ctx, deadline)
	go func() {
		defer cancel()
		ticker := time.NewTicker(transferRecheck)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
			if browser {
				expiry, err := s.db.queries.GatewayGetBrowserSessionExpiry(ctx, gatewaydb.GatewayGetBrowserSessionExpiryParams{
					ID:     auth.claims.BrowserSessionID,
					UserID: auth.claims.UserID,
				})
				if err != nil || !time.Now().Before(expiry) {
					return
				}
			}
			if authorize(ctx) != nil {
				return
			}
		}
	}()
	return ctx, cancel
}

// writeContent streams resp to w. It aborts the connection when the content
// ends early, so that a client never takes a partial body for a whole one.
func writeContent(ctx context.Context, w http.ResponseWriter, resp *http.Response) {
	defer resp.Body.Close()
	headers := []string{
		"Content-Type", "Content-Length", "Content-Range", "Content-Disposition",
		"Accept-Ranges", "ETag", "Last-Modified",
	}
	for _, name := range headers {
		if value := resp.Header.Get(name); value != "" {
			w.Header().Set(name, value)
		}
	}
	w.Header().Set("X-Content-Type-Options", "nosniff")
	stop := context.AfterFunc(ctx, func() {
		// A reader that stopped would otherwise hold the write forever.
		_ = http.NewResponseController(w).SetWriteDeadline(time.Now())
	})
	w.WriteHeader(resp.StatusCode)
	_, err := io.Copy(w, resp.Body)
	if !stop() || err != nil {
		panic(http.ErrAbortHandler)
	}
}

const (
	downloadRoute = "/api/downloads"
	// downloadTicketTTL leaves time to resume a large download. Each use
	// checks the caller's access again.
	downloadTicketTTL = time.Hour
)

// createRemoteDownload returns a URL for a file that steps stored on a customer
// cluster. The URL leads back to the gateway unless the cluster allows direct
// downloads from its bucket.
func (s *Service) createRemoteDownload(w http.ResponseWriter, r *http.Request, agent string, scope gatewayapi.StepScope, id string) {
	ctx := r.Context()
	auth, _ := requestAuthState(ctx)
	if auth.actorType != requestActorUser || auth.claims == nil {
		apiutil.WriteError(w, r, resourceForbidden(errors.New("only a user can download a file")))
		return
	}
	expires := time.Now().Add(downloadTicketTTL)
	switch {
	case auth.claims.BrowserSessionID != "":
		expiry, err := s.db.queries.GatewayGetBrowserSessionExpiry(ctx, gatewaydb.GatewayGetBrowserSessionExpiryParams{
			ID:     auth.claims.BrowserSessionID,
			UserID: auth.userID,
		})
		if errors.Is(err, pgx.ErrNoRows) {
			apiutil.WriteError(w, r, apiutil.Unauthorized("Browser session has expired", err))
			return
		}
		if err != nil {
			apiutil.WriteError(w, r, apiutil.RequestFailed(err))
			return
		}
		if expiry.Before(expires) {
			expires = expiry
		}
	case auth.claims.ExpiresAt != nil && auth.claims.ExpiresAt.Before(expires):
		expires = auth.claims.ExpiresAt.Time
	}
	var ref gatewayapi.ArtifactRef
	if apiErr := apiutil.DecodeJSONBody(r, &ref, false); apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	raw, err := json.Marshal(ref)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	source := &pb.LocateStepFileRequest{RefJson: raw}
	var installation string
	switch scope {
	case gatewayapi.StepScopeKindChat:
		conversation, apiErr := s.conversationRef(ctx, agent, id)
		if apiErr != nil {
			apiutil.WriteError(w, r, apiErr)
			return
		}
		source.Source = &pb.LocateStepFileRequest_Conversation{Conversation: conversation}
		installation = conversation.Agent.Scope.InstallationId
	case gatewayapi.StepScopeKindWorkflow:
		workflow, apiErr := s.workflowFileSource(ctx, agent, id, nil)
		if apiErr != nil {
			apiutil.WriteError(w, r, apiErr)
			return
		}
		source.Source = &pb.LocateStepFileRequest_Workflow{Workflow: workflow}
		installation = workflow.Agent.Scope.InstallationId
	default:
		apiutil.WriteError(w, r, apiutil.BadRequest("invalid step scope", errBadRequest))
		return
	}
	conn, err := s.clusterConn(installation)
	if err != nil {
		apiutil.WriteError(w, r, stepFileError(err))
		return
	}
	file, err := pb.NewStepFilesClient(conn).Locate(ctx, source)
	if err != nil {
		apiutil.WriteError(w, r, stepFileError(err))
		return
	}
	if file.Url != "" {
		apiutil.WriteJSON(w, http.StatusOK, gatewayapi.ArtifactURL{
			Url:       file.Url,
			ExpiresAt: file.UrlExpiresAt.AsTime(),
			Type:      gatewayapi.StepOutputType(file.Type),
		})
		return
	}
	// The ticket names what this user was allowed to read, not what the
	// cluster echoed back.
	file.Source = source
	stored, err := proto.Marshal(file)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	ticket := rand.Text() + rand.Text()
	hash := sha256.Sum256([]byte(ticket))
	err = s.db.queries.GatewayCreateDownloadTicket(ctx, gatewaydb.GatewayCreateDownloadTicketParams{
		TicketHash:  hash[:],
		WorkspaceID: auth.workspaceID,
		UserID:      auth.userID,
		BrowserSessionID: pgtype.Text{
			String: auth.claims.BrowserSessionID,
			Valid:  auth.claims.BrowserSessionID != "",
		},
		File:      stored,
		ExpiresAt: expires,
	})
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	apiutil.WriteJSON(w, http.StatusOK, gatewayapi.ArtifactURL{
		Url:       downloadRoute + "?" + url.Values{"ticket": {ticket}}.Encode(),
		ExpiresAt: expires,
		Type:      gatewayapi.StepOutputType(file.Type),
	})
}

// downloadFile sends the file a ticket names, as the user it was issued to.
func (s *Service) downloadFile(w http.ResponseWriter, r *http.Request) {
	hash := sha256.Sum256([]byte(r.URL.Query().Get("ticket")))
	ticket, err := s.db.queries.GatewayGetDownloadTicket(r.Context(), hash[:])
	if errors.Is(err, pgx.ErrNoRows) {
		expired := apiutil.NewError(http.StatusForbidden, "download_expired", "This link has expired. Download the file again", err)
		apiutil.WriteError(w, r, expired)
		return
	}
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	file := &pb.StepFile{}
	if err := proto.Unmarshal(ticket.File, file); err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	resolve := func(*http.Request) (requestAuth, error) {
		return requestAuth{
			claims: &gatewayClaims{
				UserID:           ticket.UserID,
				UserName:         ticket.UserName,
				OrganizationID:   ticket.OrganizationID,
				WorkspaceID:      ticket.WorkspaceID,
				BrowserSessionID: ticket.BrowserSessionID.String,
			},
			userID:         ticket.UserID,
			userName:       ticket.UserName,
			actorID:        ticket.UserID,
			actorName:      ticket.UserName,
			actorType:      requestActorUser,
			workspaceID:    ticket.WorkspaceID,
			organizationID: ticket.OrganizationID,
		}, nil
	}
	s.tenantRequestWithAuth(resolve)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithDeadline(placedAgents(r.Context()), ticket.ExpiresAt)
		defer cancel()
		s.sendStepFile(w, r.WithContext(ctx), file)
	})).ServeHTTP(w, r)
}

func (s *Service) sendStepFile(w http.ResponseWriter, r *http.Request, file *pb.StepFile) {
	authorize := func(ctx context.Context) *apiutil.APIError {
		if want := file.Source.GetWorkflow(); want != nil {
			current, apiErr := s.workflowFileSource(ctx, want.Agent.Name, want.Name, want.Binding)
			if apiErr != nil {
				return apiErr
			}
			if !proto.Equal(current, want) {
				return runNotFound(want.Name)
			}
			return nil
		}
		want := file.Source.GetConversation()
		current, apiErr := s.conversationRef(ctx, want.GetAgent().GetName(), want.GetSessionId())
		if apiErr != nil {
			return apiErr
		}
		if !proto.Equal(current, want) {
			return apiutil.NotFound("The conversation that stored this file was deleted", nil)
		}
		return nil
	}
	if apiErr := authorize(r.Context()); apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	agent := file.Source.GetConversation().GetAgent()
	if workflow := file.Source.GetWorkflow(); workflow != nil {
		agent = workflow.Agent
	}
	conn, err := s.clusterConn(agent.Scope.InstallationId)
	if err != nil {
		apiutil.WriteError(w, r, stepFileError(err))
		return
	}
	ctx, cancel := s.whileAuthorized(r.Context(), authorize)
	defer cancel()
	resp, err := runtime.ReadStepFile(ctx, conn, &pb.ReadStepFileRequest{File: file, Range: r.Header.Get("Range")})
	if err != nil {
		apiutil.WriteError(w, r, stepFileError(err))
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", "sandbox; default-src 'none'")
	writeContent(ctx, w, resp)
}

// A worker can start a run before the control plane has observed it. Bind the
// ticket to the live run and its original destination, even in that interval.
func (s *Service) workflowFileSource(ctx context.Context, agent, name string, binding *pb.WorkflowFileBinding) (*pb.WorkflowFileSource, *apiutil.APIError) {
	access, apiErr := s.resolveAgentAccess(ctx, agent, authorization.OperationUseSharedAgent)
	if apiErr != nil {
		return nil, apiErr
	}
	ref, apiErr := s.agentRef(ctx, access, agent)
	if apiErr != nil {
		return nil, apiErr
	}
	source := &pb.WorkflowFileSource{Agent: ref, Name: name, Binding: binding}
	if binding == nil {
		conn, err := s.clusterConn(access.installationID)
		if err != nil {
			return nil, stepFileError(err)
		}
		source.Binding, err = pb.NewStepFilesClient(conn).ResolveWorkflow(ctx, source)
		if err != nil {
			return nil, stepFileError(err)
		}
	}
	installation, err := uuid.Parse(access.installationID)
	if err != nil {
		return nil, apiutil.RequestFailed(err)
	}
	blocked, err := s.db.queries.GatewayWorkflowFileBlocked(ctx, gatewaydb.GatewayWorkflowFileBlockedParams{
		InstallationID: installation,
		RunUid:         source.Binding.Uid,
		WorkspaceID:    access.workspaceID,
		AgentName:      agent,
		RunName:        name,
	})
	if err != nil {
		return nil, apiutil.RequestFailed(err)
	}
	if blocked {
		return nil, runNotFound(name)
	}
	visible, err := s.visibleRun(ctx, access, gatewaydb.WorkflowRun{
		AgentName: agent,
		RunName:   name,
		Delivery:  source.Binding.DeliveryJson,
	})
	if err != nil {
		return nil, apiutil.RequestFailed(err)
	}
	if !visible {
		return nil, runNotFound(name)
	}
	return source, nil
}

// conversationRef names the current generation of a root chat that the caller
// may read, on the cluster that runs its agent.
func (s *Service) conversationRef(ctx context.Context, agent, session string) (*pb.ConversationRef, *apiutil.APIError) {
	access, apiErr := s.resolveAgentAccess(ctx, agent, authorization.OperationUseSharedAgent)
	if apiErr != nil {
		return nil, apiErr
	}
	root, eligible, err := s.authorizeChat(ctx, access, agent, session)
	if err != nil {
		return nil, mapGatewayStoreError("access chat", err)
	}
	if !eligible {
		return nil, resourceForbidden(errors.New("only root conversations store files"))
	}
	ref, apiErr := s.agentRef(ctx, access, agent)
	if apiErr != nil {
		return nil, apiErr
	}
	return &pb.ConversationRef{Agent: ref, SessionId: session, Generation: root.Generation}, nil
}

func stepFileError(err error) *apiutil.APIError {
	if link.Undelivered(err) {
		return clusterCallError(err)
	}
	message := status.Convert(err).Message()
	switch status.Code(err) {
	case codes.InvalidArgument:
		return apiutil.BadRequest(message, err)
	case codes.NotFound:
		return apiutil.NotFound(message, err)
	case codes.Aborted:
		return apiutil.NewError(http.StatusPreconditionFailed, "file_changed", message, err)
	case codes.OutOfRange:
		return apiutil.NewError(http.StatusRequestedRangeNotSatisfiable, "invalid_range", message, err)
	}
	return apiutil.RequestFailed(err)
}
