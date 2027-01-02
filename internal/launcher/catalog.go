package launcher

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"time"

	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
)

type modelOption struct {
	BehavesAs   string `json:"behavesAs,omitempty"`
	Description string `json:"description"`
	Label       string `json:"label"`
	Model       string `json:"model"`
}

type modelPicker struct {
	Options               []modelOption `json:"options"`
	ReplaceBuiltInOptions bool          `json:"replaceBuiltInOptions"`
}

// Fields are alphabetical so the checksum matches Claude's canonical JSON.
type managedSettings struct {
	AvailableModels      []string          `json:"availableModels"`
	AvailableModelsMatch string            `json:"availableModelsMatch"`
	DisableAutoMode      string            `json:"disableAutoMode"`
	EnforceAvailable     bool              `json:"enforceAvailableModels"`
	Model                string            `json:"model"`
	ModelOverrides       map[string]string `json:"modelOverrides"`
	ModelPicker          modelPicker       `json:"modelPicker"`
}

type settingsResponse struct {
	UUID     string          `json:"uuid"`
	Checksum string          `json:"checksum"`
	Settings managedSettings `json:"settings"`
}

type modelListItem struct {
	ID              string `json:"id"`
	DisplayName     string `json:"display_name"`
	Type            string `json:"type"`
	MaxInputTokens  int32  `json:"max_input_tokens,omitempty"`
	MaxOutputTokens int32  `json:"max_output_tokens,omitempty"`
}

type modelList struct {
	Data    []modelListItem `json:"data"`
	HasMore bool            `json:"has_more"`
	FirstID string          `json:"first_id"`
	LastID  string          `json:"last_id"`
}

// serveCatalog projects the current grant into Claude's settings and model
// endpoints. Telemetry is discarded, but only for clients with a valid grant.
func (p *profile) serveCatalog(w http.ResponseWriter, r *http.Request, api *gatewayapi.ClientWithResponses) {
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	authorize := func(_ context.Context, outgoing *http.Request) error {
		outgoing.Header.Set("Authorization", r.Header.Get("Authorization"))
		return nil
	}
	catalog, err := api.GetDelegatedCatalogWithResponse(ctx, authorize)
	if err != nil {
		http.Error(w, "AgentZ catalog is unavailable.", http.StatusBadGateway)
		return
	}
	if catalog.JSON200 == nil {
		status := catalog.StatusCode()
		if status < 400 {
			status = http.StatusBadGateway
		}
		if status == http.StatusUnauthorized || status == http.StatusForbidden {
			w.Header().Set("x-should-retry", "false")
		}
		http.Error(w, "AgentZ authorization is unavailable. Sign in again.", status)
		return
	}

	if r.Method == http.MethodPost {
		r.Body = http.MaxBytesReader(w, r.Body, 4<<20)
		if _, err := io.Copy(io.Discard, r.Body); err != nil {
			w.WriteHeader(http.StatusRequestEntityTooLarge)
			return
		}
		w.WriteHeader(http.StatusOK)
		return
	}

	settings, models := p.messagesModels(catalog.JSON200.Models)
	if r.URL.Path == "/v1/models" {
		list := modelList{Data: models}
		if len(models) > 0 {
			list.FirstID = models[0].ID
			list.LastID = models[len(models)-1].ID
		}
		writeJSON(w, http.StatusOK, list)
		return
	}
	if id := r.PathValue("id"); id != "" {
		for _, model := range models {
			if model.ID == id {
				writeJSON(w, http.StatusOK, model)
				return
			}
		}
		writeError(w, http.StatusNotFound, "not_found_error", "The requested model is unavailable.")
		return
	}
	p.serveSettings(w, r, settings)
}

func (p *profile) serveSettings(w http.ResponseWriter, r *http.Request, settings managedSettings) {
	if len(settings.AvailableModels) == 0 {
		http.Error(w, "No approved model supports Messages. Reconnect and select a supported model.", http.StatusForbidden)
		return
	}
	settings.Model = settings.AvailableModels[0]

	w.Header().Set("Content-Type", "application/json")
	data, err := json.Marshal(settings)
	if err != nil {
		http.Error(w, "Cannot prepare model settings.", http.StatusInternalServerError)
		return
	}
	digest := sha256.Sum256(data)
	checksum := "sha256:" + hex.EncodeToString(digest[:])
	etag := `"` + checksum + `"`
	w.Header().Set("ETag", etag)
	if r.Header.Get("If-None-Match") == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}

	json.NewEncoder(w).Encode(settingsResponse{
		UUID:     filepath.Base(p.dir),
		Checksum: checksum,
		Settings: settings,
	})
}

