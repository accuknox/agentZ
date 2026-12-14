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
	"fmt"
	"io"
	"net/http"
	"net/http/httputil"
	"net/url"
	"path"
	"strings"

	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

const (
	filesystemPort           = 4097
	filesystemProxyBodyLimit = 8 << 20
	attachmentsDirectory     = ".agentz/attachments"
)

// CreateAgentDirectory handles POST /api/agent/{agentName}/fs/directory.
func (s *Service) CreateAgentDirectory(w http.ResponseWriter, r *http.Request, agentName gatewayapi.AgentNamePath) {
	s.proxyFilesystem(w, r, agentName, "/directory")
}

// DeleteAgentEntry handles DELETE /api/agent/{agentName}/fs/entry.
func (s *Service) DeleteAgentEntry(w http.ResponseWriter, r *http.Request, agentName gatewayapi.AgentNamePath, _ gatewayapi.DeleteAgentEntryParams) {
	s.proxyFilesystem(w, r, agentName, "/entry")
}

// ReadAgentFile handles GET /api/agent/{agentName}/fs/file.
func (s *Service) ReadAgentFile(w http.ResponseWriter, r *http.Request, agentName gatewayapi.AgentNamePath, _ gatewayapi.ReadAgentFileParams) {
	s.proxyFilesystem(w, r, agentName, "/file")
}

// CreateAgentFile handles POST /api/agent/{agentName}/fs/file.
func (s *Service) CreateAgentFile(w http.ResponseWriter, r *http.Request, agentName gatewayapi.AgentNamePath) {
	s.proxyFilesystem(w, r, agentName, "/file")
}

// WriteAgentFile handles PUT /api/agent/{agentName}/fs/file.
func (s *Service) WriteAgentFile(w http.ResponseWriter, r *http.Request, agentName gatewayapi.AgentNamePath) {
	s.proxyFilesystem(w, r, agentName, "/file")
}

// ReadAgentFileRaw handles GET /api/agent/{agentName}/fs/raw.
func (s *Service) ReadAgentFileRaw(w http.ResponseWriter, r *http.Request, agentName gatewayapi.AgentNamePath, _ gatewayapi.ReadAgentFileRawParams) {
	s.proxyFilesystem(w, r, agentName, "/raw")
}

// WriteAgentFileRaw handles PUT /api/agent/{agentName}/fs/raw.
func (s *Service) WriteAgentFileRaw(w http.ResponseWriter, r *http.Request, agentName gatewayapi.AgentNamePath, _ gatewayapi.WriteAgentFileRawParams) {
	s.proxyFilesystem(w, r, agentName, "/raw")
}

// RenameAgentEntry handles POST /api/agent/{agentName}/fs/rename.
func (s *Service) RenameAgentEntry(w http.ResponseWriter, r *http.Request, agentName gatewayapi.AgentNamePath) {
	s.proxyFilesystem(w, r, agentName, "/rename")
}

// StatAgentFile handles GET /api/agent/{agentName}/fs/stat.
func (s *Service) StatAgentFile(w http.ResponseWriter, r *http.Request, agentName gatewayapi.AgentNamePath, _ gatewayapi.StatAgentFileParams) {
	s.proxyFilesystem(w, r, agentName, "/stat")
}

// ListAgentMutableSkills handles GET /api/agent/{agentName}/skill.
func (s *Service) ListAgentMutableSkills(w http.ResponseWriter, r *http.Request, agentName gatewayapi.AgentNamePath, _ gatewayapi.ListAgentMutableSkillsParams) {
	s.proxyFilesystem(w, r, agentName, "/skill")
}

// DeleteAgentMutableSkills handles DELETE /api/agent/{agentName}/skill.
func (s *Service) DeleteAgentMutableSkills(w http.ResponseWriter, r *http.Request, agentName gatewayapi.AgentNamePath, _ gatewayapi.DeleteAgentMutableSkillsParams) {
	s.proxyFilesystem(w, r, agentName, "/skill")
}

// ExportAgentMutableSkills handles POST /api/agent/{agentName}/skill/export.
func (s *Service) ExportAgentMutableSkills(w http.ResponseWriter, r *http.Request, agentName gatewayapi.AgentNamePath, _ gatewayapi.ExportAgentMutableSkillsParams) {
	s.proxyFilesystem(w, r, agentName, "/skill/export")
}

