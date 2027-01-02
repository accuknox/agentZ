package gateway

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/getkin/kin-openapi/openapi3filter"
	"github.com/go-chi/chi/v5"
	"github.com/go-chi/cors"
	"github.com/golang-jwt/jwt/v5"
	nethttpmiddleware "github.com/oapi-codegen/nethttp-middleware"

	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/inference"
	"github.com/accuknox/agentz/internal/steps"
)

type statusRecorder struct {
	http.ResponseWriter
	status  int
	apiCode string
	cause   error
}

// WriteHeader records the status code for request logging before sending it.
func (r *statusRecorder) WriteHeader(status int) {
	r.status = status
	r.ResponseWriter.WriteHeader(status)
}

// SetAPIError stores the structured error details for request logging.
func (r *statusRecorder) SetAPIError(code string, cause error) {
	r.apiCode = code
	r.cause = cause
}

// Flush forwards streaming responses to writers that support flushing.
func (r *statusRecorder) Flush() {
	flusher, ok := r.ResponseWriter.(http.Flusher)
	if ok {
		flusher.Flush()
	}
}

// FlushError exposes disconnects to http.ResponseController.
func (r *statusRecorder) FlushError() error {
	return http.NewResponseController(r.ResponseWriter).Flush()
}

// Hijack hands the connection to callers when the underlying writer supports it.
func (r *statusRecorder) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	hijacker, ok := r.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, errors.New("response writer does not support hijacking")
	}
	return hijacker.Hijack()
}

// ReadFrom preserves the underlying writer's optimized copy path.
func (r *statusRecorder) ReadFrom(src io.Reader) (int64, error) {
	readerFrom, ok := r.ResponseWriter.(io.ReaderFrom)
	if ok {
		return readerFrom.ReadFrom(src)
	}
	return io.Copy(r.ResponseWriter, src)
}

// Unwrap exposes the original writer to http.ResponseController.
func (r *statusRecorder) Unwrap() http.ResponseWriter {
	return r.ResponseWriter
}

// openCodeClientOrigin matches the origins upstream OpenCode trusts for its
// own clients, such as the desktop app's oc://renderer.
var openCodeClientOrigin = regexp.MustCompile(`^(oc://renderer|tauri://localhost|https?://tauri\.localhost|http://(localhost|127\.0\.0\.1):[0-9]+|https://([a-z0-9-]+\.)*opencode\.ai)$`)

// corsHandler answers preflights before authentication, since browsers send them without
// credentials.
func corsHandler(allowed func(origin string) bool) func(http.Handler) http.Handler {
	return cors.Handler(cors.Options{
		AllowOriginFunc:  func(_ *http.Request, origin string) bool { return allowed(origin) },
		AllowedMethods:   []string{"GET", "POST", "PUT", "PATCH", "DELETE", "OPTIONS"},
		AllowedHeaders:   []string{"*"},
		ExposedHeaders:   []string{"X-Next-Cursor", "ETag", "Content-Range", "Accept-Ranges"},
		AllowCredentials: false,
		MaxAge:           300,
	})
}

func (s *Service) openCodeOrigin(origin string) bool {
	return slices.Contains(s.cfg.AllowedWebOrigins, origin) || openCodeClientOrigin.MatchString(origin)
}

// openCodeRoutes serves native OpenCode clients, which authenticate with Basic auth only.
func (s *Service) openCodeRoutes() http.Handler {
	r := chi.NewRouter()
	r.Use(requestLog, corsHandler(s.openCodeOrigin), s.tenantRequestWithAuth(s.withOpenCodeTicket(s.resolveOpenCodePortAuth)))
	r.HandleFunc("/*", s.handleOpenCodeProxy)
	return r
}

