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
	"cmp"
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

	"github.com/accuknox/agentz/internal/controller/ctrlutil"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/mcp"
	"github.com/accuknox/agentz/internal/networkpolicy"
	"github.com/accuknox/agentz/internal/resources"
	"github.com/accuknox/agentz/internal/skill"
	"github.com/accuknox/agentz/internal/tool"
	"github.com/accuknox/agentz/internal/workflow"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

const (
	opencodeConfigKey           = "opencode.json"
	immutableSkillsManifestKey  = "immutable-skills.json"
	toolsManifestKey            = "tools.json"
	configVolume                = "config"
	opencodeConfigDir           = "/etc/agentz/opencode"
	opencodeSystemKey           = "system.md"
	opencodeJudgeKey            = "judge.md"
	opencodeInstructionKey      = "instruction.md"
	opencodeSystemPath          = opencodeConfigDir + "/" + opencodeSystemKey
	opencodeJudgePath           = opencodeConfigDir + "/" + opencodeJudgeKey
	agentClaimVolume            = "agent-claim"
	claimRootMount              = "/pvc"
	homeSubPath                 = "home"
	immutableSkillsSubPath      = "immutable-skills"
	homeInitName                = "home-init"
	agentRuntimeUID             = int64(1000)
	agentRuntimeGID             = int64(1000)
	skillsJobNameSuffix         = "-skills"
	skillsJobHashAnnotation     = "agentz.accuknox.com/skills-job-hash"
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
	filesystemContainerName     = "filesystem"
	filesystemTempVolume        = "filesystem-tmp"
	filesystemPort              = int32(4097)
)

// opencodeInstructionPath is a subPath mount of the config volume. OpenCode
// remembers each session's instruction files by resolved path, and a ConfigMap
// volume's files resolve into a directory named for each pod's mount, so every
// restart would tell resumed sessions their instructions changed.
const opencodeInstructionPath = "/etc/agentz/instructions/" + opencodeInstructionKey

// OpenCode reads its service config, which holds the server password, from
// $XDG_CONFIG_HOME/opencode. The environment provides /etc/opencode read-only,
// so the Agent moves XDG_CONFIG_HOME to a directory holding only this file.
const (
	opencodeServiceKey    = "service.json"
	opencodeServiceVolume = "opencode-service"
	opencodeConfigHome    = "/etc/agentz/xdg"
)

var errPodCreateFailed = errors.New("cannot create pods")

func agentSecurityContext(readOnlyRootFilesystem *bool) *corev1.SecurityContext {
	return ctrlutil.RestrictedContainer(readOnlyRootFilesystem, new(agentRuntimeUID), new(agentRuntimeGID))
}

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
	// Destinations decides which private hosts a Sandbox may name.
	Destinations          networkpolicy.Destinations
	BrowserImage          string
	BrowserSeccompProfile string
	AgentDefaultImage     string
	GatewayURL            string
	// TraceEndpoint receives the traces of Agents that set no endpoint of their own.
	TraceEndpoint           string
	OpenBaoAddr             string
	OpenBaoSecretMountPath  string
	ControllerImage         string
	SinjectorCASecretName   string
	OpenBaoK8sAuthMountPath string
	GatewayTokenAudience    string
	SkillStore              skill.Config
	TenantPods              resources.TenantPods
	Tiers                   resources.Tiers
	// ImagePullSecrets reference the Workspace's registry pull Secret copy.
	ImagePullSecrets []corev1.LocalObjectReference
}

// traceEndpoint is where the Agent exports traces, or empty when it exports none.
func (r *Reconciler) traceEndpoint(agt *agentzv1alpha1.Agent) string {
	if !agt.Spec.Telemetry.Enabled {
		return ""
	}
	return cmp.Or(agt.Spec.Telemetry.TraceEndpoint, r.Config.TraceEndpoint)
}

const sinjectorLabel = "agentz.accuknox.com/sinjector"

