package main

import (
	"bytes"
	"crypto/sha256"
	_ "embed"
	"encoding/json"
	"fmt"
	"go/format"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"sigs.k8s.io/yaml"
)

const (
	baseSpecPath       = "openapi/base.yaml"
	outputSpecPath     = "openapi/gateway.yaml"
	routesPath         = "internal/native/opencode.routes.gen.go"
	upstreamSpecSHA256 = "bc555d388c3f484b42544a012652fdd915fba1b00309881570ae176f09b1e6da"
	opencodePrefix     = "/api/opencode/{agentName}"
)

// opencodeName namespaces upstream components. Effect suffixes alternate
// encodings with _N, which would collide with generated union variant names.
func opencodeName(name string) string {
	return "Opencode" + strings.ReplaceAll(name, "_", "Alt")
}

// componentBuckets lists the OpenAPI component kinds that upstream names are
// namespaced in.
var componentBuckets = []string{
	"schemas",
	"parameters",
	"responses",
	"requestBodies",
	"headers",
	"examples",
	"securitySchemes",
	"links",
	"callbacks",
}

type routeSpec struct {
	Method    string
	Path      string
	Operation string
	ID        string
	Query     []string
	Body      string
	Websocket bool
}

type operationCapability struct {
	Scheme string
	Scope  string
}