func (s *Service) routes() http.Handler {
	r := chi.NewRouter()
	r.Use(requestLog)
	r.Use(func(next http.Handler) http.Handler {
		browser := s.ptyWebsocketAuth(next)
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasPrefix(r.URL.Path, "/api/coding/") {
				r.Body = http.MaxBytesReader(w, r.Body, 90<<20)
			}
			agentPath, isAgent := strings.CutPrefix(r.URL.Path, "/api/agent/")
			_, route, _ := strings.Cut(agentPath, "/")
			if !isAgent || !strings.HasPrefix(route, "browser/") {
				next.ServeHTTP(w, r)
				return
			}

			limit := int64(1 << 20)
			if r.Method == http.MethodPut {
				limit = 90 << 20
				// Allow multipart overhead. The worker limits the decoded files to 90 MiB.
				if strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/form-data") {
					limit += 1 << 20
				}
			}
			r.Body = http.MaxBytesReader(w, r.Body, limit)
			browser.ServeHTTP(w, r)
		})
	})
	managementCORS := corsHandler(func(origin string) bool {
		return slices.Contains(s.cfg.AllowedWebOrigins, origin)
	})
	openCode := r.With(corsHandler(s.openCodeOrigin), s.ptyWebsocketAuth, s.tenantRequestWithAuth(s.withOpenCodeTicket(s.resolveRequestAuth)))
	openCode.HandleFunc(opencodeAgentPath, s.handleOpenCodeProxy)
	openCode.HandleFunc(opencodeAgentPath+"/*", s.handleOpenCodeProxy)

	if s.cfg.DelegationNamespace != "" {
		preflight := func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNoContent)
		}
		r.Route("/api/inference/v1", func(r chi.Router) {
			r.Use(s.delegationCORS)
			r.Get("/models", s.handleDelegatedRequest)
			r.Options("/models", preflight)
			r.Get("/catalog", s.GetDelegatedCatalog)
			r.Options("/catalog", preflight)
			r.Post("/traces", s.handleDelegatedRequest)
			for _, operation := range inference.DelegatedOperations {
				r.Method(operation.Method(), string(operation), http.HandlerFunc(s.handleDelegatedRequest))
				r.Options(string(operation), preflight)
			}
			notFound := func(w http.ResponseWriter, r *http.Request) {
				s.delegationError(w, r, http.StatusNotFound, "not_found", "This inference endpoint is unavailable.")
			}
			// Native Gemini, Vertex and Bedrock paths carry their model.
			modelPath := func(next http.HandlerFunc) http.HandlerFunc {
				return func(w http.ResponseWriter, r *http.Request) {
					_, ok := inference.ParseModelPath(strings.TrimPrefix(r.URL.Path, "/api/inference/v1"))
					if !ok {
						notFound(w, r)
						return
					}
					next(w, r)
				}
			}
			r.Post("/*", modelPath(s.handleDelegatedRequest))
			r.Options("/*", modelPath(preflight))
			r.NotFound(notFound)
			r.MethodNotAllowed(func(w http.ResponseWriter, r *http.Request) {
				message := "Use the supported HTTP method for this endpoint."
				s.delegationError(w, r, http.StatusMethodNotAllowed, "method_not_allowed", message)
			})
		})
		// Cohere v2 clients call /v2/rerank, which agentgateway parses as rerank.
		rerank := r.With(
			func(next http.Handler) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					r = r.Clone(r.Context())
					r.URL.Path = "/api/inference/v1" + string(inference.Rerank)
					next.ServeHTTP(w, r)
				})
			},
			s.delegationCORS,
		)
		rerank.Post("/api/inference/v2/rerank", s.handleDelegatedRequest)
		rerank.Options("/api/inference/v2/rerank", preflight)
		r.With(s.delegationCORS).HandleFunc("/api/mcp", s.handleDelegatedRequest)
	}

	r.Post(steps.ArtifactRoute, s.stepArtifact)
	r.With(managementCORS).Get(downloadRoute, s.downloadFile)

	if s.cfg.CopilotStudioAudience != "" {
		r.Post("/api/copilot-studio/webhooks/{integrationId}/validate", s.copilotStudioWebhook)
		r.Post("/api/copilot-studio/webhooks/{integrationId}/analyze-tool-execution", s.copilotStudioWebhook)
		r.Post("/internal/guardrails/completion", func(w http.ResponseWriter, _ *http.Request) {
			apiutil.WriteJSON(w, http.StatusOK, map[string]any{
				"id":      "guardrail-evaluation",
				"object":  "chat.completion",
				"created": 0,
				"model":   "guardrail-evaluation",
				"choices": []map[string]any{{
					"index":         0,
					"message":       map[string]string{"role": "assistant", "content": ""},
					"finish_reason": "stop",
				}},
			})
		})
	}
	apiRouter := chi.NewRouter()
	apiRouter.Use(managementCORS)
	apiRouter.Use(s.validateAPI())
	gatewayapi.HandlerWithOptions(s, gatewayapi.ChiServerOptions{
		BaseRouter: apiRouter,
		ErrorHandlerFunc: func(w http.ResponseWriter, r *http.Request, err error) {
			apiutil.WriteError(w, r, apiutil.BadRequest("request is invalid", err))
		},
		Middlewares: []gatewayapi.MiddlewareFunc{
			requireExplicitCapability,
			requireTenantRequest(s),
			s.selectTarget,
			requirePlacedRoute,
			requireAgentBoundAccess(s),
		},
	})
	r.Mount("/", apiRouter)
	return r
}

func openAPIRequestFields(err error) []gatewayapi.FieldError {
	var requestErr *openapi3filter.RequestError
	if !errors.As(err, &requestErr) {
		return nil
	}
	field := "request"
	message := requestErr.Reason
	if requestErr.RequestBody != nil {
		field = "body"
	}
	if requestErr.Parameter != nil {
		field = requestErr.Parameter.Name
	}
	if schemaErr, ok := errors.AsType[*openapi3.SchemaError](requestErr); ok {
		// A discriminated oneOf validates only its selected schema, whose
		// error names the offending field.
		for schemaErr.SchemaField == "oneOf" && schemaErr.Schema.Discriminator != nil {
			selected, ok := errors.AsType[*openapi3.SchemaError](schemaErr.Origin)
			if !ok {
				break
			}
			schemaErr = selected
		}
		path := schemaErr.JSONPointer()
		if len(path) > 0 {
			field = strings.Join(path, ".")
		}
		message = schemaErr.Reason
	}
	if strings.TrimSpace(message) == "" {
		message = "does not match the declared schema"
	}
	return []gatewayapi.FieldError{{Field: field, Message: message}}
}

