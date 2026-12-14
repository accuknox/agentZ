package main

import (
	"encoding/json"
	"fmt"
	"go/format"
	"io"
	"log"
	"maps"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
)

const (
	opencodeCommit = "012c2f57f976489d88bd4598a056b4bdcdd428ee"
	catalogURL     = "https://raw.githubusercontent.com/anomalyco/opencode/" + opencodeCommit + "/packages/opencode/test/tool/fixtures/models-api.json"
	catalogOutput  = "internal/inference/providers.go"
)

type provider struct {
	ID     string           `json:"id"`
	Name   string           `json:"name"`
	NPM    string           `json:"npm"`
	API    string           `json:"api"`
	Doc    string           `json:"doc"`
	Models map[string]model `json:"models"`
}

type model struct {
	Provider *modelProvider `json:"provider"`
}

type modelProvider struct {
	NPM string `json:"npm"`
}

type entry struct {
	ProviderID      string
	Name            string
	Kind            string
	BaseURL         string
	BaseURLTemplate string
	AuthHeader      string
	AuthPrefix      string
	Doc             string
	Formats         []providerFormat
}

type providerFormat struct {
	Type string
	Path string
}

const entryFormat = `	{
		ProviderID: %q,
		Name: %q,
		Kind: agentzv1alpha1.InferenceProviderKind%s,
		BaseURL: %q,
		BaseURLTemplate: %q,
		AuthHeader: %q,
		AuthPrefix: %q,
		Doc: %q,
`

// presetFormats mirrors the custom provider presets of agentgateway v1.8.1
// (crates/llm/src/custom.rs, ProviderPreset::provider) for the catalog
// providers they describe.
var presetFormats = map[string][]providerFormat{
	"baseten":  {{"Completions", ""}, {"Messages", ""}},
	"cerebras": {{"Completions", ""}},
	"cohere": {
		{"Completions", "/compatibility/v1/chat/completions"},
		{"Embeddings", "/compatibility/v1/embeddings"},
		{"Rerank", "/v2/rerank"},
	},
	"deepinfra": {{"Completions", ""}, {"Messages", "/anthropic/v1/messages"}, {"Embeddings", ""}},
	"deepseek":  {{"Completions", ""}, {"Messages", "/anthropic/v1/messages"}, {"Responses", ""}},
	"fireworks-ai": {
		{"Completions", ""}, {"Messages", ""}, {"Responses", ""}, {"Embeddings", ""}, {"Rerank", ""},
	},
	"groq":        {{"Completions", ""}, {"Responses", ""}},
	"huggingface": {{"Completions", ""}, {"Responses", ""}},
	"meta":        {{"Completions", ""}, {"Messages", ""}, {"Responses", ""}},
	"mistral":     {{"Completions", ""}, {"Embeddings", ""}},
	"nebius":      {{"Completions", ""}, {"Embeddings", ""}},
	"openrouter": {
		{"Completions", ""}, {"Messages", ""}, {"Responses", ""}, {"Embeddings", ""}, {"Rerank", ""},
	},
	"perplexity-agent": {{"Responses", ""}},
	"togetherai":       {{"Completions", ""}, {"Embeddings", ""}, {"Rerank", ""}},
	"wandb":            {{"Completions", ""}},
	"xai":              {{"Completions", ""}, {"Responses", ""}, {"Realtime", ""}},
}

var excluded = map[string]string{
	"github-copilot": "GitHub Copilot subscriptions are unsupported",
	"gitlab":         "GitLab Duo uses a provider-specific agentic protocol",
	"sap-ai-core":    "SAP AI Core requires service-key token and deployment discovery",
}