var baseOperationCapabilities = map[string][]string{
	"inference:use":              {"getDelegatedCatalog", "exportExternalAgentTraces"},
	"agent.author":               {"createAgent"},
	"agent.delete_shared_secret": {"deleteSecret"},
	"agent.read_shared_secret":   {"listSecrets", "watchSecrets", "getSecretCredential"},
	"agent.use_shared": {
		"runBrowser", "streamBrowser", "uploadBrowserFile",
		"listChatBackground",
		"listChatInputs",
		"updateChatSession",
		"getChatSessionState",
		"submitChatInput",
		"updateChatInput",
		"listCodingProjects",
		"createCodingProject",
		"getCodingProject",
		"renameCodingProject",
		"updateCodingProjectPreference",
		"deleteCodingProject",
		"prepareCodingCheckout",
		"getCodingThread",
		"runCodingGit",
		"suggestCodingText",
		"listCodingRepositories",
		"listCodingRefs",
		"refreshCodingRepository",
		"adoptCodingWorktree",
		"startCodingOperation",
		"listCodingOperations",
		"getCodingOperation",
		"watchCoding",
		"createDashboard",
		"createAgentDirectory",
		"createAgentFile",
		"createWorkflow",
		"setWorkflowLock",
		"listAgentModelCatalog",
		"createWorkflowEvaluation",
		"listWorkflowEvaluations",
		"getWorkflowEvaluation",
		"updateWorkflowEvaluation",
		"deleteWorkflowEvaluation",
		"createWorkflowRun",
		"createWorkflowSchedule",
		"deleteAgent",
		"deleteAgentEntry",
		"deleteAgentMutableSkills",
		"deleteAgentShare",
		"cancelWorkflowRun",
		"deleteWorkflowRun",
		"deleteWorkflows",
		"deleteWorkflowSchedule",
		"deleteDashboard",
		"exportAgentMutableSkills",
		"getChatSessionPreference",
		"importMutableSkills",
		"getAgentActivity",
		"getAgentCompute",
		"wakeAgent",
		"getAgentOwner",
		"getWorkflow",
		"getDashboard",
		"getWorkflowRun",
		"getWorkflowRunDefinition",
		"listAgents",
		"listAgentTools",
		"getAgentTool",
		"createAgentTool",
		"updateAgentTool",
		"deleteAgentTool",
		"listAgentDashboards",
		"listDashboards",
		"listDashboardTableRows",
		"listChatSessions",
		"listAgentAccessTargets",
		"listAgentMutableSkills",
		"listAgentShares",
		"listAgentWorkflowSchedules",
		"previewMutableSkillImport",
		"publishDashboardData",
		"queryDashboard",
		"listWorkflowRuns",
		"listWorkflowSchedules",
		"listWorkflowSummaries",
		"listWorkspaceWorkflows",
		"listWorkflowWebhookTriggers",
		"startWorkflowRun",
		"readAgentFile",
		"readAgentFileRaw",
		"renameAgentEntry",
		"statAgentFile",
		"transferAgentOwner",
		"updateAgent",
		"updateChatSessionPreference",
		"updateDashboard",
		"updateWorkflowSchedule",
		"upsertAgentShare",
		"watchAgents",
		"watchChatSessions",
		"watchWorkflowRun",
		"watchWorkflowRuns",
		"getSteps",
		"createRunFileDownload",
		"writeAgentFile",
		"writeAgentFileRaw",
	},
	"agent.write_shared_secret": {
		"putSecret",
		"prepareSecretCredential",
		"discoverSecretAuthorization",
		"startSecretAuthorization",
		"submitSecretCredential",
		"cancelSecretCredential",
	},
	"api_key.workflow_invoke": {"invokeWorkflowWebhook"},
	"guardrail_connection.create": {
		"createGuardrailConnection",
		"prepareGuardrailConnectionCredential",
		"getGuardrailConnectionCredential",
		"submitGuardrailConnectionCredential",
		"cancelGuardrailConnectionCredential",
	},
	"guardrail_connection.modify": {
		"updateGuardrailConnection",
		"prepareGuardrailConnectionReplacement",
		"getGuardrailConnectionReplacement",
		"submitGuardrailConnectionReplacement",
		"cancelGuardrailConnectionReplacement",
	},
	"guardrail_connection.delete": {"deleteGuardrailConnection"},
	"guardrail_connection.read": {
		"getGuardrailConnection",
		"listGuardrailConnections",
		"discoverGuardrailConnectionResources",
	},
	"guardrail_policy.create": {"createGuardrailPolicy"},
	"guardrail_policy.modify": {"updateGuardrailPolicy", "updateGuardrailSettings"},
	"guardrail_policy.delete": {"deleteGuardrailPolicy"},
	"guardrail_policy.read": {
		"getGuardrailPolicy",
		"listGuardrailPolicies",
		"getGuardrailSettings",
		"getEffectiveGuardrails",
	},
	"guardrail_event.read": {
		"listGuardrailEvents",
		"getGuardrailEvent",
		"getGuardrailEventChart",
		"listGuardrailEventSources",
	},
	"inference_pool.create": {"createInferencePool"},
	"inference_pool.delete": {"deleteInferencePool"},
	"inference_pool.modify": {"updateInferencePool"},
	"inference_pool.read": {
		"getInferencePool",
		"getInferencePoolUsage",
		"listInferencePools",
		"watchInferencePools",
	},
	"inference_provider.create": {
		"createInferenceProvider",
		"startInferenceProviderAuthorization",
		"prepareInferenceProviderCredential",
		"getInferenceProviderCredential",
		"submitInferenceProviderCredential",
		"cancelInferenceProviderCredential",
	},
	"inference_provider.delete": {"deleteInferenceProvider"},
	"inference_provider.modify": {
		"updateInferenceProvider",
		"startInferenceProviderReauthorization",
		"prepareInferenceProviderReplacement",
		"getInferenceProviderReplacement",
		"submitInferenceProviderReplacement",
		"cancelInferenceProviderReplacement",
	},
	"inference_provider.read": {
		"getInferenceProvider",
		"getInferenceProviderUsage",
		"listInferenceModelSuggestions",
		"listInferenceProviderCatalog",
		"listInferenceProviders",
		"refreshInferenceProviderModels",
		"watchInferenceProviders",
	},
	"mcp_connection.create": {
		"createMCPConnection",
		"discoverMCPConnectionAuthorization",
		"startMCPConnectionAuthorization",
		"prepareMCPConnectionCredential",
		"getMCPConnectionCredential",
		"submitMCPConnectionCredential",
		"cancelMCPConnectionCredential",
	},
	"mcp_connection.modify": {
		"reauthenticateMCPConnection",
		"startMCPConnectionReauthorization",
		"prepareMCPConnectionReplacement",
		"getMCPConnectionReplacement",
		"submitMCPConnectionReplacement",
		"cancelMCPConnectionReplacement",
	},
	"mcp_connection.delete": {"deleteMCPConnection"},
	"mcp_connection.read":   {"getMCPConnection", "listMCPConnections", "watchMCPConnections"},
	"observability.read": {
		"listLensApps",
		"listAppSessions",
		"listAppTraces",
		"getAppTraceChart",
		"listAppSpans",
		"getAppOperation",
		"getAppMCPGraph",
		"getEventTrailEvent",
		"getMCPGraph",
		"getSpanDetail",
		"listEventTrailEvents",
		"listFileObservability",
		"listFileObservabilitySummary",
		"listNetworkObservability",
		"listNetworkObservabilitySummary",
		"listProcessObservability",
		"listProcessObservabilitySummary",
		"listSpans",
		"listTraceSessions",
	},
	"organization.administer": {
		"listClusters",
		"watchClusters",
		"getCluster",
		"getClusterReadiness",
		"listClusterInheritedResources",
		"createClusterEnrollment",
		"approveClusterEncryptionKey",
		"replaceClusterEncryptionKey",
		"disconnectCluster",
		"deleteCluster",
		"abandonCluster",
		"setClusterPlacement",
		"listCopilotStudioIntegrations",
		"getCopilotStudioIntegration",
		"createCopilotStudioIntegration",
		"updateCopilotStudioIntegration",
		"createWorkspace",
		"listWorkspaceInheritedResources",
		"listWorkspaceMemberCandidates",
		"replaceWorkspaceInheritedResources",
		"retryWorkspace",
		"updateWorkspaceLifecycle",
	},
	// Each sign-in keeps the permission of the resource it is for, which its
	// handler checks again.
	"organization.member": {
		"listUnavailableClusterFeatures",
		"completeAuthorization",
		"getAuthorization",
		"submitAuthorizationClient",
		"pollAuthorization",
		"cancelAuthorization",
		"getDelegationCatalog",
		"watchExternalAgents",
		"watchWorkspaceHealth",
		"listCopilotStudioAgents",
		"ensureTenant",
		"getTenant",
		"getWorkspace",
		"listWorkspaces",
		"resolveWorkspaceSlug",
	},
	"sandbox.create": {"createSandbox"},
	"sandbox.delete": {"deleteSandbox"},
	"sandbox.modify": {"updateSandbox"},
	"sandbox.read":   {"listSandboxes"},
	"skill.create":   {"createSkill", "importImmutableSkills"},
	"skill.delete":   {"deleteImmutableSkills", "deleteSkill"},
	"skill.modify":   {"updateSkill"},
	"skill.read": {
		"exportImmutableSkills",
		"getSkillReferences",
		"listImmutableSkillSummaries",
		"listImmutableSkillVersions",
		"listSkills",
		"previewImmutableSkillImport",
	},
	"workflow_run.report": {
		"patchWorkflowRunNodeStatus", "deliverWorkflowSession",
		"patchWorkflowRunStatus",
	},
	"workflow_run.orchestrate": {
		"submitSteps", "receiveSteps", "cancelStepBatch", "createArtifactDownload", "createArtifactUpload",
	},
}

