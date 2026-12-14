package agent

import (
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// TestPlatformEnvNamesCoverForcedEnv keeps every variable the controller
// sets on the Agent container out of reach of user env and secret keys.
func TestPlatformEnvNamesCoverForcedEnv(t *testing.T) {
	t.Parallel()
	agt := &agentzv1alpha1.Agent{
		ObjectMeta: metav1.ObjectMeta{Name: "helper", Namespace: "ws-1"},
		Spec: agentzv1alpha1.AgentSpec{
			Memory: agentzv1alpha1.MemoryConfig{Enabled: true},
			Telemetry: agentzv1alpha1.TelemetryConfig{
				Enabled:       true,
				TraceEndpoint: "observer.agentz-system:4317",
			},
		},
	}
	r := &Reconciler{
		Config: RuntimeConfig{GatewayURL: "http://gateway.agentz-system.svc.cluster.local:8090"},
	}
	env := r.agentEnv(agt, sandboxConfig{WorkspaceType: agentzv1alpha1.WorkspaceTypeGeneral})
	if len(env) == 0 {
		t.Fatal("agentEnv() set no variables")
	}
	for _, item := range env {
		if !agentzv1alpha1.IsPlatformEnvName(item.Name) {
			t.Errorf("forced env %s is not a platform env name", item.Name)
		}
	}
}
