package agent

import (
	"encoding/json"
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
	key := client.ObjectKey{
		Namespace: agt.Namespace,
		Name:      agt.Name + agentzv1alpha1.OpenCodeSecretSuffix,
	}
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
	var service map[string]string
	err := json.Unmarshal(secret.Data[opencodeServiceKey], &service)
	if err != nil || service["password"] != password {
		t.Fatalf("service config %q does not hold the password: %v", secret.Data[opencodeServiceKey], err)
	}

	_, err = r.reconcileDeployment(t.Context(), agt, "hash", sandboxConfig{Environment: "registry.test/env@sha256:1"}, 1)
	if err != nil {
		t.Fatal(err)
	}
	deployment := &appsv1.Deployment{}
	if err := c.Get(t.Context(), client.ObjectKeyFromObject(agt), deployment); err != nil {
		t.Fatal(err)
	}
	opencode := deployment.Spec.Template.Spec.Containers[0]
	if !slices.Contains(opencode.Args, "--service") {
		t.Fatalf(
			"args = %v, want OpenCode to run as a service, which recovers interrupted work on start",
			opencode.Args,
		)
	}
	served := slices.ContainsFunc(deployment.Spec.Template.Spec.Volumes, func(v corev1.Volume) bool {
		items := []corev1.KeyToPath{{Key: opencodeServiceKey, Path: "opencode/" + opencodeServiceKey}}
		return v.Name == opencodeServiceVolume && v.Secret != nil && v.Secret.SecretName == key.Name &&
			slices.Equal(v.Secret.Items, items)
	})
	mounted := slices.ContainsFunc(opencode.VolumeMounts, func(m corev1.VolumeMount) bool {
		return m.Name == opencodeServiceVolume && m.MountPath == opencodeConfigHome && m.ReadOnly
	})
	if !served || !mounted {
		t.Fatalf("service config is not mounted under %s", opencodeConfigHome)
	}
	env := map[string]corev1.EnvVar{}
	for _, item := range opencode.Env {
		if _, ok := env[item.Name]; ok {
			t.Fatalf("%s is set twice", item.Name)
		}
		env[item.Name] = item
	}
	if got := env["XDG_CONFIG_HOME"].Value; got != opencodeConfigHome {
		t.Fatalf("XDG_CONFIG_HOME = %q, want %s, where OpenCode finds service.json", got, opencodeConfigHome)
	}
	if got := env["OPENCODE_DB"].Value; got != "opencode.db" {
		t.Fatalf("OPENCODE_DB = %q, want opencode.db", got)
	}
	ref := env["OPENCODE_PASSWORD"]
	if ref.Value != "" || ref.ValueFrom == nil || ref.ValueFrom.SecretKeyRef == nil {
		t.Fatalf("OPENCODE_PASSWORD = %+v, want a Secret reference", ref)
	}
	secretRef := ref.ValueFrom.SecretKeyRef
	if secretRef.Name != key.Name || secretRef.Key != agentzv1alpha1.OpenCodePasswordKey {
		t.Fatalf(
			"OPENCODE_PASSWORD references %+v, want %s/%s",
			secretRef, key.Name, agentzv1alpha1.OpenCodePasswordKey,
		)
	}
	if _, ok := env["OPENCODE_ENABLE_TELEMETRY"]; ok {
		t.Fatal("OPENCODE_ENABLE_TELEMETRY is set, but any value enables the otel plugin")
	}
	for _, arg := range append(opencode.Command, opencode.Args...) {
		if strings.Contains(arg, password) {
			t.Fatal("password appears in the container command line")
		}
	}
}

// TestOpenCodeSecretRefusesForeignSecret keeps a pre-planted Secret from
// choosing an Agent's password.
func TestOpenCodeSecretRefusesForeignSecret(t *testing.T) {
	t.Parallel()
	scheme := runtime.NewScheme()
	utilruntime.Must(corev1.AddToScheme(scheme))
	utilruntime.Must(agentzv1alpha1.AddToScheme(scheme))
	agt := &agentzv1alpha1.Agent{
		ObjectMeta: metav1.ObjectMeta{Name: "helper", Namespace: "tenant", UID: "agent-uid"},
	}
	planted := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      agt.Name + agentzv1alpha1.OpenCodeSecretSuffix,
			Namespace: agt.Namespace,
		},
		Data: map[string][]byte{agentzv1alpha1.OpenCodePasswordKey: []byte("known")},
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(agt, planted).Build()
	r := &Reconciler{Client: c, Scheme: scheme}
	if err := r.reconcileOpenCodeSecret(t.Context(), agt); err == nil {
		t.Fatal("adopted a Secret that the Agent does not control")
	}
}