var npmKinds = map[string]string{
	"@ai-sdk/amazon-bedrock":          "Bedrock",
	"@ai-sdk/anthropic":               "AnthropicCompatible",
	"@ai-sdk/azure":                   "Azure",
	"@ai-sdk/cerebras":                "OpenAICompatible",
	"@ai-sdk/cohere":                  "OpenAICompatible",
	"@ai-sdk/deepinfra":               "OpenAICompatible",
	"@ai-sdk/gateway":                 "OpenAICompatible",
	"@ai-sdk/google":                  "Gemini",
	"@ai-sdk/google-vertex":           "VertexAI",
	"@ai-sdk/google-vertex/anthropic": "VertexAI",
	"@ai-sdk/groq":                    "OpenAICompatible",
	"@ai-sdk/mistral":                 "OpenAICompatible",
	"@ai-sdk/openai":                  "OpenAICompatible",
	"@ai-sdk/openai-compatible":       "OpenAICompatible",
	"@ai-sdk/perplexity":              "OpenAICompatible",
	"@ai-sdk/togetherai":              "OpenAICompatible",
	"@ai-sdk/vercel":                  "OpenAICompatible",
	"@ai-sdk/xai":                     "OpenAICompatible",
	"@aihubmix/ai-sdk-provider":       "OpenAICompatible",
	"@openrouter/ai-sdk-provider":     "OpenAICompatible",
	"ai-gateway-provider":             "OpenAICompatible",
	"merge-gateway-ai-sdk-provider":   "OpenAICompatible",
	"venice-ai-sdk-provider":          "OpenAICompatible",
}

var providerKinds = map[string]string{
	"amazon-bedrock":           "Bedrock",
	"anthropic":                "Anthropic",
	"azure":                    "Azure",
	"azure-cognitive-services": "Azure",
	"cloudflare-ai-gateway":    "OpenAICompatible",
	"google":                   "Gemini",
	"google-vertex":            "VertexAI",
	"google-vertex-anthropic":  "VertexAI",
	"openai":                   "OpenAI",
}

var baseURLs = map[string]string{
	"aihubmix":              "https://aihubmix.com/v1",
	"cerebras":              "https://api.cerebras.ai/v1",
	"cloudflare-ai-gateway": "https://gateway.ai.cloudflare.com/v1/${CLOUDFLARE_ACCOUNT_ID}/${CLOUDFLARE_GATEWAY_ID}/compat",
	"cohere":                "https://api.cohere.ai/compatibility/v1",
	"deepinfra":             "https://api.deepinfra.com/v1/openai",
	"groq":                  "https://api.groq.com/openai/v1",
	"merge-gateway":         "https://api-gateway.merge.dev/v1/openai",
	"mistral":               "https://api.mistral.ai/v1",
	"perplexity":            "https://api.perplexity.ai",
	"togetherai":            "https://api.together.xyz/v1",
	"v0":                    "https://api.v0.dev/v1",
	"venice":                "https://api.venice.ai/api/v1",
	"vercel":                "https://ai-gateway.vercel.sh/v1",
	"xai":                   "https://api.x.ai/v1",
}

