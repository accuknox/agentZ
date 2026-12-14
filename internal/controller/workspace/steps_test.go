package workspace

import (
	"testing"

	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// TestStepExecutor gives Argo's executor a token that can only report task results.
func TestStepExecutor(t *testing.T) {
	t.Parallel()
	scheme := runtime.NewScheme()
	utilruntime.Must(corev1.AddToScheme(scheme))
	utilruntime.Must(rbacv1.AddToScheme(scheme))
	utilruntime.Must(agentzv1alpha1.AddToScheme(scheme))
	workspace := &agentzv1alpha1.Workspace{
		ObjectMeta: metav1.ObjectMeta{Name: "ws-1", UID: "ws-uid"},
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(workspace).Build()
	r := &Reconciler{Direct: c, Scheme: scheme}

	for range 2 {
		err := r.reconcileStepExecutor(t.Context(), workspace, map[string]string{"managed": "true"})
		if err != nil {
			t.Fatal(err)
		}
	}
	token := &corev1.Secret{}
	key := client.ObjectKey{
		Namespace: "ws-1",
		Name:      "agentz-step-executor.service-account-token",
	}
	if err := c.Get(t.Context(), key, token); err != nil {
		t.Fatal(err)
	}
	executor := token.Annotations[corev1.ServiceAccountNameKey] == "agentz-step-executor"
	serviceToken := token.Type == corev1.SecretTypeServiceAccountToken
	if !serviceToken || !executor || !metav1.IsControlledBy(token, workspace) {
		t.Fatalf("token Secret = %+v", token)
	}
	key.Name = "agentz-step-executor"
	role := &rbacv1.Role{}
	if err := c.Get(t.Context(), key, role); err != nil {
		t.Fatal(err)
	}
	want := rbacv1.PolicyRule{
		APIGroups: []string{"argoproj.io"},
		Resources: []string{"workflowtaskresults"},
		Verbs:     []string{"create", "patch"},
	}
	if len(role.Rules) != 1 || role.Rules[0].String() != want.String() {
		t.Fatalf("executor rules = %v", role.Rules)
	}
	binding := &rbacv1.RoleBinding{}
	if err := c.Get(t.Context(), key, binding); err != nil {
		t.Fatal(err)
	}
	bound := len(binding.Subjects) == 1 && binding.Subjects[0].Name == "agentz-step-executor"
	if binding.RoleRef.Name != role.Name || !bound {
		t.Fatalf("binding = %+v", binding)
	}
}
