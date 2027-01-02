package gateway

import (
	"bytes"
	"context"
	"embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path"
	"regexp"
	"slices"
	"strings"
	"text/template"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"

	"github.com/accuknox/agentz/internal/authorization"
	"github.com/accuknox/agentz/internal/filesystem"
	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/native"
	"github.com/accuknox/agentz/internal/runtime"
	"github.com/accuknox/agentz/internal/scope"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

//go:embed prompts/*.tmpl
var gatewayPromptFiles embed.FS

var gatewayPrompts = template.Must(template.ParseFS(gatewayPromptFiles, "prompts/*.tmpl"))

var codingBranchName = regexp.MustCompile(`^(feat|fix|perf|refactor|docs|test|build|ci|chore|style|revert)/[a-z0-9]+(-[a-z0-9]+)*$`)

type gatewayLockKey struct{}

type codingPromptData struct {
	Text   string
	Branch string
	Files  string
	Patch  string
}

// codingWorktree exposes the agent path and keeps deleting checkouts unavailable.
func codingWorktree(tree gatewaydb.CodingWorktree) gatewayapi.CodingWorktree {
	return gatewayapi.CodingWorktree{
		Id:        tree.ID,
		ProjectId: tree.ProjectID,
		AgentName: tree.AgentName,
		Directory: "/home/agentz/" + tree.Directory,
		Branch:    tree.Branch,
		Ready:     tree.Ready && !tree.Deleting,
		Shared:    tree.Shared,
	}
}

// codingProjectRoot is the project's directory relative to an Agent's home.
func codingProjectRoot(project gatewaydb.CodingProject) string {
	return path.Join("Projects", base64.RawURLEncoding.EncodeToString([]byte(project.OwnerID)), "github", project.ID)
}

// codingAccess requires a human in a Coding workspace. Administrator privileges
// never replace the owner predicate on the project queries below.
func (s *Service) codingAccess(ctx context.Context, agentName string) (resourceAccess, *apiutil.APIError) {
	if _, apiErr := externalWorkspaceClaims(ctx); apiErr != nil {
		return resourceAccess{}, apiErr
	}
	operation := authorization.OperationListAgents
	if agentName != "" {
		operation = authorization.OperationUseSharedAgent
	}
	access, apiErr := s.resolveAgentAccess(ctx, agentName, operation)
	if apiErr != nil {
		return access, apiErr
	}
	workspace, err := s.db.queries.GatewayGetWorkspace(ctx, gatewaydb.GatewayGetWorkspaceParams{
		ID:             access.workspaceID,
		OrganizationID: access.organizationID,
	})
	if err != nil {
		return access, mapGatewayStoreError("get workspace", err)
	}
	if workspace.Type != gatewaydb.WorkspaceTypeCoding {
		return access, apiutil.NotFound("Coding workspace required", nil)
	}

	return access, nil
}

// ListCodingProjects lists only projects owned by the caller in this workspace.
func (s *Service) ListCodingProjects(w http.ResponseWriter, r *http.Request) {
	access, apiErr := s.codingAccess(r.Context(), "")
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	rows, err := s.db.queries.GatewayListCodingProjects(r.Context(), gatewaydb.GatewayListCodingProjectsParams{
		WorkspaceID: access.workspaceID,
		OwnerID:     access.userID,
	})
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	projects := make([]gatewayapi.CodingProject, 0, len(rows))
	for _, row := range rows {
		var agentName *string
		if row.LastAgentName.Valid {
			agentName = &row.LastAgentName.String
		}
		projects = append(projects, gatewayapi.CodingProject{
			LastAgentName: agentName,
			Id:            row.ID,
			Name:          row.Name,
			Repository:    row.Repository,
			RepositoryId:  row.RepositoryID,
			DefaultBranch: row.DefaultBranch,
			CreatedAt:     row.CreatedAt.Time,
			Deleting:      row.Deleting,
		})
	}
	apiutil.WriteJSON(w, http.StatusOK, projects)
}

// CreateCodingProject records a personal repository without provisioning a checkout.
func (s *Service) CreateCodingProject(w http.ResponseWriter, r *http.Request) {
	access, apiErr := s.codingAccess(r.Context(), "")
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	capabilities, err := s.agentCapabilityProjections(r.Context(), access, "")
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	if len(usableAgentNames(nil, capabilities)) == 0 {
		apiutil.WriteError(w, r, resourceForbidden(errors.New("a usable agent is required")))
		return
	}
	var req gatewayapi.CreateCodingProjectRequest
	if apiErr := apiutil.DecodeJSONBody(r, &req, false); apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	identity, err := s.codingIdentity(r.Context(), access.userID)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.NewError(http.StatusBadGateway, "github_failed", err.Error(), err))
		return
	}
	repo, err := identity.repository(r.Context(), req.RepositoryId)
	if err != nil {
		apiErr, ok := errors.AsType[*apiutil.APIError](err)
		if !ok {
			apiErr = apiutil.NewError(http.StatusBadGateway, "github_failed", err.Error(), err)
		}
		apiutil.WriteError(w, r, apiErr)
		return
	}
	project, err := s.db.queries.GatewayCreateCodingProject(r.Context(), gatewaydb.GatewayCreateCodingProjectParams{
		ID:            uuid.NewString(),
		WorkspaceID:   access.workspaceID,
		OwnerID:       access.userID,
		Name:          req.Name,
		RepositoryID:  req.RepositoryId,
		Repository:    repo.GetFullName(),
		DefaultBranch: repo.GetDefaultBranch(),
	})
	if err != nil {
		apiutil.WriteError(w, r, mapGatewayStoreError("create project", err))
		return
	}
	apiutil.WriteJSON(w, http.StatusCreated, gatewayapi.CodingProject{
		Id:            project.ID,
		Name:          project.Name,
		Repository:    project.Repository,
		RepositoryId:  project.RepositoryID,
		DefaultBranch: project.DefaultBranch,
		CreatedAt:     project.CreatedAt.Time,
		Deleting:      project.Deleting,
	})
}

// GetCodingProject includes threads only on agents the caller can use.
func (s *Service) GetCodingProject(w http.ResponseWriter, r *http.Request, projectId string) {
	access, apiErr := s.codingAccess(r.Context(), "")
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	project, err := s.db.queries.GatewayGetCodingProject(r.Context(), gatewaydb.GatewayGetCodingProjectParams{
		ID:          projectId,
		WorkspaceID: access.workspaceID,
		OwnerID:     access.userID,
	})
	if err != nil {
		apiutil.WriteError(w, r, mapGatewayStoreError("get project", err))
		return
	}
	trees, err := s.db.queries.GatewayListCodingWorktrees(r.Context(), gatewaydb.GatewayListCodingWorktreesParams{
		ProjectID:   projectId,
		WorkspaceID: access.workspaceID,
	})
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	threads, err := s.db.queries.GatewayListCodingThreads(r.Context(), gatewaydb.GatewayListCodingThreadsParams{
		ProjectID:   projectId,
		WorkspaceID: access.workspaceID,
	})
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	capabilities, err := s.agentCapabilityProjections(r.Context(), access, "")
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	result := gatewayapi.CodingProjectDetail{
		Project: gatewayapi.CodingProject{
			Id:            project.ID,
			Name:          project.Name,
			Repository:    project.Repository,
			RepositoryId:  project.RepositoryID,
			DefaultBranch: project.DefaultBranch,
			CreatedAt:     project.CreatedAt.Time,
			Deleting:      project.Deleting,
		},
		Worktrees: []gatewayapi.CodingWorktree{},
		Threads:   []gatewayapi.CodingThread{},
	}
	if project.LastAgentName.Valid {
		result.Project.LastAgentName = &project.LastAgentName.String
	}
	result.Agents, err = s.codingProjectAgents(r.Context(), access, projectId, capabilities)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	for _, tree := range trees {
		if capabilities[tree.AgentName].Use {
			result.Worktrees = append(result.Worktrees, codingWorktree(tree))
		}
	}
	for _, thread := range threads {
		if capabilities[thread.CodingThread.AgentName].Use {
			result.Threads = append(result.Threads, gatewayapi.CodingThread{
				Id:           thread.CodingThread.ID,
				SessionId:    thread.CodingThread.SessionID.String,
				Worktree:     codingWorktree(thread.CodingWorktree),
				Repository:   thread.CodingProject.Repository,
				RepositoryId: thread.CodingProject.RepositoryID,
			})
		}
	}
	apiutil.WriteJSON(w, http.StatusOK, result)
}

