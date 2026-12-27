package gateway

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"sigs.k8s.io/controller-runtime/pkg/client"

	db "github.com/accuknox/agentz/internal/gateway/db"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/inference"
	"github.com/accuknox/agentz/internal/networkpolicy"
	"github.com/accuknox/agentz/internal/runtime"
	pb "github.com/accuknox/agentz/internal/runtime/runtimepb"
	api "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

type delegationPlacement struct {
	Installation string
	UID          string
}

// A grant is immutable. Its targets, permission checks and placement come
// from the same database snapshot, even when they span several workspaces.
func delegationAccess(row db.GatewayGetDelegationGrantRow, selection gatewayapi.DelegationCatalog) (*pb.DelegationAccess, error) {
	g := row.DelegationGrant
	registered := row.WorkspaceID.Valid
	revoked := registered && (!row.WorkspaceReady || row.AgentUserID.String != g.UserID ||
		!slices.Contains(row.InferenceWorkspaces, row.WorkspaceID.String) && !slices.Contains(row.McpWorkspaces, row.WorkspaceID.String))
	if revoked {
		return nil, errors.New("external agent access is no longer allowed")
	}
	var placements map[string]delegationPlacement
	if len(row.Placements) > 0 {
		if err := json.Unmarshal(row.Placements, &placements); err != nil {
			return nil, err
		}
	}
	hash := sha256.Sum256(g.Selection)
	a := &pb.DelegationAccess{
		GrantId:   g.ID,
		UserId:    g.UserID,
		ClientId:  g.ClientID,
		Revision:  hash[:],
		CreatedAt: g.CreatedAt.Time.Unix(),
	}
	if registered {
		a.AgentKind = string(row.Kind.ExternalAgentKind)
	}
	policies := row.Policies
	if policies == nil && row.AppPolicies != nil {
		policies = row.AppPolicies
		a.Application = true
	}
	a.PoliciesJson, _ = json.Marshal(policies)
	seen := map[string]bool{}
	add := func(id string, allowed []string) error {
		p, ok := placements[id]
		if !ok || id == "" || !slices.Contains(allowed, id) || registered && (row.WorkspaceID.String != id || row.AgentOrganizationID.String != g.OrganizationID.String) {
			return errors.New("resource delegation is no longer allowed")
		}
		if seen[id] {
			return nil
		}
		if len(a.Workspaces) > 0 && a.Workspaces[0].InstallationId != p.Installation || (p.Installation == "") != (p.UID == "") {
			return errors.New("delegated resources must be on one target")
		}
		seen[id] = true
		a.Workspaces = append(a.Workspaces, &pb.WorkspaceRef{
			OrganizationId: g.OrganizationID.String,
			WorkspaceId:    id,
			InstallationId: p.Installation,
			Uid:            p.UID,
		})
		return nil
	}
	for _, m := range selection.Models {
		if err := add(m.WorkspaceId, row.InferenceWorkspaces); err != nil {
			return nil, err
		}
	}
	for _, m := range selection.Mcp {
		if err := add(m.WorkspaceId, row.McpWorkspaces); err != nil {
			return nil, err
		}
	}
	return a, nil
}

func monitorDelegation(ctx context.Context, cancel context.CancelFunc, valid func(context.Context) bool) {
	tick := time.NewTicker(2 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			check, done := context.WithTimeout(ctx, 2*time.Second)
			ok := valid(check)
			done()
			if !ok {
				cancel()
				return
			}
		}
	}
}

type workerDelegations struct {
	pb.UnimplementedDelegationsServer
	*Service
	stopping context.Context
}

// NewWorkerDelegations serves authorized requests with the worker's local resources.
func NewWorkerDelegations(ctx context.Context, c client.Client, namespace, account, delegations, store string) pb.DelegationsServer {
	if delegations == "" {
		return nil
	}
	proxy := newDelegationProxy(&url.URL{
		Scheme: "http",
		Host:   "delegations." + delegations + ".svc.cluster.local:8080",
	})
	proxy.secretStore = store
	proxy.destinations = networkpolicy.Destinations{
		Private:             true,
		ProtectedNamespaces: networkpolicy.InfrastructureNamespaces(namespace),
	}
	s := &Service{
		cfg: Config{
			DelegationNamespace:            delegations,
			GatewayServiceAccountName:      account,
			GatewayServiceAccountNamespace: namespace,
		},
		kube:       kubeClients{client: c, live: c, cache: c},
		delegation: proxy,
	}
	context.AfterFunc(ctx, s.delegation.close)
	return &workerDelegations{Service: s, stopping: ctx}
}