func selectorLabels(agt *agentzv1alpha1.Agent) map[string]string {
	return map[string]string{
		"app.kubernetes.io/name":      agentzv1alpha1.AgentAppName,
		"app.kubernetes.io/instance":  agt.Name,
		agentzv1alpha1.AgentLabel:     agt.Name,
		"agentz.accuknox.com/managed": "true",
	}
}

func skillsJobLabels(agt *agentzv1alpha1.Agent) map[string]string {
	labels := make(map[string]string, len(agt.Labels)+4)
	maps.Copy(labels, agt.Labels)
	labels["app.kubernetes.io/name"] = "agent-skills"
	labels["app.kubernetes.io/instance"] = agt.Name
	labels[agentzv1alpha1.AgentSkillsJobLabel] = agt.Name
	labels["agentz.accuknox.com/managed"] = "true"
	return labels
}

func sinjectorSelectorLabels(agt *agentzv1alpha1.Agent) map[string]string {
	return map[string]string{
		"app.kubernetes.io/name":      agentzv1alpha1.SinjectorAppName,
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

func sinjectorHost(agt *agentzv1alpha1.Agent) string {
	return sinjectorName(agt) + "." + agt.Namespace + ".svc.cluster.local"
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

func (envCfg sandboxConfig) openCodeConfig() opencodeConfigFile {
	cfg := opencodeConfigFile{
		Schema:      opencodeConfigSchema,
		Automations: false,
		Model:       envCfg.Model,
		SmallModel:  envCfg.SmallModel,
		// Later skill sources win. OpenCode loads the bundled /etc/opencode/skills
		// and writable ~/.agents/skills itself, before these attached immutable skills.
		Skills:           []string{opencodeImmutableSkillsPath},
		Provider:         envCfg.Providers,
		EnabledProviders: slices.Sorted(maps.Keys(envCfg.Providers)),
		Permissions: gatewayapi.OpencodePermissionRuleset{{
			Action:   "*",
			Resource: "*",
			Effect:   gatewayapi.Allow,
		}},
	}
	if envCfg.MCPURL != "" {
		cfg.MCP = map[string]opencodeMCPRemoteFile{
			mcp.OpenCodeGatewayToolsetName: {
				Type: "remote",
				URL:  envCfg.MCPURL,
			},
		}
	}
	return cfg
}

func renderOpencodeConfig(agt *agentzv1alpha1.Agent, envCfg sandboxConfig) ([]byte, []opencodeInstructionFile, error) {
	general := envCfg.WorkspaceType != agentzv1alpha1.WorkspaceTypeCoding
	// OpenCode bundles skills about developing OpenCode itself.
	hidden := []string{"opencode", "report"}
	if !general {
		hidden = append(hidden, skill.GeneralOnly()...)
	}
	skills := make(gatewayapi.OpencodePermissionRuleset, 0, len(hidden))
	for _, name := range hidden {
		skills = append(skills, deny("skill", name))
	}
	agent := opencodeAgentFile{
		System:      "{file:" + opencodeSystemPath + "}",
		Permissions: skills,
	}
	// Uploaded scripts can mutate the sandbox. Keep them out of Plan even
	// though the global runtime policy permits their use during execution.
	plan := agent
	plan.Permissions = slices.Clone(skills)
	browserNames := tool.BrowserNames()
	for _, t := range agt.Spec.Tools {
		if slices.Contains(browserNames, t.Name) {
			return nil, nil, fmt.Errorf("uploaded tool %q uses a reserved browser tool name", t.Name)
		}
		plan.Permissions = append(plan.Permissions, deny(t.Name, "*"))
	}
	for _, name := range tool.BrowserMutations() {
		plan.Permissions = append(plan.Permissions, deny(name, "*"))
	}
	if !general {
		// The global allow rule overrides Plan's native restrictions. Restore them.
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
	child := agent
	child.Permissions = slices.Clone(skills)
	stepReads := []string{"get_steps", "artifact_get"}
	for _, action := range stepReads {
		child.Permissions = append(child.Permissions, deny(action, "*"))
	}
	stepWrites := []string{"run_steps", "wait_steps", "artifact_put", "cancel_steps"}
	for _, action := range stepWrites {
		rule := deny(action, "*")
		plan.Permissions = append(plan.Permissions, rule)
		child.Permissions = append(child.Permissions, rule)
	}
	cfg := envCfg.openCodeConfig()
	cfg.Agents = map[string]opencodeAgentFile{"build": agent, "general": child, "plan": plan}
	if general {
		// keep the home catalog warmed by the startup probe.
		// Reloading an evicted location briefly serves empty catalogs.
		cfg.Experimental = map[string]bool{"location_idle_timeout": false}
		cfg.Agents[workflow.JudgeAgent] = opencodeAgentFile{
			System:      "{file:" + opencodeJudgePath + "}",
			Mode:        "primary",
			Hidden:      true,
			Permissions: gatewayapi.OpencodePermissionRuleset{deny("*", "*")},
		}
	}
	instructionFiles, err := renderOpencodeInstructions(agt, envCfg.WorkspaceType)
	if err != nil {
		return nil, nil, err
	}
	if strings.TrimSpace(agt.Spec.Instruction) != "" {
		cfg.Instructions = []string{opencodeInstructionPath}
	}
	// Only an executing WorkflowRun can update its procedure status.
	disabled := []string{"set_workflowrun_status"}
	if !general {
		disabled = append(disabled, stepReads...)
		disabled = append(disabled, stepWrites...)
		disabled = append(disabled,
			"create_workflow", "get_workflow", "list_workflows", "delete_workflows",
			"create_workflow_schedule", "list_workflow_schedules", "delete_workflow_schedule", "update_workflow_schedule",
			"list_workflow_runs", "get_workflow_run", "start_workflow_run", "cancel_workflow_run",
			"create_dashboard", "get_dashboard", "query_dashboard", "update_dashboard", "list_dashboards", "delete_dashboard",
			"publish_dashboard_data",
		)
	}
	if !general || !agt.Spec.Memory.Enabled {
		disabled = append(disabled, "memory", "journal")
	}
	if !agt.Spec.Browser.Enabled {
		disabled = append(disabled, browserNames...)
	}
	slices.Sort(disabled)
	for _, name := range disabled {
		cfg.Permissions = append(cfg.Permissions, deny(name, "*"))
	}
	consent := mcp.ConsentActions(envCfg.MCPRefs)
	if general {
		consent = append(consent, tool.DestructiveActions()...)
	}
	if agt.Spec.Browser.Enabled {
		consent = append(consent, tool.BrowserSubmit)
	}
	for _, action := range consent {
		cfg.Permissions = append(cfg.Permissions, gatewayapi.OpencodePermissionRule{
			Action:   action,
			Resource: "*",
			Effect:   gatewayapi.Ask,
		})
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
	Schema           string                               `json:"$schema"`
	Automations      bool                                 `json:"automations"`
	Experimental     map[string]bool                      `json:"experimental,omitempty"`
	Model            string                               `json:"model,omitempty"`
	SmallModel       string                               `json:"small_model,omitempty"`
	Agents           map[string]opencodeAgentFile         `json:"agents,omitempty"`
	Instructions     []string                             `json:"instructions,omitempty"`
	Skills           []string                             `json:"skills,omitempty"`
	Provider         map[string]*opencodeProviderFile     `json:"provider,omitempty"`
	EnabledProviders []string                             `json:"enabled_providers,omitempty"`
	MCP              map[string]opencodeMCPRemoteFile     `json:"mcp,omitempty"`
	Permissions      gatewayapi.OpencodePermissionRuleset `json:"permissions,omitempty"`
}

type opencodeAgentFile struct {
	System      string                               `json:"system"`
	Mode        string                               `json:"mode,omitempty"`
	Hidden      bool                                 `json:"hidden,omitempty"`
	Permissions gatewayapi.OpencodePermissionRuleset `json:"permissions,omitempty"`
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
	Config                 json.RawMessage                   `json:"config"`
	Instructions           []string                          `json:"instructions"`
	Env                    []corev1.EnvVar                   `json:"env"`
	MCPURL                 string                            `json:"mcpUrl"`
	MCPRefs                []agentzv1alpha1.MCPConnectionRef `json:"mcpRefs"`
	Skills                 []skill.ManifestSkill             `json:"skills"`
	Tools                  []agentzv1alpha1.AgentTool        `json:"tools"`
	OpenAICodexProviderIDs []string                          `json:"openAICodexProviderIds"`
	OpenAICodexPoolIDs     []string                          `json:"openAICodexPoolIds"`
}

type skillsJobHashInput struct {
	S3Endpoint string                   `json:"s3Endpoint"`
	Region     string                   `json:"region"`
	Bucket     string                   `json:"bucket"`
	Skills     []skill.ManifestSkill    `json:"skills"`
	Placement  agentzv1alpha1.Placement `json:"placement"`
}

func configHash(opencodeCfg []byte, instructionFiles []opencodeInstructionFile, env []corev1.EnvVar, envCfg sandboxConfig, tools []agentzv1alpha1.AgentTool) string {
	instructions := make([]string, 0, len(instructionFiles))
	for _, item := range instructionFiles {
		instructions = append(instructions, item.Path+"\n"+item.Content)
	}

	hashInput, _ := json.Marshal(configHashInput{
		Config:                 opencodeCfg,
		Instructions:           instructions,
		Env:                    env,
		MCPURL:                 envCfg.MCPURL,
		MCPRefs:                envCfg.MCPRefs,
		Skills:                 envCfg.Skills,
		Tools:                  tools,
		OpenAICodexProviderIDs: envCfg.OpenAICodexProviderIDs,
		OpenAICodexPoolIDs:     envCfg.OpenAICodexPoolIDs,
	})
	return fmt.Sprintf("%x", sha256.Sum256(hashInput))
}

func skillsJobHash(store skill.Config, skills []skill.ManifestSkill, placement agentzv1alpha1.Placement) string {
	hashInput, _ := json.Marshal(skillsJobHashInput{
		S3Endpoint: store.Endpoint,
		Region:     store.Region,
		Bucket:     store.Bucket,
		Skills:     skills,
		Placement:  placement,
	})
	return fmt.Sprintf("%x", sha256.Sum256(hashInput))
}

func renderOpencodeInstructions(agt *agentzv1alpha1.Agent, workspaceType agentzv1alpha1.WorkspaceType) ([]opencodeInstructionFile, error) {
	instruction := strings.TrimSpace(agt.Spec.Instruction)
	general := workspaceType != agentzv1alpha1.WorkspaceTypeCoding
	var system strings.Builder
	err := systemTemplate.Execute(&system, systemData{
		AgentName:    agt.Name,
		Base:         !agt.Spec.OverrideBaseInstructions,
		General:      general,
		Memory:       general && agt.Spec.Memory.Enabled,
		Browser:      agt.Spec.Browser.Enabled,
		Instructions: instruction != "",
	})
	if err != nil {
		return nil, fmt.Errorf("render agent system prompt: %w", err)
	}

	files := []opencodeInstructionFile{{
		Path:    opencodeSystemPath,
		Content: strings.TrimSpace(system.String()),
	}}
	if general {
		files = append(files, opencodeInstructionFile{
			Path:    opencodeJudgePath,
			Content: strings.TrimSpace(judgePrompt),
		})
	}
	if instruction != "" {
		files = append(files, opencodeInstructionFile{
			Path:    opencodeInstructionPath,
			Content: instruction,
		})
	}
	return files, nil
}
