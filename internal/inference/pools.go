package inference

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/accuknox/agentz/internal/runtime/configuration"

	agentgatewayv1alpha1 "github.com/agentgateway/agentgateway/controller/api/v1alpha1/agentgateway"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/accuknox/agentz/internal/scope"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

const (
	// PoolLabel identifies resources owned by an InferencePool.
	PoolLabel = "agentz.accuknox.com/inference-pool"
	// PoolByProviderIndex indexes Pools by referenced provider ID.
	PoolByProviderIndex = "spec.members.provider"
	// SandboxByPoolIndex indexes Sandboxes by referenced Pool ID.
	SandboxByPoolIndex = "spec.inference.models.pool"
)

// PoolProviderSecretName returns the Pool-local credential projection name for
// an inherited Organisation provider.
func PoolProviderSecretName(pool, provider string) string {
	return pool + "-" + provider
}

// ResolvedPoolMember binds one Pool reference to its typed Provider and model.
type ResolvedPoolMember struct {
	Ref      agentzv1alpha1.InferencePoolMember
	Provider *agentzv1alpha1.InferenceProvider
	Model    agentzv1alpha1.InferenceModel
	API      agentzv1alpha1.InferenceModelAPI
	Protocol agentzv1alpha1.InferenceProtocol
	Section  gwv1.SectionName
}

// PoolDefinition contains the validated, derived Pool configuration consumed
// by reconciliation, gateway reads, and Agent configuration rendering.
type PoolDefinition struct {
	Contract agentzv1alpha1.InferencePoolContract
	Protocol agentzv1alpha1.InferenceProtocol
	Warnings []agentzv1alpha1.InferencePoolWarning
	Members  []ResolvedPoolMember
}

