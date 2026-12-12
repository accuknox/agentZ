package extauth

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"

	authv3 "github.com/envoyproxy/go-control-plane/envoy/service/auth/v3"
	typev3 "github.com/envoyproxy/go-control-plane/envoy/type/v3"
	"google.golang.org/grpc/codes"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/accuknox/agentz/internal/guardrails"
	"github.com/accuknox/agentz/internal/inference"
	api "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

func (s *Service) evaluateGuardrailRevision(ctx context.Context, attrs *authv3.AttributeContext, request requestAttrs) (checkDecision, requestAttrs) {
	extensions := attrs.GetContextExtensions()
	namespace := extensions["agentz.guardrail_namespace"]
	sandboxName := extensions["agentz.guardrail_sandbox"]
	request.sandboxNamespace = namespace
	request.sandbox = sandboxName
	sandbox := &api.Sandbox{}
	err := s.authorityReader().Get(ctx, client.ObjectKey{Namespace: namespace, Name: sandboxName}, sandbox)
	if err == nil && !sandbox.DeletionTimestamp.IsZero() {
		err = errors.New("sandbox is terminating")
	}
	if err == nil {
		var bundle *guardrails.Bundle
		bundle, err = guardrails.Resolve(ctx, s.authorityReader(), namespace, sandbox.Spec.Guardrails)
		if err == nil && bundle.Revision == extensions["agentz.guardrail_revision"] {
			// Only form uploads are forwarded, with the target's models; the
			// route's allowlist leaves their model to admission. See
			// inference.RenderSandboxTarget.
			if models, upload := extensions[inference.FormModelsExtension]; upload {
				httpRequest := attrs.GetRequest().GetHttp()
				body := httpRequest.GetRawBody()
				if len(body) == 0 {
					body = []byte(httpRequest.GetBody())
				}
				model, err := inference.FormModel(httpRequest.GetHeaders()["content-type"], body)
				if err != nil {
					return denyDecision(
						codes.InvalidArgument, typev3.StatusCode_BadRequest, err.Error(), "invalid_form", slog.LevelWarn,
					), request
				}
				var allowed []string
				err = json.Unmarshal([]byte(models), &allowed)
				if model != "" && (err != nil || !slices.Contains(allowed, model)) {
					return denyDecision(
						codes.PermissionDenied,
						typev3.StatusCode_Forbidden,
						"model is not allowed",
						"model_not_allowed",
						slog.LevelWarn,
					), request
				}
			}
			return allowDecision(injectedRequest{}), request
		}
	}
	if err != nil {
		slog.WarnContext(ctx, "guardrail admission unavailable", "namespace", namespace, "sandbox", sandboxName, "err", err)
	}
	return denyDecision(
		codes.Unavailable, typev3.StatusCode_ServiceUnavailable,
		"Safeguards are being updated or are temporarily unavailable. Retry shortly.",
		"guardrail_rollout_pending", slog.LevelWarn,
	), request
}
