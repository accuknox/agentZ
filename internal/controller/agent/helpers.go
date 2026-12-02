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
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"

	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/mcp"
	"github.com/accuknox/agentz/internal/skill"
	"github.com/accuknox/agentz/internal/tool"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

const (
	opencodeConfigKey           = "opencode.json"
	immutableSkillsManifestKey  = "immutable-skills.json"
	toolsManifestKey            = "tools.json"
	configVolume                = "config"
	opencodeConfigDir           = "/etc/agentz/opencode"
	opencodePhilosophyKey       = "philosophy.md"
	opencodeUnslopKey           = "unslop.md"
	opencodeInstructionKey      = "instruction.md"
	opencodePhilosophyPath      = opencodeConfigDir + "/" + opencodePhilosophyKey
	opencodeUnslopPath          = opencodeConfigDir + "/" + opencodeUnslopKey
	opencodeInstructionPath     = opencodeConfigDir + "/" + opencodeInstructionKey
	nixAgentVolume              = "nix-agent"
	nixRuntimeStoreVolume       = "nix-runtime-store"
	nixAgentMount               = "/mnt/nix"
	nixRuntimeStoreMount        = "/nix/store"
	nixRuntimeStageMount        = "/runtime-nix-store"
	nixStoreSubPath             = "nix"
	homeStoreSubPath            = "home"
	immutableSkillsSubPath      = "immutable-skills"
	nixVolumeRootMount          = "/pvc"
	nixLinkVolume               = "nix-link"
	nixLinkMount                = "/tmp/nix-link"
	nixLinkStage                = "/tmp/nix-link"
	nixInitImage                = "public.ecr.aws/k9v9d5v2/agentz/init:latest"
	homeInitName                = "home-init"
	agentRuntimeUID             = int64(1000)
	agentRuntimeGID             = int64(1000)
	nixPkgEnv                   = "NIX_PACKAGES"
	packageJobNameSuffix        = "-packages"
	packageJobHashAnnotation    = "agentz.accuknox.com/package-job-hash"
	packageJobRootVolume        = "nix-agent-root"
	packageJobSharedVolume      = "nix-shared"
	sinjectorNameSuffix         = "-sinjector"
	sinjectorCAVolume           = "sinjector-ca"
	sinjectorCAMountPath        = "/etc/agentz/sinjector-ca"
	sinjectorFinalizer          = "agentz.accuknox.com/sinjector"
	gatewayRoleNameSuffix       = "-gateway"
	gatewayTokenVolume          = "gateway-token"
	gatewayTokenMountPath       = "/var/run/secrets/agentz/gateway"
	gatewayTokenPath            = gatewayTokenMountPath + "/token"
	egressPolicySuffix          = "-egress"
	opencodeConfigSchema        = "https://opencode.ai/config.json"
	agentHomeDir                = "/home/agentz"
	opencodeImmutableSkillsPath = "/var/lib/agentz/skills/immutable"
	immutableSkillsBucketVolume = "immutable-skills-bucket"
	immutableSkillsSecretMount  = "/var/run/secrets/agentz/immutable-skills-bucket"
	immutableSkillsInitName     = "immutable-skills-init"
	filesystemContainerName     = "filesystem"
	filesystemTempVolume        = "filesystem-tmp"
	filesystemPort              = int32(4097)
)

// OpenCode's service config holds the server password. Agent images set
// XDG_CONFIG_HOME=/etc, so `opencode serve --service` reads it from
// opencodeServicePath; mounting it there keeps older images working.
const (
	opencodeServiceKey    = "service.json"
	opencodeServiceVolume = "opencode-service"
	opencodeServicePath   = "/etc/opencode/service.json"
)

var (
	errImageEmpty       = errors.New("agent image must not be empty")
	errPackageJobFailed = errors.New("package job failed")
)

