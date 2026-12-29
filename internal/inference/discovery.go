package inference

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/accuknox/agentz/internal/networkpolicy"

	api "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// DiscoveryRequest identifies a single refresh on this provider generation.
const DiscoveryRequest = "agentz.accuknox.com/discover-models"

// Compatible returns the endpoint that implements the provider's models API.
func Compatible(spec api.InferenceProviderSpec) *api.CompatibleProviderConfig {
	switch spec.Kind {
	case api.InferenceProviderKindOpenAICompatible:
		return spec.OpenAICompatible
	case api.InferenceProviderKindAnthropicCompatible:
		return spec.AnthropicCompatible
	}
	return nil
}

type discoveredModel struct {
	ID string `json:"id"`
}

type modelPage struct {
	Data []discoveredModel `json:"data"`
}

// Discover uses only the admitted provider and its local credential. Neither
// upstream errors nor arbitrary model metadata can enter the control plane.
func Discover(ctx context.Context, transport http.RoundTripper, spec api.InferenceProviderSpec, data map[string]any, destinations networkpolicy.Destinations) ([]string, error) {
	cfg := Compatible(spec)
	failure := errors.New("model catalog unavailable")
	if cfg == nil || len(ValidateProviderOnTarget(spec, destinations)) != 0 {
		return nil, failure
	}
	endpoint, err := url.Parse(cfg.BaseURL)
	if err != nil {
		return nil, failure
	}
	if cfg.PathPrefix != "" {
		endpoint.Path = cfg.PathPrefix
		endpoint.RawPath = ""
	}
	if strings.Trim(endpoint.Path, "/") == "" {
		endpoint.Path = "/v1"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint.JoinPath("models").String(), nil)
	if err != nil {
		return nil, failure
	}
	req.Header.Set("Accept", "application/json")
	if spec.Kind == api.InferenceProviderKindAnthropicCompatible {
		req.Header.Set("anthropic-version", "2023-06-01")
	}
	for _, header := range cfg.Headers {
		req.Header.Set(header.Name, header.Value)
	}
	key, _ := data[credentialAPIKey].(string)
	if cfg.AuthMode == api.CompatibleProviderAuthModeAPIKey {
		if key == "" {
			return nil, failure
		}
		req.Header.Set(cfg.AuthHeader, cfg.AuthPrefix+key)
	}
	// RoundTrip deliberately never follows a redirect, even to the same host.
	resp, err := transport.RoundTrip(req)
	if err != nil {
		return nil, failure
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, failure
	}
	const limit = 1 << 20
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil || len(body) > limit {
		return nil, failure
	}
	var page modelPage
	if json.Unmarshal(body, &page) != nil || page.Data == nil || len(page.Data) > 500 {
		return nil, failure
	}
	ids := make([]string, 0, len(page.Data))
	for _, m := range page.Data {
		valid := strings.TrimSpace(m.ID) != "" && utf8.RuneCountInString(m.ID) <= 128 && strings.IndexFunc(m.ID, unicode.IsControl) < 0
		if !valid || key != "" && strings.Contains(m.ID, key) {
			return nil, failure
		}
		ids = append(ids, m.ID)
	}
	slices.Sort(ids)
	return slices.Compact(ids), nil
}
