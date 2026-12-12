package ctrlutil

import (
	"errors"
	"maps"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	api "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

func TestNamespaceOwnership(t *testing.T) {
	scheme := runtime.NewScheme()
	utilruntime.Must(corev1.AddToScheme(scheme))
	utilruntime.Must(api.AddToScheme(scheme))
	owner := &api.Workspace{ObjectMeta: metav1.ObjectMeta{Name: "ws-1", UID: "workspace-uid"}}
	labels := map[string]string{
		api.TenantManagedByLabel:      api.TenantManagedByValue,
		api.WorkspaceNameLabel:        owner.Name,
		api.TenantOrganizationIDLabel: "tenant-1",
	}
	annotations := map[string]string{
		api.WorkspaceIDAnnotation:          "workspace-id",
		api.TenantOrganizationIDAnnotation: "org-id",
	}
	existing := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{
		Name: owner.Name, UID: "namespace-uid", Labels: maps.Clone(labels), Annotations: maps.Clone(annotations),
	}}
	existing.Labels["other"] = "keep"
	for _, tc := range []struct {
		name   string
		change func(*corev1.Namespace)
	}{
		{"other tenant", func(ns *corev1.Namespace) { ns.Labels[api.TenantOrganizationIDLabel] = "tenant-2" }},
		{"other workspace", func(ns *corev1.Namespace) { ns.Annotations[api.WorkspaceIDAnnotation] = "other" }},
		{"missing organization", func(ns *corev1.Namespace) { delete(ns.Annotations, api.TenantOrganizationIDAnnotation) }},
		{"old controller", func(ns *corev1.Namespace) {
			ns.OwnerReferences = []metav1.OwnerReference{{Controller: new(true), UID: "old-uid"}}
		}},
		{"same workspace", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ns := existing.DeepCopy()
			if tc.change != nil {
				tc.change(ns)
			}
			c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(ns).Build()
			for range 2 {
				err := ReconcileNamespace(t.Context(), c, scheme, owner, labels, annotations)
				if tc.change != nil {
					if !errors.Is(err, ErrNamespaceConflict) {
						t.Fatalf("expected identity conflict, got %v", err)
					}
				} else if err != nil {
					t.Fatal(err)
				}
			}
			got := &corev1.Namespace{}
			if err := c.Get(t.Context(), client.ObjectKeyFromObject(ns), got); err != nil {
				t.Fatal(err)
			}
			if tc.change != nil {
				if got.ResourceVersion != ns.ResourceVersion {
					t.Fatal("modified a foreign namespace")
				}
				return
			}
			if !metav1.IsControlledBy(got, owner) || got.Labels["other"] != "keep" || got.Annotations[api.KubeArmorVisibilityAnnotation] != "process" {
				t.Fatalf("unexpected namespace metadata: %+v", got.ObjectMeta)
			}
		})
	}
}