// RuntimeConfig configures controller-side launch defaults.
type RuntimeConfig struct {
	BrowserImage                     string
	BrowserSeccompProfile            string
	AgentDefaultImage                string
	GatewayURL                       string
	SharedNixPVC                     string
	NixCacheEndpoint                 string
	AgentInitImage                   string
	OpenBaoAddr                      string
	OpenBaoSecretMountPath           string
	ControllerImage                  string
	SinjectorCASecretName            string
	SinjectorCASecretCertKey         string
	SinjectorCASecretKeyKey          string
	SinjectorCASecretBundleKey       string
	SinjectorCACertPath              string
	SinjectorCAKeyPath               string
	AgentCABundlePath                string
	OpenBaoK8sAuthMountPath          string
	SinjectorOpenBaoK8sAuthTokenPath string
	GatewayTokenAudience             string
	SkillStore                       skill.Config
}

func selectorLabels(agt *agentzv1alpha1.Agent) map[string]string {
	return map[string]string{
		"app.kubernetes.io/name":      "agentz-agent",
		"app.kubernetes.io/instance":  agt.Name,
		"agentz.accuknox.com/agent":   agt.Name,
		"agentz.accuknox.com/managed": "true",
	}
}

func packageJobLabels(agt *agentzv1alpha1.Agent) map[string]string {
	labels := make(map[string]string, len(agt.Labels)+4)
	maps.Copy(labels, agt.Labels)
	labels["app.kubernetes.io/name"] = "agentz-agent-packages"
	labels["app.kubernetes.io/instance"] = agt.Name
	labels[agentzv1alpha1.AgentPackageJobLabel] = agt.Name
	labels["agentz.accuknox.com/managed"] = "true"
	return labels
}

func packageJobName(agt *agentzv1alpha1.Agent) string {
	return agt.Name + packageJobNameSuffix
}

func sinjectorSelectorLabels(agt *agentzv1alpha1.Agent) map[string]string {
	return map[string]string{
		"app.kubernetes.io/name":        "agentz-sinjector",
		"app.kubernetes.io/instance":    agt.Name,
		"agentz.accuknox.com/sinjector": agt.Name,
		"agentz.accuknox.com/managed":   "true",
	}
}

func sinjectorLabels(agt *agentzv1alpha1.Agent) map[string]string {
	labels := make(map[string]string, len(agt.Labels)+4)
	maps.Copy(labels, agt.Labels)
	maps.Copy(labels, sinjectorSelectorLabels(agt))
	return labels
}

func sinjectorName(agt *agentzv1alpha1.Agent) string {
	return agt.Name + sinjectorNameSuffix
}

func openBaoSinjectorName(agt *agentzv1alpha1.Agent) string {
	name := "sinjector-" + agt.Namespace + "-" + agt.Name
	if len(name) <= 63 {
		return name
	}

	sum := sha256.Sum256([]byte(name))
	suffix := hex.EncodeToString(sum[:])[:10]
	limit := 63 - len("sinjector---") - len(suffix)
	agentLimit := min(len(agt.Name), limit/2)
	if agentLimit < 8 {
		agentLimit = min(len(agt.Name), 8)
	}
	namespaceLimit := limit - agentLimit
	if namespaceLimit < 8 {
		namespaceLimit = 8
		agentLimit = limit - namespaceLimit
	}

	namespace := strings.Trim(agt.Namespace[:min(len(agt.Namespace), namespaceLimit)], "-")
	agent := strings.Trim(agt.Name[:min(len(agt.Name), agentLimit)], "-")
	if namespace == "" {
		namespace = "tenant"
	}
	if agent == "" {
		agent = "agent"
	}
	return "sinjector-" + namespace + "-" + agent + "-" + suffix
}

func resourceLabels(agt *agentzv1alpha1.Agent) map[string]string {
	labels := make(map[string]string, len(agt.Labels)+4)
	maps.Copy(labels, agt.Labels)
	maps.Copy(labels, selectorLabels(agt))
	return labels
}

type opencodeInstructionFile struct {
	Path    string
	Content string
}