// ResolvePool validates references and derives the conservative Pool contract.
func ResolvePool(ctx context.Context, reader client.Reader, pool *agentzv1alpha1.InferencePool) (PoolDefinition, []Issue, error) {
	issues := []Issue{}
	if len(pool.Spec.Members) < 1 {
		return PoolDefinition{}, []Issue{{Field: "members", Message: "at least one member is required"}}, nil
	}
	if len(pool.Spec.Members) > 8 {
		return PoolDefinition{}, []Issue{{Field: "members", Message: "at most eight members are allowed"}}, nil
	}
	reader = scope.Snapshot(reader)
	resolved := make([]ResolvedPoolMember, 0, len(pool.Spec.Members))
	seen := make(map[agentzv1alpha1.InferencePoolMember]struct{}, len(pool.Spec.Members))
	providers := make(map[client.ObjectKey]*agentzv1alpha1.InferenceProvider, len(pool.Spec.Members))
	for i, ref := range pool.Spec.Members {
		field := fmt.Sprintf("members.%d", i)
		if ref.Provider == agentzv1alpha1.InferencePoolProvider {
			issues = append(issues, Issue{Field: field + ".provider", Message: "a pool cannot contain another pool"})
			continue
		}
		key, err := SelectedProviderKey(ctx, reader, pool.Namespace, agentzv1alpha1.InferenceModelRef(ref))
		if providerScopeUnavailable(err) {
			issues = append(issues, Issue{
				Field:   field + ".scope",
				Message: "scope is not available from the selected Pool scope",
			})
			continue
		}
		if err != nil {
			return PoolDefinition{}, nil, fmt.Errorf("resolve pool member %d scope: %w", i+1, err)
		}
		if _, exists := seen[ref]; exists {
			issues = append(issues, Issue{Field: field, Message: "scoped provider-model reference is duplicated"})
			continue
		}
		seen[ref] = struct{}{}

		provider := providers[key]
		if provider == nil {
			provider = &agentzv1alpha1.InferenceProvider{}
			err := reader.Get(ctx, key, provider)
			if apierrors.IsNotFound(err) {
				issues = append(issues, Issue{Field: field + ".provider", Message: "provider does not exist"})
				continue
			}
			if err != nil {
				return PoolDefinition{}, nil, fmt.Errorf("get inference provider %q: %w", ref.Provider, err)
			}
			if !configuration.Live(provider) {
				issues = append(issues, Issue{Field: field + ".provider", Message: "provider is not active"})
				continue
			}
			providers[key] = provider
		}

		if provider.Spec.Kind == agentzv1alpha1.InferenceProviderKindClaudeSubscription {
			issues = append(issues, Issue{
				Field:   field + ".provider",
				Message: "Claude subscriptions are only available to external Claude agents and cannot join pools",
			})
			continue
		}
		var model *agentzv1alpha1.InferenceModel
		for j := range provider.Spec.Models {
			if provider.Spec.Models[j].ID == ref.Model {
				model = &provider.Spec.Models[j]
				break
			}
		}
		if model == nil {
			issues = append(issues, Issue{Field: field + ".model", Message: "model is not enabled by provider"})
			continue
		}
		if !slices.Contains(model.Modalities.Input, agentzv1alpha1.InferenceModelModalityText) {
			issues = append(issues, Issue{Field: field + ".model", Message: "model must support text input"})
		}
		if !slices.Contains(model.Modalities.Output, agentzv1alpha1.InferenceModelModalityText) {
			issues = append(issues, Issue{Field: field + ".model", Message: "model must support text output"})
		}
		sum := sha256.Sum256([]byte(ref.Provider + "\x00" + ref.Model))
		section := fmt.Sprintf("p%d-%s-%s", i+1, ref.Provider, hex.EncodeToString(sum[:5]))
		resolved = append(resolved, ResolvedPoolMember{
			Ref:      ref,
			Provider: provider,
			Model:    *model,
			API:      ProviderAPI(provider.Spec.Kind, *model),
			Protocol: ProviderProtocol(provider.Spec.Kind, *model),
			Section:  gwv1.SectionName(section),
		})
	}
	if len(issues) > 0 || len(resolved) == 0 {
		return PoolDefinition{Members: resolved}, issues, nil
	}

	first := resolved[0]
	api := first.API
	unserved := slices.ContainsFunc(resolved, func(member ResolvedPoolMember) bool {
		return !member.serves(api)
	})
	if unserved {
		// AgentGateway translates Messages to every member API.
		api = agentzv1alpha1.InferenceModelAPIMessages
	}
	for i, member := range resolved {
		if !member.serves(api) {
			issues = append(issues, Issue{
				Field:   fmt.Sprintf("members.%d.model", i),
				Message: "These models cannot be used together. Choose a different model combination.",
			})
		}
	}
	if len(issues) > 0 {
		return PoolDefinition{Members: resolved}, issues, nil
	}
	contract := agentzv1alpha1.InferencePoolContract{
		API:          api,
		Capabilities: first.Model.Capabilities,
		Modalities: agentzv1alpha1.InferenceModelModalities{
			Input:  slices.Clone(first.Model.Modalities.Input),
			Output: slices.Clone(first.Model.Modalities.Output),
		},
		Limits: first.Model.Limits,
	}
	input := first.Model.Limits.Context
	if first.Model.Limits.Input != nil {
		input = *first.Model.Limits.Input
	}
	for _, member := range resolved[1:] {
		contract.Capabilities.Attachment = contract.Capabilities.Attachment && member.Model.Capabilities.Attachment
		contract.Capabilities.Reasoning = contract.Capabilities.Reasoning && member.Model.Capabilities.Reasoning
		contract.Capabilities.Temperature = contract.Capabilities.Temperature && member.Model.Capabilities.Temperature
		contract.Capabilities.ToolCall = contract.Capabilities.ToolCall && member.Model.Capabilities.ToolCall
		contract.Modalities.Input = modalityIntersection(contract.Modalities.Input, member.Model.Modalities.Input)
		contract.Modalities.Output = modalityIntersection(contract.Modalities.Output, member.Model.Modalities.Output)
		contract.Limits.Context = min(contract.Limits.Context, member.Model.Limits.Context)
		contract.Limits.Output = min(contract.Limits.Output, member.Model.Limits.Output)
		memberInput := member.Model.Limits.Context
		if member.Model.Limits.Input != nil {
			memberInput = *member.Model.Limits.Input
		}
		input = min(input, memberInput)
	}
	contract.Limits.Input = &input
	warnings := []agentzv1alpha1.InferencePoolWarning{}
	mixed := slices.ContainsFunc(resolved[1:], func(member ResolvedPoolMember) bool {
		return member.Protocol != first.Protocol
	})
	if mixed {
		warnings = append(warnings, agentzv1alpha1.InferencePoolWarning{
			Code:    agentzv1alpha1.InferencePoolWarningMixedProtocols,
			Message: "cross-family fallback may lose provider-specific fields, reasoning controls, structured-output details, and Anthropic cache annotations",
		})
	}
	return PoolDefinition{
		Contract: contract,
		Protocol: first.Protocol,
		Warnings: warnings,
		Members:  resolved,
	}, nil, nil
}