//go:embed operations.yaml
var operationContracts []byte

var operationClasses = []string{
	"cp", "index", "detail", "coordinate", "control", "seal", "local", "return", "excluded",
	"bytes", "live", "automation", "diagnostics", "nativeSecrets", "nativeNetwork", "nativeSpace", "tickets", "rpc",
}

// loadClasses maps each reviewed operation ID to its class in operations.yaml.
func loadClasses() (map[string]string, error) {
	var groups map[string][]string
	if err := yaml.UnmarshalStrict(operationContracts, &groups); err != nil {
		return nil, err
	}
	classes := make(map[string]string)
	for group, ids := range groups {
		if !slices.Contains(operationClasses, group) {
			return nil, fmt.Errorf("unknown operation classification %q", group)
		}
		for _, id := range ids {
			if classes[id] != "" {
				return nil, fmt.Errorf("invalid or duplicate classification for %q", id)
			}
			classes[id] = group
		}
	}
	return classes, nil
}

// checkCoverage requires every gateway operation to be classified exactly once.
func checkCoverage(doc map[string]any, classes map[string]string) error {
	remaining := maps.Clone(classes)
	for path, raw := range doc["paths"].(map[string]any) {
		item := raw.(map[string]any)
		for _, method := range pathMethods(item) {
			id := item[method].(map[string]any)["operationId"].(string)
			if remaining[id] == "" {
				return fmt.Errorf("unclassified or duplicate operation %s %s (%q)", method, path, id)
			}
			delete(remaining, id)
		}
	}
	if len(remaining) != 0 {
		return fmt.Errorf("classified operations missing from gateway: %v", slices.Sorted(maps.Keys(remaining)))
	}
	return nil
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintf(os.Stderr, "generate opencode gateway spec: %v\n", err)
		os.Exit(1)
	}
}

func run() error {
	base, err := readYAML(baseSpecPath)
	if err != nil {
		return err
	}
	if err := applyBaseCapabilities(base); err != nil {
		return err
	}

	// The runtime in flake.nix uses the same exact plugin release.
	plugin, err := readYAML("opencode/config/package.json")
	if err != nil {
		return err
	}
	client, err := readYAML("web/package.json")
	if err != nil {
		return err
	}
	version, _ := ensureMap(plugin, "devDependencies")["@opencode/plugin"].(string)
	if version == "" || ensureMap(client, "dependencies")["@opencode/client"] != version {
		return fmt.Errorf("OpenCode client and plugin must pin the same release")
	}
	upstreamSpecURL := "https://raw.githubusercontent.com/anomalyco/opencode/v" + version + "/packages/protocol/openapi.json"
	upstream, err := fetchJSON(upstreamSpecURL)
	if err != nil {
		return err
	}

	rewriteOpenAPI31Keywords(upstream)
	if err := applyOAPICodegenFixups(upstream); err != nil {
		return err
	}
	rewritten, routes, err := rewriteOpenCode(upstream)
	if err != nil {
		return err
	}

	// Evaluation evidence shares the pinned native session contract with the SDK.
	externalRefs := make(map[string]string)
	sessionContracts := []string{"Session.Info", "Session.Message.Info"}
	for _, name := range sessionContracts {
		externalRefs[upstreamSpecURL+"#/components/schemas/"+name] = "#/components/schemas/" + opencodeName(name)
	}
	rewriteRefs(base, externalRefs)
	mergeSpec(base, rewritten)
	classes, err := loadClasses()
	if err != nil {
		return err
	}
	if err := checkCoverage(base, classes); err != nil {
		return err
	}

	if err := writeYAML(outputSpecPath, base); err != nil {
		return err
	}
	return writeRoutesGo(routesPath, routes, classes)
}

