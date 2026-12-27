package runtime

import (
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	authenticationv1 "k8s.io/api/authentication/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"golang.org/x/oauth2"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"

	"github.com/accuknox/agentz/internal/runtime/runtimepb"
	api "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

type connectorOnlyCase struct {
	authorization string
	method        string
	want          codes.Code
}

func TestOnlyTheConnectorMayCallTheRuntime(t *testing.T) {
	const connector = "system:serviceaccount:agentz-system:agentz-connector"
	users := map[string]string{
		"connector": connector,
		"agent":     "system:serviceaccount:ws-1:agent",
	}
	kube := fake.NewClientset()
	kube.PrependReactor("create", "tokenreviews", func(action k8stesting.Action) (bool, runtime.Object, error) {
		review := action.(k8stesting.CreateAction).GetObject().(*authenticationv1.TokenReview)
		user, ok := users[review.Spec.Token]
		review.Status = authenticationv1.TokenReviewStatus{
			Authenticated: ok,
			Audiences:     review.Spec.Audiences,
			User:          authenticationv1.UserInfo{Username: user},
		}
		return true, review, nil
	})
	callers := &callerAuth{
		kube:     kube,
		audience: "agentz-runtime",
		callers:  []string{connector},
		reviewed: map[[sha256.Size]byte]time.Time{},
	}

	// The connector goes first, so its cached review must not admit the others.
	tests := []connectorOnlyCase{
		{"Bearer connector", runtimepb.Readiness_Check_FullMethodName, codes.OK},
		{"Bearer connector", runtimepb.Readiness_Check_FullMethodName, codes.OK},
		{"Bearer agent", runtimepb.Readiness_Check_FullMethodName, codes.PermissionDenied},
		{"Bearer forged", runtimepb.Readiness_Check_FullMethodName, codes.PermissionDenied},
		{"connector", runtimepb.Readiness_Check_FullMethodName, codes.Unauthenticated},
		{"", runtimepb.Workspaces_Delete_FullMethodName, codes.Unauthenticated},
		{"", healthpb.Health_Check_FullMethodName, codes.OK},
	}
	for _, tt := range tests {
		ctx := metadata.NewIncomingContext(t.Context(), metadata.Pairs("authorization", tt.authorization))
		if err := callers.authorize(ctx, tt.method); status.Code(err) != tt.want {
			t.Errorf("%q calling %s returned %v", tt.authorization, tt.method, err)
		}
	}
	if reviews := len(kube.Actions()); reviews != 3 {
		t.Errorf("made %d token reviews", reviews)
	}
}

func TestWorkerChecksEachCallAgainstItsOwnContract(t *testing.T) {
	token := callerToken{
		source: oauth2.StaticTokenSource(&oauth2.Token{AccessToken: "connector"}),
	}
	callers := &callerAuth{
		reviewed: map[[sha256.Size]byte]time.Time{
			sha256.Sum256([]byte("connector")): time.Now().Add(reviewTTL),
		},
	}
	for _, method := range []string{runtimepb.Workspaces_Delete_FullMethodName, runtimepb.Observations_Read_FullMethodName} {
		info := credentials.RequestInfo{Method: method}
		headers, err := token.GetRequestMetadata(credentials.NewContextWithRequestInfo(t.Context(), info))
		if err != nil {
			t.Fatal(err)
		}
		op, _ := runtimepb.Lookup(method)
		want := strconv.FormatUint(uint64(op.Contract), 10)
		if headers[contractHeader] != want {
			t.Fatalf("%s sent contract %q, want %q", method, headers[contractHeader], want)
		}
		if err := callers.authorize(metadata.NewIncomingContext(t.Context(), metadata.New(headers)), method); err != nil {
			t.Fatalf("%s rejected a matching contract: %v", method, err)
		}
		older := strconv.FormatUint(uint64(op.Contract)-1, 10)
		newer := strconv.FormatUint(uint64(op.Contract)+1, 10)
		for _, contracts := range [][]string{nil, {older}, {newer}, {want, want}} {
			md := metadata.New(headers)
			md[contractHeader] = contracts
			err := callers.authorize(metadata.NewIncomingContext(t.Context(), md), method)
			if status.Code(err) != codes.FailedPrecondition || !strings.Contains(err.Error(), "upgrade") {
				t.Errorf("%s with contracts %q returned %v", method, contracts, err)
			}
		}
	}
}

// dialServer connects as the connector does, except that dial replaces TCP.
func dialServer(t *testing.T, dial func(context.Context) (net.Conn, error)) *grpc.ClientConn {
	t.Helper()
	token := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(token, []byte("connector"), 0o600); err != nil {
		t.Fatal(err)
	}
	conn, err := Dial("passthrough:///runtime", token, grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
		return dial(ctx)
	}))
	if err != nil {
		t.Fatal(err)
	}
	return conn
}

