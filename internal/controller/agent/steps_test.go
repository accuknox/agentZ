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

// TestStepTemplate runs script steps on the Agent's runtime and egress, with
// a running deadline that queue time never consumes.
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
	r := &Reconciler{Client: c, Scheme: scheme, Config: RuntimeConfig{SinjectorCASecretName: "sinjector-ca", AgentCABundlePath: "/etc/ca.crt"}}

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
	tmpl := wft.Spec.Templates[0]
	if tmpl.Name != "script" || tmpl.Timeout != "" || tmpl.RetryStrategy != nil ||
		tmpl.ActiveDeadlineSeconds == nil || tmpl.ActiveDeadlineSeconds.String() != "{{inputs.parameters.timeout}}" {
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
	if main.Image != "agent:test" || !slices.Equal(main.Command, []string{"{{inputs.parameters.interpreter}}"}) || tmpl.Script.Source != "{{inputs.parameters.source}}" {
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
	if len(tmpl.InitContainers) != 2 || main.Resources.Requests.Cpu().IsZero() || main.Resources.Requests.Memory().IsZero() {
		t.Fatalf("package staging or quota requests missing: inits=%d resources=%v", len(tmpl.InitContainers), main.Resources)
	}
}

// TestBucketEgress lets general Workspaces' Agent and step pods reach the
// bucket host their presigned URLs name, and coding Workspaces not.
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
	}
}
