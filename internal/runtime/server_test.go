package runtime

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"testing"
	"testing/synctest"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"

	"github.com/accuknox/agentz/internal/runtime/runtimepb"
	api "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// interactiveFixture runs the runtime in front of agent, which answers for every
// agent pod.
func interactiveFixture(t *testing.T, agent http.HandlerFunc) (ctx context.Context, conn *grpc.ClientConn, stopRuntime func()) {
	t.Helper()
	pods := bufconn.Listen(1 << 20)
	web := &http.Server{Handler: agent}
	go func() { _ = web.Serve(pods) }()
	dial := func(ctx context.Context, _, _ string) (net.Conn, error) { return pods.DialContext(ctx) }
	base, native := http.DefaultTransport, nativeTransport
	http.DefaultTransport = &http.Transport{DialContext: dial, DisableKeepAlives: true}
	nativeTransport = NewAgentTransport()

	owner := fileAgent()
	f := newAgentFixture(t, 5, owner, &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Namespace:       owner.Namespace,
			Name:            owner.Name + api.OpenCodeSecretSuffix,
			OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(owner, api.SchemeGroupVersion.WithKind("Agent"))},
		},
		Data: map[string][]byte{api.OpenCodePasswordKey: []byte("synthetic")},
	})
	stopping, stop := context.WithCancel(t.Context())
	server := grpc.NewServer()
	Register(stopping, server, Config{
		Client:    f.client,
		APIReader: f.client,
		Kube:      f.leases,
	})
	listener := bufconn.Listen(1 << 20)
	go func() { _ = server.Serve(listener) }()
	conn, err := grpc.NewClient(
		"passthrough:///worker",
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
			return listener.DialContext(ctx)
		}),
	)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(func() {
		cancel()
		stop()
		conn.Close()
		server.Stop()
		// Lets connections linger, since the bubble waits for their goroutines.
		_ = web.Shutdown(context.Background())
		http.DefaultTransport, nativeTransport = base, native
	})
	return ctx, conn, stop
}

func openNative(t *testing.T, ctx context.Context, conn *grpc.ClientConn, operation string) runtimepb.Interactive_ConnectClient {
	t.Helper()
	stream, err := runtimepb.NewInteractiveClient(conn).Connect(ctx)
	if err == nil {
		err = stream.Send(&runtimepb.InteractiveInput{
			Open: &runtimepb.InteractiveOpen{
				Agent: scopedRef(),
				Service: &runtimepb.InteractiveOpen_Native{
					Native: &runtimepb.NativeCall{Operation: operation},
				},
			},
		})
	}
	if err == nil {
		err = stream.CloseSend()
	}
	if err != nil {
		t.Fatal(err)
	}
	return stream
}

func TestShutdownEndsLiveStreamsAndFinishesCalls(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const work = 3 * time.Second
		ctx, conn, stopRuntime := interactiveFixture(t, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/api/event" {
				time.Sleep(work)
				_, _ = io.WriteString(w, "finished")
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "data: first\n\n")
			_ = http.NewResponseController(w).Flush()
			<-r.Context().Done()
		})
		events := openNative(t, ctx, conn, "event.subscribe")
		for range 2 {
			if _, err := events.Recv(); err != nil {
				t.Fatal(err)
			}
		}
		call := openNative(t, ctx, conn, "agent.list")
		synctest.Wait()

		stopped := time.Now()
		stopRuntime()
		_, err := events.Recv()
		if status.Code(err) != codes.Unavailable || time.Since(stopped) > time.Second {
			t.Errorf("the event stream ended after %s with %v", time.Since(stopped), err)
		}
		var body []byte
		for {
			out, err := call.Recv()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				t.Fatalf("a call in progress was cut off: %v", err)
			}
			body = append(body, out.Data...)
		}
		if string(body) != "finished" {
			t.Errorf("a call in progress returned %q", body)
		}
	})
}

func TestCanceledUploadDoesNotCommitPartialFile(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		upload := make(chan error, 1)
		ctx, conn, _ := interactiveFixture(t, func(_ http.ResponseWriter, r *http.Request) {
			_, err := io.Copy(io.Discard, r.Body)
			upload <- err
		})
		ctx, cancel := context.WithCancel(ctx)
		defer cancel()
		stream, err := runtimepb.NewAgentFilesClient(conn).Transfer(ctx)
		if err != nil {
			t.Fatal(err)
		}
		inputs := []*runtimepb.AgentFileInput{
			{
				Kind: &runtimepb.AgentFileInput_Request{
					Request: &runtimepb.AgentFileRequest{
						Agent:     scopedRef(),
						Operation: fileWrite,
						Path:      "report.bin",
					},
				},
			},
			{Kind: &runtimepb.AgentFileInput_Data{Data: []byte("half")}},
		}
		for _, input := range inputs {
			if err := stream.Send(input); err != nil {
				t.Fatal(err)
			}
		}
		synctest.Wait()

		cancel()
		// A normal end would make the agent keep half of the file.
		if err := <-upload; err == nil {
			t.Error("the agent received a complete upload")
		}
		if _, err := stream.Recv(); status.Code(err) != codes.Canceled {
			t.Errorf("the caller received %v", err)
		}
	})
}