func renderOpencodeConfig(agt *agentzv1alpha1.Agent, envCfg sandboxConfig) ([]byte, []opencodeInstructionFile, error) {
	general := envCfg.WorkspaceType != agentzv1alpha1.WorkspaceTypeCoding
	var skills []gatewayapi.OpencodePermissionRule
	if !general {
		for _, name := range []string{"workflow-creator", "workflow-scheduler", "workflow-results", "dashboard-creator"} {
			skills = append(skills, deny("skill", name))
		}
	}
	agent := opencodeAgentFile{
		System:      "{file:" + opencodePhilosophyPath + "}\n\n{file:" + opencodeUnslopPath + "}",
		Permissions: skills,
	}
	// Uploaded scripts can mutate the sandbox. Keep them out of Plan even
	// though the global runtime policy permits their use during execution.
	plan := agent
	plan.Permissions = slices.Clone(skills)
	browserNames := tool.BrowserNames()
	legacyBrowserTools := make(map[string]bool)
	for _, t := range agt.Spec.Tools {
		plan.Permissions = append(plan.Permissions, deny(t.Name, "*"))
		if slices.Contains(browserNames, t.Name) {
			if agt.Spec.Browser.Enabled {
				return nil, nil, fmt.Errorf("rename uploaded tool %q before enabling browser use", t.Name)
			}
			legacyBrowserTools[t.Name] = true
		}
	}
	// Plan can observe and navigate. Editing pages, evaluating scripts and
	// answering dialogs require execution mode, as other mutation tools do.
	for _, name := range []string{"preview_act", "preview_evaluate", "preview_dialog"} {
		plan.Permissions = append(plan.Permissions, deny(name, "*"))
	}
	if !general {
		// The global allow rule overrides Plan's native restrictions; restore them.
		plan.Permissions = append(
			plan.Permissions,
			deny("edit", "*"),
			gatewayapi.OpencodePermissionRule{
				Action:   "edit",
				Resource: "~/.opencode/plan/*",
				Effect:   gatewayapi.Allow,
			},
			deny("subagent", "general"),
		)
	}
	cfg := opencodeConfigFile{
		Schema: opencodeConfigSchema,
		Agents: map[string]opencodeAgentFile{
			"build":   agent,
			"general": agent,
			"plan":    plan,
		},
		Permissions: []gatewayapi.OpencodePermissionRule{{Action: "*", Resource: "*", Effect: gatewayapi.Allow}},
		Model:       envCfg.Model,
		SmallModel:  envCfg.SmallModel,
		// Later skill sources win. OpenCode loads the bundled /etc/opencode/skills
		// and writable ~/.agents/skills itself, before these attached immutable skills.
		Skills:           []string{opencodeImmutableSkillsPath},
		Provider:         envCfg.Providers,
		EnabledProviders: slices.Sorted(maps.Keys(envCfg.Providers)),
	}
	instructionFiles, err := renderOpencodeInstructions(agt, envCfg.WorkspaceType)
	if err != nil {
		return nil, nil, err
	}
	if strings.TrimSpace(agt.Spec.Instruction) != "" {
		cfg.Instructions = []string{opencodeInstructionPath}
	}
	// Tools are on by default. Workflow runs enable their own tools per session.
	disabled := map[string]bool{
		"set_workflowrun_status":   true,
		"submit_steps":             true,
		"get_steps":                true,
		"wait_for_steps":           true,
		"artifact_get":             true,
		"artifact_put":             true,
		"cancel_steps":             true,
		"create_workflow":          !general,
		"create_workflow_schedule": !general,
		"list_workflow_schedules":  !general,
		"get_workflow":             !general,
		"list_workflows":           !general,
		"delete_workflows":         !general,
		"delete_workflow_schedule": !general,
		"update_workflow_schedule": !general,
		"create_dashboard":         !general,
		"get_dashboard":            !general,
		"list_dashboards":          !general,
		"delete_dashboard":         !general,
		"publish_dashboard_data":   !general,
		"memory":                   !general || !agt.Spec.Memory.Enabled,
		"journal":                  !general || !agt.Spec.Memory.Enabled,
	}
	for _, name := range browserNames {
		if !legacyBrowserTools[name] {
			disabled[name] = !agt.Spec.Browser.Enabled
		}
	}
	for _, name := range slices.Sorted(maps.Keys(disabled)) {
		if disabled[name] {
			cfg.Permissions = append(cfg.Permissions, deny(name, "*"))
		}
	}
	if envCfg.MCPURL != "" {
		cfg.MCP = map[string]opencodeMCPRemoteFile{
			mcp.OpenCodeGatewayToolsetName: {
				Type: "remote",
				URL:  envCfg.MCPURL,
			},
		}
	}
	var singleMCPConnectionName string
	if len(envCfg.MCPRefs) == 1 {
		singleMCPConnectionName = envCfg.MCPRefs[0].Name
	}
	ask := func(permissionID string) {
		cfg.Permissions = append(cfg.Permissions, gatewayapi.OpencodePermissionRule{
			Action:   mcp.OpenCodeGatewayToolsetName + "_" + permissionID,
			Resource: "*",
			Effect:   gatewayapi.Ask,
		})
	}
	for _, permissionID := range envCfg.MCPConsentPermissionIDs {
		ask(permissionID)
		if singleMCPConnectionName == "" {
			continue
		}
		aliasPermissionID, ok := strings.CutPrefix(permissionID, singleMCPConnectionName+"_")
		if ok && aliasPermissionID != "" {
			ask(aliasPermissionID)
		}
	}

	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return nil, nil, fmt.Errorf("marshal opencode json: %w", err)
	}
	return append(data, '\n'), instructionFiles, nil
}

