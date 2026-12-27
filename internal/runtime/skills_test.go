package runtime

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	kruntime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/accuknox/agentz/internal/runtime/configuration"
	pb "github.com/accuknox/agentz/internal/runtime/runtimepb"
	"github.com/accuknox/agentz/internal/skill"
	"github.com/accuknox/agentz/internal/skill/skilltest"
	api "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

type skillCluster struct {
	t      *testing.T
	conn   *grpc.ClientConn
	skills pb.SkillsClient
	kube   client.Client
	store  *skilltest.Store
	org    string
	id     string
}

func newSkillCluster(t *testing.T) *skillCluster {
	t.Helper()
	// Unique names keep runs apart in a real bucket.
	c := &skillCluster{t: t, org: "org-" + uuid.NewString()[:8], id: uuid.NewString()}
	tenant := &api.Tenant{
		ObjectMeta: metav1.ObjectMeta{Name: c.namespace(""), UID: "tenant-uid"},
		Spec:       api.TenantSpec{OrganizationID: c.org},
		Status: api.TenantStatus{
			Namespace: c.namespace(""),
			Conditions: []metav1.Condition{
				{Type: api.TenantConditionReady, Status: metav1.ConditionTrue},
			},
		},
	}
	workspaces := []string{"ws-1", "ws-2"}
	objects := make([]client.Object, 0, 3+2*len(workspaces))
	objects = append(objects, tenant,
		&api.Installation{
			ObjectMeta: metav1.ObjectMeta{Name: api.InstallationName},
			Spec: api.InstallationSpec{
				Identity: &api.InstallationIdentity{OrganizationID: c.org, InstallationID: c.id},
			},
		},
		&corev1.Namespace{
			ObjectMeta: metav1.ObjectMeta{
				Name: tenant.Name,
				Labels: map[string]string{
					api.TenantOrganizationIDLabel: tenant.Name,
					api.TenantNameLabel:           tenant.Name,
				},
			},
		},
	)
	for _, id := range workspaces {
		name := c.namespace(id)
		ws := &api.Workspace{
			ObjectMeta: metav1.ObjectMeta{
				Name: name,
				UID:  "uid-1",
				OwnerReferences: []metav1.OwnerReference{
					*metav1.NewControllerRef(tenant, api.SchemeGroupVersion.WithKind("Tenant")),
				},
			},
			Spec: api.WorkspaceSpec{
				WorkspaceID:    id + "-" + c.org,
				OrganizationID: c.org,
				Type:           api.WorkspaceTypeGeneral,
			},
			Status: api.WorkspaceStatus{State: api.WorkspaceStateReady, Namespace: name},
		}
		ws.Spec.SelectedOrganizationResources.Skills = []string{"shared"}
		ws.Spec.SelectedOrganizationResources.Sandboxes = []string{"base"}
		objects = append(objects, ws, &corev1.Namespace{
			ObjectMeta: metav1.ObjectMeta{
				Name: name,
				Labels: map[string]string{
					api.TenantOrganizationIDLabel: tenant.Name,
					api.WorkspaceNameLabel:        name,
				},
			},
		})
	}
	scheme := kruntime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := api.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	// The fake API server leaves out the identity that a real one assigns.
	identify := interceptor.Funcs{
		Create: func(ctx context.Context, kube client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
			obj.SetUID(types.UID(uuid.NewString()))
			obj.SetGeneration(1)
			return kube.Create(ctx, obj, opts...)
		},
	}
	c.kube = fake.NewClientBuilder().WithScheme(scheme).WithObjects(objects...).WithInterceptorFuncs(identify).Build()
	bucket, store := skilltest.New(t)
	c.store = store
	server := grpc.NewServer()
	pb.RegisterSkillsServer(server, &skillServer{
		local: &LocalSkills{
			scopedTarget: scopedTarget{Target: configuration.Target{Reader: c.kube, Writer: c.kube}},
			lists:        c.kube,
			store:        bucket,
		},
	})
	listener := bufconn.Listen(1 << 20)
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(server.Stop)
	conn, err := grpc.NewClient("passthrough:///skills",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return listener.DialContext(ctx) }),
		grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	c.conn, c.skills = conn, pb.NewSkillsClient(conn)
	return c
}