func validateWebOrigins(origins []string) ([]string, error) {
	if len(origins) == 0 {
		return nil, errors.New("at least one allowed web origin is required")
	}

	validated := make([]string, 0, len(origins))
	seen := make(map[string]struct{}, len(origins))
	for _, origin := range origins {
		if strings.Contains(origin, "*") {
			return nil, fmt.Errorf("allowed web origin %q must not contain a wildcard", origin)
		}

		parsed, err := url.Parse(origin)
		if err != nil {
			return nil, fmt.Errorf("parse allowed web origin %q: %w", origin, err)
		}
		validScheme := parsed.Scheme == "http" || parsed.Scheme == "https"
		rootPath := parsed.Path == "" || parsed.Path == "/"
		validHost := parsed.Host != "" && parsed.User == nil
		originOnly := rootPath && parsed.RawQuery == "" && parsed.Fragment == ""
		if !validScheme || !validHost || !originOnly {
			return nil, fmt.Errorf("allowed web origin %q must be an absolute HTTP(S) origin", origin)
		}

		canonical := parsed.Scheme + "://" + parsed.Host
		if _, duplicate := seen[canonical]; duplicate {
			continue
		}
		seen[canonical] = struct{}{}
		validated = append(validated, canonical)
	}

	return validated, nil
}

func requestLog(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		debug := slog.Default().Enabled(r.Context(), slog.LevelDebug)

		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)

		attrs := []slog.Attr{
			slog.String("method", r.Method),
			slog.String("path", r.URL.Path),
			slog.Int("status", rec.status),
			slog.Duration("duration", time.Since(start)),
			slog.String("request_id", requestID(r)),
		}
		if rec.apiCode != "" {
			attrs = append(attrs, slog.String("code", rec.apiCode))
		}
		// The OAuth server depends on this check to renew delegated grants.
		// Record the validation category without logging bearer input.
		if rec.status == http.StatusUnauthorized && r.URL.Path == "/api/delegations/catalog" {
			reason := "bearer_rejected"
			switch {
			case errors.Is(rec.cause, jwt.ErrTokenUsedBeforeIssued):
				reason = "issued_in_future"
			case errors.Is(rec.cause, jwt.ErrTokenExpired):
				reason = "expired"
			case errors.Is(rec.cause, jwt.ErrTokenUnverifiable):
				reason = "unverifiable"
			case errors.Is(rec.cause, jwt.ErrTokenSignatureInvalid):
				reason = "invalid_signature"
			case errors.Is(rec.cause, jwt.ErrTokenInvalidClaims):
				reason = "invalid_claims"
			}
			attrs = append(attrs, slog.String("auth_reason", reason))
		}
		failed := rec.status >= http.StatusInternalServerError
		rejected := rec.status >= http.StatusBadRequest
		logCause := failed || rec.status == http.StatusOK || rejected && debug
		if rec.cause != nil && logCause {
			attrs = append(attrs, slog.Any("err", rec.cause))
		}
		if failed {
			slog.LogAttrs(r.Context(), slog.LevelError, "gateway request completed", attrs...)
			return
		}
		if rejected && debug {
			slog.LogAttrs(r.Context(), slog.LevelDebug, "gateway request completed", attrs...)
			return
		}
		slog.LogAttrs(r.Context(), slog.LevelInfo, "gateway request completed", attrs...)
	})
}

func (s *Service) validateAPI() func(http.Handler) http.Handler {
	return nethttpmiddleware.OapiRequestValidatorWithOptions(s.openAPI, &nethttpmiddleware.Options{
		Options: openapi3filter.Options{
			AuthenticationFunc: openapi3filter.NoopAuthenticationFunc,
		},
		ErrorHandlerWithOpts: func(_ context.Context, err error, w http.ResponseWriter, r *http.Request, opts nethttpmiddleware.ErrorHandlerOpts) {
			if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
				message := "request body exceeds the maximum allowed size"
				apiutil.WriteError(w, r, apiutil.NewError(http.StatusRequestEntityTooLarge, "request_too_large", message, err))
				return
			}
			converted := openapi3filter.ConvertErrors(err)
			status := opts.StatusCode
			if statusErr, ok := converted.(openapi3filter.StatusCoder); ok {
				status = statusErr.StatusCode()
			}
			message := "request does not match the API contract. Correct the listed fields and retry"
			fields := openAPIRequestFields(err)
			apiutil.WriteError(w, r, apiutil.NewError(status, "invalid_request", message, err, fields...))
		},
		DoNotValidateServers: true,
	})
}
