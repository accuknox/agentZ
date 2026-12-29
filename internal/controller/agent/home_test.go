package agent

import (
	"strings"
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

func (h *hibernation) homeClaim() *corev1.PersistentVolumeClaim {
	h.t.Helper()
	claim := &corev1.PersistentVolumeClaim{}
	key := client.ObjectKey{
		Namespace: tenantName,
		Name:      h.agent.Name + agentzv1alpha1.AgentHomeSuffix,
	}
	if err := h.c.Get(h.t.Context(), key, claim); err != nil {
		h.t.Fatal(err)
	}
	return claim
}

func (h *hibernation) must(err error) {
	h.t.Helper()
	if err != nil {
		h.t.Fatal(err)
	}
}

// swapClaim deletes the home claim and, given a volume, puts an ownerless one
// with the same name on it, as an administrator would.
func (h *hibernation) swapClaim(volume string) {
	h.t.Helper()
	err := h.c.Delete(h.t.Context(), &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{
			Name:      h.agent.Name + agentzv1alpha1.AgentHomeSuffix,
			Namespace: tenantName,
		},
	})
	h.must(client.IgnoreNotFound(err))
	if volume == "" {
		return
	}
	h.must(h.c.Create(h.t.Context(), &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{
			Name:      h.agent.Name + agentzv1alpha1.AgentHomeSuffix,
			Namespace: tenantName,
		},
		Spec:   corev1.PersistentVolumeClaimSpec{VolumeName: volume},
		Status: corev1.PersistentVolumeClaimStatus{Phase: corev1.ClaimBound},
	}))
}

// assertQuarantined checks that activity cannot run the agent or clear the
// condition.
func (h *hibernation) assertQuarantined(reason string) {
	h.t.Helper()
	for range 3 {
		h.renewAgo(0)
		h.reconcile()
		degraded := h.condition(agentzv1alpha1.ConditionTypeDegraded)
		quarantined := degraded.Status == metav1.ConditionTrue && degraded.Reason == reason
		if h.replicas(h.agent.Name) != 0 || !quarantined {
			h.t.Fatalf("replicas = %d, Degraded = %+v, want a home quarantined for %s", h.replicas(h.agent.Name), degraded, reason)
		}
		ready := h.condition(agentzv1alpha1.ConditionTypeReady)
		if ready.Status != metav1.ConditionFalse {
			h.t.Fatalf("Ready = %+v in quarantine", ready)
		}
	}
}

// TestLostHomeIsNeverReplaced quarantines an agent whose original volume is
// gone and resumes it only on that volume.
func TestLostHomeIsNeverReplaced(t *testing.T) {
	t.Parallel()
	losses := map[string]func(*hibernation, *corev1.PersistentVolume){
		"claim deleted": func(h *hibernation, _ *corev1.PersistentVolume) { h.swapClaim("") },
		"claim replaced": func(h *hibernation, _ *corev1.PersistentVolume) {
			h.must(h.c.Create(h.t.Context(), &corev1.PersistentVolume{
				ObjectMeta: metav1.ObjectMeta{Name: "empty", UID: "empty"},
			}))
			h.swapClaim("empty")
		},
		"volume deleted": func(h *hibernation, volume *corev1.PersistentVolume) {
			h.must(h.c.Delete(h.t.Context(), volume.DeepCopy()))
		},
		"volume replaced": func(h *hibernation, volume *corev1.PersistentVolume) {
			h.must(h.c.Delete(h.t.Context(), volume.DeepCopy()))
			h.must(h.c.Create(h.t.Context(), &corev1.PersistentVolume{
				ObjectMeta: metav1.ObjectMeta{Name: volume.Name, UID: "other"},
			}))
		},
	}
	for name, lose := range losses {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newHibernation(t, idleTimeout)
			h.sleep()
			volume := &corev1.PersistentVolume{}
			h.must(h.c.Get(t.Context(), client.ObjectKey{Name: h.homeClaim().Spec.VolumeName}, volume))
			if home := h.status().Home; home == nil || home.VolumeUID != volume.UID {
				t.Fatalf("home = %+v, want it bound to %s", home, volume.UID)
			}

			lose(h, volume)
			h.assertQuarantined(agentzv1alpha1.ReasonHomeUnavailable)
			if home := h.status().Home; home.VolumeUID != volume.UID {
				t.Fatalf("quarantine changed the binding to %+v", home)
			}
			claim := &corev1.PersistentVolumeClaim{}
			err := h.c.Get(t.Context(), client.ObjectKey{
				Namespace: tenantName,
				Name:      h.agent.Name + agentzv1alpha1.AgentHomeSuffix,
			}, claim)
			if name == "claim deleted" && !apierrors.IsNotFound(err) {
				t.Fatalf("recreated a lost home: %+v, %v", claim, err)
			}
			if name == "claim replaced" && metav1.GetControllerOf(claim) != nil {
				t.Fatal("took over a claim on another volume")
			}

			volume.ResourceVersion = ""
			h.must(client.IgnoreNotFound(h.c.Delete(t.Context(), volume.DeepCopy())))
			h.must(h.c.Create(t.Context(), volume))
			h.swapClaim(volume.Name)
			h.renewAgo(0)
			h.settle()
			h.reconcile()
			h.assertReady(metav1.ConditionTrue, agentzv1alpha1.ReasonDeploymentReady)
			if !metav1.IsControlledBy(h.homeClaim(), h.agent) {
				t.Fatal("the reattached home would outlive its agent")
			}
		})
	}
}

