package runtime

import (
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/accuknox/agentz/internal/custody"
	"github.com/accuknox/agentz/internal/mcp"
	"github.com/accuknox/agentz/internal/runtime/configuration"
	pb "github.com/accuknox/agentz/internal/runtime/runtimepb"
	api "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

var trackerServer = mcp.Configuration{
	Name:    "tracker",
	URL:     "https://mcp.corp.internal/mcp",
	Headers: map[string]string{"X-Team": "core", "X-Region": "eu"},
	Location: &api.MCPConnectionAuthLocation{
		Header: &api.MCPConnectionHeaderLocation{Name: "Authorization", Prefix: new("Bearer")},
	},
}

func (w *worker) mcpService() *mcpConnections {
	return &mcpConnections{
		scopedTarget: scopedTarget{Target: configuration.Target{Reader: w.kube, Writer: w.kube}},
	}
}

func (w *worker) change(name string) *pb.ConfigurationChange {
	installation := w.installationID.String()
	ref := &pb.WorkspaceRef{
		OrganizationId: "org-1",
		WorkspaceId:    "ws-1",
		Uid:            "ws-uid",
		InstallationId: installation,
	}
	return &pb.ConfigurationChange{
		Scope: &pb.ConfigurationScope{
			InstallationId: installation,
			ActorId:        "user-1",
			Workspace:      ref,
		},
		Name:        name,
		ResourceId:  uuid.NewString(),
		OperationId: uuid.NewString(),
		Digest:      "digest",
	}
}

func (w *worker) stageMCP(t *testing.T, cfg mcp.Configuration) (*pb.ConfigurationChange, custody.Resource) {
	t.Helper()
	spec, err := cfg.Spec()
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(spec)
	if err != nil {
		t.Fatal(err)
	}
	change := w.change(cfg.Name)
	var record *pb.MCPConnectionRecord
	for range 2 {
		record, err = w.mcpService().Stage(t.Context(), &pb.MCPConnectionWrite{Change: change, SpecJson: raw})
		if err != nil {
			t.Fatal(err)
		}
	}
	change.Uid, change.Generation = record.Uid, record.Generation
	return change, custody.Resource{
		ID:  uuid.MustParse(change.ResourceId),
		UID: types.UID(record.Uid),
	}
}

func (w *worker) sealMCP(t *testing.T, cfg mcp.Configuration, resource custody.Resource, previous uuid.UUID, token string) sealed {
	t.Helper()
	recipient, err := w.Recipient(t.Context(), &pb.RecipientRequest{})
	if err != nil {
		t.Fatal(err)
	}
	key, err := custody.PublicKey(recipient.PublicKey, recipient.KeyId)
	if err != nil {
		t.Fatal(err)
	}
	public, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	s := sealed{
		Descriptor: custody.Descriptor{
			Binding: custody.Binding{
				Operation:        uuid.New(),
				Actor:            "user-1",
				Organization:     "org-1",
				Workspace:        "ws-1",
				Installation:     w.installationID,
				Kind:             custody.KindMCPConnection,
				Purpose:          custody.PurposeCreate,
				Resource:         resource,
				ExpectedRevision: previous,
				KeyID:            key.KeyID,
			},
			Configuration: jsontext.Value(public),
		},
	}
	if previous != uuid.Nil {
		s.Purpose = custody.PurposeReplace
	}
	if s.raw, err = jsonv2.Marshal(s.Descriptor); err != nil {
		t.Fatal(err)
	}
	if s.envelope, err = custody.Seal(key, s.raw, mcp.BearerCredential{Token: token}); err != nil {
		t.Fatal(err)
	}
	return s
}

func (w *worker) tracker(t *testing.T) *api.MCPConnection {
	t.Helper()
	conn := &api.MCPConnection{}
	err := w.kube.Get(t.Context(), client.ObjectKey{Namespace: w.namespace, Name: "tracker"}, conn)
	if err != nil {
		if client.IgnoreNotFound(err) == nil {
			return nil
		}
		t.Fatal(err)
	}
	return conn
}

func (w *worker) listMCP(t *testing.T) []*pb.MCPConnectionRecord {
	t.Helper()
	page, err := w.mcpService().List(t.Context(), &pb.ListMCPConnectionsRequest{Scope: w.change("").Scope})
	if err != nil {
		t.Fatal(err)
	}
	return page.Items
}

// TestCreateMCPConnectionWithCredential keeps a connection unused until its
// encrypted credential is stored, then activates both in one step.
func TestCreateMCPConnectionWithCredential(t *testing.T) {
	t.Parallel()
	w := newWorker(t)
	change, resource := w.stageMCP(t, trackerServer)
	if len(w.listMCP(t)) != 0 || !configuration.Staged(w.tracker(t)) {
		t.Fatal("a reserved connection is in use")
	}
	if _, err := w.mcpService().Save(t.Context(), &pb.MCPConnectionWrite{Change: change}); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("activation without a credential = %v", err)
	}
	plaintext := &pb.MCPConnectionWrite{Change: change, CredentialRevision: uuid.NewString()}
	if _, err := w.mcpService().Save(t.Context(), plaintext); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("activation with an unencrypted credential = %v", err)
	}

	s := w.sealMCP(t, trackerServer, resource, uuid.Nil, secretMarker)
	for range 2 {
		w.mustAccept(t, s)
	}
	if !configuration.Staged(w.tracker(t)) {
		t.Fatal("storing a credential activated the connection")
	}
	for range 2 {
		if refusal := w.activate(t, s); refusal != 0 {
			t.Fatalf("activate refused: %v", refusal)
		}
	}
	conn := w.tracker(t)
	if configuration.Staged(conn) || mcp.Revision(conn) != s.Operation.String() {
		t.Fatalf("active connection = %+v", conn)
	}
	stored, err := w.kv.Get(t.Context(), conn.Spec.Auth.Bearer.SecretRef.Path)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := stored.Data[conn.Spec.Auth.Bearer.SecretRef.Key].(string)
	if !strings.Contains(raw, secretMarker) {
		t.Fatal("the proxy cannot read the stored credential")
	}
	// The control plane confirms its own change from the cluster's record.
	resolved, err := w.mcpService().Resolve(t.Context(), change)
	if err != nil || resolved.Decision != change.OperationId+"."+change.Digest {
		t.Fatalf("resolve after activation = %v, %v", resolved, err)
	}
	items := w.listMCP(t)
	if len(items) != 1 || strings.Contains(items[0].String(), secretMarker) {
		t.Fatalf("list = %v", items)
	}
}

