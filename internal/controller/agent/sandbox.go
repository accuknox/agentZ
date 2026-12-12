/*
Copyright 2026 AccuKnox Inc.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package agent

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/accuknox/agentz/internal/inference"
	"github.com/accuknox/agentz/internal/mcp"
	"github.com/accuknox/agentz/internal/scope"
	skillpkg "github.com/accuknox/agentz/internal/skill"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

type sandboxConfig struct {
	WorkspaceType agentzv1alpha1.WorkspaceType
	// Environment is the Sandbox's environment image, set only while its
	// EnvironmentReady condition is true.
	Environment             string
	EnvironmentReady        *metav1.Condition
	AllowedHosts            []string
	Model                   string
	SmallModel              string
	AttachmentModel         string
	Providers               map[string]*opencodeProviderFile
	OpenAICodexProviderIDs  []string
	OpenAICodexPoolIDs      []string
	InferenceURL            string
	MCPURL                  string
	SandboxNamespace        string
	MCPConsentPermissionIDs []string
	MCPRefs                 []mcpRefConfig
	Skills                  []skillpkg.ManifestSkill
}

type mcpRefConfig struct {
	Name  string
	Tools []mcpToolConfig
}

type mcpToolConfig struct {
	Name           string
	RequireConsent bool
}

func (r *Reconciler) resolveSandbox(ctx context.Context, agt *agentzv1alpha1.Agent) (sandboxConfig, error) {
	cfg := sandboxConfig{
		AllowedHosts:            []string{},
		Providers:               map[string]*opencodeProviderFile{},
		OpenAICodexProviderIDs:  []string{},
		OpenAICodexPoolIDs:      []string{},
		MCPConsentPermissionIDs: []string{},
		MCPRefs:                 []mcpRefConfig{},
		Skills:                  []skillpkg.ManifestSkill{},
	}
	var workspace agentzv1alpha1.Workspace
	err := r.Get(ctx, client.ObjectKey{Name: agt.Namespace}, &workspace)
	if err != nil {
		return cfg, fmt.Errorf("get Agent Workspace: %w", err)
	}
	cfg.WorkspaceType = workspace.Spec.Type
	var skillKeys []types.NamespacedName
	addSkills := func(namespace string, refs []agentzv1alpha1.ResourceReference) error {
		for _, ref := range refs {
			if ref.Name == "" {
				continue
			}
			key, err := r.skillKey(ctx, namespace, ref)
			if err != nil {
				return fmt.Errorf("resolve skill %q scope: %w", ref.Name, err)
			}
			if !slices.Contains(skillKeys, key) {
				skillKeys = append(skillKeys, key)
			}
		}
		return nil
	}
	if err := addSkills(agt.Namespace, agt.Spec.Skills); err != nil {
		return sandboxConfig{}, err
	}

	sandbox, err := r.agentSandbox(ctx, agt)
	if err != nil {
		return sandboxConfig{}, err
	}
	sandboxNamespace := sandbox.Namespace
	if err := r.resolveModels(ctx, agt, sandbox, &cfg); err != nil {
		return sandboxConfig{}, err
	}
	if err := addSkills(sandbox.Namespace, sandbox.Spec.Skills); err != nil {
		return sandboxConfig{}, err
	}
	allowedHosts := make([]string, len(sandbox.Spec.AllowedHosts))
	copy(allowedHosts, sandbox.Spec.AllowedHosts)
	mcpConsentPermissionIDs := make([]string, 0, len(sandbox.Spec.MCPConnectionRefs))
	mcpRefs := make([]mcpRefConfig, 0, len(sandbox.Spec.MCPConnectionRefs))
	for _, ref := range sandbox.Spec.MCPConnectionRefs {
		tools := make([]mcpToolConfig, 0, len(ref.Tools))
		for _, tool := range ref.Tools {
			tools = append(tools, mcpToolConfig{
				Name:           tool.Name,
				RequireConsent: tool.RequireConsent,
			})
			if !tool.RequireConsent {
				continue
			}
			mcpConsentPermissionIDs = append(mcpConsentPermissionIDs, ref.Name+"_"+tool.Name)
		}
		mcpRefs = append(mcpRefs, mcpRefConfig{
			Name:  ref.Name,
			Tools: tools,
		})
	}
	slices.Sort(mcpConsentPermissionIDs)
	skills, err := r.resolveImmutableSkills(ctx, skillKeys)
	if err != nil {
		return sandboxConfig{}, err
	}
	cfg.EnvironmentReady = apimeta.FindStatusCondition(sandbox.Status.Conditions, agentzv1alpha1.SandboxConditionEnvironmentReady)
	if cfg.EnvironmentReady != nil && cfg.EnvironmentReady.Status == metav1.ConditionTrue {
		cfg.Environment = sandbox.Status.Environment.Image
	}
	cfg.AllowedHosts = allowedHosts
	cfg.MCPURL = r.sandboxMCPURL(ctx, agt, sandbox)
	cfg.SandboxNamespace = sandboxNamespace
	cfg.MCPConsentPermissionIDs = mcpConsentPermissionIDs
	cfg.MCPRefs = mcpRefs
	cfg.Skills = skills
	return cfg, nil
}

func (r *Reconciler) resolveModels(ctx context.Context, agt *agentzv1alpha1.Agent, sandbox *agentzv1alpha1.Sandbox, cfg *sandboxConfig) error {
	sandboxNamespace := sandbox.Namespace
	cfg.InferenceURL = "http://" + inference.GatewayName + "." + sandboxNamespace + ".svc.cluster.local"
	providers := make(map[string]*agentzv1alpha1.InferenceProvider)
	for _, modelRef := range sandbox.Spec.Inference.Models {
		modelNamespace, err := scope.Namespace(ctx, r.Client, sandboxNamespace, modelRef.Scope)
		if err != nil {
			return fmt.Errorf("resolve inference model scope: %w", err)
		}
		if modelRef.Provider == agentzv1alpha1.InferencePoolProvider {
			if err := r.resolvePool(ctx, agt, sandbox.Name, modelNamespace, modelRef, cfg); err != nil {
				return err
			}
			continue
		}
		modelNamespace, err = scope.SelectedNamespace(ctx, r.Client, sandboxNamespace, scope.Selection{
			Scope: modelRef.Scope,
			Kind:  agentzv1alpha1.OrganizationResourceKindInferenceProvider,
			Name:  modelRef.Provider,
		})
		if err != nil {
			return fmt.Errorf("resolve inference provider scope: %w", err)
		}
		providerKey := modelNamespace + "/" + modelRef.Provider
		provider := providers[providerKey]
		if provider == nil {
			provider = &agentzv1alpha1.InferenceProvider{}
			key := types.NamespacedName{Name: modelRef.Provider, Namespace: modelNamespace}
			if err := r.Get(ctx, key, provider); err != nil {
				return fmt.Errorf("get inference provider %q: %w", modelRef.Provider, err)
			}
			providers[providerKey] = provider
			if provider.Spec.Kind == agentzv1alpha1.InferenceProviderKindOpenAICodex {
				cfg.OpenAICodexProviderIDs = append(cfg.OpenAICodexProviderIDs, modelRef.Provider)
			}
			if provider.Spec.Kind == agentzv1alpha1.InferenceProviderKindClaudeSubscription {
				return errors.New("claude subscriptions are only available to external Claude agents")
			}
		}
		var selected *agentzv1alpha1.InferenceModel
		for i := range provider.Spec.Models {
			if provider.Spec.Models[i].ID == modelRef.Model {
				selected = &provider.Spec.Models[i]
				break
			}
		}
		if selected == nil {
			return fmt.Errorf("inference provider %q does not enable model %q", modelRef.Provider, modelRef.Model)
		}
		if !inference.ChatModel(*selected) {
			continue
		}
		if cfg.Providers[modelRef.Provider] == nil {
			path := inference.SandboxProviderPath(sandbox.Name, modelRef.Provider)
			path = inference.AgentRoutePath(agt.Namespace, agt.Name, path)
			npm := "@ai-sdk/openai-compatible"
			var apiKey string
			switch provider.Spec.Kind {
			case agentzv1alpha1.InferenceProviderKindOpenAI,
				agentzv1alpha1.InferenceProviderKindOpenAICodex:
				npm = "@ai-sdk/openai"
				apiKey = "inference-gateway"
			case agentzv1alpha1.InferenceProviderKindAnthropic,
				agentzv1alpha1.InferenceProviderKindAnthropicCompatible:
				npm = "@ai-sdk/anthropic"
				apiKey = "inference-gateway"
			}
			cfg.Providers[modelRef.Provider] = &opencodeProviderFile{
				Name:   provider.Spec.DisplayName,
				NPM:    npm,
				Models: map[string]opencodeModelFile{},
				Options: &opencodeProviderOptionsFile{
					APIKey:  apiKey,
					BaseURL: cfg.InferenceURL + path,
				},
			}
		}
		opencodeProvider := cfg.Providers[modelRef.Provider]
		opencodeProvider.Models[modelRef.Model] = opencodeModel(
			modelRef.Model, selected.DisplayName, opencodeProvider.NPM,
			selected.Capabilities, selected.Limits, selected.Modalities,
		)
	}
	slices.Sort(cfg.OpenAICodexProviderIDs)
	slices.Sort(cfg.OpenAICodexPoolIDs)
	cfg.OpenAICodexPoolIDs = slices.Compact(cfg.OpenAICodexPoolIDs)

	return cfg.selectModels(sandbox)
}

func (r *Reconciler) resolvePool(ctx context.Context, agt *agentzv1alpha1.Agent, sandboxName, modelNamespace string, modelRef agentzv1alpha1.InferenceModelRef, cfg *sandboxConfig) error {
	pool := &agentzv1alpha1.InferencePool{}
	key := types.NamespacedName{Name: modelRef.Model, Namespace: modelNamespace}
	if err := r.Get(ctx, key, pool); err != nil {
		return fmt.Errorf("get inference pool %q: %w", modelRef.Model, err)
	}
	if pool.Status.Contract == nil {
		return fmt.Errorf("inference pool %q contract is not ready", modelRef.Model)
	}

	provider := cfg.Providers[agentzv1alpha1.InferencePoolProvider]
	if provider == nil {
		provider = &opencodeProviderFile{
			Name:   "Pools",
			Models: map[string]opencodeModelFile{},
			Options: &opencodeProviderOptionsFile{
				APIKey: "inference-gateway",
			},
		}
		cfg.Providers[agentzv1alpha1.InferencePoolProvider] = provider
	}

	contract := pool.Status.Contract
	npm := "@ai-sdk/openai-compatible"
	switch contract.API {
	case agentzv1alpha1.InferenceModelAPIResponses:
		npm = "@ai-sdk/openai"
	case agentzv1alpha1.InferenceModelAPIMessages:
		npm = "@ai-sdk/anthropic"
	}
	path := inference.SandboxPoolPath(sandboxName, pool.Name)
	path = inference.AgentRoutePath(agt.Namespace, agt.Name, path)
	model := opencodeModel(pool.Name, pool.Spec.DisplayName, npm, contract.Capabilities, contract.Limits, contract.Modalities)
	model.Provider = &opencodeModelProviderFile{
		NPM: npm,
		API: cfg.InferenceURL + path,
	}
	provider.Models[pool.Name] = model
	for _, member := range pool.Spec.Members {
		memberNamespace, err := scope.SelectedNamespace(ctx, r.Client, pool.Namespace, scope.Selection{
			Scope: member.Scope,
			Kind:  agentzv1alpha1.OrganizationResourceKindInferenceProvider,
			Name:  member.Provider,
		})
		if err != nil {
			return fmt.Errorf("resolve inference pool %q provider scope: %w", pool.Name, err)
		}
		memberProvider := &agentzv1alpha1.InferenceProvider{}
		key := types.NamespacedName{Name: member.Provider, Namespace: memberNamespace}
		if err := r.Get(ctx, key, memberProvider); err != nil {
			return fmt.Errorf("get inference pool %q provider %q: %w", pool.Name, member.Provider, err)
		}
		if memberProvider.Spec.Kind == agentzv1alpha1.InferenceProviderKindOpenAICodex {
			cfg.OpenAICodexPoolIDs = append(cfg.OpenAICodexPoolIDs, modelRef.Provider+"/"+pool.Name)
		}
	}
	return nil
}

func (cfg *sandboxConfig) selectModels(sandbox *agentzv1alpha1.Sandbox) error {
	cfg.Model = sandbox.Spec.Inference.DefaultModel.Provider + "/" + sandbox.Spec.Inference.DefaultModel.Model
	if sandbox.Spec.Inference.SmallModel != nil {
		cfg.SmallModel = sandbox.Spec.Inference.SmallModel.Provider + "/" + sandbox.Spec.Inference.SmallModel.Model
	}
	attachmentModel := sandbox.Spec.Inference.AttachmentModel
	if attachmentModel == nil {
		attachmentModel = &sandbox.Spec.Inference.DefaultModel
	}
	var capable bool
	provider := cfg.Providers[attachmentModel.Provider]
	if provider != nil {
		model, ok := provider.Models[attachmentModel.Model]
		imageInput := slices.Contains(model.Modalities.Input, agentzv1alpha1.InferenceModelModalityImage)
		capable = ok && model.Attachment && imageInput
	}
	if capable {
		cfg.AttachmentModel = attachmentModel.Provider + "/" + attachmentModel.Model
	}
	if sandbox.Spec.Inference.AttachmentModel != nil && !capable {
		return fmt.Errorf(
			"attachment model %q does not support image input",
			attachmentModel.Provider+"/"+attachmentModel.Model,
		)
	}
	return nil
}

func (r *Reconciler) agentSandbox(ctx context.Context, agt *agentzv1alpha1.Agent) (*agentzv1alpha1.Sandbox, error) {
	ref := agt.Spec.SandboxRef
	namespace, err := scope.SelectedNamespace(ctx, r.Client, agt.Namespace, scope.Selection{
		Scope: ref.Scope,
		Kind:  agentzv1alpha1.OrganizationResourceKindSandbox,
		Name:  ref.Name,
	})
	if err != nil {
		return nil, fmt.Errorf("resolve sandbox scope: %w", err)
	}
	sandbox := &agentzv1alpha1.Sandbox{}
	if err := r.Get(ctx, types.NamespacedName{Name: ref.Name, Namespace: namespace}, sandbox); err != nil {
		return nil, fmt.Errorf("get sandbox %q: %w", ref.Name, err)
	}
	return sandbox, nil
}

func (r *Reconciler) skillKey(ctx context.Context, namespace string, ref agentzv1alpha1.ResourceReference) (types.NamespacedName, error) {
	ns, err := scope.SelectedNamespace(ctx, r.Client, namespace, scope.Selection{
		Scope: ref.Scope,
		Kind:  agentzv1alpha1.OrganizationResourceKindSkill,
		Name:  ref.Name,
	})
	return types.NamespacedName{Namespace: ns, Name: ref.Name}, err
}

func opencodeModel(
	id, name, npm string,
	capabilities agentzv1alpha1.InferenceModelCapabilities,
	limits agentzv1alpha1.InferenceModelLimits,
	modalities agentzv1alpha1.InferenceModelModalities,
) opencodeModelFile {
	model := opencodeModelFile{
		ID:          id,
		Name:        name,
		Attachment:  capabilities.Attachment,
		Reasoning:   capabilities.Reasoning,
		Temperature: capabilities.Temperature,
		ToolCall:    capabilities.ToolCall,
		Limit: opencodeModelLimitFile{
			Context: limits.Context,
			Input:   limits.Input,
			Output:  limits.Output,
		},
		Modalities: opencodeModelModalitiesFile{
			Input:  slices.Clone(modalities.Input),
			Output: slices.Clone(modalities.Output),
		},
	}
	// Responses reasoning is opaque unless summaries are explicitly requested.
	if capabilities.Reasoning && npm == "@ai-sdk/openai" {
		model.Options = &opencodeModelOptionsFile{ReasoningSummary: "auto"}
	}
	return model
}

func (r *Reconciler) resolveImmutableSkills(ctx context.Context, keys []types.NamespacedName) ([]skillpkg.ManifestSkill, error) {
	skills := make([]skillpkg.ManifestSkill, 0, len(keys))
	for _, key := range keys {
		skill := &agentzv1alpha1.Skill{}
		if err := r.Get(ctx, key, skill); err != nil {
			return nil, fmt.Errorf("get immutable skill %q: %w", key.Name, err)
		}
		skills = append(skills, skillpkg.ManifestSkill{
			Namespace:   skill.Namespace,
			Name:        skill.Name,
			Version:     skill.Spec.Version,
			StoragePath: skill.Spec.StoragePath,
		})
	}
	slices.SortFunc(skills, func(a, b skillpkg.ManifestSkill) int {
		return strings.Compare(a.Name, b.Name)
	})
	return skills, nil
}

func (r *Reconciler) sandboxMCPURL(ctx context.Context, agt *agentzv1alpha1.Agent, sandbox *agentzv1alpha1.Sandbox) string {
	conns, err := mcp.LoadConnections(ctx, r.Client, sandbox)
	if err != nil || len(conns) == 0 {
		return ""
	}
	return fmt.Sprintf(
		"http://%s.%s.svc.cluster.local%s",
		mcp.GatewayName,
		sandbox.Namespace,
		mcp.AgentRoutePath(sandbox.Name, agt.Namespace, agt.Name),
	)
}
