package runtime

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"testing/iotest"
	"testing/synctest"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/smithy-go"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/accuknox/agentz/internal/filesystem"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/runtime/configuration"
	pb "github.com/accuknox/agentz/internal/runtime/runtimepb"
	"github.com/accuknox/agentz/internal/steps"
	api "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

const (
	fileRead  = pb.AgentFileOperation_AGENT_FILE_OPERATION_READ
	fileWrite = pb.AgentFileOperation_AGENT_FILE_OPERATION_WRITE
)

func fileAgent() *api.Agent {
	return &api.Agent{
		ObjectMeta: metav1.ObjectMeta{
			Namespace:   api.ScopeNamespace(api.ResourceScopeWorkspace, "one"),
			Name:        "helper",
			UID:         "helper-uid",
			Annotations: map[string]string{configuration.ResourceID: "resource"},
		},
		Status: api.AgentStatus{
			Conditions: []metav1.Condition{{
				Type:   api.ConditionTypeReady.String(),
				Status: metav1.ConditionTrue,
				Reason: "Ready",
			}},
		},
	}
}

func fileAgentRef() *pb.AgentRef {
	return &pb.AgentRef{
		Scope:      agentScope("one"),
		Name:       "helper",
		Uid:        "helper-uid",
		ResourceId: "resource",
	}
}