// RenameCodingProject renames a project owned by the caller.
func (s *Service) RenameCodingProject(w http.ResponseWriter, r *http.Request, projectId string) {
	access, apiErr := s.codingAccess(r.Context(), "")
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	var req gatewayapi.RenameCodingProjectJSONBody
	if apiErr := apiutil.DecodeJSONBody(r, &req, false); apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	count, err := s.db.queries.GatewayRenameCodingProject(r.Context(), gatewaydb.GatewayRenameCodingProjectParams{
		ID:          projectId,
		WorkspaceID: access.workspaceID,
		OwnerID:     access.userID,
		Name:        req.Name,
	})
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	if count == 0 {
		apiutil.WriteError(w, r, apiutil.NotFound("project not found", nil))
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// UpdateCodingProjectPreference remembers the agent for this personal project.
func (s *Service) UpdateCodingProjectPreference(w http.ResponseWriter, r *http.Request, projectId string) {
	var body gatewayapi.UpdateCodingProjectPreferenceJSONBody
	if apiErr := apiutil.DecodeJSONBody(r, &body, false); apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	access, apiErr := s.codingAccess(r.Context(), body.AgentName)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	params := gatewaydb.GatewayUpdateCodingProjectPreferenceParams{
		ID:          projectId,
		WorkspaceID: access.workspaceID,
		OwnerID:     access.userID,
		AgentName:   pgtype.Text{String: body.AgentName, Valid: true},
	}
	count, err := s.db.queries.GatewayUpdateCodingProjectPreference(r.Context(), params)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	if count == 0 {
		apiutil.WriteError(w, r, mapGatewayStoreError("get project", pgx.ErrNoRows))
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// DeleteCodingProject stops project work and removes its managed files on every agent.
func (s *Service) DeleteCodingProject(w http.ResponseWriter, r *http.Request, projectId string) {
	access, apiErr := s.codingAccess(r.Context(), "")
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	project, err := s.db.queries.GatewayGetCodingProject(r.Context(), gatewaydb.GatewayGetCodingProjectParams{
		ID:          projectId,
		WorkspaceID: access.workspaceID,
		OwnerID:     access.userID,
	})
	if err != nil {
		apiutil.WriteError(w, r, mapGatewayStoreError("get project", err))
		return
	}
	agents, err := s.codingProjectAgents(r.Context(), access, project.ID, nil)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	for _, agent := range agents {
		if agent.DeleteDisabledReason != nil {
			apiutil.WriteError(w, r, apiutil.NewError(http.StatusConflict, "cleanup_failed", *agent.DeleteDisabledReason, nil))
			return
		}
	}
	// The project disappears now. Its checkouts go once each Agent is ready,
	// so a sleeping Agent never holds up the deletion.
	if err := s.db.queries.GatewayBeginCodingProjectDeletion(r.Context(), project.ID); err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	project.Deleting = true
	go s.finishCodingProjectDeletion(context.WithoutCancel(r.Context()), access.namespace, project)
	w.WriteHeader(http.StatusNoContent)
}

// finishCodingProjectDeletions removes deleted projects from their Agents.
func (s *Service) finishCodingProjectDeletions(ctx context.Context) {
	rows, err := s.db.queries.GatewayDeletingCodingProjects(ctx)
	if err != nil {
		slog.ErrorContext(ctx, "list deleted coding projects", "error", err)
		return
	}
	for _, row := range rows {
		s.finishCodingProjectDeletion(ctx, row.Namespace, row.CodingProject)
	}
}

func (s *Service) finishCodingProjectDeletion(ctx context.Context, namespace string, project gatewaydb.CodingProject) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	access := resourceAccess{
		workspaceID: project.WorkspaceID,
		namespace:   namespace,
		userID:      project.OwnerID,
	}
	if err := s.deleteCodingProject(ctx, access, project); err != nil && ctx.Err() == nil {
		slog.ErrorContext(ctx, "delete coding project", "project", project.ID, "error", err)
	}
}

// codingProjectAgents includes inaccessible checkouts, and lets anyone delete
// the checkouts of deleted Agents.
func (s *Service) codingProjectAgents(ctx context.Context, access resourceAccess, projectID string, capabilities map[string]gatewayapi.AgentCapabilities) ([]gatewayapi.CodingProjectAgent, error) {
	names, deleted, err := s.codingProjectAgentNames(ctx, access.namespace, projectID)
	if err != nil {
		return nil, err
	}
	if capabilities == nil {
		capabilities, err = s.agentCapabilityProjections(ctx, access, "")
		if err != nil {
			return nil, err
		}
	}
	agents := make([]gatewayapi.CodingProjectAgent, 0, len(names))
	for _, name := range names {
		agent := gatewayapi.CodingProjectAgent{Name: name}
		if !slices.Contains(deleted, name) && !capabilities[name].Use {
			agent.DeleteDisabledReason = new("Access to agent " + name + " is required to delete its checkouts.")
		}
		agents = append(agents, agent)
	}
	return agents, nil
}

// codingProjectAgentNames lists the Agents with checkouts of a project and
// which of them no longer exist. Only the API server and database together
// prove deletion. A missing informer entry may just reflect a watch delay.
func (s *Service) codingProjectAgentNames(ctx context.Context, namespace, projectID string) (names, deleted []string, err error) {
	rows, err := s.db.queries.GatewayCodingProjectAgents(ctx, gatewaydb.GatewayCodingProjectAgentsParams{
		ProjectID:       projectID,
		TenantNamespace: namespace,
	})
	if err != nil {
		return nil, nil, err
	}
	for _, row := range rows {
		name := row.AgentName
		names = append(names, name)
		if row.AgentExists {
			continue
		}
		err = s.kube.authorityReader().Get(ctx, types.NamespacedName{Namespace: namespace, Name: name}, &agentzv1alpha1.Agent{})
		if apierrors.IsNotFound(err) {
			deleted = append(deleted, name)
			continue
		}
		if err != nil {
			return nil, nil, err
		}
	}
	return names, deleted, nil
}

func (s *Service) deleteCodingProject(ctx context.Context, access resourceAccess, project gatewaydb.CodingProject) error {
	// Serialize deletion separately. A running prompt holds the project lock
	// until it finishes, and must be aborted before we wait for that lock.
	q, unlock, err := lockGatewayResource(ctx, s.db.locks, project.ID+"/delete", false)
	if err != nil {
		return err
	}
	defer unlock()
	agents, deleted, err := s.codingProjectAgentNames(ctx, access.namespace, project.ID)
	if err != nil {
		return err
	}
	// A sleeping Agent keeps its checkouts until it wakes. Awake Agents are
	// cleaned now, so one never waits for another.
	var asleep []string
	for _, agent := range agents {
		if slices.Contains(deleted, agent) {
			continue
		}
		client, err := s.agentClient(ctx, access.namespace, agent, s.agents.http)
		if agentNotReady(err) {
			asleep = append(asleep, agent)
			continue
		}
		if err != nil {
			return err
		}
		health, err := client.ServerInfoWithResponse(ctx, agent)
		if err != nil || health.StatusCode() != http.StatusOK {
			return fmt.Errorf("agent %s is unhealthy", agent)
		}
	}
	trees, err := s.db.queries.GatewayListCodingWorktrees(ctx, gatewaydb.GatewayListCodingWorktreesParams{
		ProjectID:   project.ID,
		WorkspaceID: access.workspaceID,
	})
	if err != nil {
		return err
	}
	for {
		for _, tree := range trees {
			if slices.Contains(deleted, tree.AgentName) || slices.Contains(asleep, tree.AgentName) {
				continue
			}
			if err := s.stopCodingWorktree(ctx, access, tree); err != nil {
				return fmt.Errorf("stop checkout %s on %s: %w", tree.Branch, tree.AgentName, err)
			}
		}
		locked, err := q.GatewayTryLockResource(ctx, project.ID)
		if err != nil {
			return err
		}
		if locked {
			break
		}
		// A prompt admitted just before deletion can start after the first
		// abort. Keep stopping it while its shared project lock drains.
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_, err := q.GatewayUnlockResource(ctx, gatewaydb.GatewayUnlockResourceParams{Identity: project.ID})
		if err != nil {
			slog.ErrorContext(ctx, "release project deletion lock", "error", err)
		}
	}()
	// Preparation admitted before deletion may have completed while we stopped
	// runs. Read its checkouts again under the lock before deleting any files.
	trees, err = q.GatewayListCodingWorktrees(ctx, gatewaydb.GatewayListCodingWorktreesParams{
		ProjectID:   project.ID,
		WorkspaceID: access.workspaceID,
	})
	if err != nil {
		return err
	}
	if err := q.GatewayBeginCodingProjectDeletion(ctx, project.ID); err != nil {
		return err
	}
	agents, deleted, err = s.codingProjectAgentNames(ctx, access.namespace, project.ID)
	if err != nil {
		return err
	}
	for _, agent := range agents {
		if slices.Contains(asleep, agent) {
			continue
		}
		if !slices.Contains(deleted, agent) {
			for _, tree := range trees {
				if tree.AgentName != agent {
					continue
				}
				if err := s.deleteCodingConversations(ctx, access, tree); err != nil {
					return fmt.Errorf("delete conversations on %s: %w", agent, err)
				}
				if err := s.stopCodingWorktree(ctx, access, tree); err != nil {
					return fmt.Errorf("stop checkout %s on %s: %w", tree.Branch, agent, err)
				}
			}
			remove := gatewayapi.CodingGitRequest{Operation: gatewayapi.CodingGitRemove}
			_, err = s.codingFilesystem(ctx, access.namespace, gatewaydb.CodingWorktree{AgentName: agent}, project, false, remove)
			if err != nil {
				return fmt.Errorf("delete project files on %s: %w", agent, err)
			}
		}
		err = q.GatewayDeleteCodingAgentCheckouts(ctx, gatewaydb.GatewayDeleteCodingAgentCheckoutsParams{
			ProjectID: project.ID,
			AgentName: agent,
		})
		if err != nil {
			return err
		}
	}
	_, err = q.GatewayDeleteCodingProject(ctx, gatewaydb.GatewayDeleteCodingProjectParams{
		ID:          project.ID,
		WorkspaceID: access.workspaceID,
		OwnerID:     access.userID,
	})
	return err
}

// stopCodingWorktree shuts down only this checkout's runs and terminals. Native
// abort requests bypass the project lock held by synchronous prompts.
func (s *Service) stopCodingWorktree(ctx context.Context, access resourceAccess, tree gatewaydb.CodingWorktree) error {
	client, err := s.agentClient(ctx, access.namespace, tree.AgentName, s.agents.http)
	if err != nil {
		return err
	}
	directory := "/home/agentz/" + tree.Directory
	active, err := client.SessionActiveWithResponse(ctx, tree.AgentName)
	if err != nil {
		return err
	}
	if active.JSON200 == nil {
		return errors.New("could not read agent session status")
	}
	for id := range active.JSON200.Data {
		session, err := client.SessionGetWithResponse(ctx, tree.AgentName, id)
		if err != nil {
			return err
		}
		if session.JSON200 == nil || session.JSON200.Data.Location.Directory != directory {
			continue
		}
		stopped, err := client.SessionInterruptWithResponse(ctx, tree.AgentName, id, nil)
		if err != nil {
			return err
		}
		if stopped.JSON200 == nil && stopped.StatusCode() != http.StatusNotFound {
			return errors.New("could not stop agent session")
		}
	}
	// Eviction releases terminals, watchers, and cached services for this
	// directory. Unlike listing PTYs, it also works after files vanished.
	evicted, err := client.DebugLocationEvictWithResponse(ctx, tree.AgentName, &gatewayapi.DebugLocationEvictParams{
		Location: &gatewayapi.OpencodeLocationQuery{Directory: &directory},
	})
	if err != nil {
		return err
	}
	if evicted.StatusCode() != http.StatusNoContent {
		return errors.New("could not shut down checkout resources")
	}
	return nil
}

// PrepareCodingCheckout prepares or reuses an owned checkout for native sessions.
func (s *Service) PrepareCodingCheckout(w http.ResponseWriter, r *http.Request) {
	var req gatewayapi.PrepareCodingCheckoutRequest
	if apiErr := apiutil.DecodeJSONBody(r, &req, false); apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	access, apiErr := s.codingAccess(r.Context(), req.AgentName)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	project, err := s.db.queries.GatewayGetCodingProject(r.Context(), gatewaydb.GatewayGetCodingProjectParams{
		ID:          req.ProjectId,
		WorkspaceID: access.workspaceID,
		OwnerID:     access.userID,
	})
	if err != nil {
		apiutil.WriteError(w, r, mapGatewayStoreError("get project", err))
		return
	}
	q, release, err := lockGatewayResource(r.Context(), s.db.locks, project.ID, false)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	defer release()
	// Read the owner predicate again after the lock, since deletion may have won.
	project, err = q.GatewayGetCodingProject(r.Context(), gatewaydb.GatewayGetCodingProjectParams{
		ID:          req.ProjectId,
		WorkspaceID: access.workspaceID,
		OwnerID:     access.userID,
	})
	if err != nil {
		apiutil.WriteError(w, r, mapGatewayStoreError("get project", err))
		return
	}
	if project.Deleting {
		apiutil.WriteError(w, r, apiutil.NewError(http.StatusConflict, "deleting", "Project deletion has started", nil))
		return
	}
	root := codingProjectRoot(project)
	trees, err := q.GatewayListCodingWorktrees(r.Context(), gatewaydb.GatewayListCodingWorktreesParams{
		ProjectID:   project.ID,
		WorkspaceID: access.workspaceID,
	})
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	var tree gatewaydb.CodingWorktree
	treeID := req.Id
	if req.WorktreeId != nil {
		treeID = *req.WorktreeId
	}
	existing, err := q.GatewayGetCodingWorktree(r.Context(), gatewaydb.GatewayGetCodingWorktreeParams{
		ID:          treeID,
		WorkspaceID: access.workspaceID,
	})
	switch {
	case err == nil:
		tree = existing.CodingWorktree
		if tree.ProjectID != project.ID || tree.AgentName != req.AgentName {
			apiutil.WriteError(w, r, mapGatewayStoreError("get checkout", pgx.ErrNoRows))
			return
		}
	case !errors.Is(err, pgx.ErrNoRows):
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	case req.WorktreeId != nil:
		apiutil.WriteError(w, r, mapGatewayStoreError("get checkout", pgx.ErrNoRows))
		return
	default:
		id := req.Id
		directory, branch := root+"/worktrees/"+id, "chore/"+id
		if req.MainCheckout != nil && *req.MainCheckout {
			directory, branch = root+"/repo", project.DefaultBranch
			// Another draft may have initialized the main checkout while this
			// draft still referred to it by choice rather than by worktree ID.
			for _, existing := range trees {
				if existing.AgentName == req.AgentName && existing.Directory == directory {
					tree = existing
					break
				}
			}
		}
		if tree.ID == "" {
			tree, err = q.GatewayCreateCodingWorktree(r.Context(), gatewaydb.GatewayCreateCodingWorktreeParams{
				ID:          id,
				WorkspaceID: access.workspaceID,
				ProjectID:   project.ID,
				AgentName:   req.AgentName,
				Directory:   directory,
				Branch:      branch,
			})
			if err != nil {
				apiutil.WriteError(w, r, mapGatewayStoreError("create worktree", err))
				return
			}
		}
	}
	if tree.Deleting {
		apiutil.WriteError(w, r, apiutil.NewError(http.StatusConflict, "deleting", "Checkout removal is in progress", nil))
		return
	}
	var bundle []byte
	if !tree.Ready {
		ready := false
		for _, existing := range trees {
			if existing.AgentName == tree.AgentName && existing.Ready {
				ready = true
				break
			}
		}
		if !ready {
			identity, err := s.codingIdentity(r.Context(), access.userID)
			if err != nil {
				apiutil.WriteError(w, r, apiutil.NewError(http.StatusBadGateway, "github_failed", err.Error(), err))
				return
			}
			repo, err := newCodingRepository(r.Context(), project.Repository, identity.token)
			if err != nil {
				apiutil.WriteError(w, r, apiutil.RequestFailed(err))
				return
			}
			defer os.RemoveAll(repo.dir)
			bundle, err = repo.fetchBundle(r.Context())
			if err != nil {
				apiutil.WriteError(w, r, apiutil.NewError(http.StatusBadGateway, "fetch_failed", err.Error(), err))
				return
			}
		}
		status := gatewayapi.CodingGitRequest{
			Operation: gatewayapi.CodingGitStatus,
			Bundle:    &bundle,
			Ref:       req.BaseRef,
		}
		result, err := s.codingFilesystem(r.Context(), access.namespace, tree, project, true, status)
		if err != nil {
			apiutil.WriteError(w, r, apiutil.NewError(http.StatusConflict, "checkout_failed", err.Error(), err))
			return
		}
		tree.Branch = result.Branch
	}
	err = q.GatewayRecordCodingMainCheckout(r.Context(), gatewaydb.GatewayRecordCodingMainCheckoutParams{
		ID:          uuid.NewString(),
		WorkspaceID: access.workspaceID,
		ProjectID:   project.ID,
		AgentName:   tree.AgentName,
		Directory:   root + "/repo",
		Branch:      project.DefaultBranch,
	})
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	if !tree.Ready {
		// A ready checkout must have its actual branch and main checkout recorded
		// so retries can skip preparation without losing either binding.
		err = q.GatewayReadyCodingWorktree(r.Context(), gatewaydb.GatewayReadyCodingWorktreeParams{
			ID:     tree.ID,
			Branch: tree.Branch,
		})
		if err != nil {
			apiutil.WriteError(w, r, apiutil.RequestFailed(err))
			return
		}
		tree.Ready = true
	}
	apiutil.WriteJSON(w, http.StatusCreated, codingWorktree(tree))
}

// agentClient routes the generated gateway client directly to the agent while
// retaining the caller's transport and request timeout.
func (s *Service) agentClient(ctx context.Context, namespace, agentName string, httpClient *http.Client) (*gatewayapi.ClientWithResponses, error) {
	target, err := s.openCodeTarget(ctx, namespace, agentName)
	if err != nil {
		return nil, err
	}
	return s.openCodeClient(target, agentName, httpClient)
}

// GetCodingThread returns a binding for a session on an accessible agent.
func (s *Service) GetCodingThread(w http.ResponseWriter, r *http.Request, agentName, sessionId string) {
	access, apiErr := s.codingAccess(r.Context(), agentName)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	thread, err := s.resolveCodingSession(r.Context(), access, agentName, sessionId)
	if err != nil {
		apiutil.WriteError(w, r, mapGatewayStoreError("get thread", err))
		return
	}
	apiutil.WriteJSON(w, http.StatusOK, gatewayapi.CodingThread{
		Id:           thread.CodingThread.ID,
		SessionId:    thread.CodingThread.SessionID.String,
		Worktree:     codingWorktree(thread.CodingWorktree),
		Repository:   thread.CodingProject.Repository,
		RepositoryId: thread.CodingProject.RepositoryID,
	})
}

// SuggestCodingText drafts source-control text without tools or chat history.
func (s *Service) SuggestCodingText(w http.ResponseWriter, r *http.Request, agentName, sessionId string) {
	var input gatewayapi.CodingTextRequest
	if apiErr := apiutil.DecodeJSONBody(r, &input, false); apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	access, apiErr := s.codingAccess(r.Context(), agentName)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	row, err := s.resolveCodingSession(r.Context(), access, agentName, sessionId)
	if err != nil {
		apiutil.WriteError(w, r, mapGatewayStoreError("get thread", err))
		return
	}
	result, err := s.codingSuggestion(r.Context(), access, row.CodingWorktree, row.CodingProject, sessionId, input)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.NewError(http.StatusBadGateway, "generation_failed", err.Error(), err))
		return
	}
	apiutil.WriteJSON(w, http.StatusOK, result)
}

func (s *Service) codingSuggestion(ctx context.Context, access resourceAccess, tree gatewaydb.CodingWorktree, project gatewaydb.CodingProject, sessionID string, input gatewayapi.CodingTextRequest) (gatewayapi.CodingTextSuggestion, error) {
	agentName := tree.AgentName
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	var name string
	var data codingPromptData
	switch input.Purpose {
	case gatewayapi.CodingTextBranch:
		if input.Text == nil || strings.TrimSpace(*input.Text) == "" {
			message := "A task is required to name the branch"
			return gatewayapi.CodingTextSuggestion{}, apiutil.NewError(http.StatusBadRequest, "missing_prompt", message, nil)
		}
		name = "branch.tmpl"
		data.Text = *input.Text
	case gatewayapi.CodingTextPR:
		if input.Text == nil || strings.TrimSpace(*input.Text) == "" {
			message := "A branch diff is required"
			return gatewayapi.CodingTextSuggestion{}, apiutil.NewError(http.StatusBadRequest, "missing_diff", message, nil)
		}
		name = "pr.tmpl"
		data.Text = *input.Text
	case gatewayapi.CodingTextCommit:
		status, err := s.codingFilesystem(ctx, access.namespace, tree, project, false, gatewayapi.CodingGitRequest{
			Operation:  gatewayapi.CodingGitDiff,
			Comparison: new(gatewayapi.CodingGitStaged),
		})
		if err != nil {
			return gatewayapi.CodingTextSuggestion{}, apiutil.NewError(http.StatusConflict, "git_conflict", err.Error(), err)
		}
		if input.ExpectedTree == nil || status.Tree == nil || *input.ExpectedTree != *status.Tree {
			message := "Staged changes changed. Refresh before generating a message"
			return gatewayapi.CodingTextSuggestion{}, apiutil.NewError(http.StatusConflict, "stale_diff", message, nil)
		}
		var files strings.Builder
		for _, file := range status.Files {
			if file.Index != " " && file.Index != "?" {
				fmt.Fprintf(&files, "%s %s\n", file.Index, file.Path)
			}
		}
		if files.Len() == 0 {
			message := "Stage changes before generating a commit message"
			return gatewayapi.CodingTextSuggestion{}, apiutil.NewError(http.StatusBadRequest, "nothing_staged", message, nil)
		}
		var patch strings.Builder
		if status.Patches != nil {
			for _, file := range *status.Patches {
				patch.WriteString(file.Patch[:min(len(file.Patch), 40000-patch.Len())])
				if patch.Len() == 40000 {
					break
				}
			}
		}
		name = "commit.tmpl"
		data.Branch = status.Branch
		data.Files = files.String()[:min(files.Len(), 6000)]
		data.Patch = patch.String()
	default:
		message := "Unknown suggestion purpose"
		return gatewayapi.CodingTextSuggestion{}, apiutil.NewError(http.StatusBadRequest, "invalid_purpose", message, nil)
	}
	var prompt strings.Builder
	if err := gatewayPrompts.ExecuteTemplate(&prompt, name, data); err != nil {
		return gatewayapi.CodingTextSuggestion{}, fmt.Errorf("render coding prompt: %w", err)
	}
	// Model generation uses the request's deadline instead of the short
	// timeout used for ordinary gateway lookups. Keep the shared transport.
	httpClient := *s.agents.http
	httpClient.Timeout = 0
	client, err := s.agentClient(ctx, access.namespace, agentName, &httpClient)
	if err != nil {
		return gatewayapi.CodingTextSuggestion{}, err
	}
	body := gatewayapi.SessionCreateJSONRequestBody{
		ParentID: &sessionID,
		Title:    new("Source control suggestion"),
	}
	if input.Model != nil {
		body.Model = &gatewayapi.OpencodeModelRef{
			ProviderID: input.Model.ProviderID,
			Id:         input.Model.ModelID,
		}
	}
	if body.Model == nil {
		agt, err := s.kube.resolver.getAgent(ctx, access.namespace, agentName)
		if err != nil {
			return gatewayapi.CodingTextSuggestion{}, err
		}
		ref := agt.Spec.SandboxRef
		namespace, err := scope.SelectedNamespace(ctx, s.kube.client, access.namespace, scope.Selection{
			Scope: ref.Scope,
			Kind:  agentzv1alpha1.OrganizationResourceKindSandbox,
			Name:  ref.Name,
		})
		if err != nil {
			return gatewayapi.CodingTextSuggestion{}, fmt.Errorf("resolve sandbox scope: %w", err)
		}
		var sandbox agentzv1alpha1.Sandbox
		key := types.NamespacedName{Namespace: namespace, Name: ref.Name}
		if err := s.kube.client.Get(ctx, key, &sandbox); err != nil {
			return gatewayapi.CodingTextSuggestion{}, fmt.Errorf("get sandbox: %w", err)
		}
		if model := sandbox.Spec.Inference.SmallModel; model != nil {
			body.Model = &gatewayapi.OpencodeModelRef{ProviderID: model.Provider, Id: model.Model}
		}
	}
	if body.Model == nil {
		parent, err := client.SessionGetWithResponse(ctx, agentName, sessionID)
		if err != nil || parent.JSON200 == nil {
			message := "Could not load the thread's model"
			return gatewayapi.CodingTextSuggestion{}, apiutil.NewError(http.StatusBadGateway, "generation_failed", message, err)
		}
		body.Model = parent.JSON200.Data.Model
	}
	// A fresh child keeps the thread's history and tools out of the draft.
	session, err := client.SessionCreateWithResponse(ctx, agentName, body)
	if err != nil || session.JSON200 == nil {
		message := "Could not start source-control generation"
		return gatewayapi.CodingTextSuggestion{}, apiutil.NewError(http.StatusBadGateway, "generation_failed", message, err)
	}
	draft := session.JSON200.Data.Id
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		deleted, err := client.SessionRemoveWithResponse(cleanup, agentName, draft)
		if err != nil || deleted.StatusCode() != http.StatusNoContent {
			slog.WarnContext(cleanup, "remove source-control generation session", "session", draft, "error", err)
		}
	}()
	reply, err := client.SessionGenerateWithResponse(ctx, agentName, draft, gatewayapi.SessionGenerateJSONRequestBody{
		Prompt: prompt.String(),
	})
	if err != nil || reply.JSON200 == nil {
		message := "Could not generate source-control text"
		return gatewayapi.CodingTextSuggestion{}, apiutil.NewError(http.StatusBadGateway, "generation_failed", message, err)
	}
	suggestion := strings.TrimSpace(reply.JSON200.Data.Text)
	valid := len(suggestion) > 0 && len(suggestion) <= 20000
	if input.Purpose == gatewayapi.CodingTextBranch {
		valid = codingBranchName.MatchString(suggestion) && len(suggestion) <= 60
	}
	if !valid {
		message := "The model returned an invalid suggestion. Try again"
		return gatewayapi.CodingTextSuggestion{}, apiutil.NewError(http.StatusBadGateway, "invalid_suggestion", message, nil)
	}
	result := gatewayapi.CodingTextSuggestion{Text: suggestion}
	if input.Purpose == gatewayapi.CodingTextPR {
		var pr gatewayapi.CodingPullRequestText
		err := json.Unmarshal([]byte(suggestion), &pr)
		validTitle := strings.TrimSpace(pr.Title) != "" && len(pr.Title) <= 256
		validBody := strings.TrimSpace(pr.Body) != "" && len(pr.Body) <= 20000
		if err != nil || !validTitle || !validBody {
			message := "The model returned invalid PR content. Try again"
			return gatewayapi.CodingTextSuggestion{}, apiutil.NewError(http.StatusBadGateway, "invalid_suggestion", message, err)
		}
		result.PullRequest = &pr
	}
	return result, nil
}

