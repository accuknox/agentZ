package workspace

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// TestReconcileStatusReportsReadinessOnce keeps steady-state reconciles off the
// gateway while still retrying a report that failed before the status was recorded.
func TestReconcileStatusReportsReadinessOnce(t *testing.T) {
	t.Parallel()
	var reports, failures atomic.Int32
	failures.Store(1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reports.Add(1)
		if failures.Add(-1) >= 0 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(server.Close)
	gateway, err := gatewayapi.NewClientWithResponses(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	tokenPath := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenPath, []byte("token"), 0o600); err != nil {
		t.Fatal(err)
	}
	scheme := runtime.NewScheme()
	utilruntime.Must(agentzv1alpha1.AddToScheme(scheme))
	workspace := &agentzv1alpha1.Workspace{
		ObjectMeta: metav1.ObjectMeta{Name: "ws-1"},
		Spec: agentzv1alpha1.WorkspaceSpec{
			WorkspaceID:         "1",
			OrganizationID:      "org",
			ProvisioningAttempt: 1,
		},
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(workspace).WithStatusSubresource(workspace).Build()
	r := &Reconciler{
		Direct:        c,
		Scheme:        scheme,
		GatewayClient: gateway,
		TokenPath:     tokenPath,
	}

	read := func() *agentzv1alpha1.Workspace {
		current := &agentzv1alpha1.Workspace{}
		if err := c.Get(t.Context(), client.ObjectKeyFromObject(workspace), current); err != nil {
			t.Fatal(err)
		}
		return current
	}
	provisioning := agentzv1alpha1.WorkspaceStateProvisioning
	if err := r.reconcileStatus(t.Context(), workspace, provisioning); err == nil {
		t.Fatal("reconcileStatus() succeeded although the gateway rejected the report")
	}
	if state := read().Status.State; state == agentzv1alpha1.WorkspaceStateReady {
		t.Fatal("workspace marked Ready before the gateway accepted the report")
	}
	if err := r.reconcileStatus(t.Context(), workspace, provisioning); err != nil {
		t.Fatal(err)
	}
	if state := read().Status.State; state != agentzv1alpha1.WorkspaceStateReady {
		t.Fatalf("state = %q, want Ready", state)
	}
	terminal := []agentzv1alpha1.WorkspaceState{agentzv1alpha1.WorkspaceStateReady, agentzv1alpha1.WorkspaceStateFailed}
	for _, state := range terminal {
		if err := r.reconcileStatus(t.Context(), read(), state); err != nil {
			t.Fatal(err)
		}
	}
	if got := reports.Load(); got != 2 {
		t.Fatalf("lifecycle reports = %d, want 2", got)
	}
}