// TestCredentialIsBoundToItsServer refuses a credential whose author approved
// another server or another place to send it.
func TestCredentialIsBoundToItsServer(t *testing.T) {
	t.Parallel()
	otherServer, otherHeader, otherLocation := trackerServer, trackerServer, trackerServer
	otherServer.URL = "https://attacker.example.com/mcp"
	otherHeader.Headers = map[string]string{"X-Team": "other", "X-Region": "eu"}
	otherLocation.Location = &api.MCPConnectionAuthLocation{
		Header: &api.MCPConnectionHeaderLocation{Name: "X-Debug"},
	}
	for _, approved := range []mcp.Configuration{otherServer, otherHeader, otherLocation} {
		w := newWorker(t)
		_, resource := w.stageMCP(t, trackerServer)
		s := w.sealMCP(t, approved, resource, uuid.Nil, secretMarker)
		_, refusal, err := w.accept(t.Context(), s)
		if err != nil || refusal != pb.CredentialRefusal_CREDENTIAL_REFUSAL_RESOURCE_GONE {
			t.Errorf("credential approved for %+v = %v, %v", approved, refusal, err)
		}
		if strings.Contains(w.bao.Dump(), secretMarker) {
			t.Errorf("credential approved for %+v was stored", approved)
		}
	}
}

func TestReplaceMCPCredential(t *testing.T) {
	t.Parallel()
	w := newWorker(t)
	_, resource := w.stageMCP(t, trackerServer)
	first := w.sealMCP(t, trackerServer, resource, uuid.Nil, "first")
	w.mustAccept(t, first)
	w.activate(t, first)

	second := w.sealMCP(t, trackerServer, resource, first.Operation, "second")
	stale := w.sealMCP(t, trackerServer, resource, first.Operation, "stale")
	w.mustAccept(t, second)
	w.mustAccept(t, stale)
	if refusal := w.activate(t, second); refusal != 0 {
		t.Fatal(refusal)
	}
	if refusal := w.activate(t, stale); refusal != pb.CredentialRefusal_CREDENTIAL_REFUSAL_CONFLICT {
		t.Fatalf("a stale replacement = %v, want a conflict", refusal)
	}
	conn := w.tracker(t)
	unexpected := mcp.Revision(conn) != second.Operation.String() ||
		!slices.Equal(mcp.SupersededRevisions(conn), []string{first.Operation.String()})
	if unexpected {
		t.Fatalf("after rotation: revision %s, superseded %v", mcp.Revision(conn), mcp.SupersededRevisions(conn))
	}
	if !strings.Contains(w.bao.Dump(), "first") {
		t.Fatal("the replaced credential was removed before the server accepted its successor")
	}
}