// RunCodingGit runs checkout operations under the project lock.
func (s *Service) RunCodingGit(w http.ResponseWriter, r *http.Request, worktreeId string) {
	claims, apiErr := externalWorkspaceClaims(r.Context())
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	row, err := s.db.queries.GatewayGetCodingWorktree(r.Context(), gatewaydb.GatewayGetCodingWorktreeParams{
		ID:          worktreeId,
		WorkspaceID: claims.WorkspaceID,
	})
	if err != nil {
		apiutil.WriteError(w, r, mapGatewayStoreError("get worktree", err))
		return
	}
	if row.CodingProject.OwnerID != claims.UserID {
		apiutil.WriteError(w, r, mapGatewayStoreError("get checkout", pgx.ErrNoRows))
		return
	}
	access, apiErr := s.codingAccess(r.Context(), row.CodingWorktree.AgentName)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	var req gatewayapi.CodingGitRequest
	if apiErr := apiutil.DecodeJSONBody(r, &req, false); apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}

	switch req.Operation {
	case gatewayapi.CodingGitStatus, gatewayapi.CodingGitDiff, gatewayapi.CodingGitStashes:
		if row.CodingWorktree.Deleting {
			apiutil.WriteError(w, r, apiutil.NewError(http.StatusConflict, "deleting", "Checkout removal is in progress", nil))
			return
		}
		if req.Operation == gatewayapi.CodingGitStatus && req.ExpectedHead == nil {
			params := gatewaydb.GatewayTouchCodingSnapshotParams{
				ProjectID:  row.CodingProject.ID,
				AgentName:  row.CodingWorktree.AgentName,
				WorktreeID: worktreeId,
			}
			snapshot, err := s.db.queries.GatewayTouchCodingSnapshot(r.Context(), params)
			if err != nil {
				apiutil.WriteError(w, r, apiutil.RequestFailed(err))
				return
			}
			_, err = s.db.queries.GatewayTouchCodingSnapshot(r.Context(), gatewaydb.GatewayTouchCodingSnapshotParams{
				ProjectID: row.CodingProject.ID,
				AgentName: row.CodingWorktree.AgentName,
			})
			if err != nil {
				apiutil.WriteError(w, r, apiutil.RequestFailed(err))
				return
			}
			var cached gatewayapi.CodingGitResult
			if err := json.Unmarshal(snapshot.Result, &cached); err != nil {
				apiutil.WriteError(w, r, apiutil.RequestFailed(err))
				return
			}
			if cached.Revision != "" && (req.Fresh == nil || !*req.Fresh) {
				apiutil.WriteJSON(w, http.StatusOK, cached)
				return
			}
		}
		result, err := s.codingFilesystem(r.Context(), access.namespace, row.CodingWorktree, row.CodingProject, false, req)
		if err != nil {
			apiutil.WriteError(w, r, apiutil.NewError(http.StatusConflict, "git_conflict", err.Error(), err))
			return
		}
		apiutil.WriteJSON(w, http.StatusOK, result)
		return
	}
	q, release, err := lockGatewayResource(r.Context(), s.db.locks, row.CodingProject.ID, false)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	defer release()
	row, err = q.GatewayGetCodingWorktree(r.Context(), gatewaydb.GatewayGetCodingWorktreeParams{
		ID:          worktreeId,
		WorkspaceID: claims.WorkspaceID,
	})
	if err != nil {
		apiutil.WriteError(w, r, mapGatewayStoreError("get worktree", err))
		return
	}
	switch req.Operation {
	case gatewayapi.CodingGitCheckout, gatewayapi.CodingGitRename, gatewayapi.CodingGitCreateBranch:
		bound, err := q.GatewayCodingWorktreeBound(r.Context(), worktreeId)
		if err != nil {
			apiutil.WriteError(w, r, apiutil.RequestFailed(err))
			return
		}
		if bound {
			message := "Branch selection is fixed once a conversation starts"
			apiutil.WriteError(w, r, apiutil.NewError(http.StatusConflict, "conversation_started", message, nil))
			return
		}
	}
	unavailable := row.CodingWorktree.Deleting && req.Operation != gatewayapi.CodingGitRemove
	if row.CodingProject.Deleting || unavailable {
		apiutil.WriteError(w, r, apiutil.NewError(http.StatusConflict, "deleting", "Checkout removal is in progress", nil))
		return
	}
	if req.Operation == gatewayapi.CodingGitRemove {
		err = s.checkCodingAgentIdle(r.Context(), access, row.CodingWorktree)
		if err != nil {
			apiutil.WriteError(w, r, apiutil.NewError(http.StatusConflict, "cleanup_blocked", err.Error(), err))
			return
		}
		err = q.GatewayDeletingCodingWorktree(r.Context(), gatewaydb.GatewayDeletingCodingWorktreeParams{
			ID:       worktreeId,
			Deleting: true,
		})
		if err != nil {
			apiutil.WriteError(w, r, apiutil.RequestFailed(err))
			return
		}
	}
	result, err := s.codingFilesystem(r.Context(), access.namespace, row.CodingWorktree, row.CodingProject, false, req)
	if err != nil {
		if req.Operation == gatewayapi.CodingGitRemove {
			ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 5*time.Second)
			defer cancel()
			resetErr := q.GatewayDeletingCodingWorktree(ctx, gatewaydb.GatewayDeletingCodingWorktreeParams{
				ID:       worktreeId,
				Deleting: false,
			})
			if resetErr != nil {
				apiutil.WriteError(w, r, apiutil.RequestFailed(resetErr))
				return
			}
		}
		apiutil.WriteError(w, r, apiutil.NewError(http.StatusConflict, "git_conflict", err.Error(), err))
		return
	}
	if req.Operation == gatewayapi.CodingGitRemove {
		err = s.deleteCodingConversations(r.Context(), access, row.CodingWorktree)
		if err != nil {
			apiutil.WriteError(w, r, apiutil.RequestFailed(err))
			return
		}
		if err := q.GatewayDeleteCodingWorktree(r.Context(), worktreeId); err != nil {
			apiutil.WriteError(w, r, apiutil.RequestFailed(err))
			return
		}
	}
	if req.Operation != gatewayapi.CodingGitRemove && result.Branch != row.CodingWorktree.Branch {
		err = q.GatewayUpdateCodingBranch(r.Context(), gatewaydb.GatewayUpdateCodingBranchParams{
			ID:     worktreeId,
			Branch: result.Branch,
		})
		if err != nil {
			apiutil.WriteError(w, r, apiutil.RequestFailed(err))
			return
		}
	}
	err = q.GatewayInvalidateCodingSnapshots(r.Context(), row.CodingProject.ID)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	apiutil.WriteJSON(w, http.StatusOK, result)
}

