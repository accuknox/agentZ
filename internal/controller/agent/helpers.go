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

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"

	"github.com/accuknox/agentz/internal/mcp"
	"github.com/accuknox/agentz/internal/resources"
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
	opencodeWritableSkillsPath  = agentHomeDir + "/.agents/skills"
	opencodeBundledSkillsPath   = "/etc/opencode/skills/core"
	immutableSkillsBucketVolume = "immutable-skills-bucket"
	immutableSkillsSecretMount  = "/var/run/secrets/agentz/immutable-skills-bucket"
	immutableSkillsInitName     = "immutable-skills-init"
	filesystemContainerName     = "filesystem"
	filesystemTempVolume        = "filesystem-tmp"
	filesystemPort              = int32(4097)
)

var (
	errImageEmpty       = errors.New("agent image must not be empty")
	errPackageJobFailed = errors.New("package job failed")
	errPodCreateFailed  = errors.New("cannot create pods")
)

// podCreateFailure reports the ReplicaFailure dep has observed. A missing or
// rejected PriorityClass surfaces only here, as a pod create the API server
// refuses.
func podCreateFailure(dep *appsv1.Deployment) error {
	if dep.Status.ObservedGeneration != dep.Generation {
		return nil
	}
	for _, c := range dep.Status.Conditions {
		if c.Type == appsv1.DeploymentReplicaFailure && c.Status == corev1.ConditionTrue {
			class := dep.Spec.Template.Spec.PriorityClassName
			return fmt.Errorf("%w: deployment %s, priorityClassName %q: %s", errPodCreateFailed, dep.Name, class, c.Message)
		}
	}
	return nil
}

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
	TenantPods                       resources.TenantPods
	Tiers                            resources.Tiers
}

const (
	agentPodName     = "agentz-agent"
	agentLabel       = "agentz.accuknox.com/agent"
	sinjectorPodName = "agentz-sinjector"
	sinjectorLabel   = "agentz.accuknox.com/sinjector"
)