func (s *Service) proxyFilesystem(w http.ResponseWriter, r *http.Request, rawAgentName, upstreamPath string) {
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
	skillRequest := strings.HasPrefix(upstreamPath, "/skill")

	auth, _ := requestAuthState(r.Context())
	if auth.workspaceType == agentzv1alpha1.WorkspaceTypeCoding && !skillRequest {
		access, apiErr := s.codingAccess(r.Context(), agentName)
		if apiErr != nil {
			apiutil.WriteError(w, r, apiErr)
			return
		}
		paths := []string{r.URL.Query().Get("path")}
		if upstreamPath != "/raw" && (r.Method == http.MethodPost || r.Method == http.MethodPut) {
			raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, filesystemProxyBodyLimit))
			if err != nil {
				apiutil.WriteError(w, r, apiutil.BadRequest("Invalid file request", err))
				return
			}
			switch {
			case upstreamPath == "/directory":
				var body gatewayapi.CreateAgentDirectoryRequest
				err = json.Unmarshal(raw, &body)
				paths = []string{body.Path}
			case upstreamPath == "/rename":
				var body gatewayapi.RenameAgentEntryRequest
				err = json.Unmarshal(raw, &body)
				paths = []string{body.Path, body.Target}
			case r.Method == http.MethodPost:
				var body gatewayapi.CreateAgentFileRequest
				err = json.Unmarshal(raw, &body)
				paths = []string{body.Path}
			case r.Method == http.MethodPut:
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

	if r.Method != http.MethodGet {
		if err := s.wakeAgent(r.Context(), ns, agentName); err != nil {
			apiutil.WriteError(w, r, mapGatewayStoreError("get agent", err))
			return
		}
	}
	resolved, err := s.kube.resolver.resolveAgent(r.Context(), ns, agentName)
	if err != nil {
		apiutil.WriteError(w, r, mapGatewayStoreError("get agent", err))
		return
	}
	target, err := s.filesystemTarget(resolved)
	if err != nil {
		if skillRequest {
			apiErr := apiutil.NewError(http.StatusBadGateway, "filesystem_unavailable", "agent filesystem is unavailable", err)
			apiutil.WriteError(w, r, apiErr)
			return
		}
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}

	if r.ContentLength > filesystemProxyBodyLimit {
		message := "request body exceeds the maximum allowed size"
		apiutil.WriteError(w, r, apiutil.NewError(http.StatusRequestEntityTooLarge, "request_too_large", message, nil))
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, filesystemProxyBodyLimit)

	proxy := &httputil.ReverseProxy{
		Transport: s.agents.http.Transport,
		Rewrite: func(preq *httputil.ProxyRequest) {
			preq.Out.URL.Scheme = target.Scheme
			preq.Out.URL.Host = target.Host
			preq.Out.URL.Path = upstreamPath
			preq.Out.URL.RawPath = ""
			preq.Out.Host = target.Host
			preq.Out.Header.Del("Authorization")
			preq.Out.Header.Del("Proxy-Authorization")
			preq.Out.Header.Del("Cookie")
			preq.Out.Header.Set("X-Request-ID", requestID(preq.In))
			preq.SetXForwarded()
		},
		ModifyResponse: func(resp *http.Response) error {
			stripOpenCodeCORSHeaders(resp)
			return nil
		},
		ErrorHandler: func(rw http.ResponseWriter, req *http.Request, proxyErr error) {
			if _, ok := errors.AsType[*http.MaxBytesError](proxyErr); ok {
				message := "request body exceeds the maximum allowed size"
				apiutil.WriteError(rw, req, apiutil.NewError(http.StatusRequestEntityTooLarge, "request_too_large", message, proxyErr))
				return
			}
			apiErr := apiutil.NewError(http.StatusBadGateway, "filesystem_unavailable", "agent filesystem is unavailable", proxyErr)
			apiutil.WriteError(rw, req, apiErr)
		},
	}
	proxy.ServeHTTP(w, r)
}

// deleteChatAttachments removes the files uploaded to a chat from its Agent.
func (s *Service) deleteChatAttachments(ctx context.Context, namespace, agent, sessionID string) error {
	resolved, err := s.kube.resolver.resolveAgent(ctx, namespace, agent)
	if err != nil {
		return err
	}
	target, err := s.filesystemTarget(resolved)
	if err != nil {
		return err
	}
	endpoint := target.JoinPath("entry")
	endpoint.RawQuery = url.Values{"path": {path.Join(attachmentsDirectory, sessionID)}}.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, endpoint.String(), nil)
	if err != nil {
		return err
	}
	resp, err := s.agents.http.Do(req)
	if err != nil {
		return fmt.Errorf("delete chat attachments: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent && resp.StatusCode != http.StatusNotFound {
		return fmt.Errorf("delete chat attachments: %s", resp.Status)
	}
	return nil
}

func (s *Service) filesystemTarget(resolved *resolvedAgent) (*url.URL, error) {
	address := strings.TrimSpace(s.cfg.FilesystemTargetOverride)
	if address == "" {
		serviceName := strings.TrimSpace(resolved.Agent.Status.ServiceName)
		if serviceName == "" {
			serviceName = resolved.Agent.Name
		}
		address = fmt.Sprintf("%s.%s.svc.cluster.local:%d", serviceName, resolved.Agent.Namespace, filesystemPort)
	}
	address = strings.TrimPrefix(address, "https://")
	address = strings.TrimPrefix(address, "http://")
	target, err := url.Parse("http://" + address)
	if err != nil {
		return nil, fmt.Errorf("parse filesystem target: %w", err)
	}
	if target.Host == "" {
		return nil, errors.New("filesystem target is empty")
	}
	return target, nil
}