func TestDialFindsARestartedServer(t *testing.T) {
	outages := map[string]func(context.Context) error{
		"refused": func(context.Context) error { return syscall.ECONNREFUSED },
		"dropped": func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() },
	}
	for name, down := range outages {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				const outage = 3 * time.Minute
				listener := bufconn.Listen(1 << 20)
				server := grpc.NewServer()
				healthpb.RegisterHealthServer(server, health.NewServer())
				go func() { _ = server.Serve(listener) }()
				defer server.Stop()
				started, attempts := time.Now(), 0
				conn := dialServer(t, func(ctx context.Context) (net.Conn, error) {
					if time.Since(started) < outage {
						attempts++
						return nil, down(ctx)
					}
					return listener.DialContext(ctx)
				})
				defer conn.Close()
				for {
					_, err := healthpb.NewHealthClient(conn).Check(t.Context(), &healthpb.HealthCheckRequest{})
					if err == nil {
						break
					}
					if time.Since(started) > outage+6*time.Second {
						t.Fatalf("still unreachable %s after the server returned: %v", time.Since(started)-outage, err)
					}
					time.Sleep(100 * time.Millisecond)
				}
				if attempts > 150 {
					t.Fatalf("dialed %d times in %s", attempts, outage)
				}
			})
		})
	}
}

// drainFixture runs the runtime in front of agent, which answers for every
// agent pod. Calling drain stops the runtime as its process does.
func drainFixture(t *testing.T, agent http.HandlerFunc) (ctx context.Context, conn *grpc.ClientConn, drain func()) {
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
	f.leases.PrependReactor("create", "tokenreviews", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, &authenticationv1.TokenReview{
			Status: authenticationv1.TokenReviewStatus{
				Authenticated: true,
				Audiences:     []string{"runtime"},
				User:          authenticationv1.UserInfo{Username: "connector"},
			},
		}, nil
	})
	stopping, stop := context.WithCancel(t.Context())
	server := NewServer(stopping, Config{
		Client:    f.client,
		APIReader: f.client,
		Kube:      f.leases,
		Audience:  "runtime",
		Caller:    "connector",
	})
	listener := bufconn.Listen(1 << 20)
	go func() { _ = server.Serve(listener) }()
	conn = dialServer(t, listener.DialContext)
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
	return ctx, conn, func() { stop(); Drain(server) }
}

func openNative(t *testing.T, ctx context.Context, conn *grpc.ClientConn, operation string) runtimepb.Interactive_ConnectClient {
	t.Helper()
	stream, err := runtimepb.NewInteractiveClient(conn).Connect(ctx)
	if err == nil {
		err = stream.Send(&runtimepb.InteractiveInput{
			Open: &runtimepb.InteractiveOpen{
				Agent: fileAgentRef(),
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

func TestDrainEndsLiveStreamsAndFinishesCalls(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const work = 3 * time.Second
		ctx, conn, drain := drainFixture(t, func(w http.ResponseWriter, r *http.Request) {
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
		drained := make(chan time.Duration, 1)
		go func() { drain(); drained <- time.Since(stopped) }()
		if _, err := events.Recv(); status.Code(err) != codes.Unavailable || time.Since(stopped) > time.Second {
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
		if took := <-drained; took > work+time.Second {
			t.Errorf("draining took %s", took)
		}
	})
}

func TestDrainCutsOffAStalledUpload(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		upload := make(chan error, 1)
		ctx, conn, drain := drainFixture(t, func(_ http.ResponseWriter, r *http.Request) {
			_, err := io.Copy(io.Discard, r.Body)
			upload <- err
		})
		stream, err := runtimepb.NewAgentFilesClient(conn).Transfer(ctx)
		if err != nil {
			t.Fatal(err)
		}
		inputs := []*runtimepb.AgentFileInput{
			{
				Kind: &runtimepb.AgentFileInput_Request{
					Request: &runtimepb.AgentFileRequest{
						Agent:     fileAgentRef(),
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

		stopped := time.Now()
		drain()
		if took := time.Since(stopped); took < drainLimit || took > drainLimit+time.Second {
			t.Errorf("draining took %s", took)
		}
		// A normal end would make the agent keep half of the file.
		if err := <-upload; err == nil {
			t.Error("the agent received a complete upload")
		}
		if _, err := stream.Recv(); status.Code(err) != codes.Unavailable {
			t.Errorf("the caller received %v", err)
		}
	})
}