func (c *skillCluster) namespace(workspace string) string {
	if workspace == "" {
		return api.ScopeNamespace(api.ResourceScopeOrganisation, c.org)
	}
	return api.ScopeNamespace(api.ResourceScopeWorkspace, workspace+"-"+c.org)
}

func (c *skillCluster) scope(workspace string) *pb.ConfigurationScope {
	ref := &pb.WorkspaceRef{OrganizationId: c.org, InstallationId: c.id}
	if workspace != "" {
		ref.WorkspaceId, ref.Uid = workspace+"-"+c.org, "uid-1"
	}
	return &pb.ConfigurationScope{InstallationId: c.id, ActorId: "user-1", Workspace: ref}
}

// write builds one change to name, based on the record it read.
func (c *skillCluster) write(workspace, name, body string, base *pb.SkillRecord) (*pb.SkillWrite, []byte) {
	c.t.Helper()
	markdown := fmt.Sprintf("---\nname: %s\ndescription: %s\n---\n%s\n", name, body, body)
	tree := skill.Tree{
		Name: name,
		Files: []skill.File{
			{Path: "SKILL.md", Content: []byte(markdown)},
			{Path: "scripts/run.sh", Content: []byte("echo " + body)},
		},
	}
	var archive bytes.Buffer
	if err := (skill.Bundle{Skills: []skill.Tree{tree}}).WriteZIP(&archive); err != nil {
		c.t.Fatal(err)
	}
	digest := sha256.Sum256(archive.Bytes())
	req := &pb.SkillWrite{
		Change:        c.change(workspace, name, base),
		ArchiveDigest: hex.EncodeToString(digest[:]),
	}
	return req, archive.Bytes()
}

func (c *skillCluster) change(workspace, name string, base *pb.SkillRecord) *pb.ConfigurationChange {
	change := &pb.ConfigurationChange{
		Scope:       c.scope(workspace),
		Name:        name,
		OperationId: uuid.NewString(),
		Digest:      "digest",
		ResourceId:  uuid.NewString(),
	}
	if base != nil {
		change.Uid, change.Generation, change.Predecessor, change.ResourceId = base.Uid, base.Generation, base.Decision, base.ResourceId
	}
	return change
}

func (c *skillCluster) stage(req *pb.SkillWrite, archive []byte) (*pb.SkillRecord, codes.Code) {
	record, err := StageRemoteSkill(c.t.Context(), c.conn, req, archive)
	if err == nil && req.Change.Uid == "" {
		// The control plane binds the identity that Stage returns.
		req.Change.Uid, req.Change.Generation = record.Uid, record.Generation
	}
	return record, status.Code(err)
}

func (c *skillCluster) save(req *pb.SkillWrite) *pb.SkillRecord {
	c.t.Helper()
	record, err := c.skills.Save(c.t.Context(), req)
	if err != nil {
		c.t.Fatal(err)
	}
	return record
}

func (c *skillCluster) put(workspace, name, body string, base *pb.SkillRecord) *pb.SkillRecord {
	c.t.Helper()
	req, archive := c.write(workspace, name, body, base)
	if _, code := c.stage(req, archive); code != codes.OK {
		c.t.Fatalf("stage %s: %v", name, code)
	}
	return c.save(req)
}

func (c *skillCluster) list(workspace string, req *pb.ListSkillRequest) []*pb.SkillRecord {
	c.t.Helper()
	req.Scope, req.Inherited = c.scope(workspace), true
	page, err := c.skills.List(c.t.Context(), req)
	if err != nil {
		c.t.Fatal(err)
	}
	return page.Items
}

func TestSkillSummaryPage(t *testing.T) {
	c := newSkillCluster(t)
	for _, name := range []string{"deploy", "deploy-app", "test"} {
		c.put("ws-1", name, "one", nil)
	}
	for _, offset := range []uint64{1, 3} {
		items := c.list("ws-1", &pb.ListSkillRequest{Files: true, FileOffset: offset, FileLimit: 1})
		if len(items) != 3 {
			t.Fatalf("got %d records, want 3", len(items))
		}
		for _, item := range items {
			wantFiles := offset == 1 && item.Name == "deploy-app"
			if (item.Files != nil) != wantFiles {
				t.Errorf("offset %d: %s files = %v", offset, item.Name, item.Files)
			}
		}
	}
}