func (s *Service) codingFilesystem(ctx context.Context, namespace string, tree gatewaydb.CodingWorktree, project gatewaydb.CodingProject, prepare bool, git gatewayapi.CodingGitRequest) (gatewayapi.CodingGitResult, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	result := gatewayapi.CodingGitResult{}
	resolved, err := s.kube.resolver.resolveAgent(ctx, namespace, tree.AgentName)
	if err != nil {
		return result, err
	}
	body, err := json.Marshal(filesystem.GitRequest{
		Root:       codingProjectRoot(project),
		Directory:  tree.Directory,
		Branch:     tree.Branch,
		BaseBranch: project.DefaultBranch,
		Prepare:    prepare,
		Git:        git,
	})
	if err != nil {
		return result, err
	}
	method, endpoint := http.MethodPost, "git"
	if project.Deleting && git.Operation == gatewayapi.CodingGitRemove {
		method, endpoint = http.MethodDelete, "project"
	}
	target, err := runtime.FilesystemURL(resolved.Agent, s.cfg.FilesystemTargetOverride)
	if err != nil {
		return result, err
	}
	request, err := http.NewRequestWithContext(ctx, method, target.JoinPath(endpoint).String(), bytes.NewReader(body))
	if err != nil {
		return result, err
	}
	request.Header.Set("Content-Type", "application/json")
	// Match the filesystem operation deadline, including bundle transfer time.
	httpClient := *s.agents.http
	httpClient.Timeout = 0
	response, err := httpClient.Do(request)
	if err != nil {
		return result, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		var failure gatewayapi.Error
		err = json.NewDecoder(io.LimitReader(response.Body, 1<<20)).Decode(&failure)
		if err != nil {
			return result, fmt.Errorf("filesystem Git returned %d", response.StatusCode)
		}
		return result, errors.New(failure.Message)
	}
	err = json.NewDecoder(io.LimitReader(response.Body, 90<<20)).Decode(&result)
	return result, err
}