func readYAML(path string) (map[string]any, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}

	var out map[string]any
	if err := yaml.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("decode %s: %w", path, err)
	}
	return out, nil
}

func fetchJSON(rawURL string) (map[string]any, error) {
	resp, err := http.Get(rawURL)
	if err != nil {
		return nil, fmt.Errorf("fetch upstream spec: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("fetch upstream spec: unexpected status %s", resp.Status)
	}

	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("read upstream spec: %w", err)
	}

	if got := fmt.Sprintf("%x", sha256.Sum256(raw)); got != upstreamSpecSHA256 {
		return nil, fmt.Errorf("unreviewed OpenCode schema at %s (SHA256 %s)", rawURL, got)
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("decode upstream spec: %w", err)
	}
	return out, nil
}

func rewriteOpenCode(doc map[string]any) (map[string]any, []routeSpec, error) {
	paths, ok := doc["paths"].(map[string]any)
	if !ok {
		return nil, nil, fmt.Errorf("upstream spec has no paths")
	}

	components, _ := doc["components"].(map[string]any)
	refMap := buildRefMap(components)
	rewriteRefs(doc, refMap)

	filteredPaths := make(map[string]any)
	var routes []routeSpec
	for path, itemAny := range paths {
		item, ok := itemAny.(map[string]any)
		// Pairing mints tokens equivalent to the server password, which only
		// the gateway may hold.
		if !ok || path == "/api/pair" || path == "/auth/connect/{code}" {
			continue
		}

		filteredItem := maps.Clone(item)
		filteredItem["parameters"] = prependAgentParameter(filteredItem["parameters"])
		gatewayPath := opencodePrefix + path
		filteredPaths[gatewayPath] = filteredItem

		for _, method := range pathMethods(filteredItem) {
			op, ok := filteredItem[method].(map[string]any)
			if !ok {
				return nil, nil, fmt.Errorf("%s %s is not an operation", method, path)
			}
			operationID, ok := op["operationId"].(string)
			if !ok {
				return nil, nil, fmt.Errorf("%s %s has no operationId", method, path)
			}
			// Generate clients for single operations without every unrelated
			// endpoint under their tag.
			switch operationID {
			case "debug.location.evict": // coding cleanup evicts a checkout's services
				op["tags"] = []any{"debug", "coding"}
			case "experimental.job.list", "experimental.job.cancel": // workflow runs settle background jobs
				op["tags"] = []any{"experimental", "session"}
			}
			operation, capability, err := opencodeOperation(operationID)
			if err != nil {
				return nil, nil, fmt.Errorf("map %s %s: %w", method, path, err)
			}
			op["security"] = []any{map[string]any{
				"GatewayBearer": []any{capability},
			}}
			responses, ok := op["responses"].(map[string]any)
			if !ok {
				return nil, nil, fmt.Errorf("%s %s has no responses", method, path)
			}
			// The gateway refuses traffic to an Agent that isn't ready with 409 agent_not_ready.
			if _, ok := responses["409"]; !ok {
				responses["409"] = map[string]any{"$ref": "#/components/responses/Conflict"}
			}
			var query []string
			params, _ := op["parameters"].([]any)
			for _, raw := range params {
				p := raw.(map[string]any)
				if p["in"] != "query" {
					continue
				}
				name := p["name"].(string)
				if name == "location" {
					name = "location[directory]"
				}
				query = append(query, name)
			}
			var media string
			if body, ok := op["requestBody"].(map[string]any); ok {
				types := slices.Collect(maps.Keys(body["content"].(map[string]any)))
				if len(types) != 1 {
					return nil, nil, fmt.Errorf("review native content types for %s", operationID)
				}
				media = types[0]
			}
			routes = append(routes, routeSpec{
				Method:    strings.ToUpper(method),
				Path:      gatewayPath,
				Operation: operation,
				ID:        operationID,
				Query:     query,
				Body:      media,
				Websocket: op["x-websocket"] == true,
			})
		}
	}

	slices.SortFunc(routes, func(a, b routeSpec) int {
		if a.Path == b.Path {
			return strings.Compare(a.Method, b.Method)
		}
		return strings.Compare(a.Path, b.Path)
	})

	namespaced := make(map[string]any, len(componentBuckets))
	for _, bucket := range componentBuckets {
		namespaced[bucket] = namespaceBucket(components, bucket)
	}
	return map[string]any{
		"openapi":    "3.0.3",
		"paths":      filteredPaths,
		"components": namespaced,
		"tags":       filterTags(doc["tags"], filteredPaths),
	}, routes, nil
}

