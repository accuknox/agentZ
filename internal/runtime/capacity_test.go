package runtime

import (
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	kruntime "k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	kueue "sigs.k8s.io/kueue/apis/kueue/v1beta2"

	"github.com/accuknox/agentz/internal/runtime/runtimepb"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// TestReadCapacity counts sleeping and terminating Agents across workspaces,
// and leaves out Agents of any other Tenant.
func TestReadCapacity(t *testing.T) {
	t.Parallel()

	const organizationID = "org-1"
	tenantName := agentzv1alpha1.ScopeNamespace(agentzv1alpha1.ResourceScopeOrganisation, organizationID)
	namespace := func(name, tenant string) *corev1.Namespace {
		return &corev1.Namespace{
			ObjectMeta: metav1.ObjectMeta{
				Name: name,
				Labels: map[string]string{
					agentzv1alpha1.TenantOrganizationIDLabel: tenant,
					agentzv1alpha1.WorkspaceNameLabel:        name,
				},
			},
		}
	}
	agent := func(namespace, name, reason string) *agentzv1alpha1.Agent {
		agt := &agentzv1alpha1.Agent{
			ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name},
		}
		agt.Status.SetCondition(metav1.Condition{
			Type:   agentzv1alpha1.ConditionTypeReady.String(),
			Reason: reason,
		})
		return agt
	}
	terminating := agent("ws-1", "terminating", agentzv1alpha1.ReasonAsleep)
	terminating.Finalizers = []string{"agentz.accuknox.com/test"}
	terminating.DeletionTimestamp = &metav1.Time{Time: time.Now()}
	usage := func(flavor string, name corev1.ResourceName, total string) kueue.FlavorUsage {
		return kueue.FlavorUsage{
			Name:      kueue.ResourceFlavorReference(flavor),
			Resources: []kueue.ResourceUsage{{Name: name, Total: resource.MustParse(total)}},
		}
	}
	compute := usage("agentz-step", corev1.ResourceCPU, "1500m")
	compute.Resources = append(compute.Resources, kueue.ResourceUsage{
		Name:  corev1.ResourceMemory,
		Total: resource.MustParse("3Gi"),
	})

	scheme := kruntime.NewScheme()
	utilruntime.Must(corev1.AddToScheme(scheme))
	utilruntime.Must(agentzv1alpha1.AddToScheme(scheme))
	utilruntime.Must(kueue.AddToScheme(scheme))
	objects := []client.Object{
		&agentzv1alpha1.Installation{
			ObjectMeta: metav1.ObjectMeta{Name: agentzv1alpha1.InstallationName},
			Spec: agentzv1alpha1.InstallationSpec{
				Identity: &agentzv1alpha1.InstallationIdentity{OrganizationID: organizationID},
			},
		},
		&agentzv1alpha1.Tenant{
			ObjectMeta: metav1.ObjectMeta{Name: tenantName},
			Spec: agentzv1alpha1.TenantSpec{
				Tier: agentzv1alpha1.TierCustom,
				TierSpec: &agentzv1alpha1.TierSpec{
					Agents: agentzv1alpha1.AgentTier{Count: 5},
					Steps: agentzv1alpha1.StepTier{
						Quota: agentzv1alpha1.StepQuota{
							Resources: agentzv1alpha1.ComputeResources{
								CPU:    resource.MustParse("4"),
								Memory: resource.MustParse("8Gi"),
							},
							SubAgentSessions: 3,
							ScriptPods:       6,
						},
					},
				},
			},
		},
		namespace("ws-1", tenantName), namespace("ws-2", tenantName), namespace("ws-3", "org-other"),
		agent("ws-1", "ready", agentzv1alpha1.ReasonDeploymentReady),
		agent("ws-2", "waking", agentzv1alpha1.ReasonWaking),
		agent("ws-2", "asleep", agentzv1alpha1.ReasonAsleep),
		agent("ws-3", "other", agentzv1alpha1.ReasonDeploymentReady),
		terminating,
		&kueue.ClusterQueue{
			ObjectMeta: metav1.ObjectMeta{Name: tenantName},
			Status: kueue.ClusterQueueStatus{
				AdmittedWorkloads: 3,
				PendingWorkloads:  2,
				FlavorsReservation: []kueue.FlavorUsage{
					compute,
					usage("agentz-subagent", corev1.ResourcePods, "1"),
					usage("agentz-script", corev1.ResourcePods, "2"),
				},
			},
		},
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(objects...).Build()

	before := time.Now()
	got, err := readCapacity(t.Context(), c)
	if err != nil {
		t.Fatal(err)
	}
	if got.GetObservedAt().AsTime().Before(before) {
		t.Fatalf("observed at %v, want after %v", got.GetObservedAt().AsTime(), before)
	}
	got.ObservedAt = nil
	want := &runtimepb.Capacity{
		Agents: &runtimepb.Agents{Slots: &runtimepb.Usage{Limit: 5, Used: 4}, Awake: 2},
		Steps: &runtimepb.Steps{
			Running:     3,
			Queued:      2,
			MilliCpu:    &runtimepb.Usage{Limit: 4000, Used: 1500},
			MemoryBytes: &runtimepb.Usage{Limit: 8 << 30, Used: 3 << 30},
			Subagents:   &runtimepb.Usage{Limit: 3, Used: 1},
			Scripts:     &runtimepb.Usage{Limit: 6, Used: 2},
		},
	}
	if !proto.Equal(got, want) {
		t.Fatalf("capacity = %v, want %v", got, want)
	}
}

type organizationCheckCase struct {
	objects []client.Object
	message string
}

// TestOrganizationCheck explains a rejected tier, unless the Tenant still runs
// on its earlier one.
func TestOrganizationCheck(t *testing.T) {
	t.Parallel()

	const organizationID = "org-1"
	installation := func(reason string) *agentzv1alpha1.Installation {
		installation := &agentzv1alpha1.Installation{
			ObjectMeta: metav1.ObjectMeta{Name: agentzv1alpha1.InstallationName},
			Spec: agentzv1alpha1.InstallationSpec{
				Identity: &agentzv1alpha1.InstallationIdentity{OrganizationID: organizationID},
			},
		}
		installation.Status.SetCondition(metav1.Condition{
			Type:   agentzv1alpha1.InstallationConditionTierApplied,
			Reason: reason,
		})
		return installation
	}
	ready := &agentzv1alpha1.Tenant{
		ObjectMeta: metav1.ObjectMeta{
			Name: agentzv1alpha1.ScopeNamespace(agentzv1alpha1.ResourceScopeOrganisation, organizationID),
		},
	}
	ready.Status.SetCondition(metav1.Condition{
		Type:   agentzv1alpha1.TenantConditionReady,
		Status: metav1.ConditionTrue,
	})
	rejected := installation(agentzv1alpha1.InstallationReasonRejected)
	cases := map[string]organizationCheckCase{
		"ready": {
			objects: []client.Object{installation(agentzv1alpha1.InstallationReasonApplied), ready},
		},
		"rejected, earlier tier works": {objects: []client.Object{rejected, ready}},
		"rejected":                     {objects: []client.Object{rejected}, message: "limits"},
		"no Tenant yet": {
			objects: []client.Object{installation(agentzv1alpha1.InstallationReasonApplied)},
			message: "Cluster setup is still in progress",
		},
	}
	scheme := kruntime.NewScheme()
	utilruntime.Must(agentzv1alpha1.AddToScheme(scheme))
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			builder := fake.NewClientBuilder().WithScheme(scheme)
			for _, object := range tc.objects {
				// The fake client sets a resource version on what it is given.
				builder.WithObjects(object.DeepCopyObject().(client.Object))
			}
			c := builder.Build()
			check := (&readiness{cfg: Config{Client: c}}).organization(t.Context())
			if check.Ready != (tc.message == "") || !strings.Contains(check.Message, tc.message) {
				t.Fatalf("check = %v, want message with %q", check, tc.message)
			}
		})
	}
}