// resolveCodingSession verifies ancestry before exposing or cataloging a child.
// Tasks create sessions inside the engine, so their first direct link can arrive
// before the gateway has seen any metadata for them.
func (s *Service) resolveCodingSession(ctx context.Context, access resourceAccess, agentName, sessionID string) (gatewaydb.GatewayResolveCodingSessionRow, error) {
	params := gatewaydb.GatewayResolveCodingSessionParams{
		WorkspaceID: access.workspaceID,
		AgentName:   agentName,
		SessionID:   sessionID,
		OwnerID:     access.userID,
	}
	row, err := s.db.queries.GatewayResolveCodingSession(ctx, params)
	if !errors.Is(err, pgx.ErrNoRows) {
		return row, err
	}
	client, err := s.agentClient(ctx, access.namespace, agentName, s.agents.http)
	if err != nil {
		return row, err
	}
	var children []gatewayapi.OpencodeSessionInfo
	seen := make(map[string]bool)
	for {
		if seen[params.SessionID] {
			return row, pgx.ErrNoRows
		}
		seen[params.SessionID] = true
		response, err := client.SessionGetWithResponse(ctx, agentName, params.SessionID)
		if err != nil {
			return row, err
		}
		if response.JSON200 == nil {
			return row, pgx.ErrNoRows
		}
		session := response.JSON200.Data
		switch session.ParentID {
		case nil:
			err = s.storeOpenCodeSession(ctx, access.workspaceID, agentName, gatewaydb.ChatSessionKindChat, session)
			if err != nil {
				return row, err
			}
		default:
			children = append(children, session)
			params.SessionID = *session.ParentID
		}
		row, err = s.db.queries.GatewayResolveCodingSession(ctx, params)
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return row, err
		}
		for _, child := range children {
			if path.Clean(child.Location.Directory) != "/home/agentz/"+row.CodingWorktree.Directory {
				return row, pgx.ErrNoRows
			}
		}
		for _, child := range slices.Backward(children) {
			err = s.storeOpenCodeSession(ctx, access.workspaceID, agentName, gatewaydb.ChatSessionKindChat, child)
			if err != nil {
				return row, err
			}
		}
		return row, nil
	}
}

