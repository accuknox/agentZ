package gateway

import (
	"errors"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

var agentNameInUse = gatewayapi.FieldError{Field: "name", Message: "already in-use"}

func invalidRequest(fields ...gatewayapi.FieldError) *apiutil.APIError {
	return apiutil.BadRequest("request validation failed", errBadRequest, fields...)
}

func mapGatewayStoreError(action string, err error) *apiutil.APIError {
	var apiErr *apiutil.APIError
	if errors.As(err, &apiErr) {
		return apiErr
	}
	if errors.Is(err, errAgentNotFound) {
		return apiutil.NotFound("agent not found", err)
	}
	if errors.Is(err, pgx.ErrNoRows) || apierrors.IsNotFound(err) {
		return apiutil.NotFound("session not found", err)
	}

	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		if strings.Contains(pgErr.ConstraintName, "agent_name") {
			return apiutil.Conflict("request conflicts with current state", err, agentNameInUse)
		}
		return apiutil.Conflict(action+" conflicts with existing data", err)
	}

	return apiutil.RequestFailed(err)
}

func mapKubeHTTPError(action string, err error) *apiutil.APIError {
	var apiErr *apiutil.APIError
	if errors.As(err, &apiErr) {
		return apiErr
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return apiutil.NotFound(action+" not found", err)
	}
	if apierrors.IsConflict(err) {
		return apiutil.Conflict(action+" changed concurrently. Retry", err)
	}
	if apierrors.IsAlreadyExists(err) {
		if action == "create agent" {
			return apiutil.Conflict("request conflicts with current state", err, agentNameInUse)
		}
		return apiutil.Conflict(action+" already exists", err)
	}
	if apierrors.IsNotFound(err) {
		return apiutil.NotFound(action+" not found", err)
	}
	if cause, ok := apierrors.StatusCause(err, agentzv1alpha1.AgentQuotaExceededCause); ok {
		return apiutil.NewError(http.StatusConflict, "quota_exceeded", cause.Message, err)
	}
	if apierrors.IsInvalid(err) || apierrors.IsBadRequest(err) {
		var statusErr apierrors.APIStatus
		var details *metav1.StatusDetails
		if errors.As(err, &statusErr) {
			details = statusErr.Status().Details
		}
		if details == nil {
			return apiutil.BadRequest(action+" is invalid", err)
		}

		fields := make([]gatewayapi.FieldError, 0, len(details.Causes))
		for _, cause := range details.Causes {
			if cause.Field == "" {
				continue
			}
			field := strings.TrimPrefix(strings.TrimPrefix(cause.Field, "spec."), "metadata.")
			fields = append(fields, gatewayapi.FieldError{Field: field, Message: cause.Message})
		}
		if len(fields) == 0 {
			return apiutil.BadRequest(action+" is invalid", err)
		}

		return apiutil.BadRequest("request validation failed", err, fields...)
	}

	return apiutil.RequestFailed(err)
}