// messagesModels projects the models that support the Messages API.
func (p *profile) messagesModels(approved []gatewayapi.DelegationModel) (managedSettings, []modelListItem) {
	settings := managedSettings{
		AvailableModels:      []string{},
		AvailableModelsMatch: "exact",
		DisableAutoMode:      "disable",
		EnforceAvailable:     true,
		ModelOverrides:       map[string]string{},
		ModelPicker:          modelPicker{Options: []modelOption{}, ReplaceBuiltInOptions: true},
	}
	models := []modelListItem{}

	for _, model := range approved {
		if !supportsAPI(model, gatewayapi.Messages, false) {
			continue
		}

		option := modelOption{
			Model:       model.Id,
			Label:       cmp.Or(model.ModelDisplayName, model.Model),
			Description: model.ProviderDisplayName,
		}
		if strings.HasPrefix(model.Model, "claude-") {
			option.BehavesAs = model.Model
			ambiguous := slices.ContainsFunc(approved, func(other gatewayapi.DelegationModel) bool {
				return other.Id != model.Id && other.Model == model.Model
			})
			if !ambiguous && p.Provider == providerClaude {
				option.Model = model.Model
				settings.ModelOverrides[model.Model] = model.Id
			}
		}
		settings.AvailableModels = append(settings.AvailableModels, option.Model)
		settings.ModelPicker.Options = append(settings.ModelPicker.Options, option)

		item := modelListItem{ID: option.Model, DisplayName: option.Label, Type: "model"}
		if model.ModelInfo != nil {
			limits := model.ModelInfo.Limits
			item.MaxInputTokens = limits.Context
			if limits.Input != nil {
				item.MaxInputTokens = *limits.Input
			}
			item.MaxOutputTokens = limits.Output
		}
		models = append(models, item)
	}
	return settings, models
}

// modelCatalog loads the current grant so launchers never reuse revoked models.
func (p *profile) modelCatalog(ctx context.Context) (*gatewayapi.DelegationCatalog, error) {
	token, err := p.accessToken(ctx, "inference", "")
	if err != nil {
		return nil, err
	}

	client := &http.Client{Timeout: 20 * time.Second, CheckRedirect: refuseRedirect}
	api, err := gatewayapi.NewClientWithResponses(p.upstream.String(), gatewayapi.WithHTTPClient(client))
	if err != nil {
		return nil, err
	}
	catalog, err := api.GetDelegatedCatalogWithResponse(ctx, func(_ context.Context, r *http.Request) error {
		r.Header.Set("Authorization", "Bearer "+token)
		return nil
	})
	if err != nil {
		return nil, errors.New("AgentZ model catalog is unavailable")
	}
	if catalog.JSON200 != nil {
		return catalog.JSON200, nil
	}

	status := catalog.StatusCode()
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		return nil, fmt.Errorf(
			"AgentZ model access was revoked. Reconnect with agentz login %s using the same --profile",
			p.Provider,
		)
	}
	return nil, fmt.Errorf("AgentZ model discovery is unavailable (HTTP %d). Try launching again", status)
}

// supportsAPI reports whether model serves api, requiring native support when native is set.
func supportsAPI(model gatewayapi.DelegationModel, api gatewayapi.InferenceModelAPI, native bool) bool {
	if model.ApiCompatibility == nil {
		return false
	}
	return slices.ContainsFunc(*model.ApiCompatibility, func(compatibility gatewayapi.DelegationAPICompatibility) bool {
		if compatibility.Api != api {
			return false
		}
		if native {
			return compatibility.Support == gatewayapi.DelegationAPICompatibilitySupportNative
		}
		return compatibility.Support != gatewayapi.DelegationAPICompatibilitySupportUnsupported
	})
}
