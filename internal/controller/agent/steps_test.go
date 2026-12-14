package agent

import (
	"encoding/json"
	"reflect"
	"slices"
	"testing"

	wfv1 "github.com/argoproj/argo-workflows/v4/pkg/apis/workflow/v1alpha1"
	ciliumapi "github.com/cilium/cilium/pkg/policy/api"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/skill"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

type stepTemplateCase struct {
	kind  agentzv1alpha1.StepKind
	files string
}

// TestStepTemplates runs every step kind on the Agent's environment, as
// non-root, and without the Agent's credentials or claim. Each step is metered
// on its kind's flavor, sized, prioritised and placed by the Tenant's tier. Its
// pod deadline bounds start-up, but queue time never consumes it. Sub-agents
// load the sandbox's skills as inputs.
func TestStepTemplates(t *testing.T) {
	t.Parallel()
	agt := testAgent(agentzv1alpha1.AgentSpec{Image: "agent:test"})
	r := newTestReconciler(t, agentzv1alpha1.TenantSpec{}, agt)
	placed := corev1.Toleration{
		Key:      "pool",
		Operator: corev1.TolerationOpEqual,
		Value:    "acme",
		Effect:   corev1.TaintEffectNoSchedule,
	}
	tier := agentzv1alpha1.TierSpec{
		Steps: agentzv1alpha1.StepTier{
			Request: agentzv1alpha1.ComputeResources{
				CPU:    resource.MustParse("500m"),
				Memory: resource.MustParse("512Mi"),
			},
			Limit:             agentzv1alpha1.MemoryLimit{Memory: resource.MustParse("2Gi")},
			PriorityClassName: "agentz-step",
		},
		Placement: agentzv1alpha1.Placement{
			NodeSelector: map[string]string{"pool": "acme"},
			Tolerations:  []corev1.Toleration{placed},
		},
	}
	envCfg := sandboxConfig{
		Model:  "pool/fast",
		MCPURL: "http://mcp." + tenantName + ".svc.cluster.local/mcp/agents/" + tenantName + "/agent/sandboxes/sandbox",
		Providers: map[string]*opencodeProviderFile{
			"pool":   {Models: map[string]opencodeModelFile{"fast": {}, "deep": {}}},
			"openai": {Models: map[string]opencodeModelFile{"gpt": {}}},
		},
		Skills: []skill.ManifestSkill{{Namespace: "org-acme", Name: "pdf", Version: 3}},
	}
	if err := r.reconcileSteps(t.Context(), agt, tier, envCfg, testEnvironment); err != nil {
		t.Fatal(err)
	}
	key := client.ObjectKey{Namespace: agt.Namespace, Name: agt.Name + "-steps"}
	wft := &wfv1.WorkflowTemplate{}
	if err := r.Get(t.Context(), key, wft); err != nil {
		t.Fatal(err)
	}

	environmentMount := corev1.VolumeMount{
		Name:      agentzv1alpha1.EnvironmentVolume,
		MountPath: "/nix",
		SubPath:   "nix",
		ReadOnly:  true,
	}
	environment := func(mount corev1.VolumeMount) bool { return reflect.DeepEqual(mount, environmentMount) }
	cases := []stepTemplateCase{
		{kind: agentzv1alpha1.StepKindScript, files: "/agentz/outputs/result /agentz/outputs/result.json"},
		{
			kind:  agentzv1alpha1.StepKindSubagent,
			files: "/agentz/outputs/result /agentz/outputs/result.json /agentz/outputs/tokens.json",
		},
	}
	for _, tc := range cases {
		tmpl := wft.GetTemplateByName(string(tc.kind))
		if tmpl == nil {
			t.Fatalf("no %s template", tc.kind)
		}
		for _, param := range []string{"step", "node", "timeout"} {
			if tmpl.Inputs.GetParameterByName(param) == nil {
				t.Fatalf("%s template lacks %s", tc.kind, param)
			}
		}
		main := tmpl.Script.Container
		for _, item := range main.Env {
			credential := item.ValueFrom != nil ||
				item.Name == "OPENCODE_PASSWORD" ||
				item.Name == "AGENTZ_GATEWAY_TOKEN_PATH"
			if credential {
				t.Fatalf("%s step inherits the Agent's %s", tc.kind, item.Name)
			}
		}
		var image *corev1.ImageVolumeSource
		for _, volume := range tmpl.Volumes {
			if volume.Projected != nil || volume.PersistentVolumeClaim != nil {
				t.Fatalf("%s step mounts a token or claim volume %q", tc.kind, volume.Name)
			}
			if volume.Name == agentzv1alpha1.EnvironmentVolume {
				image = volume.Image
			}
		}
		if image == nil || image.Reference != testEnvironment || image.PullPolicy != corev1.PullIfNotPresent {
			t.Fatalf("%s environment = %+v, want %s", tc.kind, image, testEnvironment)
		}
		if !slices.ContainsFunc(main.VolumeMounts, environment) {
			t.Fatalf("%s step mounts %v, not the environment at /nix", tc.kind, main.VolumeMounts)
		}
		if tmpl.SecurityContext.RunAsNonRoot != nil {
			t.Fatal("a pod-level runAsNonRoot stops Argo's root executor containers")
		}
		if main.SecurityContext.RunAsNonRoot == nil || !*main.SecurityContext.RunAsNonRoot {
			t.Fatalf("%s step container runs as root", tc.kind)
		}
		deadline := "{{=asInt(inputs.parameters.timeout) + 910}}"
		if tmpl.Timeout != "" || tmpl.RetryStrategy != nil || tmpl.ActiveDeadlineSeconds.String() != deadline {
			t.Fatalf("%s deadline = timeout %q retry %v ADS %v", tc.kind, tmpl.Timeout, tmpl.RetryStrategy, tmpl.ActiveDeadlineSeconds)
		}
		toleration := corev1.Toleration{
			Key:      agentzv1alpha1.StepKindTaintKey,
			Operator: corev1.TolerationOpEqual,
			Value:    string(tc.kind),
			Effect:   corev1.TaintEffectNoSchedule,
		}
		if !slices.Equal(tmpl.Tolerations, []corev1.Toleration{toleration, placed}) {
			t.Fatalf("%s tolerations = %v", tc.kind, tmpl.Tolerations)
		}
		prioritised := tmpl.PriorityClassName == "agentz-step"
		pinned := reflect.DeepEqual(tmpl.NodeSelector, map[string]string{"pool": "acme"})
		if !prioritised || !pinned {
			t.Fatalf("%s priority class = %q, node selector = %v", tc.kind, tmpl.PriorityClassName, tmpl.NodeSelector)
		}
		sized := corev1.ResourceRequirements{
			Requests: corev1.ResourceList{
				corev1.ResourceCPU:    resource.MustParse("500m"),
				corev1.ResourceMemory: resource.MustParse("512Mi"),
			},
			Limits: corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("2Gi")},
		}
		if !equality.Semantic.DeepEqual(main.Resources, sized) {
			t.Fatalf("%s resources = %v, want %v", tc.kind, main.Resources, sized)
		}
		if len(tmpl.InitContainers) != 1 {
			t.Fatalf("%s init containers = %d, want only outputs-init", tc.kind, len(tmpl.InitContainers))
		}
		init := tmpl.InitContainers[0]
		want := []string{
			"/bin/sh",
			"-c",
			"touch " + tc.files + " && chmod 0666 " + tc.files + " && chmod +t /agentz/outputs",
		}
		if !equality.Semantic.DeepEqual(init.Resources, tenantPods.Init) {
			t.Fatalf("%s outputs-init resources = %v, want %v", tc.kind, init.Resources, tenantPods.Init)
		}
		asRoot := *init.SecurityContext.RunAsUser == 0
		if !slices.Equal(init.Command, want) || !asRoot || !slices.ContainsFunc(init.VolumeMounts, environment) {
			t.Fatalf("%s first init = %+v, want root running %q on the environment", tc.kind, init.Container, want)
		}
		prefix := []string{"/nix/var/agentz/runtime/bin/agentz", "step", "--timeout={{inputs.parameters.timeout}}", "--"}
		if len(main.Command) <= len(prefix) || !slices.Equal(main.Command[:len(prefix)], prefix) {
			t.Fatalf("%s step is not timed by the environment's runner: %v", tc.kind, main.Command)
		}
	}

	skills := wft.GetTemplateByName(string(agentzv1alpha1.StepKindScript)).Inputs.Artifacts
	if len(skills) != 0 {
		t.Fatalf("script inputs = %v, want none", skills)
	}
	subagent := wft.GetTemplateByName(string(agentzv1alpha1.StepKindSubagent))
	i := slices.IndexFunc(subagent.Volumes, func(v corev1.Volume) bool { return v.Name == agentzv1alpha1.StepConfigVolume })
	if i < 0 || subagent.Volumes[i].ConfigMap == nil || subagent.Volumes[i].ConfigMap.Name != agt.Name+".chat-worker" {
		t.Fatalf("sub-agent template config = %v, want the chat worker's", subagent.Volumes)
	}
	skillInput := wfv1.Artifact{
		Name:    "skill-pdf",
		Path:    "/var/lib/agentz/skills/immutable/pdf",
		Mode:    new(int32(0o755)),
		Archive: &wfv1.ArchiveStrategy{Tar: &wfv1.TarStrategy{}},
		ArtifactLocation: wfv1.ArtifactLocation{Plugin: &wfv1.PluginArtifact{
			Name:          "agentz",
			Configuration: "directory",
			Key:           "skills/org-acme/immutable-skills/pdf/v3",
		}},
	}
	if !reflect.DeepEqual(subagent.Inputs.Artifacts, wfv1.Artifacts{skillInput}) {
		t.Fatalf("sub-agent inputs = %+v, want the skill", subagent.Inputs.Artifacts)
	}
	model := subagent.Inputs.GetParameterByName("model")
	enum := make([]string, 0, len(model.Enum))
	for _, m := range model.Enum {
		enum = append(enum, m.String())
	}
	if model.Default.String() != "pool/fast" || !slices.Equal(enum, []string{"openai/gpt", "pool/deep", "pool/fast"}) {
		t.Fatalf("model parameter = default %v enum %v", model.Default, enum)
	}
}