func main() {
	resp, err := http.Get(catalogURL)
	if err != nil {
		log.Fatalf("fetch catalog: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		log.Fatalf("fetch catalog: %s", resp.Status)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		log.Fatalf("read catalog: %v", err)
	}
	providers := map[string]provider{}
	if err := json.Unmarshal(body, &providers); err != nil {
		log.Fatalf("decode catalog: %v", err)
	}
	if len(providers) != 159 {
		log.Fatalf("catalog has %d providers, want 159", len(providers))
	}

	entries := make([]entry, 0, len(providers))
	supported := 0
	for id, provider := range providers {
		if _, skip := excluded[id]; skip {
			continue
		}
		supported++
		kinds := runtimeKinds(id, provider)
		if len(kinds) == 0 {
			log.Fatalf("provider %q has no runtime kind", id)
		}
		baseURL := provider.API
		if baseURL == "" {
			baseURL = baseURLs[id]
		}
		var baseURLTemplate string
		if strings.Contains(baseURL, "${") {
			baseURLTemplate = baseURL
			baseURL = ""
		}
		for providerKind := range kinds {
			profile := entry{
				ProviderID:      id,
				Name:            provider.Name,
				Kind:            providerKind,
				BaseURL:         strings.TrimSuffix(baseURL, "/"),
				BaseURLTemplate: baseURLTemplate,
				Doc:             provider.Doc,
			}
			if providerKind == "OpenAICompatible" {
				profile.AuthHeader = "authorization"
				profile.AuthPrefix = "Bearer "
				profile.Formats = presetFormats[id]
			}
			if providerKind == "AnthropicCompatible" {
				profile.AuthHeader = "x-api-key"
			}
			if id == "cloudflare-ai-gateway" {
				profile.AuthHeader = "cf-aig-authorization"
				profile.AuthPrefix = "Bearer "
			}
			entries = append(entries, profile)
		}
		if id == "openai" {
			entries = append(entries, entry{
				ProviderID: id,
				Name:       "OpenAI Codex",
				Kind:       "OpenAICodex",
				Doc:        provider.Doc,
			})
		}
	}
	if supported != 156 {
		log.Fatalf("catalog has %d supported providers, want 156", supported)
	}
	for id := range presetFormats {
		cataloged := slices.ContainsFunc(entries, func(entry entry) bool {
			return entry.ProviderID == id && entry.Formats != nil
		})
		if !cataloged {
			log.Fatalf("preset provider %q has no OpenAI-compatible catalog entry", id)
		}
	}
	slices.SortFunc(entries, func(a, b entry) int {
		if order := strings.Compare(a.Name, b.Name); order != 0 {
			return order
		}
		if order := strings.Compare(a.ProviderID, b.ProviderID); order != 0 {
			return order
		}
		return strings.Compare(a.Kind, b.Kind)
	})

	var output strings.Builder
	output.WriteString("// Code generated by hack/inference/generate_providers.go; DO NOT EDIT.\n\n")
	output.WriteString("package inference\n\n")
	output.WriteString("import (\n")
	output.WriteString("\tagentgatewayv1alpha1 \"github.com/agentgateway/agentgateway/controller/api/v1alpha1/agentgateway\"\n\n")
	output.WriteString("\tagentzv1alpha1 \"github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1\"\n)\n\n")
	output.WriteString("const catalogCommit = ")
	output.WriteString(strconv.Quote(opencodeCommit))
	output.WriteString("\n\nvar catalogEntries = []CatalogEntry{\n")
	for _, entry := range entries {
		fmt.Fprintf(&output, entryFormat,
			entry.ProviderID,
			entry.Name,
			entry.Kind,
			entry.BaseURL,
			entry.BaseURLTemplate,
			entry.AuthHeader,
			entry.AuthPrefix,
			entry.Doc,
		)
		if entry.Formats != nil {
			output.WriteString("\t\tFormats: []agentgatewayv1alpha1.ProviderFormatConfig{\n")
			for _, providerFormat := range entry.Formats {
				fmt.Fprintf(&output, "\t\t\t{Type: agentgatewayv1alpha1.ProviderFormat%s", providerFormat.Type)
				if providerFormat.Path != "" {
					fmt.Fprintf(&output, ", Path: %q", providerFormat.Path)
				}
				output.WriteString("},\n")
			}
			output.WriteString("\t\t},\n")
		}
		output.WriteString("\t},\n")
	}
	output.WriteString("}\n\nvar catalogNPMKinds = map[string]agentzv1alpha1.InferenceProviderKind{\n")
	npms := slices.Sorted(maps.Keys(npmKinds))
	for _, npm := range npms {
		fmt.Fprintf(&output, "\t%q: agentzv1alpha1.InferenceProviderKind%s,\n", npm, npmKinds[npm])
	}
	output.WriteString("}\n\nvar catalogProviderKinds = map[string]agentzv1alpha1.InferenceProviderKind{\n")
	ids := slices.Sorted(maps.Keys(providerKinds))
	for _, id := range ids {
		fmt.Fprintf(&output, "\t%q: agentzv1alpha1.InferenceProviderKind%s,\n", id, providerKinds[id])
	}
	output.WriteString("}\n")

	formatted, err := format.Source([]byte(output.String()))
	if err != nil {
		log.Fatalf("format catalog: %v", err)
	}
	if err := os.WriteFile(catalogOutput, formatted, 0o644); err != nil {
		log.Fatalf("write catalog: %v", err)
	}
}

// runtimeKinds returns the provider's pinned kind, or the kinds of the npm
// packages its models use.
func runtimeKinds(id string, provider provider) map[string]struct{} {
	if forced := providerKinds[id]; forced != "" {
		return map[string]struct{}{forced: {}}
	}
	kinds := map[string]struct{}{}
	for _, model := range provider.Models {
		npm := provider.NPM
		if model.Provider != nil && model.Provider.NPM != "" {
			npm = model.Provider.NPM
		}
		kind, ok := npmKinds[npm]
		if !ok {
			log.Fatalf("provider %q uses unsupported npm package %q", id, npm)
		}
		kinds[kind] = struct{}{}
	}
	return kinds
}