// enforceCodingSession prevents the generic engine routes from bypassing
// project-bound creation, directory routing, and shared-worktree revert rules.
// The returned request carries any project lock the proxied call must hold.
func (s *Service) enforceCodingSession(r *http.Request, access resourceAccess, route *native.Match, agentName string) (*http.Request, func(), *apiutil.APIError) {
	workspace, err := s.db.queries.GatewayGetWorkspace(r.Context(), gatewaydb.GatewayGetWorkspaceParams{
		ID:             access.workspaceID,
		OrganizationID: access.organizationID,
	})
	if err != nil {
		return r, nil, mapGatewayStoreError("get workspace", err)
	}
	if workspace.Type != gatewaydb.WorkspaceTypeCoding {
		return r, nil, nil
	}
	endpoint := route.Path
	changesCheckout := strings.HasPrefix(endpoint, "/api/worktree") ||
		route.ID == "session.move" || route.ID == "vcs.init"
	if changesCheckout && r.Method != http.MethodGet {
		return r, nil, apiutil.NewError(http.StatusConflict, "managed_checkout", "Manage Coding checkouts from the project", nil)
	}
	var create *gatewayapi.SessionCreateJSONBody
	if route.ID == "session.create" {
		create = new(gatewayapi.SessionCreateJSONBody)
		if err := apiutil.DecodeJSONBody(r, create, true); err != nil {
			return r, nil, mapGatewayStoreError("read session", err)
		}
	}
	sessionID := route.Params["sessionID"]
	var tree gatewaydb.CodingWorktree
	switch {
	case sessionID != "":
		thread, err := s.resolveCodingSession(r.Context(), access, agentName, sessionID)
		if err != nil {
			return r, nil, mapGatewayStoreError("get conversation", err)
		}
		tree = thread.CodingWorktree
	default:
		catalog := false
		// These catalogs are agent capabilities, available before a checkout exists.
		if r.Method == http.MethodGet {
			switch endpoint {
			case "/api/agent", "/api/agent/{agentID}", "/api/provider", "/api/provider/{providerID}",
				"/api/model", "/api/model/default", "/api/reference", "/api/integration",
				"/api/integration/{integrationID}", "/api/command", "/api/skill", "/api/config",
				"/api/config/shell", "/api/info":
				catalog = true
			}
		}
		switch {
		case catalog:
		case endpoint == "/api/event", endpoint == "/api/session", endpoint == "/api/session/active",
			endpoint == "/api/location", endpoint == "/api/project", endpoint == "/api/mcp",
			endpoint == "/api/mcp/resource", endpoint == "/api/form", endpoint == "/api/permission/request",
			strings.HasPrefix(endpoint, "/api/pty"), strings.HasPrefix(endpoint, "/api/fs/"),
			strings.HasPrefix(endpoint, "/api/vcs"):
		default:
			return r, nil, mapGatewayStoreError("get resource", pgx.ErrNoRows)
		}
		directory := r.URL.Query().Get(opencodeLocationQuery)
		if create != nil && create.Location != nil {
			directory = create.Location.Directory
		}
		if catalog && (directory == "" || path.Clean(directory) == "/home/agentz") {
			// Pre-checkout catalogs must use the agent home, never a caller's
			// workspace selector or a previously active project's configuration.
			query := r.URL.Query()
			query.Set(opencodeLocationQuery, "/home/agentz")
			r.URL.RawQuery = query.Encode()
			r.Header.Del("X-Opencode-Directory")
			return r, nil, nil
		}
		directory = strings.TrimPrefix(path.Clean(directory), "/home/agentz/")
		tree, err = s.db.queries.GatewayOwnedCodingDirectory(r.Context(), gatewaydb.GatewayOwnedCodingDirectoryParams{
			WorkspaceID: access.workspaceID,
			AgentName:   agentName,
			OwnerID:     access.userID,
			Directory:   directory,
		})
		if err != nil {
			return r, nil, mapGatewayStoreError("get checkout", err)
		}
		// File routes accept paths outside their location.
		if strings.HasPrefix(endpoint, "/api/fs/") {
			for _, name := range []string{r.URL.Query().Get("path"), route.Params["*"]} {
				clean := path.Clean(name)
				if path.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, "../") {
					return r, nil, mapGatewayStoreError("get file", pgx.ErrNoRows)
				}
			}
		}
		if route.ID == "pty.create" {
			var body gatewayapi.PtyCreateJSONBody
			if err := apiutil.DecodeJSONBody(r, &body, false); err != nil {
				return r, nil, apiutil.BadRequest("Invalid terminal request", err)
			}
			body.Cwd = new("/home/agentz/" + tree.Directory)
			if err := replaceOpenCodeRequest(r, body); err != nil {
				return r, nil, apiutil.Internal("Could not prepare terminal", err)
			}
		}
	}
	// Generation holds the project lock until it finishes. Its cancellation
	// and input responses must be able to reach the agent.
	response := false
	switch route.ID {
	case "session.permission.reply", "session.form.reply", "session.form.cancel", "session.interrupt":
		response = true
	}
	execution := openCodeInput(route.ID) || route.ID == "session.compact" || route.ID == "experimental.session.wait"
	var release func()
	if r.Method != http.MethodGet && r.Method != http.MethodHead && !response {
		q, unlock, err := lockGatewayResource(r.Context(), s.db.locks, tree.ProjectID, execution)
		if err != nil {
			return r, nil, mapGatewayStoreError("lock coding project", err)
		}
		release = unlock
		r = r.WithContext(context.WithValue(r.Context(), gatewayLockKey{}, q))
		current, err := q.GatewayGetCodingWorktree(r.Context(), gatewaydb.GatewayGetCodingWorktreeParams{
			ID:          tree.ID,
			WorkspaceID: access.workspaceID,
		})
		if err != nil {
			return r, release, mapGatewayStoreError("get coding checkout", err)
		}
		tree = current.CodingWorktree
	}
	if tree.Deleting || !tree.Ready {
		message := "This checkout is being prepared or removed"
		return r, release, apiutil.NewError(http.StatusConflict, "checkout_unavailable", message, nil)
	}
	if strings.Contains(route.Path, "/revert") && tree.Shared {
		message := "Filesystem revert is unavailable after multiple threads have used this worktree"
		return r, release, apiutil.NewError(http.StatusConflict, "shared_worktree", message, nil)
	}
	checkout := "/home/agentz/" + tree.Directory
	if create != nil {
		if create.ParentID != nil {
			parent, err := s.resolveCodingSession(r.Context(), access, agentName, *create.ParentID)
			if err != nil || parent.CodingWorktree.ID != tree.ID {
				return r, release, mapGatewayStoreError("get parent session", pgx.ErrNoRows)
			}
		}
		create.Location = &gatewayapi.OpencodeLocationPublicRef{Directory: checkout}
		if err := replaceOpenCodeRequest(r, create); err != nil {
			return r, release, apiutil.BadRequest("Invalid session request", err)
		}
	}
	query := r.URL.Query()
	if route.ID == "session.list" {
		// Native cursors embed the list filters and override URL parameters.
		// Require the exact upstream JSON field names. Go struct decoding
		// also accepts uppercase names that OpenCode ignores.
		if encoded := query.Get("cursor"); encoded != "" {
			raw, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(encoded, "="))
			if err != nil {
				return r, release, apiutil.NewError(http.StatusBadRequest, "invalid_cursor", "Invalid session cursor", err)
			}
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(raw, &fields); err != nil {
				return r, release, apiutil.NewError(http.StatusBadRequest, "invalid_cursor", "Invalid session cursor", err)
			}
			var directory string
			err = json.Unmarshal(fields["directory"], &directory)
			if err != nil || directory != checkout {
				message := "Session cursor belongs to another checkout"
				return r, release, apiutil.NewError(http.StatusBadRequest, "invalid_cursor", message, err)
			}
		}
		query.Set("directory", checkout)
		query.Del("project")
		query.Del("subpath")
	}
	query.Set(opencodeLocationQuery, checkout)
	r.URL.RawQuery = query.Encode()
	r.Header.Del("X-Opencode-Directory")
	return r, release, nil
}