func deny(action, resource string) gatewayapi.OpencodePermissionRule {
	return gatewayapi.OpencodePermissionRule{
		Action:   action,
		Resource: resource,
		Effect:   gatewayapi.Deny,
	}
}

// opencodeConfigFile uses OpenCode v2's native agent, permission and skill keys.
type opencodeConfigFile struct {
	Schema           string                              `json:"$schema"`
	Model            string                              `json:"model,omitempty"`
	SmallModel       string                              `json:"small_model,omitempty"`
	Agents           map[string]opencodeAgentFile        `json:"agents,omitempty"`
	Instructions     []string                            `json:"instructions,omitempty"`
	Skills           []string                            `json:"skills,omitempty"`
	Provider         map[string]*opencodeProviderFile    `json:"provider,omitempty"`
	EnabledProviders []string                            `json:"enabled_providers,omitempty"`
	MCP              map[string]opencodeMCPRemoteFile    `json:"mcp,omitempty"`
	Permissions      []gatewayapi.OpencodePermissionRule `json:"permissions,omitempty"`
}

type opencodeAgentFile struct {
	System      string                              `json:"system"`
	Permissions []gatewayapi.OpencodePermissionRule `json:"permissions,omitempty"`
}

type opencodeMCPRemoteFile struct {
	Type string `json:"type"`
	URL  string `json:"url"`
}

type opencodeProviderFile struct {
	Name    string                       `json:"name,omitempty"`
	NPM     string                       `json:"npm,omitempty"`
	Models  map[string]opencodeModelFile `json:"models,omitempty"`
	Options *opencodeProviderOptionsFile `json:"options,omitempty"`
}

type opencodeModelFile struct {
	ID          string                      `json:"id,omitempty"`
	Name        string                      `json:"name,omitempty"`
	Attachment  bool                        `json:"attachment"`
	Reasoning   bool                        `json:"reasoning"`
	Temperature bool                        `json:"temperature"`
	ToolCall    bool                        `json:"tool_call"`
	Limit       opencodeModelLimitFile      `json:"limit"`
	Modalities  opencodeModelModalitiesFile `json:"modalities"`
	Provider    *opencodeModelProviderFile  `json:"provider,omitempty"`
	Options     *opencodeModelOptionsFile   `json:"options,omitempty"`
}

type opencodeModelOptionsFile struct {
	ReasoningSummary string `json:"reasoningSummary,omitempty"`
}

type opencodeModelProviderFile struct {
	NPM string `json:"npm"`
	API string `json:"api"`
}

type opencodeModelLimitFile struct {
	Context int32  `json:"context"`
	Input   *int32 `json:"input,omitempty"`
	Output  int32  `json:"output"`
}

type opencodeModelModalitiesFile struct {
	Input  []agentzv1alpha1.InferenceModelModality `json:"input"`
	Output []agentzv1alpha1.InferenceModelModality `json:"output"`
}

type opencodeProviderOptionsFile struct {
	BaseURL string `json:"baseURL,omitempty"`
	APIKey  string `json:"apiKey,omitempty"`
}