func TestCancelMCPConnection(t *testing.T) {
	t.Parallel()
	w := newWorker(t)
	_, resource := w.stageMCP(t, trackerServer)
	s := w.sealMCP(t, trackerServer, resource, uuid.Nil, secretMarker)
	for range 2 {
		closure, err := w.Close(t.Context(), s.request())
		if err != nil || closure.Active {
			t.Fatalf("close = %v, %v", closure, err)
		}
	}
	if conn := w.tracker(t); conn != nil && conn.DeletionTimestamp.IsZero() {
		t.Fatal("the reservation outlived its cancellation")
	}
	receipt, _, err := w.accept(t.Context(), s)
	if err != nil || receipt.Outcome != custody.OutcomeClosed {
		t.Fatalf("late delivery = %+v, %v", receipt, err)
	}
	if strings.Contains(w.bao.Dump(), secretMarker) {
		t.Fatal("a cancelled credential was stored")
	}
}

// TestReplacedMCPConnectionKeepsItsOwnCredential recreates a connection with
// the same name and server while requests for the first are in flight.
func TestReplacedMCPConnectionKeepsItsOwnCredential(t *testing.T) {
	t.Parallel()
	w := newWorker(t)
	_, original := w.stageMCP(t, trackerServer)
	first := w.sealMCP(t, trackerServer, original, uuid.Nil, "first")
	w.mustAccept(t, first)
	w.activate(t, first)
	delayed := w.sealMCP(t, trackerServer, original, first.Operation, secretMarker)

	if removal, err := w.Remove(t.Context(), first.request()); err != nil || removal.Complete {
		t.Fatalf("remove before cleanup = %v, %v", removal, err)
	}
	conn := w.tracker(t)
	conn.Finalizers = nil
	if err := w.kube.Update(t.Context(), conn); err != nil {
		t.Fatal(err)
	}
	if removal, err := w.Remove(t.Context(), first.request()); err != nil || !removal.Complete {
		t.Fatalf("remove after cleanup = %v, %v", removal, err)
	}

	change, replacement := w.stageMCP(t, trackerServer)
	next := w.sealMCP(t, trackerServer, replacement, uuid.Nil, "next")
	w.mustAccept(t, next)
	w.activate(t, next)
	_, refusal, err := w.accept(t.Context(), delayed)
	if err != nil || refusal != pb.CredentialRefusal_CREDENTIAL_REFUSAL_RESOURCE_GONE {
		t.Fatalf("delayed delivery = %v, %v", refusal, err)
	}
	if refusal := w.activate(t, first); refusal != pb.CredentialRefusal_CREDENTIAL_REFUSAL_RESOURCE_GONE {
		t.Fatalf("delayed activation = %v", refusal)
	}
	if removal, err := w.Remove(t.Context(), first.request()); err != nil || !removal.Complete {
		t.Fatalf("repeated remove = %v, %v", removal, err)
	}
	stale := change
	stale.Uid = string(original.UID)
	if _, err := w.mcpService().Delete(t.Context(), stale); status.Code(err) != codes.Aborted {
		t.Fatalf("delete of the replaced connection = %v", err)
	}
	got := w.tracker(t)
	if mcp.Revision(got) != next.Operation.String() || !got.DeletionTimestamp.IsZero() {
		t.Fatal("a delayed request changed the replacement")
	}
}

