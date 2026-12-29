package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/google/uuid"
	baoapi "github.com/openbao/openbao/api/v2"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/accuknox/agentz/internal/custody"
	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/inference"
	"github.com/accuknox/agentz/internal/runtime/configuration"
	pb "github.com/accuknox/agentz/internal/runtime/runtimepb"
	api "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

func inferenceName(prefix string, id uuid.UUID) string {
	return prefix + strings.ReplaceAll(id.String(), "-", "")[:12]
}

func (s *Service) saveProvider(w http.ResponseWriter, r *http.Request, a resourceAccess, name string, id uuid.UUID, revision string, write gatewayapi.InferenceProviderWriteDiscriminator, ticket *uuid.UUID) {
	ctx := r.Context()
	input, err := providerInputFromWrite(write)
	if err != nil {
		writeProviderInputError(w, r, err)
		return
	}
	if a.installationID != "" && input.Credentials != (inference.CredentialValues{}) {
		s.rejectResource(w, r, a, name, apiutil.BadRequest("Encrypt credentials for the selected cluster before saving.", errBadRequest))
		return
	}
	p := providerFromInput(a.namespace, name, input)
	if issues := inference.ValidateProviderOnTarget(p.Spec, a.destinations()); len(issues) != 0 {
		writeInferenceIssues(w, r, issues)
		return
	}
	if revision == "" && a.installationID != "" && !p.Spec.Kind.IsSubscription() {
		if _, err := inference.CredentialsForCreate(p.Spec, input.Credentials); err != nil {
			writeProviderInputError(w, r, err)
			return
		}
	}
	if ticket != nil && !p.Spec.Kind.IsSubscription() {
		writeProviderInputError(w, r, &inference.InputError{
			Field:   "oauth_ticket",
			Message: "Only valid for subscription providers",
		})
		return
	}
	spec, err := json.Marshal(p.Spec)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	req := &pb.InferenceWrite{Kind: inferenceProvider, SpecJson: spec}
	if ticket != nil {
		if apiErr := s.checkSubscription(ctx, a.organizationID, p.Spec.Kind); apiErr != nil {
			apiutil.WriteError(w, r, apiErr)
			return
		}
		req.AuthorizationId = ticket.String()
	}
	var prepare func(context.Context, *api.InferenceProvider) error
	if a.installationID == "" && !p.Spec.Kind.IsSubscription() {
		record, _, err := inference.CredentialsForUpdate(p.Spec, input.Credentials)
		if revision == "" {
			record, err = inference.CredentialsForCreate(p.Spec, input.Credentials)
		}
		if err != nil {
			writeProviderInputError(w, r, err)
			return
		}
		if record != nil {
			raw, err := json.Marshal(record)
			if err != nil {
				apiutil.WriteError(w, r, apiutil.RequestFailed(err))
				return
			}
			req.CredentialDigest = custody.Digest(raw)
			a.eventAction = "reauthenticate"
			if revision == "" {
				a.eventAction = "create"
			}
			stored := false
			prepare = func(ctx context.Context, obj *api.InferenceProvider) error {
				if !stored {
					path := inference.CredentialPath(obj.Namespace, obj.Name, obj.Spec.Kind, id.String())
					_, err := s.baoKV.Put(ctx, path, record, baoapi.WithCheckAndSet(0))
					if err != nil {
						return status.Error(codes.Unavailable, "Could not store the provider credential")
					}
					stored = true
				}
				obj.Spec.CredentialRevision = id.String()
				return nil
			}
		}
	}
	result, apiErr := s.saveInference(ctx, a, name, id, revision, req, prepare)
	if apiErr != nil {
		s.rejectResource(w, r, a, name, apiErr)
		return
	}
	if err := decodeInference(result, a.namespace, &p.ObjectMeta, &p.Spec, &p.Status); err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	actors, err := s.resourceActors(ctx, p.Spec.CreatedByUserID, p.Spec.LastModifiedByUserID)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	view, err := providerToAPI(p, len(result.Sandboxes), a, actors)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	code := http.StatusOK
	if revision == "" {
		code = http.StatusCreated
	}
	apiutil.WriteJSON(w, code, view)
}

func (s *Service) savePool(w http.ResponseWriter, r *http.Request, a resourceAccess, name string, id uuid.UUID, revision string, input gatewayapi.InferencePoolWrite) {
	pool := poolFromAPI(a.namespace, name, input)
	if issues := validateInferencePoolDependencies(a, pool); len(issues) > 0 {
		writeInferenceIssues(w, r, issues)
		return
	}
	spec, err := json.Marshal(pool.Spec)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	result, apiErr := s.saveInference(r.Context(), a, name, id, revision, &pb.InferenceWrite{Kind: inferencePool, SpecJson: spec}, nil)
	if apiErr != nil {
		s.rejectResource(w, r, a, name, apiErr)
		return
	}
	err = decodeInference(result, a.namespace, &pool.ObjectMeta, &pool.Spec, &pool.Status)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	code := http.StatusOK
	if revision == "" {
		code = http.StatusCreated
	}
	apiutil.WriteJSON(w, code, poolToAPI(pool, len(result.Sandboxes), a))
}

func (s *Service) refreshCompatibleModels(w http.ResponseWriter, r *http.Request, a resourceAccess, p *api.InferenceProvider) {
	t, err := s.inferenceRuntime(a, nil)
	if err != nil {
		apiutil.WriteError(w, r, configurationError(err))
		return
	}
	result, err := t.Discover(r.Context(), &pb.DiscoverModelsRequest{
		Scope:    a.configurationScope(),
		Name:     p.Name,
		Revision: configuration.Revision(p),
	})
	if err != nil {
		apiutil.WriteError(
			w, r,
			apiutil.NewError(
				http.StatusBadGateway, "model_discovery_failed",
				"Model catalog unavailable. Check the saved endpoint, credentials and network access.", err,
			),
		)
		return
	}
	models := make([]gatewayapi.InferenceModelSuggestion, 0, len(result.ModelIds))
	for _, id := range result.ModelIds {
		models = append(models, gatewayapi.InferenceModelSuggestion{
			Id:              id,
			DisplayName:     id,
			CatalogProvider: p.Spec.CatalogProvider,
			Capabilities:    gatewayapi.InferenceModelCapabilities{Temperature: true, ToolCall: true},
			Modalities: gatewayapi.InferenceModelModalities{
				Input:  []gatewayapi.InferenceModelModality{"text"},
				Output: []gatewayapi.InferenceModelModality{"text"},
			},
			Limits: gatewayapi.InferenceModelLimits{Context: 128000, Output: 16384},
		})
	}
	apiutil.WriteJSON(w, http.StatusOK, gatewayapi.InferenceModelSuggestions{Provenance: "live", Models: models})
}
