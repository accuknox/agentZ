package observer

import (
	"crypto/sha256"
	"strconv"
	"strings"
	"testing"
	"time"

	authenticationv1 "k8s.io/api/authentication/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"golang.org/x/oauth2"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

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
		err = auth.authorize(metadata.NewIncomingContext(t.Context(), metadata.New(headers)), method)
		if err != nil {
			t.Fatalf("%s rejected a matching contract: %v", method, err)
		}
		older := strconv.FormatUint(uint64(op.Contract)-1, 10)
		newer := strconv.FormatUint(uint64(op.Contract)+1, 10)
		for _, contracts := range [][]string{nil, {older}, {newer}, {want, want}} {
			md := metadata.New(headers)
			md[contractHeader] = contracts
			err := auth.authorize(metadata.NewIncomingContext(t.Context(), md), method)
			refused := status.Code(err) == codes.FailedPrecondition && strings.Contains(err.Error(), "upgrade")
			if !refused {
				t.Errorf("%s with contracts %q returned %v", method, contracts, err)
			}
		}
	}
}
