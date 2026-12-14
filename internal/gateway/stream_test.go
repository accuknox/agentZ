package gateway

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
)

type streamQueries struct {
	gatewaydb.Querier
	expiry    time.Time
	loggedOut bool
}

func (q *streamQueries) GatewayGetBrowserSessionExpiry(context.Context, gatewaydb.GatewayGetBrowserSessionExpiryParams) (time.Time, error) {
	if q.loggedOut {
		return time.Time{}, pgx.ErrNoRows
	}
	return q.expiry, nil
}

// TestStreamRefusesEndedSession refuses a stream whose browser session has
// already logged out.
func TestStreamRefusesEndedSession(t *testing.T) {
	t.Parallel()
	s := &Service{db: database{queries: &streamQueries{loggedOut: true}}}
	s.streams.resetAuthority(t.Context())
	auth := requestAuth{
		authority: s.streams.authority.Load(),
		claims:    &gatewayClaims{BrowserSessionID: "session", UserID: "user"},
	}
	_, _, apiErr := s.authorizeStream(context.WithValue(t.Context(), authContextKey{}, auth))
	if apiErr == nil || apiErr.Status != http.StatusUnauthorized {
		t.Fatalf("authorizeStream() error = %v, want 401", apiErr)
	}
}

// TestStreamAuthorization ends a stream when its browser session logs out or
// expires, its authority changes, or its client leaves.
func TestStreamAuthorization(t *testing.T) {
	for _, cause := range []string{"session notification", "expiry", "permission change", "listener loss", "client disconnect"} {
		t.Run(cause, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				q := &streamQueries{expiry: start.Add(time.Minute)}
				s := &Service{
					db:  database{queries: q},
					ctx: t.Context(),
				}
				s.streams.resetAuthority(t.Context())
				auth := requestAuth{
					authority: s.streams.authority.Load(),
					claims:    &gatewayClaims{BrowserSessionID: "session", UserID: "user"},
				}
				ctx, cancel := context.WithCancel(context.WithValue(t.Context(), authContextKey{}, auth))
				defer cancel()
				req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/watch", nil)
				rec := httptest.NewRecorder()
				done := make(chan struct{})
				go func() {
					defer close(done)
					s.serveStream(rec, req, func(*http.Request, chan<- struct{}) (*stream, *apiutil.APIError) {
						return &stream{update: invalidations(func(revision string) any { return revision })}, nil
					})
				}()
				synctest.Wait()
				var want time.Duration
				switch cause {
				case "session notification":
					s.streams.revocations.publish("unrelated")
					synctest.Wait()
					select {
					case <-done:
						t.Fatal("unrelated logout ended stream")
					default:
					}
					s.streams.revocations.publish(fmt.Sprintf("%x", sha256.Sum256([]byte("session"))))
				case "expiry":
					want = time.Minute
				case "permission change":
					s.streams.resetAuthority(t.Context())
				case "listener loss":
					s.streams.authority.Swap(nil).cancel()
				case "client disconnect":
					cancel()
				}
				select {
				case <-done:
					if elapsed := time.Since(start); elapsed != want {
						t.Fatalf("stream closed after %s, want %s", elapsed, want)
					}
				case <-time.After(want + time.Second):
					t.Fatal("stream still open")
				}
				if !strings.HasPrefix(rec.Body.String(), "data: \"0\"\n\n") || rec.Code != http.StatusOK {
					t.Fatalf("initial snapshot: %d %q", rec.Code, rec.Body)
				}
				if cause == "permission change" || cause == "listener loss" {
					if _, stop, err := s.authorizeStream(ctx); err == nil {
						stop()
						t.Fatal("admitted a request authorized before revocation")
					}
				}
			})
		})
	}
}