// serveFiles runs the real filesystem server and worker services, and connects
// to them as the control plane does.
func serveFiles(t *testing.T, store StepFiles, objects ...client.Object) (RemoteFiles, LocalFiles, string) {
	t.Helper()
	f := newAgentFixture(t, 5, objects...)
	home := t.TempDir()
	reserved := listenLocal(t)
	addr := reserved.Addr().String()
	reserved.Close()
	ctx, stop := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() { served <- filesystem.Serve(ctx, filesystem.Config{Addr: addr, Root: home}) }()
	t.Cleanup(func() {
		stop()
		if err := <-served; err != nil {
			t.Error(err)
		}
	})

	local := LocalFiles{
		Execution:      f.local,
		Transport:      NewAgentTransport(),
		TargetOverride: addr,
	}
	server := grpc.NewServer()
	store.Batches = f.client
	pb.RegisterStepFilesServer(server, &stepFiles{store: store, reader: f.client})
	pb.RegisterAgentFilesServer(server, &agentFiles{local: local, reader: f.client})
	listener := listenLocal(t)
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(server.Stop)
	conn, err := grpc.NewClient(listener.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return RemoteFiles{Conn: conn}, local, home
}

func listenLocal(t *testing.T) net.Listener {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	return listener
}

func readAll(t *testing.T, resp *http.Response) []byte {
	t.Helper()
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func TestAgentFilesKeepContentAndIdentity(t *testing.T) {
	files, _, home := serveFiles(t, StepFiles{}, fileAgent())
	ctx := t.Context()
	content := make([]byte, 5<<20)
	_, _ = rand.Read(content)
	upload := &pb.AgentFileRequest{
		Agent:         fileAgentRef(),
		Operation:     fileWrite,
		Path:          "docs/report.bin",
		ContentLength: new(int64(len(content))),
	}
	resp, err := files.Do(ctx, upload, bytes.NewReader(content))
	if err != nil {
		t.Fatal(err)
	}
	var meta gatewayapi.AgentFileMetadata
	if err := json.Unmarshal(readAll(t, resp), &meta); err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(content)
	if resp.StatusCode != http.StatusOK || meta.Version != hex.EncodeToString(digest[:]) {
		t.Fatalf("upload = %d %+v", resp.StatusCode, meta)
	}

	read := func(conditions *pb.ReadConditions) (*http.Response, []byte) {
		t.Helper()
		resp, err := files.Do(ctx, &pb.AgentFileRequest{
			Agent:      fileAgentRef(),
			Operation:  fileRead,
			Path:       "docs/report.bin",
			Conditions: conditions,
		}, nil)
		if err != nil {
			t.Fatal(err)
		}
		return resp, readAll(t, resp)
	}
	whole, body := read(nil)
	etag := whole.Header.Get("ETag")
	if !bytes.Equal(body, content) || etag == "" || whole.ContentLength != int64(len(content)) {
		t.Fatalf("download returned %d bytes with ETag %q", len(body), etag)
	}
	rest, body := read(&pb.ReadConditions{Range: "bytes=1000000-", IfMatch: etag})
	if rest.StatusCode != http.StatusPartialContent || !bytes.Equal(body, content[1000000:]) {
		t.Fatalf("resume = %d with %d bytes", rest.StatusCode, len(body))
	}
	beyond, _ := read(&pb.ReadConditions{Range: "bytes=99999999-"})
	if beyond.StatusCode != http.StatusRequestedRangeNotSatisfiable {
		t.Fatalf("a range past the end returned %d", beyond.StatusCode)
	}

	// The same bytes in a new file are still another object.
	if err := os.WriteFile(filepath.Join(home, "new"), content, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(home, "new"), filepath.Join(home, "docs/report.bin")); err != nil {
		t.Fatal(err)
	}
	replaced, _ := read(&pb.ReadConditions{Range: "bytes=1000000-", IfMatch: etag})
	if replaced.StatusCode != http.StatusPreconditionFailed {
		t.Fatalf("resuming a replaced file returned %d", replaced.StatusCode)
	}
}

func TestAgentFilesRefuseOtherIncarnations(t *testing.T) {
	files, _, _ := serveFiles(t, StepFiles{}, fileAgent())
	stat := pb.AgentFileOperation_AGENT_FILE_OPERATION_STAT
	changes := map[string]func(*pb.AgentRef){
		"a replaced agent":   func(ref *pb.AgentRef) { ref.Uid = "old-uid" },
		"another workspace":  func(ref *pb.AgentRef) { ref.Scope = agentScope("two") },
		"another placement":  func(ref *pb.AgentRef) { ref.Scope.InstallationId = "other" },
		"an unbound request": func(ref *pb.AgentRef) { ref.Uid = "" },
	}
	for name, change := range changes {
		ref := fileAgentRef()
		change(ref)
		_, err := files.Do(t.Context(), &pb.AgentFileRequest{Agent: ref, Operation: stat, Path: "x"}, nil)
		if status.Code(err) == codes.OK || status.Code(err) == codes.Unavailable {
			t.Errorf("%s was answered with %v", name, err)
		}
	}
	// Content must not travel with interactive calls.
	stream, err := pb.NewAgentFilesClient(files.Conn).Manage(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	request := &pb.AgentFileRequest{Agent: fileAgentRef(), Operation: fileRead, Path: "x"}
	_ = stream.Send(&pb.AgentFileInput{Kind: &pb.AgentFileInput_Request{Request: request}})
	if _, err := stream.Recv(); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("a read outside the bulk lane returned %v", err)
	}
}

func TestInterruptedUploadLeavesNothing(t *testing.T) {
	files, _, home := serveFiles(t, StepFiles{}, fileAgent())
	target := filepath.Join(home, "report.bin")
	if err := os.WriteFile(target, []byte("original"), 0o600); err != nil {
		t.Fatal(err)
	}
	lost := errors.New("client left")
	for name, length := range map[string]*int64{"known size": new(int64(1 << 20)), "unknown size": nil} {
		body := io.MultiReader(bytes.NewReader(make([]byte, 200<<10)), iotest.ErrReader(lost))
		_, err := files.Do(t.Context(), &pb.AgentFileRequest{
			Agent:         fileAgentRef(),
			Operation:     fileWrite,
			Path:          "report.bin",
			ContentLength: length,
		}, body)
		if !errors.Is(err, lost) {
			t.Fatalf("%s: upload returned %v", name, err)
		}
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		uploads, err := os.ReadDir(filepath.Join(home, ".agentz/uploads"))
		if err != nil {
			t.Fatal(err)
		}
		if len(uploads) == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d uploads were left behind", len(uploads))
		}
		time.Sleep(10 * time.Millisecond)
	}
	if content, _ := os.ReadFile(target); string(content) != "original" {
		t.Fatalf("an interrupted upload changed the file to %d bytes", len(content))
	}
}

func TestDeleteChatAttachmentsKeepsOtherFiles(t *testing.T) {
	_, local, home := serveFiles(t, StepFiles{}, fileAgent())
	for _, name := range []string{".agentz/attachments/ses_a/1/x", ".agentz/attachments/ses_b/1/x", "shared.txt"} {
		name = filepath.Join(home, name)
		err := errors.Join(os.MkdirAll(filepath.Dir(name), 0o700), os.WriteFile(name, []byte("x"), 0o600))
		if err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		if err := local.DeleteChatAttachments(t.Context(), fileAgent(), "ses_a"); err != nil {
			t.Fatal(err)
		}
	}
	for _, session := range []string{"", "../x", "ses_b/1"} {
		if err := local.DeleteChatAttachments(t.Context(), fileAgent(), session); err == nil {
			t.Errorf("deleted attachments of session %q", session)
		}
	}
	paths := map[string]bool{
		".agentz/attachments/ses_a":     false,
		".agentz/attachments/ses_b/1/x": true,
		"shared.txt":                    true,
	}
	for name, kept := range paths {
		if _, err := os.Stat(filepath.Join(home, name)); (err == nil) != kept {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// bucket is an S3 store of one object.
type bucket struct {
	key, etag string
	content   []byte
}

func (b *bucket) HeadObject(_ context.Context, in *s3.HeadObjectInput, _ ...func(*s3.Options)) (*s3.HeadObjectOutput, error) {
	if *in.Key != b.key {
		return nil, &smithy.GenericAPIError{Code: "NotFound"}
	}
	return &s3.HeadObjectOutput{ETag: &b.etag}, nil
}

func (b *bucket) GetObject(_ context.Context, in *s3.GetObjectInput, _ ...func(*s3.Options)) (*s3.GetObjectOutput, error) {
	if *in.Key != b.key {
		return nil, &smithy.GenericAPIError{Code: "NoSuchKey"}
	}
	if *in.IfMatch != b.etag {
		return nil, &smithy.GenericAPIError{Code: "PreconditionFailed"}
	}
	content := b.content
	out := &s3.GetObjectOutput{ETag: &b.etag}
	if in.Range != nil {
		var from int
		if _, err := fmt.Sscanf(*in.Range, "bytes=%d-", &from); err != nil || from >= len(content) {
			return nil, &smithy.GenericAPIError{Code: "InvalidRange"}
		}
		out.ContentRange = new(fmt.Sprintf("bytes %d-%d/%d", from, len(content)-1, len(content)))
		content = content[from:]
	}
	out.Body, out.ContentLength = io.NopCloser(bytes.NewReader(content)), new(int64(len(content)))
	return out, nil
}

func TestStepFilesReadOnlyTheLocatedObject(t *testing.T) {
	agt := fileAgent()
	run := &api.StepRun{
		ObjectMeta: metav1.ObjectMeta{
			Namespace:       agt.Namespace,
			Name:            steps.ChatRunName(agt.UID, "ses_a", 3),
			UID:             "run-uid",
			OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(agt, api.SchemeGroupVersion.WithKind("Agent"))},
		},
		Spec: api.StepRunSpec{AgentName: agt.Name, SessionID: "ses_a", Generation: 3},
	}
	upload := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	tenant := api.ScopeNamespace(api.ResourceScopeOrganisation, testOrganization)
	stored := &bucket{etag: `"one"`, content: bytes.Repeat([]byte("artifact"), 20<<10)}
	stored.key = steps.RunPrefix(tenant, agt.Namespace, run.UID) + "uploads/" + upload
	files, _, _ := serveFiles(t, StepFiles{Files: stored, Bucket: "agentz"}, agt, run)

	source := &pb.LocateStepFileRequest{
		Source: &pb.LocateStepFileRequest_Conversation{
			Conversation: &pb.ConversationRef{Agent: fileAgentRef(), SessionId: "ses_a", Generation: 3},
		},
		RefJson: []byte(`{"upload":"` + upload + `"}`),
	}
	file, err := pb.NewStepFilesClient(files.Conn).Locate(t.Context(), source)
	if err != nil {
		t.Fatal(err)
	}
	if file.RunUid != "run-uid" || file.Url != "" {
		t.Fatalf("located %v; no URL may be signed without a public endpoint", file)
	}
	resp, err := ReadStepFile(t.Context(), files.Conn, &pb.ReadStepFileRequest{File: file, Range: "bytes=100000-"})
	if err != nil {
		t.Fatal(err)
	}
	body := readAll(t, resp)
	if resp.StatusCode != http.StatusPartialContent || !bytes.Equal(body, stored.content[100000:]) {
		t.Fatalf("resume = %d with %d bytes", resp.StatusCode, len(body))
	}

	read := func(file *pb.StepFile, from string) codes.Code {
		_, err := ReadStepFile(t.Context(), files.Conn, &pb.ReadStepFileRequest{File: file, Range: from})
		return status.Code(err)
	}
	if code := read(file, "bytes=9999999-"); code != codes.OutOfRange {
		t.Errorf("a range past the end returned %v", code)
	}
	recreated := &pb.StepFile{Source: source, RunUid: "old-run", Etag: file.Etag}
	if code := read(recreated, ""); code != codes.NotFound {
		t.Errorf("a link to a recreated run returned %v", code)
	}
	later := &pb.LocateStepFileRequest{
		RefJson: source.RefJson,
		Source: &pb.LocateStepFileRequest_Conversation{
			Conversation: &pb.ConversationRef{Agent: fileAgentRef(), SessionId: "ses_a", Generation: 4},
		},
	}
	code := read(&pb.StepFile{Source: later, RunUid: file.RunUid, Etag: file.Etag}, "")
	if code != codes.NotFound {
		t.Errorf("a link from another generation returned %v", code)
	}
	stored.etag = `"two"`
	if code := read(file, "bytes=100000-"); code != codes.Aborted {
		t.Errorf("a replaced object returned %v", code)
	}
}

// unroutedDials fails the first count dials the way Cilium does while a Service
// has no backend.
func unroutedDials(t *testing.T, count int) {
	t.Helper()
	original := http.DefaultTransport
	transport := original.(*http.Transport).Clone()
	dial := transport.DialContext
	transport.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		if count > 0 {
			count--
			return nil, &net.OpError{
				Op:  "dial",
				Net: network,
				Err: os.NewSyscallError("connect", syscall.EHOSTUNREACH),
			}
		}
		return dial(ctx, network, addr)
	}
	http.DefaultTransport = transport
	t.Cleanup(func() { http.DefaultTransport = original })
}

func TestAgentFilesWaitForServiceRouting(t *testing.T) {
	unroutedDials(t, 3)
	_, local, home := serveFiles(t, StepFiles{}, fileAgent())
	content := []byte("one write")
	req := &pb.AgentFileRequest{
		Operation:     fileWrite,
		Path:          "note.txt",
		ContentLength: new(int64(len(content))),
	}
	resp, err := local.Do(t.Context(), fileAgent(), req, bytes.NewReader(content))
	if err != nil {
		t.Fatal(err)
	}
	readAll(t, resp)
	saved, err := os.ReadFile(filepath.Join(home, "note.txt"))
	if err != nil || resp.StatusCode != http.StatusOK || !bytes.Equal(saved, content) {
		t.Fatalf("write = %d %q, %v", resp.StatusCode, saved, err)
	}
}

type unroutedAgentCase struct {
	latest *api.Agent
	want   codes.Code
}

func TestUnroutedAgentReportsItsReadiness(t *testing.T) {
	stopped := fileAgent()
	stopped.Status.Conditions[0].Status = metav1.ConditionFalse
	tests := map[string]unroutedAgentCase{
		"a rollout took the pod":    {stopped, codes.FailedPrecondition},
		"a ready agent is unrouted": {fileAgent(), codes.Unavailable},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			unroutedDials(t, 1000)
			synctest.Test(t, func(t *testing.T) {
				f := newAgentFixture(t, 5, tc.latest)
				local := LocalFiles{
					Execution:      f.local,
					Transport:      NewAgentTransport(),
					TargetOverride: "127.0.0.1:1",
				}
				for _, operation := range []pb.AgentFileOperation{fileRead, fileWrite} {
					start := time.Now()
					_, err := local.Do(
						t.Context(), fileAgent(), &pb.AgentFileRequest{Operation: operation, Path: "x"},
						bytes.NewReader([]byte("x")),
					)
					if status.Code(err) != tc.want {
						t.Errorf("%s = %v, want %s", operation, err, tc.want)
					}
					if waited := time.Since(start); waited > agentDialLimit {
						t.Errorf("%s waited %s", operation, waited)
					}
				}
			})
		})
	}
}
