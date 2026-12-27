package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	baoapi "github.com/openbao/openbao/api/v2"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/accuknox/agentz/internal/authorization"
	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	internalmcp "github.com/accuknox/agentz/internal/mcp"
	"github.com/accuknox/agentz/internal/runtime"
	"github.com/accuknox/agentz/internal/runtime/configuration"
	pb "github.com/accuknox/agentz/internal/runtime/runtimepb"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

const (
	mcpKind = "MCPConnection"
	// mcpRemovalWait covers a normal cleanup, which frees the name at once.
	mcpRemovalWait = 3 * time.Second
	// Clusters do not push connection status, so watches poll them.
	mcpStatusRefresh       = 5 * time.Second
	mcpSteadyStatusRefresh = 30 * time.Second
)

type mcpTarget struct {
	list    func(context.Context, *pb.ListMCPConnectionsRequest) (*pb.MCPConnectionPage, error)
	stage   func(context.Context, *pb.MCPConnectionWrite) (*pb.MCPConnectionRecord, error)
	save    func(context.Context, *pb.MCPConnectionWrite) (*pb.MCPConnectionRecord, error)
	resolve func(context.Context, *pb.ConfigurationChange) (*pb.MCPConnectionRecord, error)
	remove  func(context.Context, *pb.ConfigurationChange) (*pb.MCPConnectionDeletion, error)
}

func (s *Service) mcpTarget(a resourceAccess) (mcpTarget, error) {
	if a.installationID == "" {
		target := configuration.Target{Reader: s.kube.authorityReader(), Writer: s.kube.client}
		local := runtime.HostedMCPConnections(target, a.namespace, a.owner)
		return mcpTarget{local.List, local.Stage, local.Save, local.Resolve, local.Delete}, nil
	}
	conn, err := s.clusterConn(a.installationID)
	if err != nil {
		return mcpTarget{}, err
	}
	remote := pb.NewMCPConnectionsClient(conn)
	return mcpTarget{
		list:    remoteCall(remote.List),
		stage:   remoteCall(remote.Stage),
		save:    remoteCall(remote.Save),
		resolve: remoteCall(remote.Resolve),
		remove:  remoteCall(remote.Delete),
	}, nil
}

func (s *Service) mcpAccess(ctx context.Context, workspaceID, name string, operation authorization.Operation) (resourceAccess, *apiutil.APIError) {
	return s.configurationAccess(ctx, workspaceID, name, operation, false, s.requireMCPCreator)
}

// requireMCPCreator uses the control plane's own record when it has one, so a
// creator can replace a credential while the cluster is offline.
func (s *Service) requireMCPCreator(ctx context.Context, a resourceAccess, name string) *apiutil.APIError {
	rows, err := s.mcpCredentials(ctx, a)
	if err != nil {
		return apiutil.RequestFailed(err)
	}
	var creator string
	i := slices.IndexFunc(rows, func(row gatewaydb.GatewayListCredentialsRow) bool { return row.ResourceName == name })
	if i >= 0 {
		creator = rows[i].CreatedBy
	} else {
		conn, _, err := s.readMCPConnection(ctx, a, name)
		if err != nil {
			return configurationError(err)
		}
		creator = conn.Spec.CreatedByUserID
	}
	if creator != a.userID {
		return resourceForbidden(errors.New("MCP connection creator privilege required"))
	}
	return nil
}

func decodeMCPConnection(item *pb.MCPConnectionRecord, namespace string) (agentzv1alpha1.MCPConnection, error) {
	var conn agentzv1alpha1.MCPConnection
	if err := decodeConfiguration(item, namespace, &conn.ObjectMeta, &conn.Spec, &conn.Status); err != nil {
		return conn, err
	}
	for _, name := range item.Tools {
		conn.Status.Tools = append(conn.Status.Tools, agentzv1alpha1.MCPConnectionTool{Name: name})
	}
	return conn, nil
}