type bucketEgressCase struct {
	endpoint string
	service  string
	fqdn     string
}

// TestBucketEgress lets the Agent and step pods of general Workspaces reach the
// bucket host their presigned URLs name, bypassing the sinjector. Coding
// Workspaces cannot reach it.
func TestBucketEgress(t *testing.T) {
	t.Parallel()
	agt := &agentzv1alpha1.Agent{
		ObjectMeta: metav1.ObjectMeta{Name: "helper", Namespace: "ws-1"},
	}
	reaches := func(rule *ciliumapi.Rule, service, fqdn string) bool {
		for _, egress := range rule.Egress {
			for _, s := range egress.ToServices {
				if s.K8sService != nil && s.K8sService.ServiceName+"."+s.K8sService.Namespace == service {
					return true
				}
			}
			for _, f := range egress.ToFQDNs {
				if fqdn != "" && f.MatchName == fqdn {
					return true
				}
			}
		}
		return false
	}
	inferenceURL := "http://inference." + tenantName + ".svc.cluster.local"
	cases := []bucketEgressCase{
		{
			endpoint: "http://rustfs-svc.rustfs.svc.cluster.local:9000",
			service:  "rustfs-svc.rustfs",
		},
		{endpoint: "https://s3.example.com", fqdn: "s3.example.com"},
	}
	for _, tc := range cases {
		config := RuntimeConfig{
			GatewayURL: "http://agentz-gateway.agentz-system.svc.cluster.local:8090",
			SkillStore: skill.Config{Endpoint: tc.endpoint},
		}
		r := &Reconciler{Config: config}
		general, err := r.buildEgressPolicySpec(agt, sandboxConfig{
			WorkspaceType: agentzv1alpha1.WorkspaceTypeGeneral,
			InferenceURL:  inferenceURL,
		})
		if err != nil {
			t.Fatal(err)
		}
		coding, err := r.buildEgressPolicySpec(agt, sandboxConfig{
			WorkspaceType: agentzv1alpha1.WorkspaceTypeCoding,
			InferenceURL:  inferenceURL,
		})
		if err != nil {
			t.Fatal(err)
		}
		if !reaches(general, "inference."+tenantName, "") || !reaches(coding, "inference."+tenantName, "") {
			t.Fatalf("%s: the Agent cannot reach its inference gateway", tc.endpoint)
		}
		generalReaches, codingReaches := reaches(general, tc.service, tc.fqdn), reaches(coding, tc.service, tc.fqdn)
		if !generalReaches || codingReaches {
			t.Fatalf("%s: general reaches %v, coding reaches %v", tc.endpoint, generalReaches, codingReaches)
		}
		host := endpointHost(tc.endpoint)
		direct := slices.Contains(r.agentNoProxyHosts(agt, agentzv1alpha1.WorkspaceTypeGeneral), host)
		if !direct || slices.Contains(r.agentNoProxyHosts(agt, agentzv1alpha1.WorkspaceTypeCoding), host) {
			t.Fatalf("%s: NO_PROXY holds the bucket host for general %v, but coding must not", tc.endpoint, direct)
		}
	}
}