// checkCodingAgentIdle refuses cleanup when an agent cannot confirm it is idle.
func (s *Service) checkCodingAgentIdle(ctx context.Context, access resourceAccess, tree gatewaydb.CodingWorktree) error {
	client, err := s.agentClient(ctx, access.namespace, tree.AgentName, s.agents.http)
	if err != nil {
		return err
	}
	directory := "/home/agentz/" + tree.Directory
	active, err := client.SessionActiveWithResponse(ctx, tree.AgentName)
	if err != nil {
		return errors.New("agent is unavailable. Retry cleanup when it is running")
	}
	if active.JSON200 == nil {
		return errors.New("could not confirm agent session status")
	}
	for id := range active.JSON200.Data {
		session, err := client.SessionGetWithResponse(ctx, tree.AgentName, id)
		if err != nil || session.JSON200 == nil || session.JSON200.Data.Location.Directory == directory {
			return errors.New("stop running agent tasks before removing a checkout")
		}
	}
	terminals, err := client.PtyListWithResponse(ctx, tree.AgentName, &gatewayapi.PtyListParams{
		Location: &gatewayapi.OpencodeLocationQuery{Directory: &directory},
	})
	if err != nil {
		return err
	}
	if terminals.JSON200 == nil {
		return errors.New("could not confirm terminal status")
	}
	for _, terminal := range terminals.JSON200.Data {
		if terminal.Status == gatewayapi.OpencodePtyStatusRunning {
			return errors.New("close running terminals before removing a checkout")
		}
	}
	return nil
}