func (c *skillCluster) versions(workspace, name string) []int64 {
	c.t.Helper()
	list, err := c.skills.Versions(c.t.Context(), &pb.SkillVersionsRequest{
		Scope: c.scope(workspace),
		Skill: &pb.SkillRef{ResourceScope: string(api.ResourceScopeWorkspace), Name: name},
	})
	if err != nil {
		c.t.Fatal(err)
	}
	return list.Versions
}

func TestSkillIsInertUntilSaved(t *testing.T) {
	t.Parallel()
	c := newSkillCluster(t)
	req, archive := c.write("ws-1", "deploy", "one", nil)
	first, code := c.stage(req, archive)
	if code != codes.OK || !first.Staged || first.Version != 1 {
		t.Fatalf("stage = %v, %v", first, code)
	}
	if items := c.list("ws-1", &pb.ListSkillRequest{}); len(items) != 0 {
		t.Fatalf("a staged skill is listed: %v", items)
	}
	refs := []api.ResourceReference{{Scope: api.ResourceScopeWorkspace, Name: "deploy"}}
	errs := skill.ValidateReferences(t.Context(), c.kube, c.namespace("ws-1"), refs)
	if len(errs) != 1 {
		t.Fatalf("a staged skill can be referenced: %v", errs)
	}

	// The first reply was lost, so the control plane never learned the UID.
	req.Change.Uid, req.Change.Generation = "", 0
	again, code := c.stage(req, archive)
	if code != codes.OK || again.Uid != first.Uid || again.Version != 1 {
		t.Fatalf("repeated stage = %v, %v", again, code)
	}
	other, otherArchive := c.write("ws-1", "deploy", "two", nil)
	if _, code := c.stage(other, otherArchive); code != codes.AlreadyExists {
		t.Fatalf("a second creation took the name: %v", code)
	}
	saved := c.save(req)
	repeated := c.save(req)
	if repeated.Generation != saved.Generation || repeated.Decision != saved.Decision {
		t.Fatalf("a repeated save changed the skill: %v", repeated)
	}
	// The save took effect, but the control plane never learned of it.
	bound := req.Change.Uid
	req.Change.Uid, req.Change.Generation = "", 0
	if late, code := c.stage(req, archive); code != codes.OK || late.Uid != bound || late.Staged || late.Version != 1 {
		t.Fatalf("stage after save = %v, %v", late, code)
	}
	items := c.list("ws-1", &pb.ListSkillRequest{Files: true})
	if len(items) != 1 || items[0].Description != "one" || items[0].CreatedBy != "user-1" || items[0].Files.GetCount() != 2 {
		t.Fatalf("saved skill = %v", items)
	}
	if errs := skill.ValidateReferences(t.Context(), c.kube, c.namespace("ws-1"), refs); len(errs) != 0 {
		t.Fatalf("a saved skill cannot be referenced: %v", errs)
	}
}

