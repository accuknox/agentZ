package observer

import (
	"context"
	"crypto/sha256"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	authenticationv1 "k8s.io/api/authentication/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/transport"

	"golang.org/x/oauth2"
	"google.golang.org/grpc"
	"google.golang.org/grpc/backoff"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"github.com/accuknox/agentz/internal/runtime/runtimepb"
)

// reviewTTL bounds how long a token review is reused.
const reviewTTL = time.Minute

// AdmitWorker returns options for a server that only the worker may
// call. Agents share the cluster network, so the port alone proves nothing.
func AdmitWorker(kube kubernetes.Interface, audience, caller string) []grpc.ServerOption {
	auth := &callerAuth{
		kube:     kube,
		audience: audience,
		caller:   caller,
		reviewed: map[[sha256.Size]byte]time.Time{},
	}
	return []grpc.ServerOption{
		grpc.ChainUnaryInterceptor(auth.unary),
		grpc.ChainStreamInterceptor(auth.stream),
	}
}

type callerAuth struct {
	kube     kubernetes.Interface
	audience string
	caller   string

	mu sync.Mutex
	// reviewed holds when each accepted token, by hash, must be reviewed again.
	reviewed map[[sha256.Size]byte]time.Time
}

func (a *callerAuth) unary(ctx context.Context, req any, info *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
	if err := a.authorize(ctx, info.FullMethod); err != nil {
		return nil, err
	}
	return next(ctx, req)
}

func (a *callerAuth) stream(srv any, stream grpc.ServerStream, info *grpc.StreamServerInfo, next grpc.StreamHandler) error {
	if err := a.authorize(stream.Context(), info.FullMethod); err != nil {
		return err
	}
	return next(srv, stream)
}

func (a *callerAuth) authorize(ctx context.Context, method string) error {
	if method == healthpb.Health_Check_FullMethodName {
		return nil
	}
	if err := a.reviewCaller(ctx); err != nil {
		return err
	}
	if want := runtimeContract(method); want != "" {
		got := metadata.ValueFromIncomingContext(ctx, contractHeader)
		if len(got) != 1 || got[0] != want {
			st, err := status.New(
				codes.FailedPrecondition,
				"Worker components on this cluster have incompatible versions. Ask its administrator to finish the upgrade.",
			).WithDetails(
				&runtimepb.ContractMismatch{},
			)
			if err != nil {
				return err
			}
			return st.Err()
		}
	}
	return nil
}

const contractHeader = "agentz-runtime-contract"

// A rollout can replace the observer independently of the worker.
func runtimeContract(method string) string {
	op, ok := runtimepb.Lookup(method)
	if !ok {
		return ""
	}
	return strconv.FormatUint(uint64(op.Contract), 10)
}

func (a *callerAuth) reviewCaller(ctx context.Context) error {
	header := metadata.ValueFromIncomingContext(ctx, "authorization")
	if len(header) != 1 || !strings.HasPrefix(header[0], "Bearer ") {
		return status.Error(codes.Unauthenticated, "a bearer token is required")
	}
	token := strings.TrimPrefix(header[0], "Bearer ")
	hash := sha256.Sum256([]byte(token))
	a.mu.Lock()
	known := time.Now().Before(a.reviewed[hash])
	a.mu.Unlock()
	if known {
		return nil
	}

	review, err := a.kube.AuthenticationV1().TokenReviews().Create(ctx, &authenticationv1.TokenReview{
		Spec: authenticationv1.TokenReviewSpec{Token: token, Audiences: []string{a.audience}},
	}, metav1.CreateOptions{})
	if err != nil {
		slog.ErrorContext(ctx, "review caller token", slog.Any("err", err))
		return status.Error(codes.Unavailable, "the caller's token could not be reviewed")
	}
	accepted := review.Status.Authenticated && slices.Contains(review.Status.Audiences, a.audience)
	if !accepted || review.Status.User.Username != a.caller {
		return status.Error(codes.PermissionDenied, "this caller is not allowed")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	// Keep only accepted tokens across worker restarts and token rotations.
	now := time.Now()
	maps.DeleteFunc(a.reviewed, func(_ [sha256.Size]byte, until time.Time) bool { return !now.Before(until) })
	a.reviewed[hash] = now.Add(reviewTTL)
	return nil
}

// localConnect finds a restarted server soon after its pod is ready. The few
// clients are in the same cluster, so gRPC's two minute backoff protects nothing.
var localConnect = grpc.ConnectParams{
	Backoff: backoff.Config{
		BaseDelay:  250 * time.Millisecond,
		Multiplier: 1.6,
		Jitter:     0.2,
		MaxDelay:   2 * time.Second,
	},
	MinConnectTimeout: 3 * time.Second,
}

// Dial returns a client of a server in this cluster that AdmitWorker protects.
func Dial(addr, tokenFile string, opts ...grpc.DialOption) (*grpc.ClientConn, error) {
	return grpc.NewClient(addr, append(opts,
		grpc.WithConnectParams(localConnect),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithPerRPCCredentials(callerToken{source: transport.NewCachedFileTokenSource(tokenFile)}),
		grpc.WithNoProxy(),
		grpc.WithDisableRetry(),
		grpc.WithDisableServiceConfig(),
	)...)
}

type callerToken struct{ source oauth2.TokenSource }

// GetRequestMetadata adds the token and the caller's contract to a call.
func (c callerToken) GetRequestMetadata(ctx context.Context, _ ...string) (map[string]string, error) {
	token, err := c.source.Token()
	if err != nil {
		return nil, status.Error(codes.Unauthenticated, err.Error())
	}
	headers := map[string]string{"authorization": "Bearer " + token.AccessToken}
	info, _ := credentials.RequestInfoFromContext(ctx)
	if contract := runtimeContract(info.Method); contract != "" {
		headers[contractHeader] = contract
	}
	return headers, nil
}

// RequireTransportSecurity allows the cluster's own network, where the token's
// audience limits it to the observer.
func (callerToken) RequireTransportSecurity() bool { return false }