func applyBaseCapabilities(doc map[string]any) error {
	capabilities := make(map[string]operationCapability)
	for scope, operations := range baseOperationCapabilities {
		scheme := "GatewayBearer"
		if strings.HasPrefix(scope, "api_key.") {
			scheme = "GatewayAPIKey"
		}
		for _, operation := range operations {
			if _, exists := capabilities[operation]; exists {
				return fmt.Errorf("base operation %q has multiple capability mappings", operation)
			}
			capabilities[operation] = operationCapability{Scheme: scheme, Scope: scope}
		}
	}

	paths, ok := doc["paths"].(map[string]any)
	if !ok {
		return fmt.Errorf("base spec has no paths")
	}
	seen := make(map[string]struct{})
	for path, itemAny := range paths {
		item, ok := itemAny.(map[string]any)
		if !ok {
			return fmt.Errorf("base path %s is not a path item", path)
		}
		for _, method := range pathMethods(item) {
			op, ok := item[method].(map[string]any)
			if !ok {
				return fmt.Errorf("base operation %s %s is invalid", method, path)
			}
			operation, ok := op["operationId"].(string)
			if !ok || strings.TrimSpace(operation) == "" {
				return fmt.Errorf("base operation %s %s has no operationId", method, path)
			}
			capability, mapped := capabilities[operation]
			if !mapped {
				return fmt.Errorf("base operation %s %s (%q) has no capability mapping", method, path, operation)
			}
			op["security"] = []any{map[string]any{capability.Scheme: []any{capability.Scope}}}
			seen[operation] = struct{}{}
		}
	}
	for operation := range capabilities {
		if _, ok := seen[operation]; !ok {
			return fmt.Errorf("capability mapping references missing base operation %q", operation)
		}
	}
	return nil
}

func opencodeOperation(operationID string) (string, string, error) {
	switch operationID {
	case "integration.oauth.status", "integration.command.status":
		return "readSharedSecret", "agent.read_shared_secret", nil
	case "credential.create",
		"credential.update",
		"credential.activate",
		"integration.connect.key",
		"integration.connect.external",
		"integration.oauth.connect",
		"integration.oauth.cancel",
		"integration.oauth.complete",
		"integration.command.connect",
		"integration.command.cancel",
		"experimental.integration.wellknown.add",
		"experimental.mcp.add":
		return "writeSharedSecret", "agent.write_shared_secret", nil
	case "credential.remove", "experimental.mcp.remove":
		return "deleteSharedSecret", "agent.delete_shared_secret", nil
	default:
		if strings.TrimSpace(operationID) == "" {
			return "", "", fmt.Errorf("upstream operationId is missing")
		}
		return "useSharedAgent", "agent.use_shared", nil
	}
}

func buildRefMap(components map[string]any) map[string]string {
	out := make(map[string]string)
	for _, bucket := range componentBuckets {
		items, _ := components[bucket].(map[string]any)
		for name := range items {
			oldRef := "#/components/" + bucket + "/" + name
			newRef := "#/components/" + bucket + "/" + opencodeName(name)
			out[oldRef] = newRef
		}
	}
	return out
}

func rewriteRefs(value any, refs map[string]string) {
	switch node := value.(type) {
	case map[string]any:
		for key, child := range node {
			if raw, ok := child.(string); ok {
				if next, found := refs[raw]; found {
					node[key] = next
					continue
				}
			}
			rewriteRefs(child, refs)
		}
	case []any:
		for _, child := range node {
			rewriteRefs(child, refs)
		}
	}
}

func mergeSpec(base, extra map[string]any) {
	appendTags(base, extra["tags"])
	basePaths := ensureMap(base, "paths")
	extraPaths, _ := extra["paths"].(map[string]any)
	maps.Copy(basePaths, extraPaths)

	baseComponents := ensureMap(base, "components")
	extraComponents, _ := extra["components"].(map[string]any)
	for _, bucket := range componentBuckets {
		baseBucket := ensureMap(baseComponents, bucket)
		extraBucket, _ := extraComponents[bucket].(map[string]any)
		maps.Copy(baseBucket, extraBucket)
	}
}

func appendTags(base map[string]any, tagsAny any) {
	baseTags, _ := base["tags"].([]any)
	extraTags, _ := tagsAny.([]any)
	seen := make(map[string]struct{}, len(baseTags))

	for _, item := range baseTags {
		tag, _ := item.(map[string]any)
		name, _ := tag["name"].(string)
		if name != "" {
			seen[name] = struct{}{}
		}
	}

	for _, item := range extraTags {
		tag, _ := item.(map[string]any)
		name, _ := tag["name"].(string)
		if name == "" {
			continue
		}
		if _, ok := seen[name]; ok {
			continue
		}
		baseTags = append(baseTags, item)
		seen[name] = struct{}{}
	}

	base["tags"] = baseTags
}

