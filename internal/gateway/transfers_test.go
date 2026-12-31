package gateway

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/accuknox/agentz/internal/gateway/apiutil"
)

// TestTransfersEndWithTheirAccess stops a transfer that is already running
// once its reader loses access or their credential expires.
func TestTransfersEndWithTheirAccess(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		var revoked atomic.Bool
		ctx, cancel := (&Service{}).whileAuthorized(t.Context(), func(context.Context) *apiutil.APIError {
			if revoked.Load() {
				return resourceForbidden(errors.New("revoked"))
			}
			return nil
		})
		defer cancel()
		time.Sleep(10 * time.Minute)
		if ctx.Err() != nil {
			t.Fatal("a transfer ended while its reader had access")
		}
		revoked.Store(true)
		<-ctx.Done()
		if after := time.Since(start) - 10*time.Minute; after > transferRecheck {
			t.Fatalf("a transfer outlived its access by %v", after)
		}

		expiring := context.WithValue(t.Context(), authContextKey{}, requestAuth{apiKeyExpiry: time.Now().Add(time.Second)})
		ctx, cancel = (&Service{}).whileAuthorized(expiring, func(context.Context) *apiutil.APIError { return nil })
		defer cancel()
		time.Sleep(2 * time.Second)
		if ctx.Err() == nil {
			t.Fatal("a transfer outlived its credential")
		}
	})
}
