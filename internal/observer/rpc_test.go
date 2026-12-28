package observer

import (
	"context"
	"crypto/sha256"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	authenticationv1 "k8s.io/api/authentication/v1"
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

	"github.com/accuknox/agentz/internal/link/linkpb"
	"github.com/accuknox/agentz/internal/runtime/runtimepb"
)

type workerOnlyCase struct {
	authorization string
	method        string
	want          codes.Code
}

func TestOnlyTheWorkerMayCallTheObserver(t *testing.T) {
	const worker = "system:serviceaccount:agentz-system:agentz-runtime"
	users := map[string]string{
		"worker": worker,
		"agent":  "system:serviceaccount:ws-1:agent",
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
	auth := &callerAuth{
		kube:     kube,
		audience: "agentz-observer",
		caller:   worker,
		reviewed: map[[sha256.Size]byte]time.Time{},
	}

	// The worker goes first, so its cached review must not admit the others.
	tests := []workerOnlyCase{
		{"Bearer worker", linkpb.ObservationReports_Drain_FullMethodName, codes.OK},
		{"Bearer worker", linkpb.ObservationReports_Drain_FullMethodName, codes.OK},
		{"Bearer agent", linkpb.ObservationReports_Drain_FullMethodName, codes.PermissionDenied},
		{"Bearer forged", linkpb.ObservationReports_Drain_FullMethodName, codes.PermissionDenied},
		{"worker", linkpb.ObservationReports_Drain_FullMethodName, codes.Unauthenticated},
		{"", runtimepb.Observations_Purge_FullMethodName, codes.Unauthenticated},
		{"", healthpb.Health_Check_FullMethodName, codes.OK},
	}
	for _, tt := range tests {
		ctx := metadata.NewIncomingContext(t.Context(), metadata.Pairs("authorization", tt.authorization))
		if err := auth.authorize(ctx, tt.method); status.Code(err) != tt.want {
			t.Errorf("%q calling %s returned %v", tt.authorization, tt.method, err)
		}
	}
	if reviews := len(kube.Actions()); reviews != 3 {
		t.Errorf("made %d token reviews", reviews)
	}
}

func TestObserverChecksEachCallAgainstItsOwnContract(t *testing.T) {
	token := callerToken{
		source: oauth2.StaticTokenSource(&oauth2.Token{AccessToken: "worker"}),
	}
	auth := &callerAuth{
		reviewed: map[[sha256.Size]byte]time.Time{
			sha256.Sum256([]byte("worker")): time.Now().Add(reviewTTL),
		},
	}
	for _, method := range []string{runtimepb.Observations_Purge_FullMethodName, runtimepb.Observations_Read_FullMethodName} {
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
		if err := auth.authorize(metadata.NewIncomingContext(t.Context(), metadata.New(headers)), method); err != nil {
			t.Fatalf("%s rejected a matching contract: %v", method, err)
		}
		older := strconv.FormatUint(uint64(op.Contract)-1, 10)
		newer := strconv.FormatUint(uint64(op.Contract)+1, 10)
		for _, contracts := range [][]string{nil, {older}, {newer}, {want, want}} {
			md := metadata.New(headers)
			md[contractHeader] = contracts
			err := auth.authorize(metadata.NewIncomingContext(t.Context(), md), method)
			if status.Code(err) != codes.FailedPrecondition || !strings.Contains(err.Error(), "upgrade") {
				t.Errorf("%s with contracts %q returned %v", method, contracts, err)
			}
		}
	}
}

// dialServer connects as the worker does, except that dial replaces TCP.
func dialServer(t *testing.T, dial func(context.Context) (net.Conn, error)) *grpc.ClientConn {
	t.Helper()
	token := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(token, []byte("worker"), 0o600); err != nil {
		t.Fatal(err)
	}
	conn, err := Dial("passthrough:///observer", token, grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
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