func filterTags(tagsAny any, paths map[string]any) []any {
	used := make(map[string]struct{})
	for _, itemAny := range paths {
		item, _ := itemAny.(map[string]any)
		for _, method := range pathMethods(item) {
			op, _ := item[method].(map[string]any)
			tags, _ := op["tags"].([]any)
			for _, tag := range tags {
				name, _ := tag.(string)
				if name != "" {
					used[name] = struct{}{}
				}
			}
		}
	}

	items, _ := tagsAny.([]any)
	out := make([]any, 0, len(items))
	for _, item := range items {
		tag, _ := item.(map[string]any)
		name, _ := tag["name"].(string)
		if _, ok := used[name]; !ok {
			continue
		}
		out = append(out, item)
	}
	return out
}

func pathMethods(item map[string]any) []string {
	var out []string
	methods := []string{"get", "post", "put", "patch", "delete", "head", "options", "trace"}
	for _, method := range methods {
		if _, ok := item[method]; ok {
			out = append(out, method)
		}
	}
	return out
}

func ensureMap(parent map[string]any, key string) map[string]any {
	if existing, ok := parent[key].(map[string]any); ok {
		return existing
	}
	out := make(map[string]any)
	parent[key] = out
	return out
}

func namespaceBucket(components map[string]any, key string) map[string]any {
	bucket, _ := components[key].(map[string]any)
	out := make(map[string]any, len(bucket))
	for key, value := range bucket {
		out[opencodeName(key)] = value
	}
	return out
}

func prependAgentParameter(value any) []any {
	params, _ := value.([]any)

	out := make([]any, 0, len(params)+1)
	out = append(out, map[string]any{
		"name":        "agentName",
		"in":          "path",
		"required":    true,
		"description": "AgentZ agent name.",
		"schema": map[string]any{
			"type":      "string",
			"maxLength": 32,
			"pattern":   "^[a-z0-9]([-a-z0-9]*[a-z0-9])?$",
		},
	})
	out = append(out, params...)
	return out
}

func rewriteOpenAPI31Keywords(value any) {
	switch node := value.(type) {
	case map[string]any:
		// Nullable unions merge their variant into this node first, so its
		// 3.1 keywords are rewritten below.
		rewriteNullableSchema(node)
		rewritePrimitiveUnion(node)
		if raw, ok := node["exclusiveMinimum"]; ok {
			if num, ok := raw.(float64); ok {
				if _, exists := node["minimum"]; !exists {
					node["minimum"] = num
				}
				node["exclusiveMinimum"] = true
			}
		}
		if prefixItems, ok := node["prefixItems"].([]any); ok {
			if len(prefixItems) > 0 {
				node["items"] = map[string]any{}
			}
			delete(node, "prefixItems")
		}
		// OpenAPI 3.0 represents homogeneous keyed records with
		// additionalProperties. Keeping patternProperties leaves dangling refs
		// after oapi-codegen prunes schemas it cannot see.
		if patterns, ok := node["patternProperties"].(map[string]any); ok {
			values := make([]any, 0, len(patterns))
			for _, key := range slices.Sorted(maps.Keys(patterns)) {
				values = append(values, patterns[key])
			}
			node["additionalProperties"] = map[string]any{"anyOf": values}
			if len(values) == 1 {
				node["additionalProperties"] = values[0]
			}
			delete(node, "patternProperties")
		}
		for _, child := range node {
			rewriteOpenAPI31Keywords(child)
		}
	case []any:
		for _, child := range node {
			rewriteOpenAPI31Keywords(child)
		}
	}
}

func rewriteNullableSchema(node map[string]any) {
	keys := []string{"anyOf", "oneOf"}
	for _, key := range keys {
		items, ok := node[key].([]any)
		if !ok {
			continue
		}

		nonNull, nullable := splitNullableUnion(items)
		if !nullable {
			continue
		}

		node["nullable"] = true
		if len(nonNull) == 1 {
			schema, ok := nonNull[0].(map[string]any)
			if !ok {
				continue
			}
			delete(node, key)
			maps.Copy(node, schema)
			continue
		}

		node[key] = nonNull
	}

	types, ok := node["type"].([]any)
	if !ok {
		return
	}

	var nullable bool
	filtered := make([]any, 0, len(types))
	for _, item := range types {
		text, _ := item.(string)
		if text == "null" {
			nullable = true
			continue
		}
		filtered = append(filtered, item)
	}
	if !nullable {
		return
	}

	node["nullable"] = true
	switch len(filtered) {
	case 0:
		delete(node, "type")
	case 1:
		node["type"] = filtered[0]
	default:
		node["type"] = filtered
	}
}

func splitNullableUnion(items []any) ([]any, bool) {
	nonNull := make([]any, 0, len(items))
	var nullable bool

	for _, item := range items {
		schema, ok := item.(map[string]any)
		if !ok {
			nonNull = append(nonNull, item)
			continue
		}
		if schemaType, _ := schema["type"].(string); schemaType == "null" {
			nullable = true
			continue
		}
		nonNull = append(nonNull, item)
	}

	return nonNull, nullable
}

