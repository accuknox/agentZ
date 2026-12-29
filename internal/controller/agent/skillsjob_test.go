package agent

import (
	"slices"
	"testing"

	corev1 "k8s.io/api/core/v1"

	"github.com/accuknox/agentz/internal/skill"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// TestOnlyTheSkillsJobHoldsTheBucketCredential keeps the credential that signs
// artifacts away from the pod that runs an agent's tools, scripts and plugins.
func TestOnlyTheSkillsJobHoldsTheBucketCredential(t *testing.T) {
	t.Parallel()
	r := &Reconciler{
		Config: RuntimeConfig{TenantPods: tenantPods, GatewayTokenAudience: "agentz-gateway"},
	}
	agt := testAgent(agentzv1alpha1.AgentSpec{Browser: agentzv1alpha1.BrowserConfig{Enabled: true}})
	holds := func(pod corev1.PodSpec) bool {
		return slices.ContainsFunc(pod.Volumes, func(volume corev1.Volume) bool {
			return volume.Secret != nil && volume.Secret.SecretName == skill.BucketSecretName
		})
	}
	if !holds(r.buildSkillsJob(agt, nil, agentzv1alpha1.Placement{}).Spec.Template.Spec) {
		t.Fatal("the skills job cannot read the bucket")
	}

	pod := r.buildDeployment(agt, tiers.Free, 1, "hash", sandboxConfig{}, testEnvironment).Spec.Template.Spec
	if holds(pod) {
		t.Fatal("the agent pod mounts the bucket credential")
	}
	if pod.AutomountServiceAccountToken == nil || *pod.AutomountServiceAccountToken {
		t.Fatal("the agent pod mounts a Kubernetes API token")
	}
	for _, volume := range pod.Volumes {
		if volume.Projected == nil {
			continue
		}
		for _, source := range volume.Projected.Sources {
			token := source.ServiceAccountToken
			if token != nil && token.Audience != "agentz-gateway" {
				t.Fatalf("volume %s holds a token for %q", volume.Name, token.Audience)
			}
		}
	}
	for _, container := range slices.Concat(pod.InitContainers, pod.Containers) {
		if len(container.EnvFrom) > 0 {
			t.Fatalf("%s reads whole Secrets into its environment", container.Name)
		}
		for _, env := range container.Env {
			secret := env.ValueFrom != nil && env.ValueFrom.SecretKeyRef != nil
			if secret && env.ValueFrom.SecretKeyRef.Name == skill.BucketSecretName {
				t.Fatalf("%s reads the bucket credential as %s", container.Name, env.Name)
			}
		}
	}
}
