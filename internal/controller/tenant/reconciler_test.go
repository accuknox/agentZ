package tenant

import (
	"context"
	"testing"

	slimv1 "github.com/cilium/cilium/pkg/k8s/slim/k8s/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"

	corev1 "k8s.io/api/core/v1"

	ciliumv2 "github.com/cilium/cilium/pkg/k8s/apis/cilium.io/v2"
	"k8s.io/apimachinery/pkg/api/equality"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	kueue "sigs.k8s.io/kueue/apis/kueue/v1beta2"

	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

func TestTenantIsolationExcludesPrivateRuntimes(t *testing.T) {
	t.Parallel()

	scheme := runtime.NewScheme()
	utilruntime.Must(corev1.AddToScheme(scheme))
	utilruntime.Must(ciliumv2.AddToScheme(scheme))
	utilruntime.Must(agentzv1alpha1.AddToScheme(scheme))
	namespace := &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			Name: "org-05d3f392d8021c42b0434f9f5f20eac6",
			UID:  "namespace-uid",
		},
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(namespace).Build()
	r := &Reconciler{
		Client:                         c,
		Scheme:                         scheme,
		ManagerServiceAccountNamespace: "custom-system",
	}
	tenant := &agentzv1alpha1.Tenant{
		ObjectMeta: metav1.ObjectMeta{
			Name: "org-05d3f392d8021c42b0434f9f5f20eac6",
			UID:  "tenant-uid",
		},
	}
	err := r.reconcileIsolationPolicy(context.Background(), tenant, tenant.Name)
	if err != nil {
		t.Fatalf("reconcileIsolationPolicy() error = %v", err)
	}

	policy := &ciliumv2.CiliumNetworkPolicy{}
	key := client.ObjectKey{
		Name:      agentzv1alpha1.TenantIsolationPolicyName,
		Namespace: tenant.Name,
	}
	if err := c.Get(context.Background(), key, policy); err != nil {
		t.Fatalf("get CiliumNetworkPolicy: %v", err)
	}
	if err := policy.Spec.EndpointSelector.Sanitize(); err != nil {
		t.Fatal(err)
	}
	selector, err := slimv1.LabelSelectorAsSelector(policy.Spec.EndpointSelector.LabelSelector)
	if err != nil {
		t.Fatal(err)
	}
	serviceAccounts := []string{"inference", "mcp", "extauth", "agent", "infrastructure"}
	for _, account := range serviceAccounts {
		t.Run(account, func(t *testing.T) {
			selected := selector.Matches(labels.Set{"k8s.io.cilium.k8s.policy.serviceaccount": account})
			protected := account == "inference" || account == "mcp" || account == "extauth"
			if selected == protected {
				t.Fatalf("broad infrastructure policy selects %s: %v", account, selected)
			}
		})
	}
	baseline := &ciliumv2.CiliumNetworkPolicy{}
	key = client.ObjectKey{Name: "runtime-isolation", Namespace: tenant.Name}
	if err := c.Get(t.Context(), key, baseline); err != nil {
		t.Fatal(err)
	}
	if !*baseline.Spec.EnableDefaultDeny.Ingress {
		t.Fatal("private runtime ingress is not isolated without grants")
	}
	owner := baseline.OwnerReferences[0]
	if owner.Kind != "Namespace" || owner.UID != namespace.UID {
		t.Fatalf("runtime isolation must outlive runtime pods, owner=%v", owner)
	}

	got := policy.Spec.Ingress[1].FromEndpoints[0].MatchLabels["k8s:io.kubernetes.pod.namespace"]
	if got != r.ManagerServiceAccountNamespace {
		t.Fatalf("manager namespace selector = %q, want %q", got, r.ManagerServiceAccountNamespace)
	}
}

