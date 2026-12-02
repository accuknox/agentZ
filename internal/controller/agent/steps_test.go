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

type stepTemplateCase struct {
	kind  agentzv1alpha1.StepKind
	files string
}

// TestStepTemplates runs every step kind without the Agent's credentials, as
// non-root, metered on its kind's flavor, with a pod deadline that bounds
// start-up but that queue time never consumes.
func TestStepTemplates(t *testing.T) {
	t.Parallel()
	scheme := runtime.NewScheme()
	utilruntime.Must(corev1.AddToScheme(scheme))
	utilruntime.Must(agentzv1alpha1.AddToScheme(scheme))
	utilruntime.Must(wfv1.AddToScheme(scheme))
	agt := &agentzv1alpha1.Agent{
		ObjectMeta: metav1.ObjectMeta{Name: "helper", Namespace: "ws-1", UID: "agent-uid"},
		Spec:       agentzv1alpha1.AgentSpec{Image: "agent:test"},
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(agt).Build()
	r := &Reconciler{
		Client: c,
		Scheme: scheme,
		Config: RuntimeConfig{AgentInitImage: "init:test"},
	}
	envCfg := sandboxConfig{
		Model:    "pool/fast",
		Packages: []string{"python3"},
		Providers: map[string]*opencodeProviderFile{
			"pool":   {Models: map[string]opencodeModelFile{"fast": {}, "deep": {}}},
			"openai": {Models: map[string]opencodeModelFile{"gpt": {}}},
		},
	}
	if err := r.reconcileSteps(t.Context(), agt, envCfg); err != nil {
		t.Fatal(err)
	}
	key := client.ObjectKey{Namespace: "ws-1", Name: "helper-worker"}
	if err := c.Get(t.Context(), key, &corev1.ServiceAccount{}); err != nil {
		t.Fatalf("worker ServiceAccount: %v", err)
	}
	key.Name = "helper-steps"
	wft := &wfv1.WorkflowTemplate{}
	if err := c.Get(t.Context(), key, wft); err != nil {
		t.Fatal(err)
	}

	cases := []stepTemplateCase{
		{kind: agentzv1alpha1.StepKindScript, files: "/agentz/outputs/result.json"},
		{
			kind:  agentzv1alpha1.StepKindSubagent,
			files: "/agentz/outputs/result.json /agentz/outputs/tokens.json",
		},
	}
	for _, tc := range cases {
		tmpl := wft.GetTemplateByName(string(tc.kind))
		if tmpl == nil {
			t.Fatalf("no %s template", tc.kind)
		}
		main := tmpl.Script.Container
		for _, item := range main.Env {
			credential := item.ValueFrom != nil || item.Name == "OPENCODE_PASSWORD" || item.Name == "AGENTZ_GATEWAY_TOKEN_PATH"
			if credential {
				t.Fatalf("%s step inherits the Agent's %s", tc.kind, item.Name)
			}
		}
		for _, volume := range tmpl.Volumes {
			if volume.Projected != nil {
				t.Fatalf("%s step mounts a projected token volume %q", tc.kind, volume.Name)
			}
		}
		for _, mount := range main.VolumeMounts {
			if mount.MountPath == agentHomeDir {
				t.Fatalf("%s step mounts the Agent's home", tc.kind)
			}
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
		if !slices.Equal(tmpl.Tolerations, []corev1.Toleration{toleration}) {
			t.Fatalf("%s tolerations = %v", tc.kind, tmpl.Tolerations)
		}
		init := tmpl.InitContainers[0]
		want := []string{"/bin/sh", "-c", "touch " + tc.files + " && chmod 0666 " + tc.files + " && chmod +t /agentz/outputs"}
		if !slices.Equal(init.Command, want) || *init.SecurityContext.RunAsUser != 0 {
			t.Fatalf("%s first init = %+v, want root running %q", tc.kind, init.Container, want)
		}
		runner := tmpl.InitContainers[1]
		timed := main.Command[0] == "/agentz/step/agentz" && main.Command[2] == "--timeout={{inputs.parameters.timeout}}"
		if runner.Image != "init:test" || !timed {
			t.Fatalf("%s step is not timed by the init image's runner: init %s command %v", tc.kind, runner.Image, main.Command)
		}
	}

	model := wft.GetTemplateByName(string(agentzv1alpha1.StepKindSubagent)).Inputs.GetParameterByName("model")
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

// TestBucketEgress lets general Workspaces' Agent and step pods reach the
// bucket host their presigned URLs name, bypassing the sinjector, and coding
// Workspaces not.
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
		general, err := r.buildEgressPolicySpec(agt, sandboxConfig{WorkspaceType: agentzv1alpha1.WorkspaceTypeGeneral})
		if err != nil {
			t.Fatal(err)
		}
		coding, err := r.buildEgressPolicySpec(agt, sandboxConfig{WorkspaceType: agentzv1alpha1.WorkspaceTypeCoding})
		if err != nil {
			t.Fatal(err)
		}
		generalReaches, codingReaches := reaches(general, tc.service, tc.fqdn), reaches(coding, tc.service, tc.fqdn)
		if !generalReaches || codingReaches {
			t.Fatalf("%s: general reaches %v, coding reaches %v", tc.endpoint, generalReaches, codingReaches)
		}
		host := endpointHost(tc.endpoint)
		direct := slices.Contains(r.agentNoProxyHosts(agt, agentzv1alpha1.WorkspaceTypeGeneral), host)
		if !direct || slices.Contains(r.agentNoProxyHosts(agt, agentzv1alpha1.WorkspaceTypeCoding), host) {
			t.Fatalf("%s: NO_PROXY holds the bucket host for general %v; coding must not", tc.endpoint, direct)
		}
	}
}
