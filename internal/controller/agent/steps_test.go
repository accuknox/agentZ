package agent

import (
	"slices"
	"testing"

	wfv1 "github.com/argoproj/argo-workflows/v4/pkg/apis/workflow/v1alpha1"
	ciliumapi "github.com/cilium/cilium/pkg/policy/api"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/accuknox/agentz/internal/skill"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// TestStepTemplate runs script steps on the Agent's runtime and egress,
// timing only the script itself, with a pod deadline that also bounds its
// start-up and that queue time never consumes.
func TestStepTemplate(t *testing.T) {
	t.Parallel()
	scheme := runtime.NewScheme()
	utilruntime.Must(agentzv1alpha1.AddToScheme(scheme))
	utilruntime.Must(wfv1.AddToScheme(scheme))
	agt := &agentzv1alpha1.Agent{
		ObjectMeta: metav1.ObjectMeta{Name: "helper", Namespace: "ws-1", UID: "agent-uid"},
		Spec:       agentzv1alpha1.AgentSpec{Image: "agent:test"},
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(agt).Build()
	r := &Reconciler{Client: c, Scheme: scheme, Config: RuntimeConfig{SinjectorCASecretName: "sinjector-ca", AgentCABundlePath: "/etc/ca.crt", AgentInitImage: "init:test"}}

	if err := r.reconcileStepTemplate(t.Context(), agt, sandboxConfig{Packages: []string{"python3"}}); err != nil {
		t.Fatal(err)
	}
	wft := &wfv1.WorkflowTemplate{}
	if err := c.Get(t.Context(), client.ObjectKey{Namespace: "ws-1", Name: "helper-steps"}, wft); err != nil {
		t.Fatal(err)
	}
	if !metav1.IsControlledBy(wft, agt) || wft.Labels["workflows.argoproj.io/controller-instanceid"] != "agentz" {
		t.Fatalf("template metadata = %+v", wft.ObjectMeta)
	}
	tmpl := &wft.Spec.Templates[0]
	if tmpl.Name != "script" || tmpl.Timeout != "" || tmpl.RetryStrategy != nil ||
		tmpl.ActiveDeadlineSeconds == nil || tmpl.ActiveDeadlineSeconds.String() != "{{=asInt(inputs.parameters.timeout) + 910}}" {
		t.Fatalf("deadline fields = timeout %q retry %v ADS %v", tmpl.Timeout, tmpl.RetryStrategy, tmpl.ActiveDeadlineSeconds)
	}
	if !slices.Equal(tmpl.Tolerations, []corev1.Toleration{{
		Key: "agentz.accuknox.com/step-kind", Operator: corev1.TolerationOpEqual, Value: "script", Effect: corev1.TaintEffectNoSchedule,
	}}) {
		t.Fatalf("tolerations = %v", tmpl.Tolerations)
	}
	if tmpl.SecurityContext.RunAsNonRoot != nil {
		t.Fatal("a pod-level runAsNonRoot stops Argo's root executor containers")
	}
	main := tmpl.Script.Container
	if main.SecurityContext.RunAsNonRoot == nil || !*main.SecurityContext.RunAsNonRoot {
		t.Fatal("the step container must run as non-root")
	}
	if main.Image != "agent:test" || !slices.Equal(main.Command, []string{"/agentz/step/agentz", "step", "--timeout={{inputs.parameters.timeout}}", "--", "{{inputs.parameters.interpreter}}"}) || tmpl.Script.Source != "{{inputs.parameters.source}}" {
		t.Fatalf("script = %+v", tmpl.Script)
	}
	env := map[string]string{}
	for _, item := range main.Env {
		if item.ValueFrom != nil {
			t.Fatalf("%s reads a Secret", item.Name)
		}
		env[item.Name] = item.Value
	}
	if env["HTTPS_PROXY"] != "http://helper-sinjector.ws-1.svc.cluster.local:4096" || env["SSL_CERT_FILE"] != "/etc/ca.crt" || env["NIX_PROFILES"] == "" {
		t.Fatalf("env = %v", env)
	}
	if env["AGENTZ_INPUTS"] != "/agentz/inputs" || env["AGENTZ_OUTPUTS"] != "/agentz/outputs" || env["AGENTZ_RESULT"] != "/agentz/outputs/result.json" ||
		!slices.ContainsFunc(main.VolumeMounts, func(m corev1.VolumeMount) bool { return m.MountPath == "/agentz/outputs" && !m.ReadOnly }) {
		t.Fatalf("step files: env %v mounts %v", env, main.VolumeMounts)
	}
	if tmpl.Metadata.Labels["agentz.accuknox.com/step-kind"] != "script" {
		t.Fatalf("pod labels = %v", tmpl.Metadata.Labels)
	}
	for _, name := range []string{"OPENCODE_PASSWORD", "AGENTZ_GATEWAY_TOKEN_PATH"} {
		if _, ok := env[name]; ok {
			t.Fatalf("step inherits the Agent's %s", name)
		}
	}
	for _, volume := range tmpl.Volumes {
		if volume.Projected != nil {
			t.Fatalf("step mounts a projected token volume %q", volume.Name)
		}
	}
	if len(tmpl.InitContainers) != 4 || main.Resources.Requests.Cpu().IsZero() || main.Resources.Requests.Memory().IsZero() {
		t.Fatalf("package staging or quota requests missing: inits=%d resources=%v", len(tmpl.InitContainers), main.Resources)
	}
	pinsParameterFiles(t, tmpl, "/agentz/outputs/result.json")
	runner := tmpl.InitContainers[1]
	if runner.Image != "init:test" || !slices.Equal(runner.Command, []string{"cp", "/usr/local/bin/agentz", "/agentz/step/agentz"}) || !*runner.SecurityContext.RunAsNonRoot {
		t.Fatalf("step runner init = %+v, want a non-root copy of the init image's agentz", runner.Container)
	}
}

// pinsParameterFiles checks that the files Argo's wait container reads as
// output parameters exist, owned by root in a sticky directory, before the
// step runs.
func pinsParameterFiles(t *testing.T, tmpl *wfv1.Template, files string) {
	t.Helper()
	init := tmpl.InitContainers[0]
	want := []string{"/bin/sh", "-c", "touch " + files + " && chmod 0666 " + files + " && chmod +t /agentz/outputs"}
	if !slices.Equal(init.Command, want) || *init.SecurityContext.RunAsUser != 0 || init.Image != tmpl.Script.Image {
		t.Fatalf("first init = %+v, want root running %q", init.Container, want)
	}
}

// TestBucketEgress lets general Workspaces' Agent and step pods reach the
// bucket host their presigned URLs name, bypassing the sinjector, and coding
// Workspaces not.
func TestBucketEgress(t *testing.T) {
	t.Parallel()
	agt := &agentzv1alpha1.Agent{ObjectMeta: metav1.ObjectMeta{Name: "helper", Namespace: "ws-1"}}
	reaches := func(rule *ciliumapi.Rule, service, fqdn string) bool {
		return slices.ContainsFunc(rule.Egress, func(e ciliumapi.EgressRule) bool {
			return slices.ContainsFunc(e.ToServices, func(s ciliumapi.Service) bool {
				return s.K8sService != nil && s.K8sService.ServiceName+"."+s.K8sService.Namespace == service
			}) || slices.ContainsFunc(e.ToFQDNs, func(f ciliumapi.FQDNSelector) bool { return f.MatchName == fqdn })
		})
	}
	for _, tt := range []struct {
		endpoint, service, fqdn string
	}{
		{"http://rustfs-svc.rustfs.svc.cluster.local:9000", "rustfs-svc.rustfs", ""},
		{"https://s3.example.com", "", "s3.example.com"},
	} {
		r := &Reconciler{Config: RuntimeConfig{GatewayURL: "http://agentz-gateway.agentz-system.svc.cluster.local:8090", SkillStore: skill.Config{Endpoint: tt.endpoint}}}
		general, err := r.buildEgressPolicySpec(agt, sandboxConfig{WorkspaceType: agentzv1alpha1.WorkspaceTypeGeneral})
		if err != nil {
			t.Fatal(err)
		}
		coding, err := r.buildEgressPolicySpec(agt, sandboxConfig{WorkspaceType: agentzv1alpha1.WorkspaceTypeCoding})
		if err != nil {
			t.Fatal(err)
		}
		if !reaches(general, tt.service, tt.fqdn) || reaches(coding, tt.service, tt.fqdn) {
			t.Fatalf("%s: general reaches %v, coding reaches %v", tt.endpoint, reaches(general, tt.service, tt.fqdn), reaches(coding, tt.service, tt.fqdn))
		}
		host := endpointHost(tt.endpoint)
		direct := slices.Contains(r.agentNoProxyHosts(agt, agentzv1alpha1.WorkspaceTypeGeneral), host)
		if !direct || slices.Contains(r.agentNoProxyHosts(agt, agentzv1alpha1.WorkspaceTypeCoding), host) {
			t.Fatalf("%s: NO_PROXY holds the bucket host for general %v; coding must not", tt.endpoint, direct)
		}
	}
}

// TestSubagentTemplate runs sub-agents headless on the Agent's image and
// configuration, with the sandbox's models and skills but none of the Agent's
// credentials, metered on the subagent flavor.
func TestSubagentTemplate(t *testing.T) {
	t.Parallel()
	scheme := runtime.NewScheme()
	utilruntime.Must(agentzv1alpha1.AddToScheme(scheme))
	utilruntime.Must(wfv1.AddToScheme(scheme))
	agt := &agentzv1alpha1.Agent{
		ObjectMeta: metav1.ObjectMeta{Name: "helper", Namespace: "ws-1", UID: "agent-uid"},
		Spec: agentzv1alpha1.AgentSpec{
			Image:     "agent:test",
			Telemetry: agentzv1alpha1.TelemetryConfig{Enabled: true, TraceEndpoint: "observer.agentz-system.svc.cluster.local:4317"},
		},
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(agt).Build()
	r := &Reconciler{Client: c, Scheme: scheme, Config: RuntimeConfig{SinjectorCASecretName: "sinjector-ca", AgentCABundlePath: "/etc/ca.crt"}}
	envCfg := sandboxConfig{
		Model: "pool/fast",
		Providers: map[string]*opencodeProviderFile{
			"pool":   {Models: map[string]opencodeModelFile{"fast": {}, "deep": {}}},
			"openai": {Models: map[string]opencodeModelFile{"gpt": {}}},
		},
	}
	if err := r.reconcileStepTemplate(t.Context(), agt, envCfg); err != nil {
		t.Fatal(err)
	}
	wft := &wfv1.WorkflowTemplate{}
	if err := c.Get(t.Context(), client.ObjectKey{Namespace: "ws-1", Name: "helper-steps"}, wft); err != nil {
		t.Fatal(err)
	}
	tmpl := wft.GetTemplateByName("subagent")
	if tmpl == nil {
		t.Fatalf("templates = %v, want a subagent template", wft.Spec.Templates)
	}
	pinsParameterFiles(t, tmpl, "/agentz/outputs/result.json /agentz/outputs/tokens.json")
	if tmpl.Metadata.Labels["agentz.accuknox.com/step-kind"] != "subagent" || !slices.Equal(tmpl.Tolerations, []corev1.Toleration{{
		Key: "agentz.accuknox.com/step-kind", Operator: corev1.TolerationOpEqual, Value: "subagent", Effect: corev1.TaintEffectNoSchedule,
	}}) {
		t.Fatalf("flavor: labels %v tolerations %v", tmpl.Metadata.Labels, tmpl.Tolerations)
	}
	if tmpl.ActiveDeadlineSeconds == nil || tmpl.ActiveDeadlineSeconds.String() != "{{=asInt(inputs.parameters.timeout) + 910}}" || tmpl.RetryStrategy != nil {
		t.Fatalf("deadline = %v retry = %v", tmpl.ActiveDeadlineSeconds, tmpl.RetryStrategy)
	}
	model := tmpl.Inputs.GetParameterByName("model")
	enum := make([]string, 0, len(model.Enum))
	for _, m := range model.Enum {
		enum = append(enum, m.String())
	}
	if model.Default.String() != "pool/fast" || !slices.Equal(enum, []string{"openai/gpt", "pool/deep", "pool/fast"}) {
		t.Fatalf("model parameter = default %v enum %v", model.Default, enum)
	}
	main := tmpl.Script.Container
	if main.Image != "agent:test" || tmpl.Script.Source != "{{inputs.parameters.prompt}}" ||
		!slices.Equal(main.Command, []string{"/agentz/step/agentz", "step", "--timeout={{inputs.parameters.timeout}}", "--", "/bin/agentz", "subagent", "--model={{inputs.parameters.model}}"}) {
		t.Fatalf("container = image %s command %v source %q", main.Image, main.Command, tmpl.Script.Source)
	}
	if main.SecurityContext.RunAsNonRoot == nil || !*main.SecurityContext.RunAsNonRoot {
		t.Fatal("the sub-agent must run as non-root")
	}
	env := map[string]string{}
	for _, item := range main.Env {
		if item.ValueFrom != nil {
			t.Fatalf("%s reads a Secret", item.Name)
		}
		env[item.Name] = item.Value
	}
	for _, name := range []string{"OPENCODE_PASSWORD", "AGENTZ_GATEWAY_TOKEN_PATH", "AGENTZ_BROWSER_TOKEN_PATH", "AGENTZ_TOOLS_PATH"} {
		if _, ok := env[name]; ok {
			t.Fatalf("sub-agent inherits the Agent's %s", name)
		}
	}
	want := map[string]string{
		"OPENCODE_CONFIG":              "/etc/agentz/opencode/opencode.json",
		"AGENTZ_IMMUTABLE_SKILLS_PATH": "/var/lib/agentz/skills/immutable",
		"HTTPS_PROXY":                  "http://helper-sinjector.ws-1.svc.cluster.local:4096",
		"OPENCODE_ENABLE_TELEMETRY":    "true",
		"OPENCODE_DISABLE_LOGS":        "true",
		"OPENCODE_OTLP_ENDPOINT":       "http://observer.agentz-system.svc.cluster.local:4317",
		"OPENCODE_RESOURCE_ATTRIBUTES": "agentz.agent_name=helper,agentz.tenant_namespace=ws-1",
		"AGENTZ_OUTPUTS":               "/agentz/outputs",
	}
	for name, value := range want {
		if env[name] != value {
			t.Errorf("env %s = %q, want %q", name, env[name], value)
		}
	}
	mounts := map[string]corev1.VolumeMount{}
	for _, m := range main.VolumeMounts {
		mounts[m.MountPath] = m
	}
	volumes := map[string]corev1.Volume{}
	for _, v := range tmpl.Volumes {
		if v.Projected != nil {
			t.Fatalf("sub-agent mounts a projected token volume %q", v.Name)
		}
		volumes[v.Name] = v
	}
	config, skills := mounts["/etc/agentz/opencode"], mounts["/var/lib/agentz/skills/immutable"]
	if !config.ReadOnly || volumes[config.Name].ConfigMap == nil || volumes[config.Name].ConfigMap.Name != "helper" {
		t.Fatalf("configuration mount = %+v volume %+v", config, volumes[config.Name])
	}
	if !skills.ReadOnly || skills.SubPath != "immutable-skills" || volumes[skills.Name].PersistentVolumeClaim == nil ||
		volumes[skills.Name].PersistentVolumeClaim.ClaimName != "helper-nix" {
		t.Fatalf("skills mount = %+v volume %+v", skills, volumes[skills.Name])
	}
	if _, ok := mounts["/home/agentz"]; ok {
		t.Fatal("a sub-agent's home must be ephemeral, not the Agent's")
	}
}
