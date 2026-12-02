package agent

import (
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"slices"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// TestOpenCodeServerCredential runs every Agent behind a stable password that
// only reaches OpenCode through its Secret.
func TestOpenCodeServerCredential(t *testing.T) {
	t.Parallel()
	scheme := runtime.NewScheme()
	utilruntime.Must(corev1.AddToScheme(scheme))
	utilruntime.Must(appsv1.AddToScheme(scheme))
	utilruntime.Must(agentzv1alpha1.AddToScheme(scheme))
	agt := &agentzv1alpha1.Agent{
		ObjectMeta: metav1.ObjectMeta{Name: "helper", Namespace: "tenant", UID: "agent-uid"},
		Spec: agentzv1alpha1.AgentSpec{
			Image: "agent:test",
			Env: []corev1.EnvVar{
				{Name: "OPENCODE_PASSWORD", Value: "chosen-by-user"},
				{Name: "OPENCODE_DB", Value: "opencode-dev.db"},
			},
		},
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(agt).Build()
	r := &Reconciler{Client: c, Scheme: scheme}

	if err := r.reconcileOpenCodeSecret(t.Context(), agt); err != nil {
		t.Fatal(err)
	}
	secret := &corev1.Secret{}
	key := client.ObjectKey{Namespace: agt.Namespace, Name: agt.Name + agentzv1alpha1.OpenCodeSecretSuffix}
	if err := c.Get(t.Context(), key, secret); err != nil {
		t.Fatal(err)
	}
	password := string(secret.Data[agentzv1alpha1.OpenCodePasswordKey])
	if len(password) < 26 {
		t.Fatalf("password has %d characters, want at least 26", len(password))
	}
	if !metav1.IsControlledBy(secret, agt) {
		t.Fatal("Secret is not controlled by its Agent")
	}
	if err := r.reconcileOpenCodeSecret(t.Context(), agt); err != nil {
		t.Fatal(err)
	}
	if err := c.Get(t.Context(), key, secret); err != nil {
		t.Fatal(err)
	}
	if string(secret.Data[agentzv1alpha1.OpenCodePasswordKey]) != password {
		t.Fatal("reconcile rotated the password under a running pod")
	}
	var service struct{ Password string }
	if err := json.Unmarshal(secret.Data[opencodeServiceKey], &service); err != nil || service.Password != password {
		t.Fatalf("service config %q does not hold the password: %v", secret.Data[opencodeServiceKey], err)
	}

	if err := r.reconcileDeployment(t.Context(), agt, "hash", sandboxConfig{}, true); err != nil {
		t.Fatal(err)
	}
	deployment := &appsv1.Deployment{}
	if err := c.Get(t.Context(), client.ObjectKeyFromObject(agt), deployment); err != nil {
		t.Fatal(err)
	}
	opencode := deployment.Spec.Template.Spec.Containers[0]
	if !slices.Contains(opencode.Args, "--service") {
		t.Fatalf("args = %v, want OpenCode to run as a service, which recovers interrupted work on start", opencode.Args)
	}
	volumes := deployment.Spec.Template.Spec.Volumes
	served := slices.ContainsFunc(volumes, func(volume corev1.Volume) bool {
		return volume.Name == opencodeServiceVolume && volume.Secret != nil && volume.Secret.SecretName == key.Name &&
			slices.Equal(volume.Secret.Items, []corev1.KeyToPath{{Key: opencodeServiceKey, Path: opencodeServiceKey}})
	})
	mounted := slices.ContainsFunc(opencode.VolumeMounts, func(mount corev1.VolumeMount) bool {
		return mount.Name == opencodeServiceVolume && mount.MountPath == opencodeServicePath && mount.SubPath == opencodeServiceKey && mount.ReadOnly
	})
	if !served || !mounted {
		t.Fatalf("service config is not mounted at %s", opencodeServicePath)
	}
	env := map[string]corev1.EnvVar{}
	for _, item := range opencode.Env {
		if _, ok := env[item.Name]; ok {
			t.Fatalf("%s is set twice", item.Name)
		}
		env[item.Name] = item
	}
	if got := env["OPENCODE_DB"].Value; got != "opencode.db" {
		t.Fatalf("OPENCODE_DB = %q, want opencode.db", got)
	}
	ref := env["OPENCODE_PASSWORD"]
	if ref.Value != "" || ref.ValueFrom == nil || ref.ValueFrom.SecretKeyRef == nil {
		t.Fatalf("OPENCODE_PASSWORD = %+v, want a Secret reference", ref)
	}
	if ref.ValueFrom.SecretKeyRef.Name != key.Name || ref.ValueFrom.SecretKeyRef.Key != agentzv1alpha1.OpenCodePasswordKey {
		t.Fatalf("OPENCODE_PASSWORD references %+v, want %s/%s", ref.ValueFrom.SecretKeyRef, key.Name, agentzv1alpha1.OpenCodePasswordKey)
	}
	for _, name := range []string{"OPENCODE_SERVER_PASSWORD", "OPENCODE_EXPERIMENTAL_PLAN_MODE", "OPENCODE_CLIENT", "OPENCODE_DISABLE_SHARE"} {
		if _, ok := env[name]; ok {
			t.Fatalf("%s is set, but OpenCode v2 does not read it", name)
		}
	}
	if _, ok := env["OPENCODE_ENABLE_TELEMETRY"]; ok {
		t.Fatal("OPENCODE_ENABLE_TELEMETRY is set, but any value enables the otel plugin")
	}
	if slices.ContainsFunc(append(opencode.Command, opencode.Args...), func(arg string) bool {
		return strings.Contains(arg, password)
	}) {
		t.Fatal("password appears in the container command line")
	}
}

// TestOpenCodeSecretRefusesForeignSecret keeps a pre-planted Secret from
// choosing an Agent's password.
func TestOpenCodeSecretRefusesForeignSecret(t *testing.T) {
	t.Parallel()
	scheme := runtime.NewScheme()
	utilruntime.Must(corev1.AddToScheme(scheme))
	utilruntime.Must(agentzv1alpha1.AddToScheme(scheme))
	agt := &agentzv1alpha1.Agent{ObjectMeta: metav1.ObjectMeta{Name: "helper", Namespace: "tenant", UID: "agent-uid"}}
	planted := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: agt.Name + agentzv1alpha1.OpenCodeSecretSuffix, Namespace: agt.Namespace},
		Data:       map[string][]byte{agentzv1alpha1.OpenCodePasswordKey: []byte("known")},
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(agt, planted).Build()
	r := &Reconciler{Client: c, Scheme: scheme}
	if err := r.reconcileOpenCodeSecret(t.Context(), agt); err == nil {
		t.Fatal("adopted a Secret that the Agent does not control")
	}
}

// TestAgentReadyAfterOpenCodeSettles keeps an Agent unready while OpenCode
// serves the empty catalog it reports before its plugins activate.
func TestAgentReadyAfterOpenCodeSettles(t *testing.T) {
	t.Parallel()
	agt := &agentzv1alpha1.Agent{
		ObjectMeta: metav1.ObjectMeta{Name: "helper", Namespace: "tenant"},
		Spec:       agentzv1alpha1.AgentSpec{Image: "agent:test"},
	}
	opencode := (&Reconciler{}).buildDeployment(agt, "hash", sandboxConfig{}, true).Spec.Template.Spec.Containers[0]
	probe := opencode.StartupProbe
	if probe == nil || probe.Exec == nil {
		t.Fatalf("startup probe = %+v, want an exec probe", probe)
	}
	if budget := probe.PeriodSeconds * probe.FailureThreshold; budget < 300 {
		t.Fatalf("startup budget is %ds, want at least 5 minutes for a starved node", budget)
	}

	for _, tc := range []struct {
		name     string
		password string
		status   int
		body     string
		ready    bool
	}{
		{name: "starting", password: "secret", status: http.StatusServiceUnavailable, body: `{"code":"service_starting"}`},
		{name: "plugins activating", password: "secret", status: http.StatusOK, body: `{"location":{"directory":"/home/agentz"},"data":[]}`},
		{name: "settled", password: "secret", status: http.StatusOK, body: `{"location":{"directory":"/home/agentz"},"data":[{"id":"agentz.tools"}]}`, ready: true},
		{name: "wrong password", password: "other", status: http.StatusOK, body: `{"data":[{"id":"agentz.tools"}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				user, password, _ := r.BasicAuth()
				if r.URL.Path != "/api/plugin" || user != "opencode" || password != "secret" {
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer server.Close()
			_, port, _ := net.SplitHostPort(server.Listener.Addr().String())
			command := slices.Clone(probe.Exec.Command)
			script := command[len(command)-1]
			command[len(command)-1] = strings.Replace(script, "/127.0.0.1/4096", "/127.0.0.1/"+port, 1)
			if command[len(command)-1] == script {
				t.Fatalf("probe %q does not dial OpenCode on 127.0.0.1:4096", script)
			}
			cmd := exec.CommandContext(t.Context(), command[0], command[1:]...)
			cmd.Env = []string{"OPENCODE_PASSWORD=" + tc.password, "PATH=/usr/bin:/bin"}
			if err := cmd.Run(); (err == nil) != tc.ready {
				t.Fatalf("probe error = %v, want ready %v", err, tc.ready)
			}
		})
	}
}