func (w *workerDelegations) Catalog(query *pb.DelegationQuery, stream pb.Delegations_CatalogServer) error {
	ctx := stream.Context()
	if query.GetWorkspace().GetInstallationId() == "" {
		return status.Error(codes.PermissionDenied, "Missing installation")
	}
	if _, err := runtime.ReadyWorkspace(ctx, w.kube.live, query.Workspace); err != nil {
		return err
	}
	catalog, err := w.localCatalog(ctx, query)
	if err != nil {
		return status.Error(codes.Unavailable, "Catalog unavailable")
	}
	data, err := json.Marshal(catalog)
	if err != nil {
		return err
	}
	for len(data) > 0 {
		n := min(len(data), 128<<10)
		if err := stream.Send(&pb.DelegationPage{CatalogJson: data[:n]}); err != nil {
			return err
		}
		data = data[n:]
	}
	return nil
}

func (s *Service) grantedResources(ctx context.Context, a *pb.DelegationAccess, selection gatewayapi.DelegationCatalog) (*delegationResources, error) {
	refs := make(map[string]*pb.WorkspaceRef, len(a.Workspaces))
	for _, ref := range a.Workspaces {
		if s.delegation.destinations.Private {
			if ref.GetInstallationId() == "" {
				return nil, errors.New("missing installation")
			}
			if _, err := runtime.ReadyWorkspace(ctx, s.kube.live, ref); err != nil {
				return nil, err
			}
		} else if ref.GetInstallationId() != "" {
			return nil, errors.New("wrong installation")
		}
		refs[ref.WorkspaceId] = ref
	}
	return s.localSelection(ctx, selection, a, refs)
}

func delegationPolicies(a *pb.DelegationAccess) ([]api.ResourceReference, error) {
	var policies []api.ResourceReference
	err := json.Unmarshal(a.PoliciesJson, &policies)
	return policies, err
}

type delegatedTransport struct {
	service   *Service
	open      *pb.InteractiveOpen
	selection gatewayapi.DelegationCatalog
	body      []byte
	input     *inference.DelegatedRequest
	cancel    context.CancelFunc
}

func (t *delegatedTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Body != nil {
		defer req.Body.Close()
	}
	defer func() { t.body, t.input = nil, nil }()
	call := t.open.GetDelegated()
	a := call.Access
	if len(a.Workspaces) == 0 || a.Workspaces[0].InstallationId == "" {
		return t.service.invokeDelegated(req, t.cancel, call, t.selection, t.body, t.input)
	}
	id, err := uuid.Parse(a.Workspaces[0].InstallationId)
	if err != nil || t.service.clusters == nil {
		return nil, status.Error(codes.FailedPrecondition, "Cluster unavailable")
	}
	remote := pb.NewDelegationsClient(t.service.clusters.Conn(id))
	// MCP allowlists live on the projected backend. Never send them or the
	// full model catalog on every streamed request.
	targets := t.selection
	needed := make(map[string]bool)
	targets.Mcp = slices.Clone(targets.Mcp)
	for i := range targets.Mcp {
		m := &targets.Mcp[i]
		needed[m.WorkspaceId] = true
		m.Tools, m.Prompts, m.Resources = nil, nil, nil
	}
	targets.Models = slices.Clone(targets.Models)
	for i := range targets.Models {
		m := &targets.Models[i]
		needed[m.WorkspaceId] = true
		m.ModelInfo, m.ApiCompatibility = nil, nil
		m.ModelDisplayName, m.ProviderDisplayName = "", ""
	}
	a = proto.CloneOf(a)
	if len(needed) != 0 {
		a.Workspaces = slices.DeleteFunc(a.Workspaces, func(ref *pb.WorkspaceRef) bool { return !needed[ref.WorkspaceId] })
	}
	call.Access = a
	a.TargetsJson, err = json.Marshal(targets)
	if err != nil {
		return nil, err
	}
	call.Headers = map[string]string{}
	for k, values := range req.Header {
		if delegatedHeader(k) {
			call.Headers[k] = strings.Join(values, ", ")
		}
	}
	return runtime.OpenExchange(req, t.open, remote.Invoke)
}