// readMCPConnection returns a live connection with its tools and the sandboxes
// of its own scope that use it.
func (s *Service) readMCPConnection(ctx context.Context, a resourceAccess, name string) (agentzv1alpha1.MCPConnection, []string, error) {
	var found *pb.MCPConnectionRecord
	target, err := s.mcpTarget(a)
	if err != nil {
		return agentzv1alpha1.MCPConnection{}, nil, err
	}
	req := &pb.ListMCPConnectionsRequest{Scope: a.configurationScope(), Name: name}
	for {
		page, err := target.list(ctx, req)
		if err != nil {
			return agentzv1alpha1.MCPConnection{}, nil, err
		}
		if len(page.Items) != 1 || page.Items[0].Name != name {
			return agentzv1alpha1.MCPConnection{}, nil, status.Error(codes.NotFound, "MCP connection not found")
		}
		switch {
		case found == nil:
			found = page.Items[0]
		case found.Uid != page.Items[0].Uid:
			return agentzv1alpha1.MCPConnection{}, nil, status.Error(codes.Aborted, "MCP connection was replaced")
		default:
			found.Tools = append(found.Tools, page.Items[0].Tools...)
		}
		if page.NextPageToken == "" {
			break
		}
		req.PageToken = page.NextPageToken
	}
	conn, err := decodeMCPConnection(found, a.namespace)
	return conn, found.Sandboxes, err
}