// TestMCPConnectionPagesTools reads a catalog larger than one link message and
// names the sandboxes that use the connection.
func TestMCPConnectionPagesTools(t *testing.T) {
	t.Parallel()
	w := newWorker(t)
	open := api.MCPConnection{
		ObjectMeta: metav1.ObjectMeta{Name: "open", Namespace: w.namespace},
		Spec: api.MCPConnectionSpec{
			Endpoint: api.MCPConnectionEndpoint{URL: trackerServer.URL},
		},
	}
	for i := range 4096 {
		name := strings.Repeat("t", 60) + string(rune('a'+i%26))
		open.Status.Tools = append(open.Status.Tools, api.MCPConnectionTool{Name: name})
	}
	uses := func(name, connection string, scope api.ResourceScope) *api.Sandbox {
		return &api.Sandbox{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: w.namespace},
			Spec: api.SandboxSpec{
				MCPConnectionRefs: []api.MCPConnectionRef{{
					ResourceReference: api.ResourceReference{Scope: scope, Name: connection},
				}},
			},
		}
	}
	objects := []client.Object{
		&open, uses("consumer", "open", api.ResourceScopeWorkspace),
		uses("inherits", "open", api.ResourceScopeOrganisation), uses("other", "elsewhere", api.ResourceScopeWorkspace),
	}
	for _, obj := range objects {
		if err := w.kube.Create(t.Context(), obj); err != nil {
			t.Fatal(err)
		}
	}

	req := &pb.ListMCPConnectionsRequest{Scope: w.change("").Scope, Name: "open"}
	var tools, sandboxes []string
	var pages int
	for {
		page, err := w.mcpService().List(t.Context(), req)
		if err != nil || len(page.Items) != 1 {
			t.Fatalf("list = %v, %v", page, err)
		}
		pages++
		tools = append(tools, page.Items[0].Tools...)
		sandboxes = append(sandboxes, page.Items[0].Sandboxes...)
		if page.NextPageToken == "" {
			break
		}
		req.PageToken = page.NextPageToken
	}
	if pages < 2 || len(tools) != 4096 || tools[4095] != open.Status.Tools[4095].Name {
		t.Fatalf("read %d tools in %d pages", len(tools), pages)
	}
	if !slices.Equal(sandboxes, []string{"consumer"}) {
		t.Fatalf("sandboxes = %v", sandboxes)
	}
	items := w.listMCP(t)
	if len(items) != 1 || items[0].ToolCount != 4096 || len(items[0].Tools) != 0 {
		t.Fatalf("summary = %v", items)
	}
}

func TestMCPConnectionPagesFitTheConnection(t *testing.T) {
	t.Parallel()
	w := newWorker(t)
	target := configuration.Target{Reader: pagingReader{w.kube}, Writer: w.kube}
	service := &mcpConnections{scopedTarget: scopedTarget{Target: target}}
	create := func(name string, size int) {
		t.Helper()
		conn := &api.MCPConnection{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: w.namespace},
			Spec: api.MCPConnectionSpec{
				Endpoint: api.MCPConnectionEndpoint{
					URL:     trackerServer.URL,
					Headers: map[string]string{"X-Context": strings.Repeat("a", size)},
				},
			},
		}
		if err := w.kube.Create(t.Context(), conn); err != nil {
			t.Fatal(err)
		}
	}
	want := make([]string, 40)
	for i := range want {
		want[i] = "item-" + strconv.Itoa(100+i)
		create(want[i], 12<<10)
	}
	req := &pb.ListMCPConnectionsRequest{Scope: w.change("").Scope}
	var got []string
	for {
		page, err := service.List(t.Context(), req)
		if err != nil {
			t.Fatalf("list after %d: %v", len(got), err)
		}
		if size := proto.Size(page); size > 250<<10 {
			t.Fatalf("page is %d bytes", size)
		}
		for _, item := range page.Items {
			got = append(got, item.Name)
		}
		if page.NextPageToken == "" {
			break
		}
		req.PageToken = page.NextPageToken
	}
	if !slices.Equal(got, want) {
		t.Fatalf("listed %v, want %v", got, want)
	}

	hosted := HostedMCPConnections(target, w.namespace, metav1.OwnerReference{})
	page, err := hosted.List(t.Context(), &pb.ListMCPConnectionsRequest{Scope: &pb.ConfigurationScope{ActorId: "user-1"}})
	if err != nil || len(page.Items) != 32 {
		t.Fatalf("hosted page = %d connections, %v, want 32", len(page.GetItems()), err)
	}

	create("a-huge", 260<<10)
	req.PageToken = ""
	if _, err := service.List(t.Context(), req); status.Code(err) != codes.ResourceExhausted {
		t.Fatalf("a connection larger than one message = %v", err)
	}
}

func TestForeignScopeCannotReadConnections(t *testing.T) {
	t.Parallel()
	w := newWorker(t)
	foreign := w.change("").Scope
	foreign.InstallationId = uuid.NewString()
	foreign.Workspace.InstallationId = foreign.InstallationId
	otherOrg := w.change("").Scope
	otherOrg.Workspace.OrganizationId = "org-2"
	replaced := w.change("").Scope
	replaced.Workspace.Uid = "earlier-uid"
	for _, scope := range []*pb.ConfigurationScope{foreign, otherOrg, replaced} {
		_, err := w.mcpService().List(t.Context(), &pb.ListMCPConnectionsRequest{Scope: scope})
		if err == nil {
			t.Errorf("scope %v was served", scope)
		}
	}
}