func TestSkillVersionsSurviveInterruption(t *testing.T) {
	t.Parallel()
	c := newSkillCluster(t)
	one := c.put("ws-1", "deploy", "one", nil)
	req, archive := c.write("ws-1", "deploy", "two", one)

	c.store.Refuse("SKILL.md")
	if _, code := c.stage(req, archive); code == codes.OK {
		t.Fatal("an interrupted upload succeeded")
	}
	if _, err := c.skills.Save(t.Context(), req); status.Code(err) != codes.NotFound {
		t.Fatalf("a partial version was activated: %v", err)
	}
	c.store.Refuse("")
	if staged, code := c.stage(req, archive); code != codes.OK || staged.Version != 1 {
		t.Fatalf("staging changed the active version: %v, %v", staged, code)
	}
	if got := c.versions("ws-1", "deploy"); !slices.Equal(got, []int64{1}) {
		t.Fatalf("an unsaved version is offered: %v", got)
	}
	stale := &pb.SkillWrite{Change: c.change("ws-1", "deploy", one), Version: 2}
	if _, err := c.skills.Save(t.Context(), stale); status.Code(err) != codes.NotFound {
		t.Fatalf("another change activated an unsaved version: %v", err)
	}
	two := c.save(req)
	if two.Version != 2 || two.Description != "two" {
		t.Fatalf("saved %v", two)
	}

	// Closing a change removes what it stored, and nothing can revive it.
	abandoned, archive := c.write("ws-1", "deploy", "three", two)
	if _, code := c.stage(abandoned, archive); code != codes.OK {
		t.Fatal(code)
	}
	for range 2 {
		if _, err := c.skills.Resolve(t.Context(), abandoned.Change); status.Code(err) != codes.Aborted {
			t.Fatalf("closed change = %v", err)
		}
	}
	if _, err := c.skills.Save(t.Context(), abandoned); status.Code(err) != codes.Aborted {
		t.Fatalf("a late save took effect: %v", err)
	}
	if _, code := c.stage(abandoned, archive); code != codes.Aborted {
		t.Fatalf("a late upload was accepted: %v", code)
	}
	if got := c.versions("ws-1", "deploy"); !slices.Equal(got, []int64{1, 2}) {
		t.Fatalf("stored versions = %v", got)
	}
	current := c.list("ws-1", &pb.ListSkillRequest{Name: "deploy"})[0]
	if current.Version != 2 {
		t.Fatalf("active version = %d", current.Version)
	}
	if four := c.put("ws-1", "deploy", "four", current); four.Version != 4 {
		t.Fatalf("an abandoned number was reused: %d", four.Version)
	}

	current = c.list("ws-1", &pb.ListSkillRequest{Name: "deploy"})[0]
	missing := &pb.SkillWrite{Change: c.change("ws-1", "deploy", current), Version: 9}
	if _, err := c.skills.Save(t.Context(), missing); status.Code(err) != codes.NotFound {
		t.Fatalf("activated a missing version: %v", err)
	}
	back := c.save(&pb.SkillWrite{Change: c.change("ws-1", "deploy", current), Version: 1})
	if back.Version != 1 || back.Description != "one" {
		t.Fatalf("rolled back to %v", back)
	}
}

func TestSkillStageRejectsOtherContent(t *testing.T) {
	t.Parallel()
	c := newSkillCluster(t)
	req, archive := c.write("ws-1", "deploy", "one", nil)
	if _, code := c.stage(req, archive[:len(archive)-1]); code == codes.OK {
		t.Fatal("a truncated archive was stored")
	}
	named, archive := c.write("ws-1", "deploy", "one", nil)
	named.Change.Name = "other"
	if _, code := c.stage(named, archive); code != codes.InvalidArgument {
		t.Fatalf("stored another skill's files: %v", code)
	}
	foreign, archive := c.write("ws-1", "deploy", "one", nil)
	foreign.Change.Scope.InstallationId = uuid.NewString()
	if _, code := c.stage(foreign, archive); code != codes.PermissionDenied {
		t.Fatalf("another installation stored a skill: %v", code)
	}
	var list api.SkillList
	if err := c.kube.List(t.Context(), &list); err != nil || len(list.Items) != 0 {
		t.Fatalf("refused writes left %v, %v", list.Items, err)
	}
}