// serves reports whether the member can answer Pool requests in api. The Pool
// backend refuses operations any member does not serve.
func (m ResolvedPoolMember) serves(api agentzv1alpha1.InferenceModelAPI) bool {
	return SupportsPoolAPI(api, m.API) && slices.Contains(ProviderOperations(m.Provider.Spec), apiOperations[api])
}

var apiOperations = map[agentzv1alpha1.InferenceModelAPI]Operation{
	agentzv1alpha1.InferenceModelAPIChatCompletions: ChatCompletions,
	agentzv1alpha1.InferenceModelAPIResponses:       Responses,
	agentzv1alpha1.InferenceModelAPIMessages:        Messages,
}

// ProviderAPI returns the native request format used by a provider model.
func ProviderAPI(kind agentzv1alpha1.InferenceProviderKind, model agentzv1alpha1.InferenceModel) agentzv1alpha1.InferenceModelAPI {
	if model.API != nil {
		return *model.API
	}
	switch kind {
	case agentzv1alpha1.InferenceProviderKindOpenAI, agentzv1alpha1.InferenceProviderKindOpenAICodex:
		return agentzv1alpha1.InferenceModelAPIResponses
	case agentzv1alpha1.InferenceProviderKindClaudeSubscription, agentzv1alpha1.InferenceProviderKindAnthropic,
		agentzv1alpha1.InferenceProviderKindAnthropicCompatible:
		return agentzv1alpha1.InferenceModelAPIMessages
	default:
		return agentzv1alpha1.InferenceModelAPIChatCompletions
	}
}

// SupportsPoolAPI reports whether AgentGateway can translate the Pool request
// format to a member's native format.
func SupportsPoolAPI(poolAPI, memberAPI agentzv1alpha1.InferenceModelAPI) bool {
	if poolAPI == memberAPI {
		return true
	}
	switch poolAPI {
	case agentzv1alpha1.InferenceModelAPIChatCompletions:
		return memberAPI == agentzv1alpha1.InferenceModelAPIMessages
	case agentzv1alpha1.InferenceModelAPIResponses:
		return memberAPI == agentzv1alpha1.InferenceModelAPIChatCompletions
	case agentzv1alpha1.InferenceModelAPIMessages:
		return memberAPI == agentzv1alpha1.InferenceModelAPIChatCompletions ||
			memberAPI == agentzv1alpha1.InferenceModelAPIResponses
	default:
		return false
	}
}

// ProviderProtocol returns the request family used by a provider kind.
func ProviderProtocol(kind agentzv1alpha1.InferenceProviderKind, model agentzv1alpha1.InferenceModel) agentzv1alpha1.InferenceProtocol {
	if model.API != nil && *model.API == agentzv1alpha1.InferenceModelAPIMessages {
		return agentzv1alpha1.InferenceProtocolAnthropic
	}
	switch kind {
	case agentzv1alpha1.InferenceProviderKindClaudeSubscription, agentzv1alpha1.InferenceProviderKindAnthropic,
		agentzv1alpha1.InferenceProviderKindAnthropicCompatible:
		return agentzv1alpha1.InferenceProtocolAnthropic
	default:
		return agentzv1alpha1.InferenceProtocolOpenAI
	}
}