// TestStepWorkerIdentities gives saved workflow workers the sandbox's MCP
// tools without consent prompts, and chat workers no MCP at all.
func TestStepWorkerIdentities(t *testing.T) {
	t.Parallel()
	agt := testAgent(agentzv1alpha1.AgentSpec{})
	r := newTestReconciler(t, agentzv1alpha1.TenantSpec{}, agt)
	envCfg := sandboxConfig{
		MCPURL: "http://mcp." + tenantName + ".svc.cluster.local/mcp/agents/" + tenantName + "/agent/sandboxes/sandbox",
		MCPRefs: []agentzv1alpha1.MCPConnectionRef{{
			ResourceReference: agentzv1alpha1.ResourceReference{Name: "github"},
			Tools:             []agentzv1alpha1.SandboxMCPTool{{Name: "create_issue", RequireConsent: true}},
		}},
	}
	if err := r.reconcileSteps(t.Context(), agt, agentzv1alpha1.TierSpec{}, envCfg, testEnvironment); err != nil {
		t.Fatal(err)
	}
	config := func(account string) opencodeConfigFile {
		key := client.ObjectKey{Namespace: agt.Namespace, Name: account}
		if err := r.Get(t.Context(), key, &corev1.ServiceAccount{}); err != nil {
			t.Fatalf("%s ServiceAccount: %v", account, err)
		}
		cm := &corev1.ConfigMap{}
		if err := r.Get(t.Context(), key, cm); err != nil {
			t.Fatalf("%s ConfigMap: %v", account, err)
		}
		var cfg opencodeConfigFile
		if err := json.Unmarshal([]byte(cm.Data[opencodeConfigKey]), &cfg); err != nil {
			t.Fatal(err)
		}
		return cfg
	}

	saved := config(agt.Name + ".worker")
	if saved.MCP == nil {
		t.Fatal("saved workflow workers lost the sandbox's MCP tools")
	}
	chat := config(agt.Name + ".chat-worker")
	if chat.MCP != nil {
		t.Fatalf("chat workers get MCP %v", chat.MCP)
	}
	for _, cfg := range []opencodeConfigFile{saved, chat} {
		for _, action := range []string{"question", "subagent"} {
			if got := effect(cfg.Permissions, action, "*"); got != gatewayapi.Deny {
				t.Fatalf("worker %s = %s, want deny", action, got)
			}
		}
	}
	for _, action := range []string{"gateway_github_create_issue", "gateway_create_issue"} {
		if got := effect(saved.Permissions, action, "*"); got != gatewayapi.Allow {
			t.Fatalf("saved worker %s = %s, want allow without a consent prompt", action, got)
		}
	}
}