func (s *Service) deleteCodingConversations(ctx context.Context, access resourceAccess, tree gatewaydb.CodingWorktree) error {
	client, err := s.agentClient(ctx, access.namespace, tree.AgentName, s.agents.http)
	if err != nil {
		return err
	}
	threads, err := s.db.queries.GatewayListCodingWorktreeThreads(ctx, tree.ID)
	if err != nil {
		return err
	}
	for _, thread := range threads {
		if !thread.SessionID.Valid {
			continue
		}
		response, err := client.SessionRemoveWithResponse(ctx, tree.AgentName, thread.SessionID.String)
		if err != nil {
			return err
		}
		if response.StatusCode() != http.StatusNoContent && response.StatusCode() != http.StatusNotFound {
			return errors.New("could not delete agent conversation")
		}
		_, err = s.db.queries.GatewayDeleteSessionTraces(ctx, gatewaydb.GatewayDeleteSessionTracesParams{
			TenantNamespace: access.namespace,
			AgentName:       tree.AgentName,
			SessionID:       thread.SessionID.String,
		})
		if err != nil {
			return err
		}
	}
	return s.db.queries.GatewayDeleteCodingConversations(ctx, gatewaydb.GatewayDeleteCodingConversationsParams{
		WorkspaceID: access.workspaceID,
		AgentName:   tree.AgentName,
		WorktreeID:  tree.ID,
	})
}

// gatewayLocks gives nested request locks one connection. Keeping the scope
// alive independently of each lock lets admission end before execution does.
// Only the scope that acquired the connection releases it.
func gatewayLocks(ctx context.Context, pool *pgxpool.Pool) (context.Context, *gatewaydb.Queries, func(), error) {
	if q, ok := ctx.Value(gatewayLockKey{}).(*gatewaydb.Queries); ok {
		return ctx, q, func() {}, nil
	}
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return ctx, nil, nil, err
	}
	q := gatewaydb.New(conn)
	return context.WithValue(ctx, gatewayLockKey{}, q), q, func() {
		defer conn.Release()
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if err := q.GatewayUnlockResources(ctx); err != nil {
			conn.Conn().Close(ctx)
		}
	}, nil
}

// agentLocks is gatewayLocks for a request that keeps its connection while an
// agent answers. Customer clusters answer slowly or stall, so their requests
// always leave connections for message admission, Stop and Hosted agents.
func (d *database) agentLocks(ctx context.Context, installation string) (context.Context, func(), error) {
	// A nested scope already has its connection. Waiting here could deadlock.
	_, nested := ctx.Value(gatewayLockKey{}).(*gatewaydb.Queries)
	leave := func() {}
	if !nested && installation != "" {
		var err error
		leave, err = d.placed.enter(ctx, installation)
		if err != nil {
			return ctx, nil, err
		}
	}
	ctx, _, release, err := gatewayLocks(ctx, d.control)
	if err != nil {
		leave()
		return ctx, nil, err
	}
	return ctx, func() {
		defer leave()
		release()
	}, nil
}

// lockAgent holds a cross-replica lock while an agent answers.
func (d *database) lockAgent(ctx context.Context, installation, identity string) (*gatewaydb.Queries, func(), error) {
	ctx, done, err := d.agentLocks(ctx, installation)
	if err != nil {
		return nil, nil, err
	}
	q, release, err := lockGatewayResource(ctx, d.control, identity, false)
	if err != nil {
		done()
		return nil, nil, err
	}
	return q, func() {
		defer done()
		release()
	}, nil
}

// lockGatewayResource holds a cross-replica lock across database and engine IO.
func lockGatewayResource(ctx context.Context, pool *pgxpool.Pool, identity string, shared bool) (*gatewaydb.Queries, func(), error) {
	ctx, q, release, err := gatewayLocks(ctx, pool)
	if err != nil {
		return nil, nil, err
	}
	err = q.GatewayLockResource(ctx, gatewaydb.GatewayLockResourceParams{Identity: identity, Shared: shared})
	if err != nil {
		release()
		return nil, nil, err
	}
	return q, func() {
		defer release()
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_, err := q.GatewayUnlockResource(ctx, gatewaydb.GatewayUnlockResourceParams{Identity: identity, Shared: shared})
		if err != nil {
			slog.ErrorContext(ctx, "release gateway lock", "error", err)
		}
	}, nil
}
