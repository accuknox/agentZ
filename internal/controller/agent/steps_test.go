package agent

import (
	"reflect"
	"slices"
	"testing"

	wfv1 "github.com/argoproj/argo-workflows/v4/pkg/apis/workflow/v1alpha1"
	ciliumapi "github.com/cilium/cilium/pkg/policy/api"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	"k8s.io/apimachinery/pkg/api/resource"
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

// TestStepTemplates runs every step kind on the Agent's environment, as
// non-root, and without the Agent's credentials or claim. Each step is metered
// on its kind's flavor, sized, prioritised and placed by the Tenant's tier. Its
// pod deadline bounds start-up, but queue time never consumes it. Sub-agents
// load the sandbox's skills as inputs.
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
		Config: RuntimeConfig{TenantPods: tenantPods},
	}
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
		Model: "pool/fast",
		Providers: map[string]*opencodeProviderFile{
			"pool":   {Models: map[string]opencodeModelFile{"fast": {}, "deep": {}}},
			"openai": {Models: map[string]opencodeModelFile{"gpt": {}}},
		},
		Skills: []skill.ManifestSkill{{Namespace: "org-acme", Name: "pdf", Version: 3}},
	}
	if err := r.reconcileSteps(t.Context(), agt, tier, envCfg, testEnvironment); err != nil {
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

	environmentMount := corev1.VolumeMount{
		Name:      agentzv1alpha1.EnvironmentVolume,
		MountPath: "/nix",
		SubPath:   "nix",
		ReadOnly:  true,
	}
	environment := func(mount corev1.VolumeMount) bool { return reflect.DeepEqual(mount, environmentMount) }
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
		timed := main.Command[0] == "/nix/var/agentz/runtime/bin/agentz" &&
			main.Command[2] == "--timeout={{inputs.parameters.timeout}}"
		if !timed {
			t.Fatalf("%s step is not timed by the environment's runner: %v", tc.kind, main.Command)
		}
	}

	skills := wft.GetTemplateByName(string(agentzv1alpha1.StepKindScript)).Inputs.Artifacts
	if len(skills) != 0 {
		t.Fatalf("script inputs = %v, want none", skills)
	}
	subagent := wft.GetTemplateByName(string(agentzv1alpha1.StepKindSubagent))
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
			t.Fatalf("%s: NO_PROXY holds the bucket host for general %v, but coding must not", tc.endpoint, direct)
		}
	}
}