// TestTraceEndpoint sends an Agent's traces to the platform collector unless
// it names its own, and opens egress only to where it exports.
func TestTraceEndpoint(t *testing.T) {
	t.Parallel()
	r := &Reconciler{Config: RuntimeConfig{TraceEndpoint: "observer.agentz-system.svc.cluster.local:4317"}}
	cases := []struct {
		telemetry agentzv1alpha1.TelemetryConfig
		endpoint  string
		service   string
	}{
		{
			telemetry: agentzv1alpha1.TelemetryConfig{Enabled: true},
			endpoint:  "http://observer.agentz-system.svc.cluster.local:4317",
			service:   "observer.agentz-system",
		},
		{
			telemetry: agentzv1alpha1.TelemetryConfig{Enabled: true, TraceEndpoint: "otel.ops.svc.cluster.local:4317"},
			endpoint:  "http://otel.ops.svc.cluster.local:4317",
			service:   "otel.ops",
		},
		{telemetry: agentzv1alpha1.TelemetryConfig{TraceEndpoint: "otel.ops.svc.cluster.local:4317"}},
	}
	for _, tc := range cases {
		agt := &agentzv1alpha1.Agent{
			ObjectMeta: metav1.ObjectMeta{Name: "helper", Namespace: "ws-1"},
			Spec:       agentzv1alpha1.AgentSpec{Telemetry: tc.telemetry},
		}
		var endpoint string
		for _, env := range r.runtimeEnv(agt, sandboxConfig{}) {
			if env.Name == "OPENCODE_OTLP_ENDPOINT" {
				endpoint = env.Value
			}
		}
		rule, err := r.buildEgressPolicySpec(agt, sandboxConfig{WorkspaceType: agentzv1alpha1.WorkspaceTypeCoding})
		if err != nil {
			t.Fatal(err)
		}
		var services []string
		for _, egress := range rule.Egress {
			for _, s := range egress.ToServices {
				if s.K8sService != nil {
					services = append(services, s.K8sService.ServiceName+"."+s.K8sService.Namespace)
				}
			}
		}
		exported := slices.ContainsFunc(services, func(s string) bool { return s == "observer.agentz-system" || s == "otel.ops" })
		if endpoint != tc.endpoint || exported != (tc.service != "") || (tc.service != "" && !slices.Contains(services, tc.service)) {
			t.Fatalf("%+v: endpoint %q, services %v", tc.telemetry, endpoint, services)
		}
	}
}
