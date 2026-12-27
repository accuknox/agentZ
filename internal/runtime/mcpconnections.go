package runtime

import (
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"slices"
	"strconv"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	"github.com/accuknox/agentz/internal/custody"
	"github.com/accuknox/agentz/internal/mcp"
	"github.com/accuknox/agentz/internal/runtime/configuration"
	pb "github.com/accuknox/agentz/internal/runtime/runtimepb"
	mcpwebhook "github.com/accuknox/agentz/internal/webhook/v1alpha1/mcpconn"
	api "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// toolPageBytes leaves room for the rest of a record in one link message.
const toolPageBytes = 128 << 10

type mcpConnections struct {
	pb.UnimplementedMCPConnectionsServer
	scopedTarget
}

// HostedMCPConnections runs the same operations with a scope already verified by the local gateway.
func HostedMCPConnections(target configuration.Target, ns string, owner metav1.OwnerReference) pb.MCPConnectionsServer {
	return &mcpConnections{scopedTarget: hostedTarget(target, ns, owner)}
}

func mcpRecord(conn *api.MCPConnection) (*pb.MCPConnectionRecord, error) {
	observed := conn.Status
	observed.Tools, observed.Prompts, observed.Resources = nil, nil, nil
	spec, state, err := recordJSON(conn.Spec, observed)
	if err != nil {
		return nil, err
	}
	return &pb.MCPConnectionRecord{
		Name:       conn.Name,
		ResourceId: conn.Annotations[configuration.ResourceID],
		Uid:        string(conn.UID),
		Generation: conn.Generation,
		Decision:   conn.Annotations[configuration.Decision],
		CreatedAt:  timestamppb.New(conn.CreationTimestamp.Time),
		SpecJson:   spec,
		StatusJson: state,
		Staged:     configuration.Staged(conn),
		ToolCount:  int64(len(conn.Status.Tools)),
	}, nil
}

// List serves live connections, or one connection and its tools.
func (m *mcpConnections) List(ctx context.Context, req *pb.ListMCPConnectionsRequest) (*pb.MCPConnectionPage, error) {
	meta, err := m.scope(ctx, req.GetScope())
	if err != nil {
		return nil, err
	}
	if req.Name != "" {
		return m.withTools(ctx, client.ObjectKey{Namespace: meta.Namespace, Name: req.Name}, requestScope(req.Scope), req.PageToken)
	}
	for limit := client.Limit(32); limit > 0; limit /= 2 {
		var list api.MCPConnectionList
		err = m.Target.List(ctx, &list, client.InNamespace(meta.Namespace), limit, client.Continue(req.PageToken))
		if err != nil {
			return nil, err
		}
		page := &pb.MCPConnectionPage{NextPageToken: list.Continue}
		for i := range list.Items {
			conn := &list.Items[i]
			if !configuration.Live(conn) {
				continue
			}
			record, err := mcpRecord(conn)
			if err != nil {
				return nil, err
			}
			page.Items = append(page.Items, record)
		}
		if m.hosted != nil || proto.Size(page) <= 250<<10 {
			return page, nil
		}
		if len(page.Items) <= 1 {
			break
		}
	}
	return nil, status.Error(codes.ResourceExhausted, "The MCP connection is too large")
}

func (m *mcpConnections) withTools(ctx context.Context, key client.ObjectKey, scope api.ResourceScope, token string) (*pb.MCPConnectionPage, error) {
	var conn api.MCPConnection
	err := m.Get(ctx, key, &conn)
	if apierrors.IsNotFound(err) || err == nil && !configuration.Live(&conn) {
		return &pb.MCPConnectionPage{}, nil
	}
	if err != nil {
		return nil, err
	}
	var start int
	if token != "" {
		start, err = strconv.Atoi(token)
		if err != nil || start < 0 || start > len(conn.Status.Tools) {
			return nil, status.Error(codes.Aborted, "The tool list changed while it was being read")
		}
	}
	record, err := mcpRecord(&conn)
	if err != nil {
		return nil, err
	}
	if start == 0 {
		if record.Sandboxes, err = m.consumers(ctx, &conn, scope); err != nil {
			return nil, err
		}
	}
	page := &pb.MCPConnectionPage{Items: []*pb.MCPConnectionRecord{record}}
	var size int
	for i, tool := range conn.Status.Tools[start:] {
		size += len(tool.Name)
		if size > toolPageBytes && i > 0 {
			page.NextPageToken = strconv.Itoa(start + i)
			break
		}
		record.Tools = append(record.Tools, tool.Name)
	}
	return page, nil
}

// consumers names the sandboxes beside conn that use it. The control plane
// tracks which workspaces select an organization connection, and admission
// refuses to delete one that any of them still uses.
func (m *mcpConnections) consumers(ctx context.Context, conn *api.MCPConnection, scope api.ResourceScope) ([]string, error) {
	var sandboxes api.SandboxList
	if err := m.Target.List(ctx, &sandboxes, client.InNamespace(conn.Namespace)); err != nil {
		return nil, err
	}
	var names []string
	for _, sandbox := range sandboxes.Items {
		uses := slices.ContainsFunc(sandbox.Spec.MCPConnectionRefs, func(ref api.MCPConnectionRef) bool {
			return ref.Name == conn.Name && ref.Scope == scope
		})
		if uses && !configuration.Staged(&sandbox) {
			names = append(names, sandbox.Name)
		}
	}
	slices.Sort(names)
	return names, nil
}

func mcpError(err error) error {
	switch {
	case apierrors.IsInvalid(err), apierrors.IsForbidden(err), apierrors.IsBadRequest(err):
		if message := invalidFields(err); message != "" {
			return status.Error(codes.InvalidArgument, message)
		}
		return status.Error(codes.InvalidArgument, "This cluster did not accept the connection. Check its URL, headers and authentication.")
	case apierrors.IsNotFound(err):
		return status.Error(codes.NotFound, "MCP connection not found")
	case apierrors.IsConflict(err):
		return status.Error(codes.Aborted, "The MCP connection changed during the request")
	}
	return err
}

func invalidFields(err error) string {
	failed, ok := errors.AsType[*apierrors.StatusError](err)
	if !ok || failed.ErrStatus.Details == nil || len(failed.ErrStatus.Details.Causes) == 0 {
		return ""
	}
	cause := failed.ErrStatus.Details.Causes[0]
	return cause.Field + ": " + cause.Message
}

// Stage persists a connection that discovery, sandboxes and policies ignore.
func (m *mcpConnections) Stage(ctx context.Context, req *pb.MCPConnectionWrite) (*pb.MCPConnectionRecord, error) {
	meta, err := m.scope(ctx, req.GetChange().GetScope())
	if err != nil {
		return nil, err
	}
	meta.Name = req.Change.Name
	conn := &api.MCPConnection{ObjectMeta: meta}
	if err := json.Unmarshal(req.SpecJson, &conn.Spec); err != nil {
		return nil, status.Error(codes.InvalidArgument, "Invalid MCP connection")
	}
	if mcp.HasCredential(&conn.Spec) {
		return nil, status.Error(codes.InvalidArgument, "Credentials are added after the connection is reserved")
	}
	actor := req.Change.Scope.ActorId
	conn.Spec.ResourceAudit = api.ResourceAudit{CreatedByUserID: actor, LastModifiedByUserID: actor}
	if m.hosted == nil {
		conn.Finalizers = []string{mcp.MCPConnectionFinalizer}
	}
	if err := configuration.Stage(ctx, m.Target, conn, req.Change); err != nil {
		return nil, mcpError(err)
	}
	return mcpRecord(conn)
}

// Save activates a staged connection or switches a Hosted credential.
func (m *mcpConnections) Save(ctx context.Context, req *pb.MCPConnectionWrite) (*pb.MCPConnectionRecord, error) {
	if m.hosted == nil && req.CredentialRevision != "" {
		return nil, status.Error(codes.PermissionDenied, "Credentials for this cluster must be encrypted")
	}
	return m.decide(ctx, req.GetChange(), func(conn *api.MCPConnection) error {
		// A Hosted stage owns no runtime until this update activates it.
		if m.hosted != nil && configuration.Staged(conn) {
			controllerutil.AddFinalizer(conn, mcp.MCPConnectionFinalizer)
		}
		if !mcp.NeedsCredential(&conn.Spec) {
			if !configuration.Staged(conn) {
				return status.Error(codes.InvalidArgument, "This connection has nothing to change")
			}
			return nil
		}
		if req.CredentialRevision == "" {
			return status.Error(codes.FailedPrecondition, "This connection needs a credential")
		}
		mcp.UseRevision(conn, req.CredentialRevision)
		conn.Spec.LastModifiedByUserID = req.Change.Scope.ActorId
		return nil
	})
}

// Resolve closes an uncertain save without submitting its contents again.
func (m *mcpConnections) Resolve(ctx context.Context, change *pb.ConfigurationChange) (*pb.MCPConnectionRecord, error) {
	return m.decide(ctx, change, nil)
}

func (m *mcpConnections) decide(ctx context.Context, change *pb.ConfigurationChange, edit func(*api.MCPConnection) error) (*pb.MCPConnectionRecord, error) {
	meta, err := m.scope(ctx, change.GetScope())
	if err != nil {
		return nil, err
	}
	conn := &api.MCPConnection{
		ObjectMeta: metav1.ObjectMeta{Name: change.Name, Namespace: meta.Namespace},
	}
	var apply func() error
	if edit != nil {
		apply = func() error { return edit(conn) }
	}
	if err := configuration.Decide(ctx, m.Target, conn, change, apply); err != nil {
		return nil, mcpError(err)
	}
	return mcpRecord(conn)
}

// Delete confirms removal of this UID, including its stored credentials,
// before the name can be used again.
func (m *mcpConnections) Delete(ctx context.Context, change *pb.ConfigurationChange) (*pb.MCPConnectionDeletion, error) {
	meta, err := m.scope(ctx, change.GetScope())
	if err != nil {
		return nil, err
	}
	conn := &api.MCPConnection{
		ObjectMeta: metav1.ObjectMeta{Name: change.Name, Namespace: meta.Namespace},
	}
	// Admission refuses to delete a connection that sandboxes still use.
	complete, err := m.removeResource(ctx, conn, change, func() error { return nil }, mcpDeleteError)
	if err != nil {
		return nil, err
	}
	return &pb.MCPConnectionDeletion{Complete: complete}, nil
}

// mcpDeleteError passes on which sandboxes still use the connection.
func mcpDeleteError(err error) error {
	if apierrors.IsForbidden(err) {
		return status.Error(codes.FailedPrecondition, "Sandboxes still use this MCP connection")
	}
	return mcpError(err)
}

// mcpCredentials stores the credentials of a customer cluster's connections.
type mcpCredentials struct{ configuration.Target }

func (m *mcpCredentials) prefix(d custody.Descriptor) (string, error) {
	cfg, err := mcp.ParseConfiguration(d.Configuration)
	if err != nil {
		return "", err
	}
	return mcp.SecretPath(namespaceOf(d), cfg.Name), nil
}

func (m *mcpCredentials) record(ctx context.Context, d custody.Descriptor, credential jsontext.Value) (map[string]any, error) {
	var bearer mcp.BearerCredential
	if err := jsonv2.Unmarshal(credential, &bearer, jsonv2.RejectUnknownMembers(true)); err != nil {
		return nil, errInvalidCredential
	}
	token, err := mcp.ParseBearerToken(bearer.Token)
	if err != nil {
		return nil, errInvalidCredential
	}
	conn, err := m.bound(ctx, d)
	if err != nil {
		return nil, err
	}
	if conn.Spec.Auth.Bearer == nil {
		return nil, errInvalidCredential
	}
	if mcp.Revision(conn) != expectedRevision(d) {
		return nil, errConflict
	}
	record, err := json.Marshal(mcp.BearerSecretRecord{Token: token, UpdatedAt: time.Now().UTC()})
	if err != nil {
		return nil, err
	}
	return map[string]any{mcp.SecretRecordKey: string(record)}, nil
}

func (m *mcpCredentials) activate(ctx context.Context, d custody.Descriptor, usable func() error) error {
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		conn, err := m.bound(ctx, d)
		if err != nil || mcp.Revision(conn) == d.Operation.String() {
			return err
		}
		if mcp.Revision(conn) != expectedRevision(d) || conn.Annotations[configuration.Decision] == closedDecision(d) {
			return errConflict
		}
		if err := usable(); err != nil {
			return err
		}
		mcp.UseRevision(conn, d.Operation.String())
		conn.Spec.LastModifiedByUserID = d.Actor
		configuration.Activate(conn)
		return m.Update(ctx, conn)
	})
}