type configHashInput struct {
	Config                  json.RawMessage            `json:"config"`
	Instructions            []string                   `json:"instructions"`
	Env                     []corev1.EnvVar            `json:"env"`
	Packages                []string                   `json:"packages"`
	MCPURL                  string                     `json:"mcpUrl"`
	MCPConsentPermissionIDs []string                   `json:"mcpConsentPermissionIds"`
	MCPRefs                 []mcpRefConfig             `json:"mcpRefs"`
	Skills                  []skill.ManifestSkill      `json:"skills"`
	Tools                   []agentzv1alpha1.AgentTool `json:"tools"`
	OpenAICodexProviderIDs  []string                   `json:"openAICodexProviderIds"`
	OpenAICodexPoolIDs      []string                   `json:"openAICodexPoolIds"`
}

type packageJobHashInput struct {
	Image            string                `json:"image"`
	NixCacheEndpoint string                `json:"nixCacheEndpoint"`
	S3Endpoint       string                `json:"s3Endpoint"`
	Region           string                `json:"region"`
	Bucket           string                `json:"bucket"`
	Packages         []string              `json:"packages"`
	Skills           []skill.ManifestSkill `json:"skills"`
}

func configHash(opencodeCfg []byte, instructionFiles []opencodeInstructionFile, env []corev1.EnvVar, envCfg sandboxConfig, tools []agentzv1alpha1.AgentTool) (string, error) {
	instructions := make([]string, 0, len(instructionFiles))
	for _, item := range instructionFiles {
		instructions = append(instructions, item.Path+"\n"+item.Content)
	}

	hashInput, err := json.Marshal(configHashInput{
		Config:                  opencodeCfg,
		Instructions:            instructions,
		Env:                     env,
		Packages:                envCfg.Packages,
		MCPURL:                  envCfg.MCPURL,
		MCPConsentPermissionIDs: envCfg.MCPConsentPermissionIDs,
		MCPRefs:                 envCfg.MCPRefs,
		Skills:                  envCfg.Skills,
		Tools:                   tools,
		OpenAICodexProviderIDs:  envCfg.OpenAICodexProviderIDs,
		OpenAICodexPoolIDs:      envCfg.OpenAICodexPoolIDs,
	})
	if err != nil {
		return "", fmt.Errorf("marshal agent config hash input: %w", err)
	}
	sum := sha256.Sum256(hashInput)
	return fmt.Sprintf("%x", sum), nil
}

func packageJobHash(image, nixCacheEndpoint string, store skill.Config, envCfg sandboxConfig) (string, error) {
	hashInput, err := json.Marshal(packageJobHashInput{
		Image:            strings.TrimSpace(image),
		NixCacheEndpoint: nixCacheEndpoint,
		S3Endpoint:       store.Endpoint,
		Region:           store.Region,
		Bucket:           store.Bucket,
		Packages:         envCfg.Packages,
		Skills:           envCfg.Skills,
	})
	if err != nil {
		return "", fmt.Errorf("marshal package job hash input: %w", err)
	}
	sum := sha256.Sum256(hashInput)
	return fmt.Sprintf("%x", sum), nil
}

func renderOpencodeInstructions(agt *agentzv1alpha1.Agent, workspaceType agentzv1alpha1.WorkspaceType) ([]opencodeInstructionFile, error) {
	var philosophy strings.Builder
	err := philosophyTemplate.Execute(
		&philosophy,
		philosophyData{
			AgentName: agt.Name,
			Coding:    workspaceType == agentzv1alpha1.WorkspaceTypeCoding,
		},
	)
	if err != nil {
		return nil, fmt.Errorf("render agent philosophy: %w", err)
	}

	files := []opencodeInstructionFile{
		{
			Path:    opencodePhilosophyPath,
			Content: strings.TrimSpace(philosophy.String()),
		},
		{
			Path:    opencodeUnslopPath,
			Content: strings.TrimSpace(agentUnslop),
		},
	}

	if instruction := strings.TrimSpace(agt.Spec.Instruction); instruction != "" {
		files = append(files, opencodeInstructionFile{
			Path:    opencodeInstructionPath,
			Content: instruction,
		})
	}

	return files, nil
}
