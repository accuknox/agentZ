package apiutil

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"

	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
)

// AgentNotReadyCode is the error code for traffic to an Agent that isn't
// ready. The refused call has already woken a sleeping Agent.
const AgentNotReadyCode = "agent_not_ready"

// AgentUnreachableCode identifies an availability failure before the gateway
// sends the request to the Agent. The call is safe to retry.
const AgentUnreachableCode = "agent_unreachable"

// APIError describes an HTTP API error response.
type APIError struct {
	Status              int
	Code                string
	Message             string
	Cause               error
	Fields              []gatewayapi.FieldError
	LockedWorkflows     []gatewayapi.WorkflowLockConflict
	CurrentWorkflowLock *gatewayapi.WorkflowLock
}

// Error implements error.
func (e *APIError) Error() string {
	if e == nil {
		return ""
	}
	return e.Message
}

// NewError returns a new APIError.
func NewError(status int, code, message string, cause error, fields ...gatewayapi.FieldError) *APIError {
	return &APIError{
		Status:  status,
		Code:    code,
		Message: message,
		Cause:   cause,
		Fields:  fields,
	}
}

// BadRequest returns a 400 invalid_request error.
func BadRequest(message string, cause error, fields ...gatewayapi.FieldError) *APIError {
	return NewError(http.StatusBadRequest, "invalid_request", message, cause, fields...)
}

// Unauthorized returns a 401 unauthorized error.
func Unauthorized(message string, cause error) *APIError {
	return NewError(http.StatusUnauthorized, "unauthorized", message, cause)
}

// Forbidden returns a 403 forbidden error.
func Forbidden(message string, cause error) *APIError {
	return NewError(http.StatusForbidden, "forbidden", message, cause)
}

// NotFound returns a 404 not_found error.
func NotFound(message string, cause error, fields ...gatewayapi.FieldError) *APIError {
	return NewError(http.StatusNotFound, "not_found", message, cause, fields...)
}

// Conflict returns a 409 conflict error.
func Conflict(message string, cause error, fields ...gatewayapi.FieldError) *APIError {
	return NewError(http.StatusConflict, "conflict", message, cause, fields...)
}

// Internal returns a 500 internal_error error.
func Internal(message string, cause error) *APIError {
	return NewError(http.StatusInternalServerError, "internal_error", message, cause)
}

// RecordRequestError records the API error on the response writer or one it wraps.
func RecordRequestError(w http.ResponseWriter, code string, cause error) {
	for {
		if rec, ok := w.(interface{ SetAPIError(string, error) }); ok {
			rec.SetAPIError(code, cause)
			return
		}
		wrapper, ok := w.(interface{ Unwrap() http.ResponseWriter })
		if !ok {
			return
		}
		w = wrapper.Unwrap()
	}
}

// RequestFailed hides the internal cause from the response.
func RequestFailed(cause error) *APIError {
	return Internal("request failed", cause)
}

// NewFieldError identifies a single field for a domain-specific error.
func NewFieldError(status int, code, message string, cause error, field, detail string) *APIError {
	return NewError(status, code, message, cause, gatewayapi.FieldError{Field: field, Message: detail})
}

// WriteError writes a structured API error response.
func WriteError(w http.ResponseWriter, _ *http.Request, e *APIError) {
	if e == nil {
		e = RequestFailed(nil)
	}
	RecordRequestError(w, e.Code, e.Cause)

	body := gatewayapi.Error{
		Code:                e.Code,
		Message:             e.Message,
		CurrentWorkflowLock: e.CurrentWorkflowLock,
	}
	if len(e.LockedWorkflows) > 0 {
		body.LockedWorkflows = &e.LockedWorkflows
	}
	if len(e.Fields) > 0 {
		body.Errors = &e.Fields
	}
	WriteJSON(w, e.Status, body)
}

// WriteJSON writes a JSON response body.
func WriteJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

// DecodeJSONBody decodes a single JSON object from the request body.
func DecodeJSONBody(r *http.Request, dst any, allowEmpty bool) *APIError {
	if allowEmpty && r.Body == nil {
		return nil
	}
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()

	err := dec.Decode(dst)
	if errors.Is(err, http.ErrBodyNotAllowed) {
		err = nil
	}
	if errors.Is(err, io.EOF) && allowEmpty {
		return nil
	}
	var maxBytesErr *http.MaxBytesError
	if errors.As(err, &maxBytesErr) {
		return NewError(
			http.StatusRequestEntityTooLarge,
			"payload_too_large",
			"request body exceeds the configured limit",
			err,
			gatewayapi.FieldError{
				Field:   "body",
				Message: fmt.Sprintf("must not exceed %d bytes", maxBytesErr.Limit),
			},
		)
	}
	if err != nil {
		return BadRequest("request body is invalid", err, gatewayapi.FieldError{Field: "body", Message: "invalid JSON"})
	}
	var extra json.RawMessage
	if err := dec.Decode(&extra); err != io.EOF {
		field := gatewayapi.FieldError{Field: "body", Message: "must contain one JSON object"}
		return BadRequest("request body must contain one JSON object", err, field)
	}
	return nil
}
