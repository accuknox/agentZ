/*
Copyright 2026 AccuKnox Inc.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"path"
	"strings"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/accuknox/agentz/internal/authorization"
	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/link"
	"github.com/accuknox/agentz/internal/runtime"
	pb "github.com/accuknox/agentz/internal/runtime/runtimepb"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

const (
	filesystemProxyBodyLimit = 8 << 20
	attachmentsDirectory     = ".agentz/attachments"
)

// CreateAgentDirectory handles POST /api/agent/{agentName}/fs/directory.
func (s *Service) CreateAgentDirectory(w http.ResponseWriter, r *http.Request, agentName gatewayapi.AgentNamePath) {
	s.serveAgentFile(w, r, agentName, pb.AgentFileOperation_AGENT_FILE_OPERATION_CREATE_DIRECTORY)
}

// DeleteAgentEntry handles DELETE /api/agent/{agentName}/fs/entry.
func (s *Service) DeleteAgentEntry(w http.ResponseWriter, r *http.Request, agentName gatewayapi.AgentNamePath, _ gatewayapi.DeleteAgentEntryParams) {
	s.serveAgentFile(w, r, agentName, pb.AgentFileOperation_AGENT_FILE_OPERATION_DELETE)
}

// ReadAgentFile handles GET /api/agent/{agentName}/fs/file.
func (s *Service) ReadAgentFile(w http.ResponseWriter, r *http.Request, agentName gatewayapi.AgentNamePath, _ gatewayapi.ReadAgentFileParams) {
	s.serveAgentFile(w, r, agentName, pb.AgentFileOperation_AGENT_FILE_OPERATION_READ_TEXT)
}

// CreateAgentFile handles POST /api/agent/{agentName}/fs/file.
func (s *Service) CreateAgentFile(w http.ResponseWriter, r *http.Request, agentName gatewayapi.AgentNamePath) {
	s.serveAgentFile(w, r, agentName, pb.AgentFileOperation_AGENT_FILE_OPERATION_CREATE)
}

// WriteAgentFile handles PUT /api/agent/{agentName}/fs/file.
func (s *Service) WriteAgentFile(w http.ResponseWriter, r *http.Request, agentName gatewayapi.AgentNamePath) {
	s.serveAgentFile(w, r, agentName, pb.AgentFileOperation_AGENT_FILE_OPERATION_WRITE_TEXT)
}

// ReadAgentFileRaw handles GET /api/agent/{agentName}/fs/raw.
func (s *Service) ReadAgentFileRaw(w http.ResponseWriter, r *http.Request, agentName gatewayapi.AgentNamePath, _ gatewayapi.ReadAgentFileRawParams) {
	s.serveAgentFile(w, r, agentName, pb.AgentFileOperation_AGENT_FILE_OPERATION_READ)
}

// WriteAgentFileRaw handles PUT /api/agent/{agentName}/fs/raw.
func (s *Service) WriteAgentFileRaw(w http.ResponseWriter, r *http.Request, agentName gatewayapi.AgentNamePath, _ gatewayapi.WriteAgentFileRawParams) {
	s.serveAgentFile(w, r, agentName, pb.AgentFileOperation_AGENT_FILE_OPERATION_WRITE)
}

// RenameAgentEntry handles POST /api/agent/{agentName}/fs/rename.
func (s *Service) RenameAgentEntry(w http.ResponseWriter, r *http.Request, agentName gatewayapi.AgentNamePath) {
	s.serveAgentFile(w, r, agentName, pb.AgentFileOperation_AGENT_FILE_OPERATION_RENAME)
}

// StatAgentFile handles GET /api/agent/{agentName}/fs/stat.
func (s *Service) StatAgentFile(w http.ResponseWriter, r *http.Request, agentName gatewayapi.AgentNamePath, _ gatewayapi.StatAgentFileParams) {
	s.serveAgentFile(w, r, agentName, pb.AgentFileOperation_AGENT_FILE_OPERATION_STAT)
}

// ListAgentMutableSkills handles GET /api/agent/{agentName}/skill.
func (s *Service) ListAgentMutableSkills(w http.ResponseWriter, r *http.Request, agentName gatewayapi.AgentNamePath, _ gatewayapi.ListAgentMutableSkillsParams) {
	s.serveAgentFile(w, r, agentName, pb.AgentFileOperation_AGENT_FILE_OPERATION_LIST_SKILLS)
}

// DeleteAgentMutableSkills handles DELETE /api/agent/{agentName}/skill.
func (s *Service) DeleteAgentMutableSkills(w http.ResponseWriter, r *http.Request, agentName gatewayapi.AgentNamePath, _ gatewayapi.DeleteAgentMutableSkillsParams) {
	s.serveAgentFile(w, r, agentName, pb.AgentFileOperation_AGENT_FILE_OPERATION_DELETE_SKILLS)
}

// ExportAgentMutableSkills handles POST /api/agent/{agentName}/skill/export.
func (s *Service) ExportAgentMutableSkills(w http.ResponseWriter, r *http.Request, agentName gatewayapi.AgentNamePath, _ gatewayapi.ExportAgentMutableSkillsParams) {
	s.serveAgentFile(w, r, agentName, pb.AgentFileOperation_AGENT_FILE_OPERATION_EXPORT_SKILLS)
}

func (s *Service) serveAgentFile(w http.ResponseWriter, r *http.Request, rawAgentName string, operation pb.AgentFileOperation) {
	ns, err := tenantNamespace(r.Context())
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	agentName, apiErr := validAgentName(rawAgentName, "agentName")
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	skillRequest := operation >= pb.AgentFileOperation_AGENT_FILE_OPERATION_LIST_SKILLS

	auth, _ := requestAuthState(r.Context())
	if auth.workspaceType == agentzv1alpha1.WorkspaceTypeCoding && !skillRequest {
		access, apiErr := s.codingAccess(r.Context(), agentName)
		if apiErr != nil {
			apiutil.WriteError(w, r, apiErr)
			return
		}
		paths := []string{r.URL.Query().Get("path")}
		if operation != pb.AgentFileOperation_AGENT_FILE_OPERATION_WRITE && (r.Method == http.MethodPost || r.Method == http.MethodPut) {
			raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, filesystemProxyBodyLimit))
			if err != nil {
				apiutil.WriteError(w, r, apiutil.BadRequest("Invalid file request", err))
				return
			}
			switch operation {
			case pb.AgentFileOperation_AGENT_FILE_OPERATION_CREATE_DIRECTORY:
				var body gatewayapi.CreateAgentDirectoryRequest
				err = json.Unmarshal(raw, &body)
				paths = []string{body.Path}
			case pb.AgentFileOperation_AGENT_FILE_OPERATION_RENAME:
				var body gatewayapi.RenameAgentEntryRequest
				err = json.Unmarshal(raw, &body)
				paths = []string{body.Path, body.Target}
			case pb.AgentFileOperation_AGENT_FILE_OPERATION_CREATE:
				var body gatewayapi.CreateAgentFileRequest
				err = json.Unmarshal(raw, &body)
				paths = []string{body.Path}
			case pb.AgentFileOperation_AGENT_FILE_OPERATION_WRITE_TEXT:
				var body gatewayapi.WriteAgentFileRequest
				err = json.Unmarshal(raw, &body)
				paths = []string{body.Path}
			}
			if err != nil {
				apiutil.WriteError(w, r, apiutil.BadRequest("Invalid file request", err))
				return
			}
			r.Body = io.NopCloser(bytes.NewReader(raw))
		}
		for _, name := range paths {
			directory := strings.TrimPrefix(path.Clean(name), "/home/agentz/")
			if attachment, ok := strings.CutPrefix(directory, attachmentsDirectory+"/"); ok {
				// Attachments live outside Git checkouts and inherit session ownership.
				sessionID, _, _ := strings.Cut(attachment, "/")
				_, err := s.resolveCodingSession(r.Context(), access, agentName, sessionID)
				if err != nil {
					apiutil.WriteError(w, r, mapGatewayStoreError("get attachment", err))
					return
				}
				continue
			}
			_, err := s.db.queries.GatewayOwnedCodingDirectory(r.Context(), gatewaydb.GatewayOwnedCodingDirectoryParams{
				WorkspaceID: access.workspaceID,
				AgentName:   agentName,
				OwnerID:     access.userID,
				Directory:   directory,
			})
			if err != nil {
				apiutil.WriteError(w, r, mapGatewayStoreError("get file", err))
				return
			}
		}
	}

	if r.ContentLength > filesystemProxyBodyLimit {
		apiutil.WriteError(w, r, agentFileError(&http.MaxBytesError{Limit: filesystemProxyBodyLimit}))
		return
	}
	access := resourceAccess{namespace: ns}
	if auth.installationID != "" {
		access, apiErr = s.resolveAgentAccess(r.Context(), agentName, authorization.OperationUseSharedAgent)
		if apiErr != nil {
			apiutil.WriteError(w, r, apiErr)
			return
		}
	}
	ctx, cancel := s.whileAuthorized(r.Context(), func(ctx context.Context) *apiutil.APIError {
		_, apiErr := s.resolveAgentAccess(ctx, agentName, authorization.OperationUseSharedAgent)
		return apiErr
	})
	defer cancel()

	query := r.URL.Query()
	req := &pb.AgentFileRequest{
		Operation: operation,
		Path:      query.Get("path"),
		Conditions: &pb.ReadConditions{
			Range:       r.Header.Get("Range"),
			IfRange:     r.Header.Get("If-Range"),
			IfMatch:     r.Header.Get("If-Match"),
			IfNoneMatch: r.Header.Get("If-None-Match"),
		},
		Page: &pb.SkillPage{
			Limit:     query.Get("limit"),
			PageToken: query.Get("page_token"),
			SortBy:    query.Get("sort_by"),
			SortOrder: query.Get("sort_order"),
		},
	}
	if r.ContentLength >= 0 {
		req.ContentLength = &r.ContentLength
	}
	resp, err := s.doAgentFile(ctx, access, agentName, req, http.MaxBytesReader(w, r.Body, filesystemProxyBodyLimit))
	if err != nil {
		apiutil.WriteError(w, r, agentFileError(err))
		return
	}
	writeContent(ctx, w, resp)
}

// doAgentFile runs req on the cluster that runs the agent.
func (s *Service) doAgentFile(ctx context.Context, access resourceAccess, agent string, req *pb.AgentFileRequest, body io.Reader) (*http.Response, error) {
	if access.installationID == "" {
		agt, err := s.kube.resolver.getAgent(ctx, access.namespace, agent)
		if err != nil {
			return nil, err
		}
		return s.localFiles().Do(ctx, agt, req, body)
	}
	conn, err := s.clusterConn(access.installationID)
	if err != nil {
		return nil, err
	}
	ref, apiErr := s.agentRef(ctx, access, agent)
	if apiErr != nil {
		return nil, apiErr
	}
	req.Agent = ref
	return runtime.RemoteFiles{Conn: conn}.Do(ctx, req, body)
}

func (s *Service) localFiles() runtime.LocalFiles {
	return runtime.LocalFiles{
		Execution:      s.execution(),
		Transport:      s.agents.http.Transport,
		TargetOverride: s.cfg.FilesystemTargetOverride,
	}
}

func agentFileError(err error) *apiutil.APIError {
	if apiErr, ok := errors.AsType[*apiutil.APIError](err); ok {
		return apiErr
	}
	if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
		message := "request body exceeds the maximum allowed size"
		return apiutil.NewError(http.StatusRequestEntityTooLarge, "request_too_large", message, err)
	}
	if errors.Is(err, errAgentNotFound) {
		return mapGatewayStoreError("get agent", err)
	}
	if link.Undelivered(err) {
		return apiutil.NewError(http.StatusServiceUnavailable, "cluster_unavailable", status.Convert(err).Message(), err)
	}
	switch status.Code(err) {
	case codes.NotFound:
		return apiutil.NotFound(status.Convert(err).Message(), err)
	case codes.FailedPrecondition:
		return agentNotReadyError()
	case codes.PermissionDenied:
		return resourceForbidden(err)
	}
	return apiutil.NewError(http.StatusBadGateway, "filesystem_unavailable", "agent filesystem is unavailable", err)
}

// deleteChatAttachments removes the files uploaded to a chat from its Agent.
func (s *Service) deleteChatAttachments(ctx context.Context, namespace, agent, sessionID string) error {
	resolved, err := s.kube.resolver.resolveAgent(ctx, namespace, agent)
	if err != nil {
		return err
	}
	return s.localFiles().DeleteChatAttachments(ctx, resolved.Agent, sessionID)
}

func (s *Service) filesystemTarget(resolved *resolvedAgent) (*url.URL, error) {
	return runtime.FilesystemURL(resolved.Agent, s.cfg.FilesystemTargetOverride)
}