func selectorLabels(agt *agentzv1alpha1.Agent) map[string]string {
	return map[string]string{
		"app.kubernetes.io/name":      agentPodName,
		"app.kubernetes.io/instance":  agt.Name,
		agentLabel:                    agt.Name,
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
		"app.kubernetes.io/name":      sinjectorPodName,
		"app.kubernetes.io/instance":  agt.Name,
		sinjectorLabel:                agt.Name,
		"agentz.accuknox.com/managed": "true",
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
	agent := opencodeAgentFile{
		Prompt: "{file:" + opencodePhilosophyPath + "}\n\n{file:" + opencodeUnslopPath + "}",
		Permission: map[string]map[string]opencodePermissionRule{
			"skill": {
				"customize-opencode": "deny",
			},
		},
	}
	if !general {
		agent.Permission["skill"]["workflow-creator"] = "deny"
		agent.Permission["skill"]["workflow-scheduler"] = "deny"
		agent.Permission["skill"]["workflow-results"] = "deny"
		agent.Permission["skill"]["dashboard-creator"] = "deny"
	}
	cfg := opencodeConfigFile{
		Schema: opencodeConfigSchema,
		Agent: map[string]opencodeAgentFile{
			"build":   agent,
			"general": agent,
			"plan":    agent,
		},
		Permission: map[string]opencodePermissionRule{
			"*": "allow",
		},
	}
	// Uploaded scripts can mutate the sandbox. Keep them out of Plan even
	// though the global runtime policy permits their use during execution.
	plan := agent
	plan.Permission = maps.Clone(agent.Permission)
	browserNames := tool.BrowserNames()
	legacyBrowserTools := make(map[string]bool)
	for _, t := range agt.Spec.Tools {
		plan.Permission[t.Name] = map[string]opencodePermissionRule{"*": "deny"}
		if slices.Contains(browserNames, t.Name) {
			if agt.Spec.Browser.Enabled {
				return nil, nil, fmt.Errorf("rename uploaded tool %q before enabling browser use", t.Name)
			}
			legacyBrowserTools[t.Name] = true
		}
	}
	if !general {
		// Restore Plan's native restrictions while allowing its document in
		// the Git worktree. Agent rules follow the global allow rule.
		plan.Permission["edit"] = map[string]opencodePermissionRule{
			"*":                    "deny",
			".opencode/plans/*.md": "allow",
		}
		plan.Permission["task"] = map[string]opencodePermissionRule{
			"general": "deny",
		}
	}
	cfg.Agent["plan"] = plan
	cfg.Model = envCfg.Model
	cfg.SmallModel = envCfg.SmallModel
	instructionFiles, err := renderOpencodeInstructions(agt, envCfg.WorkspaceType)
	if err != nil {
		return nil, nil, err
	}
	if strings.TrimSpace(agt.Spec.Instruction) != "" {
		cfg.Instructions = []string{opencodeInstructionPath}
	}
	cfg.Skills = &opencodeSkillsFile{
		Paths: []string{
			opencodeBundledSkillsPath,
			opencodeImmutableSkillsPath,
			opencodeWritableSkillsPath,
		},
	}
	cfg.Provider = envCfg.Providers
	cfg.EnabledProviders = make([]string, 0, len(envCfg.Providers))
	for provider := range envCfg.Providers {
		cfg.EnabledProviders = append(cfg.EnabledProviders, provider)
	}
	slices.Sort(cfg.EnabledProviders)
	cfg.Tools = map[string]bool{
		"report_progress":          true,
		"create_workflow":          general,
		"create_workflow_schedule": general,
		"list_workflow_schedules":  general,
		"get_workflow":             general,
		"list_workflows":           general,
		"delete_workflows":         general,
		"delete_workflow_schedule": general,
		"set_workflowrun_status":   false,
		"update_workflow_schedule": general,
		"create_dashboard":         general,
		"get_dashboard":            general,
		"list_dashboards":          general,
		"delete_dashboard":         general,
		"publish_dashboard_data":   general,
		"skill":                    true,
		"list_skills":              true,
		"memory":                   general && agt.Spec.Memory.Enabled,
		"journal":                  general && agt.Spec.Memory.Enabled,
	}

	for _, name := range browserNames {
		if !legacyBrowserTools[name] {
			cfg.Tools[name] = agt.Spec.Browser.Enabled
		}
	}
	// Plan can observe and navigate. Editing pages, evaluating scripts and
	// answering dialogs require execution mode, as other mutation tools do.
	for _, name := range []string{"preview_act", "preview_evaluate", "preview_dialog"} {
		plan.Permission[name] = map[string]opencodePermissionRule{"*": "deny"}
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
	for _, permissionID := range envCfg.MCPConsentPermissionIDs {
		cfg.Permission[mcp.OpenCodeGatewayToolsetName+"_"+permissionID] = "ask"
		if singleMCPConnectionName == "" {
			continue
		}
		aliasPermissionID, ok := strings.CutPrefix(
			permissionID,
			singleMCPConnectionName+"_",
		)
		if ok && aliasPermissionID != "" {
			cfg.Permission[mcp.OpenCodeGatewayToolsetName+"_"+aliasPermissionID] = "ask"
		}
	}

	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return nil, nil, fmt.Errorf("marshal opencode json: %w", err)
	}
	return append(data, '\n'), instructionFiles, nil
}

type opencodeConfigFile struct {
	Schema           string                            `json:"$schema"`
	Model            string                            `json:"model,omitempty"`
	SmallModel       string                            `json:"small_model,omitempty"`
	Agent            map[string]opencodeAgentFile      `json:"agent,omitempty"`
	Instructions     []string                          `json:"instructions,omitempty"`
	Skills           *opencodeSkillsFile               `json:"skills,omitempty"`
	Provider         map[string]*opencodeProviderFile  `json:"provider,omitempty"`
	EnabledProviders []string                          `json:"enabled_providers,omitempty"`
	MCP              map[string]opencodeMCPRemoteFile  `json:"mcp,omitempty"`
	Permission       map[string]opencodePermissionRule `json:"permission,omitempty"`
	Tools            map[string]bool                   `json:"tools,omitempty"`
}

type opencodeAgentFile struct {
	Prompt     string                                       `json:"prompt"`
	Permission map[string]map[string]opencodePermissionRule `json:"permission"`
}

type opencodeSkillsFile struct {
	Paths []string `json:"paths,omitempty"`
	URLs  []string `json:"urls,omitempty"`
}

type opencodePermissionRule string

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
	// Placement is omitted when empty so Tenants without one keep their hash.
	Placement agentzv1alpha1.Placement `json:"placement,omitzero"`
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

func packageJobHash(image, nixCacheEndpoint string, store skill.Config, envCfg sandboxConfig, placement agentzv1alpha1.Placement) (string, error) {
	hashInput, err := json.Marshal(packageJobHashInput{
		Image:            strings.TrimSpace(image),
		NixCacheEndpoint: nixCacheEndpoint,
		S3Endpoint:       store.Endpoint,
		Region:           store.Region,
		Bucket:           store.Bucket,
		Packages:         envCfg.Packages,
		Skills:           envCfg.Skills,
		Placement:        placement,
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
