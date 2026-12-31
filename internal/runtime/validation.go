package runtime

import (
	"errors"
	"strings"

	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// apiError explains what the API server refused. invalid explains a refused
// configuration that admission gave no field details for.
func apiError(err error, invalid string) error {
	switch {
	case apierrors.IsInvalid(err), apierrors.IsBadRequest(err):
		return admissionError(err, invalid)
	case apierrors.IsNotFound(err):
		return status.Error(codes.NotFound, "The resource no longer exists")
	case apierrors.IsConflict(err):
		return status.Error(codes.Aborted, "The resource changed during the request")
	}
	return err
}

func admissionError(err error, fallback string) error {
	var rejected apierrors.APIStatus
	if !errors.As(err, &rejected) || rejected.Status().Details == nil {
		return status.Error(codes.InvalidArgument, fallback)
	}
	invalid := &errdetails.BadRequest{}
	for _, cause := range rejected.Status().Details.Causes {
		if cause.Type == metav1.CauseTypeInternal || cause.Message == "" {
			continue
		}
		field, ok := strings.CutPrefix(cause.Field, "spec.")
		if !ok {
			continue
		}
		message := cause.Message
		switch {
		case field == "sandboxRef.name":
			field = "sandbox"
			if cause.Type == metav1.CauseTypeFieldValueNotFound {
				message = "sandbox not found"
			}
		case field == "sandboxRef.scope":
			field, message = "sandbox.scope", "scope cannot be resolved from the active Workspace"
		case strings.HasPrefix(field, "skills[") && strings.HasSuffix(field, ".scope"):
			message = "scope is not available from the selected Sandbox scope"
		case strings.HasPrefix(field, "skills[") && cause.Type == metav1.CauseTypeFieldValueNotFound:
			message = "skill not found"
		}
		invalid.FieldViolations = append(invalid.FieldViolations, &errdetails.BadRequest_FieldViolation{
			Field:       field,
			Description: message,
		})
	}
	if len(invalid.FieldViolations) == 0 {
		return status.Error(codes.InvalidArgument, fallback)
	}
	return validationError(invalid)
}

func validationError(invalid *errdetails.BadRequest) error {
	st, err := status.New(codes.InvalidArgument, "request validation failed").WithDetails(invalid)
	if err != nil {
		return err
	}
	return st.Err()
}
