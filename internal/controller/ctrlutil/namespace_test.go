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

// namespaceCase changes an existing namespace before the owner reconciles it.
// A nil change leaves the namespace the owner's own.
type namespaceCase struct {
	name   string
	change func(*corev1.Namespace)
}

// TestNamespaceOwnership refuses to adopt a namespace owned by another identity.
func TestNamespaceOwnership(t *testing.T) {
	scheme := runtime.NewScheme()
	utilruntime.Must(corev1.AddToScheme(scheme))
	utilruntime.Must(api.AddToScheme(scheme))
	owner := &api.Workspace{
		ObjectMeta: metav1.ObjectMeta{Name: "ws-1", UID: "workspace-uid"},
	}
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
		Name:        owner.Name,
		UID:         "namespace-uid",
		Labels:      maps.Clone(labels),
		Annotations: maps.Clone(annotations),
	}}
	existing.Labels["other"] = "keep"
	cases := []namespaceCase{
		{
			name:   "other tenant",
			change: func(ns *corev1.Namespace) { ns.Labels[api.TenantOrganizationIDLabel] = "tenant-2" },
		},
		{
			name:   "other workspace",
			change: func(ns *corev1.Namespace) { ns.Annotations[api.WorkspaceIDAnnotation] = "other" },
		},
		{
			name:   "missing organization",
			change: func(ns *corev1.Namespace) { delete(ns.Annotations, api.TenantOrganizationIDAnnotation) },
		},
		{
			name: "old controller",
			change: func(ns *corev1.Namespace) {
				ns.OwnerReferences = []metav1.OwnerReference{{Controller: new(true), UID: "old-uid"}}
			},
		},
		{name: "same workspace"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ns := existing.DeepCopy()
			if tc.change != nil {
				tc.change(ns)
			}
			c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(ns).Build()
			for range 2 {
				err := ReconcileNamespace(t.Context(), c, scheme, owner, labels, annotations)
				if tc.change == nil && err != nil {
					t.Fatal(err)
				}
				if tc.change != nil && !errors.Is(err, ErrNamespaceConflict) {
					t.Fatalf("expected identity conflict, got %v", err)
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
			kept := got.Labels["other"] == "keep"
			visible := got.Annotations[api.KubeArmorVisibilityAnnotation] == "process"
			if !metav1.IsControlledBy(got, owner) || !kept || !visible {
				t.Fatalf("unexpected namespace metadata: %+v", got.ObjectMeta)
			}
		})
	}
}
