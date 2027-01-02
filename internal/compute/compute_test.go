package compute

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// TestComputeSharedReads checks that only viewers of the same agent and refresh interval share a read.
func TestComputeSharedReads(t *testing.T) {
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		fmt.Fprint(w, `{"status":"success","data":{"resultType":"matrix","result":[]}}`)
	}))
	defer server.Close()
	c, err := New(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	a := &agentzv1alpha1.Agent{
		ObjectMeta: metav1.ObjectMeta{Namespace: "ws-1", Name: "agent", UID: "original"},
	}
	read := func(now int64) {
		if _, _, err := c.History(t.Context(), a, gatewayapi.N1h, time.Unix(now, 0)); err != nil {
			t.Error(err)
		}
	}
	var viewers sync.WaitGroup
	for i := range 25 {
		viewers.Go(func() { read(3600 + int64(i)) })
	}
	viewers.Wait()
	// Each read queries usage and the volume seed.
	if hits.Load() != 2 {
		t.Fatalf("concurrent viewers made %d queries", hits.Load())
	}
	read(3630)
	a.UID = "replacement"
	read(3630)
	if hits.Load() != 6 {
		t.Fatalf("refresh and replacement should each make a new query, got %d total", hits.Load())
	}
}