func rewritePrimitiveUnion(node map[string]any) {
	keys := []string{"anyOf", "oneOf"}
	for _, key := range keys {
		items, ok := node[key].([]any)
		if !ok {
			continue
		}

		primitiveType, ok := samePrimitiveUnion(items)
		if !ok {
			continue
		}

		delete(node, key)
		node["type"] = primitiveType
		// OpenCode parses boolean query parameters from these strings.
		enum, _ := items[0].(map[string]any)["enum"].([]any)
		if len(items) == 1 && slices.Equal(enum, []any{"true", "false"}) {
			node["type"] = "boolean"
		}
	}
}

func samePrimitiveUnion(items []any) (string, bool) {
	if len(items) == 0 {
		return "", false
	}

	var primitiveType string
	for _, item := range items {
		schema, ok := item.(map[string]any)
		if !ok {
			return "", false
		}

		schemaType, _ := schema["type"].(string)
		switch schemaType {
		case "boolean", "integer", "number", "string":
		default:
			return "", false
		}

		if primitiveType == "" {
			primitiveType = schemaType
			continue
		}
		if primitiveType != schemaType {
			return "", false
		}
	}

	return primitiveType, true
}

// applyOAPICodegenFixups makes implicit wire contracts explicit for generated
// clients: unions decode by their tag instead of by trial, JSON numbers keep
// double precision so millisecond timestamps survive, and the location
// selector shared by most routes gets one named type.
func applyOAPICodegenFixups(doc map[string]any) error {
	components, ok := doc["components"].(map[string]any)
	if !ok {
		return fmt.Errorf("upstream spec has no components")
	}
	schemas, ok := components["schemas"].(map[string]any)
	if !ok {
		return fmt.Errorf("upstream spec has no schemas")
	}
	paths, ok := doc["paths"].(map[string]any)
	if !ok {
		return fmt.Errorf("upstream spec has no paths")
	}
	for _, itemAny := range paths {
		item := itemAny.(map[string]any)
		for _, method := range pathMethods(item) {
			parameters, _ := item[method].(map[string]any)["parameters"].([]any)
			for _, value := range parameters {
				parameter := value.(map[string]any)
				if parameter["name"] == "location" && parameter["in"] == "query" {
					schemas["Location.Query"] = parameter["schema"]
					parameter["schema"] = map[string]any{"$ref": "#/components/schemas/Location.Query"}
				}
			}
		}
	}
	// Callers read a background job's id and status whatever its kind.
	job := schemas["Job.Info"].(map[string]any)
	flattenUnion(job, unionMembers(job), schemas)
	fixSchemas(doc, schemas)
	return nil
}

func fixSchemas(value any, schemas map[string]any) {
	switch node := value.(type) {
	case map[string]any:
		if node["type"] == "number" && node["format"] == nil {
			node["format"] = "double"
		}
		if variants, ok := node["anyOf"].([]any); ok {
			fixUnion(node, variants, schemas)
		}
		for _, child := range node {
			fixSchemas(child, schemas)
		}
	case []any:
		for _, child := range node {
			fixSchemas(child, schemas)
		}
	}
}

// fixUnion types an anyOf as a lone enum member, a single primitive, or a
// oneOf whose variants one property tells apart.
func fixUnion(node map[string]any, variants []any, schemas map[string]any) {
	// A named string and a literal such as "null" are still one string.
	resolved := make([]any, len(variants))
	for i, variant := range variants {
		ref, _ := variant.(map[string]any)["$ref"].(string)
		resolved[i] = variant
		if ref != "" {
			resolved[i] = schemas[strings.TrimPrefix(ref, "#/components/schemas/")]
		}
	}
	if _, enumerated := resolved[0].(map[string]any)["enum"]; len(variants) == 1 && enumerated {
		// Keep the enum that a lone member names.
		delete(node, "anyOf")
		maps.Copy(node, variants[0].(map[string]any))
		return
	}
	if primitive, ok := samePrimitiveUnion(resolved); ok {
		delete(node, "anyOf")
		node["type"] = primitive
		return
	}
	if field, mapping, ok := discriminator(variants, schemas); ok {
		node["oneOf"] = variants
		delete(node, "anyOf")
		node["discriminator"] = map[string]any{"propertyName": field, "mapping": mapping}
	}
}