func TestSkillIsSharedByReference(t *testing.T) {
	t.Parallel()
	c := newSkillCluster(t)
	agent := &api.Agent{
		ObjectMeta: metav1.ObjectMeta{Name: "helper", Namespace: c.namespace("ws-1")},
		Spec: api.AgentSpec{
			SandboxRef: api.ResourceReference{Scope: api.ResourceScopeOrganisation, Name: "base"},
		},
	}
	base := &api.Sandbox{
		ObjectMeta: metav1.ObjectMeta{Name: "base", Namespace: c.namespace("")},
		Spec: api.SandboxSpec{
			Skills: []api.ResourceReference{{Scope: api.ResourceScopeOrganisation, Name: "shared"}},
		},
	}
	for _, obj := range []client.Object{agent, base} {
		if err := c.kube.Create(t.Context(), obj); err != nil {
			t.Fatal(err)
		}
	}
	shared := c.put("", "shared", "one", nil)
	c.put("", "private", "one", nil)
	local := c.put("ws-1", "shared", "local", nil)

	for _, workspace := range []string{"ws-1", "ws-2"} {
		items := slices.DeleteFunc(c.list(workspace, &pb.ListSkillRequest{}), func(item *pb.SkillRecord) bool {
			return item.ResourceScope != string(api.ResourceScopeOrganisation)
		})
		if len(items) != 1 || items[0].Name != "shared" || items[0].Uid != shared.Uid {
			t.Fatalf("%s inherits %v", workspace, items)
		}
	}
	loaded := c.list("ws-1", &pb.ListSkillRequest{Agent: "helper"})
	if len(loaded) != 1 || loaded[0].Uid != shared.Uid || !slices.Equal(loaded[0].Agents, []string{"helper"}) {
		t.Fatalf("the agent loads %v", loaded)
	}

	export := func(names ...string) (map[string]string, error) {
		req := &pb.ExportSkillsRequest{Scope: c.scope("ws-2")}
		for _, name := range names {
			req.Skills = append(req.Skills, &pb.SkillRef{ResourceScope: string(api.ResourceScopeOrganisation), Name: name})
		}
		resp, err := ExportRemoteSkills(t.Context(), c.conn, req)
		if err != nil {
			return nil, err
		}
		data := readAll(t, resp)
		archive, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
		if err != nil {
			t.Fatal(err)
		}
		files := map[string]string{}
		for _, file := range archive.File {
			reader, err := file.Open()
			if err != nil {
				t.Fatal(err)
			}
			var content bytes.Buffer
			if _, err := content.ReadFrom(reader); err != nil {
				t.Fatal(err)
			}
			files[file.Name] = content.String()
		}
		return files, nil
	}
	if files, err := export("shared"); err != nil || files["shared/scripts/run.sh"] != "echo one" {
		t.Fatalf("export = %v, %v", files, err)
	}
	if _, err := export("private"); status.Code(err) != codes.NotFound {
		t.Fatalf("exported an organization skill the workspace does not select: %v", err)
	}

	remove := func(workspace string, record *pb.SkillRecord) (*pb.SkillDeletion, error) {
		return c.skills.Delete(t.Context(), c.change(workspace, "shared", record))
	}
	_, err := remove("", shared)
	if status.Code(err) != codes.FailedPrecondition || !strings.Contains(status.Convert(err).Message(), "Sandbox") {
		t.Fatalf("deleted a skill in use: %v", err)
	}
	if gone, err := remove("ws-1", local); err != nil || !gone.Complete {
		t.Fatalf("delete unused skill = %v, %v", gone, err)
	}
	replacement := c.put("ws-1", "shared", "again", nil)
	if replacement.Uid == local.Uid {
		t.Fatal("the replacement has the original's identity")
	}
	if _, err := remove("ws-1", local); status.Code(err) != codes.Aborted {
		t.Fatalf("a delayed delete reached the replacement: %v", err)
	}
}

func TestAgentImportsSkills(t *testing.T) {
	files, _, home := serveFiles(t, StepFiles{}, fileAgent())
	send := func(body, decisions string) int {
		t.Helper()
		tree := skill.Tree{
			Name: "deploy",
			Files: []skill.File{{
				Path:    "SKILL.md",
				Content: []byte("---\nname: deploy\ndescription: " + body + "\n---\n" + body + "\n"),
			}},
		}
		var archive bytes.Buffer
		if err := (skill.Bundle{Skills: []skill.Tree{tree}}).WriteZIP(&archive); err != nil {
			t.Fatal(err)
		}
		resp, err := files.Do(t.Context(), &pb.AgentFileRequest{
			Agent:          fileAgentRef(),
			Operation:      pb.AgentFileOperation_AGENT_FILE_OPERATION_IMPORT_SKILLS,
			ContentLength:  new(int64(archive.Len())),
			SkillDecisions: decisions,
		}, &archive)
		if err != nil {
			t.Fatal(err)
		}
		readAll(t, resp)
		return resp.StatusCode
	}
	stored := func() string {
		t.Helper()
		content, err := os.ReadFile(filepath.Join(home, ".agents", "skills", "deploy", "SKILL.md"))
		if err != nil {
			t.Fatal(err)
		}
		return string(content)
	}
	const create, overwrite = `[{"action":"create","name":"deploy"}]`, `[{"action":"overwrite","name":"deploy"}]`
	code := send("one", create)
	if code != http.StatusNoContent || !strings.Contains(stored(), "one") {
		t.Fatalf("import = %d, stored %q", code, stored())
	}
	if code := send("two", create); code < http.StatusBadRequest || !strings.Contains(stored(), "one") {
		t.Fatalf("a repeated creation = %d, stored %q", code, stored())
	}
	if code := send("two", overwrite); code != http.StatusNoContent || !strings.Contains(stored(), "two") {
		t.Fatalf("overwrite = %d, stored %q", code, stored())
	}
}