func (m *mcpCredentials) fence(ctx context.Context, d custody.Descriptor) (bool, error) {
	var active bool
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		conn, err := m.bound(ctx, d)
		if errors.Is(err, errResourceGone) {
			return nil
		}
		if err != nil {
			return err
		}
		if active = mcp.Revision(conn) == d.Operation.String(); active {
			return nil
		}
		if d.Purpose == custody.PurposeCreate {
			return configuration.Delete(ctx, m.Target, conn)
		}
		// The write conflicts with an activation that has already read conn.
		if conn.Annotations[configuration.Decision] == closedDecision(d) {
			return nil
		}
		conn.Annotations[configuration.Decision] = closedDecision(d)
		return m.Update(ctx, conn)
	})
	return active, err
}

func (m *mcpCredentials) remove(ctx context.Context, d custody.Descriptor) (bool, error) {
	cfg, err := mcp.ParseConfiguration(d.Configuration)
	if err != nil {
		return false, err
	}
	conn := &api.MCPConnection{}
	key := client.ObjectKey{Namespace: namespaceOf(d), Name: cfg.Name}
	err = m.Get(ctx, key, conn)
	if apierrors.IsNotFound(err) || err == nil && conn.UID != d.Resource.UID {
		return true, nil
	}
	if err != nil || !conn.DeletionTimestamp.IsZero() {
		return false, err
	}
	err = m.Delete(ctx, conn, client.Preconditions{UID: &conn.UID})
	if apierrors.IsForbidden(err) {
		// A sandbox still uses it. The control plane repeats the removal.
		return false, nil
	}
	return false, client.IgnoreNotFound(err)
}