func delegatedHeader(name string) bool {
	switch http.CanonicalHeaderKey(name) {
	case "Content-Type", "Accept", "User-Agent", "Last-Event-Id", "Mcp-Session-Id", "Mcp-Protocol-Version",
		"Openai-Beta", "Anthropic-Version", "Anthropic-Beta", "Anthropic-Dangerous-Direct-Browser-Access",
		"X-Claude-Code-Agent-Id", "X-Claude-Code-Session-Id", "X-Claude-Code-Prompt-Id",
		"Thread-Id", "X-Codex-Turn-Metadata", "X-Client-Request-Id", "X-App", "X-Goog-Api-Client",
		"Sec-Websocket-Protocol", "Sec-Websocket-Extensions", "Traceparent", "Tracestate":
		return true
	}
	return strings.HasPrefix(strings.ToLower(name), "x-stainless-")
}

func (w *workerDelegations) Invoke(stream pb.Delegations_InvokeServer) error {
	ctx, cancel := context.WithCancel(stream.Context())
	defer cancel()
	first, err := stream.Recv()
	if err != nil {
		return err
	}
	call := first.GetOpen().GetDelegated()
	a := call.GetAccess()
	invalid := status.Error(codes.InvalidArgument, "Invalid delegated request")
	if len(first.Data) > 0 || len(a.GetWorkspaces()) == 0 || a.GrantId == "" || len(a.Revision) != sha256.Size || strings.ContainsAny(a.GrantId, "/\\.?#") {
		return invalid
	}
	var targets gatewayapi.DelegationCatalog
	if json.Unmarshal(a.TargetsJson, &targets) != nil {
		return invalid
	}
	input := runtime.ExchangeReader(stream)
	req := &http.Request{Header: http.Header{}, URL: &url.URL{}, ContentLength: call.Length}
	for k, v := range call.Headers {
		if delegatedHeader(k) {
			req.Header.Set(k, v)
		}
	}
	var body []byte
	if ws := first.Open.Upgrade; ws != nil {
		if call.Operation != "/realtime" || call.Length != 0 {
			return invalid
		}
		req.Header.Set("Connection", "Upgrade")
		req.Header.Set("Upgrade", "websocket")
		req.Header.Set("Sec-WebSocket-Key", ws.Key)
		req.Header.Set("Sec-WebSocket-Version", ws.Version)
	} else {
		if call.Operation == "/realtime" || call.Length < 0 || call.Length > 32<<20 || len(targets.Mcp) > 0 && call.Length > 4<<20 {
			return invalid
		}
		if !w.delegation.reserveBody(ctx, call.Length) {
			return status.Error(codes.ResourceExhausted, "Cluster busy")
		}
		retained := &delegatedBody{
			reader:  new(bytes.Reader),
			release: sync.OnceFunc(func() { w.delegation.bodies.Release(call.Length) }),
		}
		defer retained.Close()
		body, err = readDelegatedBody(io.LimitReader(input, call.Length+1), call.Length, call.Length, false)
		if err != nil || int64(len(body)) != call.Length {
			return invalid
		}
		if len(body) > 0 {
			retained.reader.Reset(body)
			req.Body = retained
		}
	}
	// These have no end of their own, so draining the runtime would wait for them.
	if first.Open.Upgrade != nil || call.Operation == "mcp.GET" {
		defer context.AfterFunc(w.stopping, cancel)()
	}
	resp, err := w.invokeDelegated(req.WithContext(ctx), cancel, call, targets, body, nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusSwitchingProtocols && first.Open.Upgrade == nil {
		return invalid
	}
	result := runtime.InteractiveResult(resp)
	result.DelegatedHeaders = map[string]string{}
	for _, k := range runtime.DelegatedResponseHeaders {
		if v := resp.Header.Get(k); v != "" {
			result.DelegatedHeaders[k] = v
		}
	}
	return runtime.SendExchange(ctx, cancel, stream, input, resp, result)
}