// TestForeignClaimIsLeftAlone never runs a new agent on storage that already
// has its name.
func TestForeignClaimIsLeftAlone(t *testing.T) {
	t.Parallel()
	h := newHibernation(t, idleTimeout)
	h.must(h.c.Create(t.Context(), &corev1.PersistentVolume{
		ObjectMeta: metav1.ObjectMeta{Name: "foreign", UID: "foreign"},
	}))
	h.swapClaim("foreign")
	before := h.homeClaim()
	h.reconcile()
	h.assertQuarantined(agentzv1alpha1.ReasonHomeUnavailable)
	if h.status().Home != nil || h.homeClaim().ResourceVersion != before.ResourceVersion {
		t.Fatal("bound the agent to storage it was not given")
	}
}

// TestDeletingHomeIsHeldUntilRetained keeps the pods that hold a claim in place
// while deleting it would delete its volume, and releases a retained one.
func TestDeletingHomeIsHeldUntilRetained(t *testing.T) {
	t.Parallel()
	h := newHibernation(t, idleTimeout)
	h.settle()
	claim := h.homeClaim()
	claim.Finalizers = []string{"kubernetes.io/pvc-protection"}
	h.must(h.c.Update(t.Context(), claim))
	h.must(h.c.Delete(t.Context(), claim))
	job := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name:      h.agent.Name + skillsJobNameSuffix,
			Namespace: tenantName,
		},
	}
	h.renewAgo(expired)
	h.reconcile()
	degraded := h.condition(agentzv1alpha1.ConditionTypeDegraded)
	if h.replicas(h.agent.Name) != 1 || degraded.Reason != agentzv1alpha1.ReasonHomeUnavailable {
		t.Fatalf("replicas = %d, Degraded = %+v, want a running pod and an explanation", h.replicas(h.agent.Name), degraded)
	}
	h.must(h.c.Get(t.Context(), client.ObjectKeyFromObject(job), job))

	volume := &corev1.PersistentVolume{}
	h.must(h.c.Get(t.Context(), client.ObjectKey{Name: claim.Spec.VolumeName}, volume))
	volume.Spec.PersistentVolumeReclaimPolicy = corev1.PersistentVolumeReclaimRetain
	h.must(h.c.Update(t.Context(), volume))
	h.assertQuarantined(agentzv1alpha1.ReasonHomeUnavailable)
	err := h.c.Get(t.Context(), client.ObjectKeyFromObject(job), job)
	if !apierrors.IsNotFound(err) {
		t.Fatalf("the skills job still holds a retained claim: %v", err)
	}
}

// TestRegressedHomeWaitsForRetry records each confirmed start, and keeps an
// agent whose volume lost it stopped until someone asks to check it again.
func TestRegressedHomeWaitsForRetry(t *testing.T) {
	t.Parallel()
	h := newHibernation(t, idleTimeout)
	h.settle()
	ended := metav1.NewTime(time.Now().Truncate(time.Second))
	pod := func(uid types.UID, code int32, message string) *corev1.Pod {
		return &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name:      string(uid),
				Namespace: tenantName,
				UID:       uid,
				Labels:    selectorLabels(h.agent),
			},
			Status: corev1.PodStatus{
				InitContainerStatuses: []corev1.ContainerStatus{{
					Name: homeInitName,
					State: corev1.ContainerState{
						Terminated: &corev1.ContainerStateTerminated{
							ExitCode:   code,
							Message:    message,
							FinishedAt: ended,
						},
					},
				}},
			},
		}
	}
	lastStart := func() string {
		start := &corev1.ConfigMap{}
		h.must(h.c.Get(t.Context(), client.ObjectKey{Namespace: tenantName, Name: h.agent.Name + homeStartSuffix}, start))
		return start.Data[homeStartKey]
	}

	// An init container from before starts were recorded confirms nothing.
	old := pod("old", 0, "")
	h.must(h.c.Create(t.Context(), old))
	h.reconcile()
	if got := lastStart(); got != "" {
		t.Fatalf("last start = %q without a confirmation", got)
	}
	h.must(h.c.Delete(t.Context(), old))
	first := pod("first", 0, "first")
	h.must(h.c.Create(t.Context(), first))
	h.reconcile()
	if got := lastStart(); got != "first" {
		t.Fatalf("last start = %q, want the confirmed pod", got)
	}
	h.must(h.c.Delete(t.Context(), first))

	refused := pod("second", homeRefused, "")
	h.must(h.c.Create(t.Context(), refused))
	h.reconcile()
	h.must(h.c.Delete(t.Context(), refused))
	h.assertQuarantined(agentzv1alpha1.ReasonHomeRegressed)
	degraded := h.condition(agentzv1alpha1.ConditionTypeDegraded)
	stamped := strings.Contains(degraded.Message, ended.UTC().Format("2006-01-02 15:04 UTC"))
	if !stamped || lastStart() != "first" {
		t.Fatalf("message = %q, last start = %q", degraded.Message, lastStart())
	}

	h.retryWake(h.status().FailedWake())
	h.settle()
	h.assertReady(metav1.ConditionTrue, agentzv1alpha1.ReasonDeploymentReady)
}

// TestDeleteOwnsReattachedHome lets garbage collection reach a home that an
// administrator reattached just before its agent was deleted.
func TestDeleteOwnsReattachedHome(t *testing.T) {
	t.Parallel()
	h := newHibernation(t, idleTimeout)
	h.sleep()
	h.swapClaim(h.homeClaim().Spec.VolumeName)
	agt := &agentzv1alpha1.Agent{}
	h.must(h.c.Get(t.Context(), client.ObjectKeyFromObject(h.agent), agt))
	h.must(h.c.Delete(t.Context(), agt))
	h.step()
	if !metav1.IsControlledBy(h.homeClaim(), h.agent) {
		t.Fatal("the home would outlive its agent")
	}
}