// TestStepQueuesMeterTenantQuota admits only the Tenant's Workspaces to its
// queue. It meters CPU and memory in one pool shared by every step kind, and
// each kind's pods on its own tainted flavor. It follows quota and Agent
// changes.
func TestStepQueuesMeterTenantQuota(t *testing.T) {
	t.Parallel()

	scheme := runtime.NewScheme()
	utilruntime.Must(corev1.AddToScheme(scheme))
	utilruntime.Must(agentzv1alpha1.AddToScheme(scheme))
	utilruntime.Must(kueue.AddToScheme(scheme))
	tenant := &agentzv1alpha1.Tenant{
		ObjectMeta: metav1.ObjectMeta{Name: "org-a", UID: "tenant-uid"},
		Spec: agentzv1alpha1.TenantSpec{
			StepQuota: &agentzv1alpha1.StepQuota{
				Resources: agentzv1alpha1.ComputeResources{
					CPU:    resource.MustParse("1"),
					Memory: resource.MustParse("1Gi"),
				},
				SubAgentSessions: 1,
				ScriptPods:       1,
			},
		},
	}
	existing := agentzv1alpha1.Agent{
		ObjectMeta: metav1.ObjectMeta{Name: "reviewer", Namespace: "ws-1", UID: "reviewer-uid"},
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(tenant).Build()
	r := &Reconciler{Client: c, Scheme: scheme}
	err := r.reconcileStepQueues(t.Context(), tenant, []agentzv1alpha1.Agent{existing})
	if err != nil {
		t.Fatalf("first reconcileStepQueues() error = %v", err)
	}

	tenant.Spec.StepQuota = &agentzv1alpha1.StepQuota{
		Resources: agentzv1alpha1.ComputeResources{
			CPU:    resource.MustParse("4"),
			Memory: resource.MustParse("8Gi"),
		},
		SubAgentSessions: 3,
		ScriptPods:       5,
	}
	added := agentzv1alpha1.Agent{
		ObjectMeta: metav1.ObjectMeta{Name: "writer", Namespace: "ws-2", UID: "writer-uid"},
	}
	err = r.reconcileStepQueues(t.Context(), tenant, []agentzv1alpha1.Agent{existing, added})
	if err != nil {
		t.Fatalf("second reconcileStepQueues() error = %v", err)
	}

	queue := &kueue.ClusterQueue{}
	if err := c.Get(t.Context(), client.ObjectKey{Name: "org-a"}, queue); err != nil {
		t.Fatalf("get ClusterQueue: %v", err)
	}
	want := kueue.ClusterQueueSpec{
		NamespaceSelector: &metav1.LabelSelector{
			MatchLabels: map[string]string{agentzv1alpha1.TenantOrganizationIDLabel: "org-a"},
			MatchExpressions: []metav1.LabelSelectorRequirement{{
				Key:      agentzv1alpha1.WorkspaceNameLabel,
				Operator: metav1.LabelSelectorOpExists,
			}},
		},
		ResourceGroups: []kueue.ResourceGroup{
			{
				CoveredResources: []corev1.ResourceName{corev1.ResourceCPU, corev1.ResourceMemory},
				Flavors: []kueue.FlavorQuotas{{
					Name: "agentz-step",
					Resources: []kueue.ResourceQuota{
						{Name: corev1.ResourceCPU, NominalQuota: resource.MustParse("4")},
						{Name: corev1.ResourceMemory, NominalQuota: resource.MustParse("8Gi")},
					},
				}},
			},
			{
				CoveredResources: []corev1.ResourceName{corev1.ResourcePods},
				Flavors: []kueue.FlavorQuotas{
					{
						Name: "agentz-subagent",
						Resources: []kueue.ResourceQuota{
							{Name: corev1.ResourcePods, NominalQuota: resource.MustParse("3")},
						},
					},
					{
						Name: "agentz-script",
						Resources: []kueue.ResourceQuota{
							{Name: corev1.ResourcePods, NominalQuota: resource.MustParse("5")},
						},
					},
				},
			},
		},
		AdmissionScope: &kueue.AdmissionScope{AdmissionMode: kueue.UsageBasedAdmissionFairSharing},
	}
	if !equality.Semantic.DeepEqual(queue.Spec, want) {
		t.Fatalf("ClusterQueue spec = %+v, want %+v", queue.Spec, want)
	}
	assertControlledBy(t, queue, "Tenant", "tenant-uid")

	flavorKinds := map[string]string{
		"agentz-step":     "",
		"agentz-subagent": "subagent",
		"agentz-script":   "script",
	}
	for name, kind := range flavorKinds {
		flavor := &kueue.ResourceFlavor{}
		if err := c.Get(t.Context(), client.ObjectKey{Name: name}, flavor); err != nil {
			t.Fatalf("get ResourceFlavor %s: %v", name, err)
		}
		var taints []corev1.Taint
		if kind != "" {
			taints = []corev1.Taint{{
				Key:    "agentz.accuknox.com/step-kind",
				Value:  kind,
				Effect: corev1.TaintEffectNoSchedule,
			}}
		}
		if !equality.Semantic.DeepEqual(flavor.Spec.NodeTaints, taints) {
			t.Fatalf("ResourceFlavor %s taints = %v, want %v", name, flavor.Spec.NodeTaints, taints)
		}
	}

	for _, agent := range []agentzv1alpha1.Agent{existing, added} {
		local := &kueue.LocalQueue{}
		key := client.ObjectKey{Name: agent.Name, Namespace: agent.Namespace}
		if err := c.Get(t.Context(), key, local); err != nil {
			t.Fatalf("get LocalQueue %s: %v", key, err)
		}
		if local.Spec.ClusterQueue != "org-a" {
			t.Fatalf("LocalQueue %s clusterQueue = %q, want org-a", key, local.Spec.ClusterQueue)
		}
		assertControlledBy(t, local, "Agent", agent.UID)
	}
}

// TestUnsetStepQuotaTakesDefault gives existing Tenants the manager's default
// StepQuota.
func TestUnsetStepQuotaTakesDefault(t *testing.T) {
	t.Parallel()

	scheme := runtime.NewScheme()
	utilruntime.Must(agentzv1alpha1.AddToScheme(scheme))
	defaults := agentzv1alpha1.StepQuota{
		Resources: agentzv1alpha1.ComputeResources{
			CPU:    resource.MustParse("2"),
			Memory: resource.MustParse("4Gi"),
		},
		SubAgentSessions: 2,
		ScriptPods:       4,
	}
	tenant := &agentzv1alpha1.Tenant{
		ObjectMeta: metav1.ObjectMeta{Name: "org-a"},
		Spec: agentzv1alpha1.TenantSpec{
			AgentQuota:     &agentzv1alpha1.AgentQuota{Count: 1},
			DashboardQuota: &agentzv1alpha1.DashboardQuota{DashboardsPerAgent: 1},
		},
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(tenant).Build()
	r := &Reconciler{Client: c, Scheme: scheme, DefaultStepQuota: defaults}

	_, err := r.Reconcile(t.Context(), ctrl.Request{NamespacedName: client.ObjectKeyFromObject(tenant)})
	if err != nil {
		t.Fatalf("Reconcile() error = %v", err)
	}

	got := &agentzv1alpha1.Tenant{}
	if err := c.Get(t.Context(), client.ObjectKeyFromObject(tenant), got); err != nil {
		t.Fatalf("get Tenant: %v", err)
	}
	if got.Spec.StepQuota == nil || !equality.Semantic.DeepEqual(*got.Spec.StepQuota, defaults) {
		t.Fatalf("stepQuota = %+v, want %+v", got.Spec.StepQuota, defaults)
	}
}

// assertControlledBy checks the controller reference garbage collection
// follows to delete Kueue objects with their Tenant or Agent.
func assertControlledBy(t *testing.T, obj client.Object, kind string, uid types.UID) {
	t.Helper()
	owner := metav1.GetControllerOf(obj)
	if owner == nil || owner.Kind != kind || owner.UID != uid {
		t.Fatalf("%s controller = %v, want %s %s", obj.GetName(), owner, kind, uid)
	}
}