// bound returns the exact connection d was issued for.
func (m *mcpCredentials) bound(ctx context.Context, d custody.Descriptor) (*api.MCPConnection, error) {
	cfg, err := mcp.ParseConfiguration(d.Configuration)
	if err != nil {
		return nil, err
	}
	conn := &api.MCPConnection{}
	err = m.Get(ctx, client.ObjectKey{Namespace: namespaceOf(d), Name: cfg.Name}, conn)
	if apierrors.IsNotFound(err) {
		return nil, errResourceGone
	}
	if err != nil {
		return nil, err
	}
	want, err := cfg.Spec()
	if err != nil {
		return nil, err
	}
	mcpwebhook.ApplyDefaults(&want)
	// The author approved one server and one place to put the credential.
	same := conn.UID == d.Resource.UID && conn.DeletionTimestamp.IsZero() &&
		conn.Annotations[configuration.ResourceID] == d.Resource.ID.String() &&
		equality.Semantic.DeepEqual(conn.Spec.Endpoint, want.Endpoint) &&
		sameMCPAuth(conn.Spec.Auth, want.Auth)
	if !same {
		return nil, errResourceGone
	}
	return conn, nil
}

// sameMCPAuth compares everything but the reference to the stored credential.
func sameMCPAuth(current, want *api.MCPConnectionAuth) bool {
	if current == nil {
		return false
	}
	current = current.DeepCopy()
	if current.Bearer != nil {
		current.Bearer.SecretRef = nil
	}
	if current.OAuth != nil {
		current.OAuth.SecretRef = nil
	}
	return equality.Semantic.DeepEqual(current, want)
}