// RenderPoolBackend composes one ordered AgentGateway priority group per Pool
// member. Passive eviction changes only subsequent request selection.
func RenderPoolBackend(pool *agentzv1alpha1.InferencePool, definition PoolDefinition) (*agentgatewayv1alpha1.AgentgatewayBackend, error) {
	groups := make([]agentgatewayv1alpha1.PriorityGroup, 0, len(definition.Members))
	var operations []Operation
	for i, member := range definition.Members {
		provider := member.Provider
		memberOperations := ProviderOperations(provider.Spec)
		if i == 0 {
			operations = memberOperations
		}
		operations = slices.DeleteFunc(operations, func(operation Operation) bool {
			return !slices.Contains(memberOperations, operation)
		})
		if member.Ref.Scope == agentzv1alpha1.ResourceScopeOrganisation {
			provider = member.Provider.DeepCopy()
			provider.Name = PoolProviderSecretName(pool.Name, member.Provider.Name)
		}
		target, err := RenderProviderTarget(provider, member.Ref.Model)
		if err != nil {
			return nil, fmt.Errorf("render pool member %d: %w", i+1, err)
		}
		policies := &agentgatewayv1alpha1.BackendWithAI{
			BackendSimple:  target.Policies.BackendSimple,
			AI:             target.Policies.AI,
			Transformation: target.Policies.Transformation,
		}
		if pool.Spec.AutomaticFailover {
			policies.Health = &agentgatewayv1alpha1.Health{
				UnhealthyCondition: new("response == null || " + retryableResponse),
				Eviction: &agentgatewayv1alpha1.BackendEviction{
					Duration:            &agentgatewayv1alpha1.Duration{Duration: 60 * time.Second},
					ConsecutiveFailures: new(int32(1)),
					RestoreHealth:       new(int32(100)),
				},
			}
		}
		groups = append(groups, agentgatewayv1alpha1.PriorityGroup{
			Providers: []agentgatewayv1alpha1.NamedLLMProvider{
				{Name: member.Section, Policies: policies, LLMProvider: target.LLM},
			},
		})
	}
	// Each member parses typed routes itself, so a member could serve an
	// operation another member cannot. Refuse operations outside the
	// intersection before member selection, matching agentgateway's longest
	// route suffix so an allowed longer route is never refused.
	backendPolicies := &agentgatewayv1alpha1.BackendFull{
		AI: &agentgatewayv1alpha1.BackendAI{Routes: BackendRoutes(operations)},
	}
	var refusals []agentgatewayv1alpha1.CELExpression
	for _, operation := range slices.Sorted(maps.Keys(routes)) {
		if operation == Models || slices.Contains(operations, operation) {
			continue
		}
		refusal := fmt.Sprintf("!request.path.endsWith(%q)", operation)
		for _, longer := range operations {
			if strings.HasSuffix(string(longer), string(operation)) {
				refusal += fmt.Sprintf(" || request.path.endsWith(%q)", longer)
			}
		}
		refusals = append(refusals, agentgatewayv1alpha1.CELExpression(refusal))
	}
	if len(refusals) > 0 {
		backendPolicies.Authorization = &agentgatewayv1alpha1.Authorization{
			Action: agentgatewayv1alpha1.AuthorizationPolicyActionRequire,
			Policy: agentgatewayv1alpha1.AuthorizationPolicy{MatchExpressions: refusals},
		}
	}
	return &agentgatewayv1alpha1.AgentgatewayBackend{
		TypeMeta: metav1.TypeMeta{
			APIVersion: agentgatewayv1alpha1.GroupVersion.String(),
			Kind:       "AgentgatewayBackend",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name:      pool.Name,
			Namespace: pool.Namespace,
			Labels:    map[string]string{PoolLabel: pool.Name},
		},
		Spec: agentgatewayv1alpha1.AgentgatewayBackendSpec{
			AI:       &agentgatewayv1alpha1.AIBackend{PriorityGroups: groups},
			Policies: backendPolicies,
		},
	}, nil
}

// IndexPools registers Pool/provider and Sandbox/Pool reference indexes.
func IndexPools(ctx context.Context, idx client.FieldIndexer) error {
	err := idx.IndexField(ctx, &agentzv1alpha1.InferencePool{}, PoolByProviderIndex, func(obj client.Object) []string {
		pool := obj.(*agentzv1alpha1.InferencePool)
		providers := make([]string, 0, len(pool.Spec.Members))
		for _, member := range pool.Spec.Members {
			providers = append(providers, member.Provider)
		}
		slices.Sort(providers)
		return slices.Compact(providers)
	})
	if err != nil {
		return fmt.Errorf("index pools by inference provider: %w", err)
	}
	return idx.IndexField(ctx, &agentzv1alpha1.Sandbox{}, SandboxByPoolIndex, func(obj client.Object) []string {
		sandbox := obj.(*agentzv1alpha1.Sandbox)
		pools := []string{}
		for _, model := range sandbox.Spec.Inference.Models {
			if model.Provider == agentzv1alpha1.InferencePoolProvider {
				pools = append(pools, model.Model)
			}
		}
		slices.Sort(pools)
		return slices.Compact(pools)
	})
}

func modalityIntersection(current, member []agentzv1alpha1.InferenceModelModality) []agentzv1alpha1.InferenceModelModality {
	intersection := make([]agentzv1alpha1.InferenceModelModality, 0, len(current))
	for _, modality := range current {
		if slices.Contains(member, modality) {
			intersection = append(intersection, modality)
		}
	}
	return intersection
}