// discriminator finds the property whose single required value tells every
// referenced variant apart.
func discriminator(variants []any, schemas map[string]any) (string, map[string]any, bool) {
	var common map[string]string
	values := make([]map[string]string, 0, len(variants))
	for _, variant := range variants {
		ref, _ := variant.(map[string]any)["$ref"].(string)
		if ref == "" {
			return "", nil, false
		}
		tags := variantTags(ref, schemas)
		values = append(values, tags)
		if common == nil {
			common = maps.Clone(tags)
		}
		for field := range common {
			if _, ok := tags[field]; !ok {
				delete(common, field)
			}
		}
	}
	for _, field := range slices.Sorted(maps.Keys(common)) {
		mapping := make(map[string]any, len(variants))
		for i, variant := range variants {
			mapping[values[i][field]] = variant.(map[string]any)["$ref"]
		}
		if len(mapping) != len(variants) {
			continue
		}
		// Generated decoders set the tag on each member, which a nested union
		// cannot hold. Merge such members into one object.
		for _, ref := range mapping {
			schema := schemas[strings.TrimPrefix(ref.(string), "#/components/schemas/")].(map[string]any)
			if members := unionMembers(schema); members != nil {
				flattenUnion(schema, members, schemas)
			}
		}
		return field, mapping, true
	}
	return "", nil, false
}

func unionMembers(schema map[string]any) []any {
	if members, ok := schema["anyOf"].([]any); ok {
		return members
	}
	members, _ := schema["oneOf"].([]any)
	return members
}

// flattenUnion keeps every member property and combines single-value enums,
// so the merged object still accepts each member's tag.
func flattenUnion(schema map[string]any, members []any, schemas map[string]any) {
	properties := make(map[string]any)
	counts := make(map[string]int)
	for _, member := range members {
		ref := member.(map[string]any)["$ref"].(string)
		object := schemas[strings.TrimPrefix(ref, "#/components/schemas/")].(map[string]any)
		for name, value := range object["properties"].(map[string]any) {
			property := value.(map[string]any)
			existing, ok := properties[name].(map[string]any)
			if !ok {
				properties[name] = maps.Clone(property)
				continue
			}
			enum, ok := existing["enum"].([]any)
			if !ok {
				continue
			}
			tags, _ := property["enum"].([]any)
			for _, tag := range tags {
				if !slices.Contains(enum, tag) {
					enum = append(enum, tag)
				}
			}
			existing["enum"] = enum
		}
		for _, field := range object["required"].([]any) {
			counts[field.(string)]++
		}
	}
	required := make([]any, 0, len(counts))
	for _, field := range slices.Sorted(maps.Keys(counts)) {
		if counts[field] == len(members) {
			required = append(required, field)
		}
	}
	clear(schema)
	schema["type"] = "object"
	schema["properties"] = properties
	schema["required"] = required
	schema["additionalProperties"] = false
}

// variantTags returns required single-value properties. A nested union is
// tagged by the values all of its members share.
func variantTags(ref string, schemas map[string]any) map[string]string {
	schema, _ := schemas[strings.TrimPrefix(ref, "#/components/schemas/")].(map[string]any)
	if members := unionMembers(schema); members != nil {
		var shared map[string]string
		for _, member := range members {
			memberRef, _ := member.(map[string]any)["$ref"].(string)
			if memberRef == "" {
				return nil
			}
			tags := variantTags(memberRef, schemas)
			if shared == nil {
				shared = tags
				continue
			}
			for field, value := range shared {
				if tags[field] != value {
					delete(shared, field)
				}
			}
		}
		return shared
	}
	tags := make(map[string]string)
	properties, _ := schema["properties"].(map[string]any)
	required, _ := schema["required"].([]any)
	for _, field := range required {
		name, _ := field.(string)
		property, _ := properties[name].(map[string]any)
		if enum, _ := property["enum"].([]any); len(enum) == 1 {
			if value, ok := enum[0].(string); ok {
				tags[name] = value
			}
		}
	}
	return tags
}

func writeYAML(path string, doc map[string]any) error {
	raw, err := yaml.Marshal(doc)
	if err != nil {
		return fmt.Errorf("encode combined spec: %w", err)
	}
	return os.WriteFile(path, raw, 0o644)
}

func writeRoutesGo(path string, routes []routeSpec, classes map[string]string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("create output dir: %w", err)
	}

	var buf bytes.Buffer
	buf.WriteString("package native\n\n")
	buf.WriteString("// Code generated by hack/openapi. DO NOT EDIT.\n")
	buf.WriteString("var Routes = []Route{\n")
	for _, route := range routes {
		fmt.Fprintf(&buf, "\t{Method: %q, Path: %q, Operation: %q, ID: %q", route.Method, route.Path, route.Operation, route.ID)
		if classes[route.ID] == "nativeSecrets" {
			buf.WriteString(", Secret: true")
		}
		if len(route.Query) != 0 {
			fmt.Fprintf(&buf, ", Query: %#v", route.Query)
		}
		if route.Body != "" {
			fmt.Fprintf(&buf, ", Body: %q", route.Body)
		}
		if route.Websocket {
			buf.WriteString(", Websocket: true")
		}
		buf.WriteString("},\n")
	}
	buf.WriteString("}\n")

	source, err := format.Source(buf.Bytes())
	if err != nil {
		return fmt.Errorf("format generated routes: %w", err)
	}
	if err := os.WriteFile(path, source, 0o644); err != nil {
		return fmt.Errorf("write route source: %w", err)
	}
	return nil
}
