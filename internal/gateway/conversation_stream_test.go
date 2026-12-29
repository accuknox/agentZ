package gateway

import (
	"context"
	"errors"
	"net"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"

	pb "github.com/accuknox/agentz/internal/runtime/runtimepb"
	api "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

type chatStreamWorker struct {
	pb.UnimplementedInteractiveServer
	subscriptions atomic.Int32
}

func (s *chatStreamWorker) Connect(stream pb.Interactive_ConnectServer) error {
	frame, err := stream.Recv()
	if err != nil {
		return err
	}
	send := func(data string) error { return stream.Send(&pb.InteractiveOutput{Data: []byte(data)}) }
	header := func(media string) error {
		return stream.Send(&pb.InteractiveOutput{
			Result: &pb.InteractiveResult{Status: 200, ContentType: media, Length: -1},
		})
	}
	switch frame.Open.GetNative().GetOperation() {
	case "event.subscribe":
		if err := header("text/event-stream"); err != nil {
			return err
		}
		if s.subscriptions.Add(1) == 1 {
			return send("data: {\"type\":\"before\"}\n\ndata: {\"type\":\"private\"}\n\n")
		}
		return send("data: {\"type\":\"reconnected\"}\n\n")
	case "session.active":
		if err := header("application/json"); err != nil {
			return err
		}
		return send(`{"data":{}}`)
	}
	return errors.New("unexpected call")
}

type slowChatReader struct {
	*httptest.ResponseRecorder
	blocked chan struct{}
	resume  chan struct{}
}

func (w *slowChatReader) Flush() {
	w.ResponseRecorder.Flush()
	if w.Body.Len() > 0 && w.blocked != nil {
		close(w.blocked)
		w.blocked = nil
		<-w.resume
	}
}

func TestChatStreamRevocationAndRepair(t *testing.T) {
	svc, queries, _ := readinessService(t, newReadinessUpstream(t), readinessAgent(api.ConditionTypeReady))
	svc.db.queries = &statusQueries{readinessQueries: queries}
	server := grpc.NewServer()
	pb.RegisterInteractiveServer(server, &chatStreamWorker{})
	listener := bufconn.Listen(1 << 20)
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(server.Stop)
	dial := func(ctx context.Context, _ string) (net.Conn, error) { return listener.DialContext(ctx) }
	insecureCredentials := grpc.WithTransportCredentials(insecure.NewCredentials())
	conn, err := grpc.NewClient("passthrough:///chat", grpc.WithContextDialer(dial), insecureCredentials)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	id := uuid.New()
	svc.clusters = testClusters{id: &testCluster{ClientConnInterface: conn}}
	access := resourceAccess{
		workspaceID:    testWorkspaceID,
		organizationID: testOrganizationID,
		namespace:      testWorkspaceNS,
		installationID: id.String(),
		userID:         testUserID,
	}
	endpoint := &nativeEndpoint{
		s: svc,
		ref: &pb.AgentRef{
			Scope: access.configurationScope(),
			Name:  readinessAgentName,
			Uid:   string(readinessAgentUID),
		},
	}
	request := func() context.Context {
		ctx := readinessUserContext(t.Context())
		auth, _ := requestAuthState(ctx)
		auth.authority = svc.streams.authority.Load()
		return context.WithValue(ctx, authContextKey{}, auth)
	}
	ctx, cancel := context.WithTimeout(request(), 10*time.Second)
	defer cancel()
	reader, stop, apiErr := svc.authorizeStream(ctx)
	if apiErr != nil {
		t.Fatal(apiErr)
	}
	defer stop()
	blocked, resume := make(chan struct{}), make(chan struct{})
	w := &slowChatReader{
		ResponseRecorder: httptest.NewRecorder(),
		blocked:          blocked,
		resume:           resume,
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		svc.streamOpenCodeEvents(
			interactiveWriter{w, reader}, httptest.NewRequestWithContext(reader, "GET", "/api/event", nil), endpoint,
			access, readinessAgentName,
		)
	}()
	select {
	case <-blocked:
	case <-done:
		t.Fatalf("ended before first event: %s", w.Body)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	svc.streams.resetAuthority(t.Context())
	<-reader.Done()
	close(resume)
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	body := w.Body.String()
	if !strings.Contains(body, "before") || strings.Contains(body, "private") {
		t.Fatalf("revoked stream: %s", w.Body)
	}
	if _, release, err := svc.authorizeStream(ctx); err == nil {
		release()
		t.Fatal("reconnected with revoked authorization")
	}
	fresh, release, apiErr := svc.authorizeStream(request())
	if apiErr != nil {
		t.Fatal(apiErr)
	}
	defer release()
	next := httptest.NewRecorder()
	svc.streamOpenCodeEvents(
		interactiveWriter{next, fresh}, httptest.NewRequestWithContext(fresh, "GET", "/api/event", nil), endpoint,
		access, readinessAgentName,
	)
	if !strings.Contains(next.Body.String(), "reconnected") {
		t.Fatalf("fresh reader: %s", next.Body)
	}
	queries.busy = true
	err = svc.refreshNativeStatus(fresh, endpoint, testWorkspaceID, readinessAgentName)
	if err != nil || queries.busy {
		t.Fatalf("missed completion not repaired: busy=%v %v", queries.busy, err)
	}
}
