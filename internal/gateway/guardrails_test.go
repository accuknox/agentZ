package gateway

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
	api "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

type failingGuardrailQueries struct{ gatewaydb.Querier }

// GatewayListOrganizationClientGuardrails fails with storage detail a client must not see.
func (failingGuardrailQueries) GatewayListOrganizationClientGuardrails(context.Context, gatewaydb.GatewayListOrganizationClientGuardrailsParams) ([]gatewaydb.GatewayListOrganizationClientGuardrailsRow, error) {
	return nil, errors.New("column app.secret_column does not exist")
}

// TestGuardrailStorageErrorsStayInTheLog keeps database detail out of responses.
func TestGuardrailStorageErrorsStayInTheLog(t *testing.T) {
	t.Parallel()
	svc := &Service{}
	svc.db.queries = failingGuardrailQueries{}
	tenant := &api.Tenant{ObjectMeta: metav1.ObjectMeta{Name: "org"}}
	apiErr := svc.validateClientGuardrails(t.Context(), resourceAccess{}, tenant, nil)
	internal := apiErr != nil && apiErr.Status == http.StatusInternalServerError
	if !internal || strings.Contains(apiErr.Message, "column") {
		t.Fatalf("error = %+v", apiErr)
	}
}
