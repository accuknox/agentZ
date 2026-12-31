package inference

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	baoapi "github.com/openbao/openbao/api/v2"
	"golang.org/x/oauth2"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	api "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// BenchmarkResolveSubscriptionContention runs bursts of 32 callers that all
// observe the same expired token. Claude's exchange uses the injected
// transport without an external DNS lookup.
func BenchmarkResolveSubscriptionContention(b *testing.B) {
	const callers = 32
	provider := &api.InferenceProvider{
		ObjectMeta: metav1.ObjectMeta{Name: "claude", Namespace: "org"},
		Spec:       api.InferenceProviderSpec{Kind: api.InferenceProviderKindClaudeSubscription},
	}
	expired, err := json.Marshal(SubscriptionRecord{
		Kind: provider.Spec.Kind,
		Token: &oauth2.Token{
			AccessToken:  "expired",
			RefreshToken: "original",
			Expiry:       time.Unix(1, 0),
		},
	})
	if err != nil {
		b.Fatal(err)
	}
	var mu sync.Mutex
	var stored json.RawMessage
	var version int
	var reads, exchanges atomic.Int64
	var ready chan struct{}
	client := &http.Client{
		Transport: roundTripper(func(r *http.Request) (*http.Response, error) {
			var body string
			switch {
			case r.URL.String() == ClaudeTokenEndpoint:
				exchanges.Add(1)
				body = `{"access_token":"fresh","refresh_token":"rotated","expires_in":3600}`
			case r.URL.Host == "bao.invalid" && r.Method == http.MethodGet:
				mu.Lock()
				body = fmt.Sprintf(`{"data":{"data":%s,"metadata":{"version":%d}}}`, stored, version)
				mu.Unlock()
				reads.Add(1)
			case r.URL.Host == "bao.invalid" && r.Method == http.MethodPut:
				var update baoWrite
				if err := json.NewDecoder(r.Body).Decode(&update); err != nil {
					return nil, err
				}
				mu.Lock()
				stored = update.Data
				version++
				body = fmt.Sprintf(`{"data":{"version":%d}}`, version)
				mu.Unlock()
			default:
				return nil, fmt.Errorf("unexpected request %s %s", r.Method, r.URL)
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(strings.NewReader(body)),
			}, nil
		}),
	}
	bao, err := baoapi.NewClient(&baoapi.Config{Address: "http://bao.invalid", HttpClient: client})
	if err != nil {
		b.Fatal(err)
	}
	kv := bao.KVv2("secrets")
	var totalReads int64
	for b.Loop() {
		subscriptions.Clear()
		stored, version = expired, 1
		reads.Store(0)
		ready = make(chan struct{})
		ctx, cancel := context.WithTimeout(b.Context(), 5*time.Second)
		var wg sync.WaitGroup
		for range callers {
			wg.Go(func() {
				<-ready
				record, _, err := resolveSubscription(ctx, client, kv, provider)
				if err != nil || record.Token == nil || record.Token.AccessToken != "fresh" {
					b.Errorf("expected a refreshed token, err = %v", err)
				}
			})
		}
		close(ready)
		wg.Wait()
		if exchanges.Load() != totalReads+1 || reads.Load() != 1 {
			b.Fatal("expected one coalesced read and exchange per burst")
		}
		cancel()
		if b.Failed() {
			b.FailNow()
		}
		totalReads += reads.Load()
	}
	b.ReportMetric(float64(totalReads)/float64(b.N), "openbao-reads/op")
	b.ReportMetric(float64(exchanges.Load())/float64(b.N), "oauth-exchanges/op")
}
