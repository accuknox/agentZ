package gateway

import (
	"net/http"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

func TestMapKubeHTTPErrorHidesConflictText(t *testing.T) {
	t.Parallel()
	err := apierrors.NewConflict(schema.GroupResource{Group: "agentz.accuknox.com", Resource: "workflowruns"}, "nightly",
		apierrors.NewBadRequest("the object has been modified; please apply your changes to the latest version and try again"))
	got := mapKubeHTTPError("receive steps", err)
	if got.Status != http.StatusConflict || got.Code != "conflict" || got.Message != "receive steps changed concurrently; retry" {
		t.Fatalf("conflict = %d %s %q", got.Status, got.Code, got.Message)
	}
}