// listWorkerMCPConnections joins live connections with the credentials the
// control plane is still delivering, including those of connections the
// cluster has not activated.
func (s *Service) listWorkerMCPConnections(ctx context.Context, a resourceAccess, selected map[string]struct{}) ([]gatewayapi.MCPConnectionSummary, error) {
	target, err := s.mcpTarget(a)
	if err != nil {
		return nil, err
	}
	req := &pb.ListMCPConnectionsRequest{Scope: a.configurationScope()}
	var records []*pb.MCPConnectionRecord
	for {
		page, err := target.list(ctx, req)
		if err != nil {
			return nil, err
		}
		records = append(records, page.Items...)
		if page.NextPageToken == "" {
			break
		}
		req.PageToken = page.NextPageToken
	}
	rows, err := s.mcpCredentials(ctx, a)
	if err != nil {
		return nil, err
	}
	pending := pendingCredentials(rows)

	included := func(name string) bool {
		_, ok := selected[name]
		return selected == nil || ok
	}
	conns := make([]agentzv1alpha1.MCPConnection, 0, len(records))
	toolCounts := make([]int64, 0, len(records))
	users := make([]string, 0, 2*(len(records)+len(pending)))
	for _, record := range records {
		if !included(record.Name) {
			continue
		}
		conn, err := decodeMCPConnection(record, a.namespace)
		if err != nil {
			return nil, err
		}
		conns = append(conns, conn)
		toolCounts = append(toolCounts, record.ToolCount)
		users = append(users, conn.Spec.CreatedByUserID, conn.Spec.LastModifiedByUserID)
	}
	for _, row := range pending {
		users = append(users, row.CreatedBy, row.ActorID)
	}
	actors, err := s.resourceActors(ctx, users...)
	if err != nil {
		return nil, err
	}

	items := make([]gatewayapi.MCPConnectionSummary, 0, len(conns)+len(pending))
	observe := gatewaydb.ObserveConfigurationsParams{
		OrganizationID: a.organizationID,
		InstallationID: a.installationID,
		WorkspaceID:    a.workspaceID,
		Kind:           mcpKind,
	}
	for i, conn := range conns {
		item := s.mcpConnectionSummary(a, conn, actors)
		item.ToolCount = toolCounts[i]
		resourceID := conn.Annotations[configuration.ResourceID]
		if row, ok := pending[resourceID]; ok {
			item.Credential = new(mcpCredentialView(row))
			delete(pending, resourceID)
		}
		items = append(items, item)
		observe.Revisions = append(observe.Revisions, mcpIdentity(resourceID, string(conn.UID)))
		observe.States = append(observe.States, string(item.Status))
	}
	for _, row := range pending {
		if !included(row.ResourceName) {
			continue
		}
		item, err := pendingMCPSummary(a, row, actors)
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	if len(conns) > 0 {
		if err := s.db.queries.ObserveConfigurations(ctx, observe); err != nil {
			return nil, err
		}
	}
	slices.SortFunc(items, func(a, b gatewayapi.MCPConnectionSummary) int { return strings.Compare(a.Name, b.Name) })
	return items, nil
}

func (s *Service) mcpSummaries(w http.ResponseWriter, r *http.Request, a resourceAccess, offset, limit int) {
	rows, err := s.confirmedConfigurations(r.Context(), a, mcpKind)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	credentials, err := s.mcpCredentials(r.Context(), a)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	pending := pendingCredentials(credentials)
	users := make([]string, 0, 2*len(pending))
	for _, row := range pending {
		users = append(users, row.CreatedBy, row.ActorID)
	}
	actors, err := s.resourceActors(r.Context(), users...)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	waiting := make([]gatewayapi.MCPConnectionSummary, 0, len(pending))
	for _, row := range pending {
		item, err := pendingMCPSummary(a, row, actors)
		if err != nil {
			apiutil.WriteError(w, r, apiutil.RequestFailed(err))
			return
		}
		waiting = append(waiting, item)
	}
	slices.SortFunc(waiting, func(a, b gatewayapi.MCPConnectionSummary) int { return strings.Compare(a.Name, b.Name) })
	confirmed := make([]gatewayapi.MCPConnectionConfirmation, len(rows))
	for i, row := range rows {
		confirmed[i] = gatewayapi.MCPConnectionConfirmation{
			Name:        row.Name,
			State:       gatewayapi.MCPConnectionLifecycle(row.State),
			ConfirmedAt: row.ConfirmedAt,
		}
	}
	page, next := offsetPage(confirmed, offset, limit)
	apiutil.WriteJSON(w, http.StatusOK, gatewayapi.ListMCPConnectionsResponse{
		McpConnections: waiting,
		Summaries:      &page,
		NextPageToken:  next,
	})
}

// mcpIdentity names one connection in the synchronized summaries. Its etag
// changes with every credential, which a summary must survive.
func mcpIdentity(resourceID, uid string) string { return resourceID + ":" + uid }

// hostedMCPCredential is a credential the control plane stores in its own cluster.
type hostedMCPCredential struct {
	path   string
	record any
	// signIn holds the credential instead of record. It can be taken again, so
	// an interrupted save is repeated instead of closed.
	signIn *pb.AuthorizationRef
}

// mcpCredentialLock keeps a delayed save from storing a Hosted credential after
// another save or the repair job settled the same change.
func mcpCredentialLock(namespace, name string) string {
	return "mcp-credential/" + namespace + "/" + name
}

// saveMCPConnection creates a connection, or switches a Hosted one to the
// credential stored under this operation's ID.
func (s *Service) saveMCPConnection(ctx context.Context, a resourceAccess, name string, id uuid.UUID, revision string, write *pb.MCPConnectionWrite, credential *hostedMCPCredential) (agentzv1alpha1.MCPConnection, *apiutil.APIError) {
	var zero agentzv1alpha1.MCPConnection
	target, err := s.mcpTarget(a)
	if err != nil {
		return zero, configurationError(err)
	}
	action := "edit"
	if revision == "" {
		action = "create"
	}
	repeatable := credential != nil && credential.signIn != nil
	if credential != nil {
		write.CredentialRevision = id.String()
	}
	if a.installationID != "" {
		_, err := target.list(ctx, &pb.ListMCPConnectionsRequest{Scope: a.configurationScope(), Name: name})
		if err != nil {
			return zero, configurationError(err)
		}
	}
	if credential != nil {
		_, release, err := lockGatewayResource(ctx, s.db.locks, mcpCredentialLock(a.namespace, name), false)
		if err != nil {
			return zero, apiutil.RequestFailed(err)
		}
		defer release()
	}
	var request proto.Message = write
	if repeatable {
		request = credential.signIn
	}
	row, fresh, apiErr := s.reserveConfiguration(ctx, a, mcpKind, name, action, id, revision, request)
	if apiErr != nil {
		return zero, apiErr
	}
	row, item, apiErr := submitConfiguration(ctx, s, a, row, fresh || repeatable, configurationWriter[*pb.MCPConnectionRecord]{
		stage: withChange(write, &write.Change, target.stage),
		save: func(ctx context.Context, change *pb.ConfigurationChange) (*pb.MCPConnectionRecord, error) {
			write.Change = change
			if credential == nil {
				return target.save(ctx, write)
			}
			var item *pb.MCPConnectionRecord
			err := s.putMCPCredential(ctx, a, *credential)
			if err == nil {
				item, err = target.save(ctx, write)
			}
			if err == nil || configurationError(err).Status >= http.StatusInternalServerError {
				return item, err
			}
			item, closed := s.resolveMCPConnection(ctx, a, target, change)
			if closed == nil || configurationError(closed).Status >= http.StatusInternalServerError {
				return item, closed
			}
			return nil, err
		},
		resolve: func(ctx context.Context, change *pb.ConfigurationChange) (*pb.MCPConnectionRecord, error) {
			return s.resolveMCPConnection(ctx, a, target, change)
		},
	})
	if apiErr != nil {
		return zero, apiErr
	}
	return s.savedMCPConnection(ctx, a, row, item)
}

func (s *Service) savedMCPConnection(ctx context.Context, a resourceAccess, row gatewaydb.ConfigurationChange, item *pb.MCPConnectionRecord) (agentzv1alpha1.MCPConnection, *apiutil.APIError) {
	conn, err := decodeMCPConnection(item, a.namespace)
	if err != nil {
		return conn, apiutil.RequestFailed(err)
	}
	state, _, _ := s.mcpConnectionStatus(conn)
	return conn, s.settleConfiguration(ctx, a, row, "saved", mcpIdentity(row.ResourceID, row.Uid), string(state))
}

// putMCPCredential stores a revision once. A repeated request finds its own.
func (s *Service) putMCPCredential(ctx context.Context, a resourceAccess, credential hostedMCPCredential) error {
	if credential.signIn != nil {
		return s.hostedAuthorizations(a).Take(ctx, credential.signIn)
	}
	encoded, err := json.Marshal(credential.record)
	if err != nil {
		return fmt.Errorf("marshal MCP credential: %w", err)
	}
	data := map[string]any{internalmcp.SecretRecordKey: string(encoded)}
	_, putErr := s.baoKV.Put(ctx, credential.path, data, baoapi.WithCheckAndSet(0))
	if putErr == nil {
		return nil
	}
	stored, err := s.baoKV.Get(ctx, credential.path)
	if err != nil {
		return fmt.Errorf("store MCP credential: %w", errors.Join(putErr, err))
	}
	raw, _ := stored.Data[internalmcp.SecretRecordKey].(string)
	same, err := sameMCPCredential([]byte(raw), encoded)
	if err != nil {
		return err
	}
	if !same {
		return status.Error(codes.Aborted, "This request ID was already used with another credential")
	}
	return nil
}

func sameMCPCredential(a, b []byte) (bool, error) {
	var left, right map[string]any
	if err := errors.Join(json.Unmarshal(a, &left), json.Unmarshal(b, &right)); err != nil {
		return false, fmt.Errorf("decode MCP credential: %w", err)
	}
	delete(left, "updatedAt")
	delete(right, "updatedAt")
	return reflect.DeepEqual(left, right), nil
}

// resolveMCPConnection has the target decide an uncertain save. When that closes
// a Hosted save, it removes the credential before it reports the refusal. A
// failed removal leaves the save undecided, so the repair job tries again.
func (s *Service) resolveMCPConnection(ctx context.Context, a resourceAccess, target mcpTarget, change *pb.ConfigurationChange) (*pb.MCPConnectionRecord, error) {
	item, err := target.resolve(ctx, change)
	if err == nil || a.installationID != "" || configurationError(err).Status >= http.StatusInternalServerError {
		return item, err
	}
	id, parseErr := uuid.Parse(change.OperationId)
	if parseErr != nil {
		return nil, parseErr
	}
	current, readErr := s.db.queries.ConfigurationAttempt(ctx, id)
	if readErr != nil {
		return nil, readErr
	}
	if current.Outcome == "saved" {
		// A later credential replaced this one, whose removal has its own rules.
		return nil, err
	}
	removeErr := s.baoKV.DeleteMetadata(ctx, internalmcp.SecretPath(a.namespace, change.Name)+"/"+change.OperationId)
	if removeErr != nil && !errors.Is(removeErr, baoapi.ErrSecretNotFound) {
		return nil, fmt.Errorf("remove rejected MCP credential: %w", removeErr)
	}
	if removeErr := s.discardMCPStage(ctx, a, current); removeErr != nil {
		return nil, removeErr
	}
	return nil, err
}

// A rejected creation must release its name even if the reply to Stage was
// lost before the gateway could bind the UID.
func (s *Service) discardMCPStage(ctx context.Context, a resourceAccess, row gatewaydb.ConfigurationChange) error {
	if a.installationID != "" || row.Action != "create" {
		return nil
	}
	var conn agentzv1alpha1.MCPConnection
	key := ctrlclient.ObjectKey{Namespace: a.namespace, Name: row.Name}
	if err := s.kube.authorityReader().Get(ctx, key, &conn); err != nil {
		return ctrlclient.IgnoreNotFound(err)
	}
	ignored := !configuration.Staged(&conn) || conn.Annotations[configuration.ResourceID] != row.ResourceID ||
		row.Uid != "" && string(conn.UID) != row.Uid || internalmcp.HasCredential(&conn.Spec)
	if ignored {
		return nil
	}
	return configuration.Delete(ctx, s.kube.client, &conn)
}

// removeMCPConnection repeats until the target confirms that the connection
// and its credentials are gone.
func (s *Service) removeMCPConnection(ctx context.Context, a resourceAccess, row gatewaydb.ConfigurationChange) *apiutil.APIError {
	if row.Outcome == "deleted" {
		return nil
	}
	pending := configurationError(status.Error(codes.Unavailable, "Removing the MCP connection"))
	if a.installationID != "" {
		removing, err := s.withdrawMCPCredential(ctx, a, row)
		if err != nil {
			return apiutil.RequestFailed(err)
		}
		if removing {
			return pending
		}
	}
	target, err := s.mcpTarget(a)
	if err != nil {
		return configurationError(err)
	}
	deletion, err := target.remove(ctx, configurationChange(a, row))
	if err != nil {
		return s.failedConfiguration(ctx, row, err)
	}
	if !deletion.Complete {
		return pending
	}
	return s.settleConfiguration(ctx, a, row, "deleted", "", "")
}

// awaitMCPRemoval gives a normal cleanup a moment to finish, because the name
// stays reserved until it does. The repair job finishes a slower one.
func (s *Service) awaitMCPRemoval(ctx context.Context, a resourceAccess, row gatewaydb.ConfigurationChange) *apiutil.APIError {
	ctx, cancel := context.WithTimeout(ctx, mcpRemovalWait)
	defer cancel()
	for {
		apiErr := s.removeMCPConnection(ctx, a, row)
		if apiErr == nil || apiErr.Status != http.StatusServiceUnavailable {
			return apiErr
		}
		select {
		case <-ctx.Done():
			return apiErr
		case <-time.After(250 * time.Millisecond):
		}
	}
}

func (s *Service) repairMCPConnection(ctx context.Context, a resourceAccess, row gatewaydb.ConfigurationChange) *apiutil.APIError {
	a.eventTarget = gatewaydb.EventTrailTargetMcpConnection
	if a.installationID == "" && row.Action != "delete" {
		q, release, err := lockGatewayResource(ctx, s.db.locks, mcpCredentialLock(a.namespace, row.Name), false)
		if err != nil {
			return apiutil.RequestFailed(err)
		}
		defer release()
		if row, err = q.ConfigurationAttempt(ctx, row.OperationID); err != nil {
			return apiutil.RequestFailed(err)
		}
		if row.Outcome != "pending" {
			return nil
		}
	}
	switch row.Action {
	case "delete":
		a.operation = authorization.OperationDeleteMCPConnection
		return s.removeMCPConnection(ctx, a, row)
	case "create":
		a.operation = authorization.OperationCreateMCPConnection
		// The credential decides whether its connection is saved.
		unresolved, err := s.credentialUnresolved(ctx, row.OperationID)
		if err != nil {
			return apiutil.RequestFailed(err)
		}
		if unresolved {
			return nil
		}
		if row.Uid == "" {
			if err := s.discardMCPStage(ctx, a, row); err != nil {
				return apiutil.RequestFailed(err)
			}
			return s.completeConfiguration(ctx, row, "rejected", "")
		}
	default:
		a.operation = authorization.OperationReauthenticateMCPConnection
	}
	target, err := s.mcpTarget(a)
	if err != nil {
		return configurationError(err)
	}
	item, err := s.resolveMCPConnection(ctx, a, target, configurationChange(a, row))
	if err != nil {
		return s.failedConfiguration(ctx, row, err)
	}
	_, apiErr := s.savedMCPConnection(ctx, a, row, item)
	return apiErr
}
