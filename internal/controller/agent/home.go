package agent

import (
	"cmp"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/accuknox/agentz/internal/controller/ctrlutil"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

const (
	// homeStartKey holds the last start the Agent's home must know of. A dot
	// keeps its ConfigMap's name apart from every Agent's own ConfigMap.
	homeStartKey    = "last-start"
	homeStartSuffix = ".home"
	// homeRefused is home-init's exit code for a home without that start.
	homeRefused = 78
	// homeRecheck is how often a quarantined home is checked for repair.
	homeRecheck = time.Minute
)

//go:embed home-init.sh.tmpl
var homeInitScript string

// initHome runs before anything reads the home. Every start is recorded beside
// it, where the Agent cannot write, so a volume that lacks the last confirmed
// start holds older state or another Agent's.
var initHome = strings.NewReplacer(
	"${CLAIM_ROOT}", claimRootMount,
	"${HOME_SUBPATH}", homeSubPath,
	"${HOME_REFUSED}", strconv.Itoa(homeRefused),
).Replace(strings.TrimSuffix(homeInitScript, "\n"))

func homeStartEnv(agent string) []corev1.EnvVar {
	return []corev1.EnvVar{
		{
			Name: "LAST_START",
			ValueFrom: &corev1.EnvVarSource{
				ConfigMapKeyRef: &corev1.ConfigMapKeySelector{
					LocalObjectReference: corev1.LocalObjectReference{Name: agent + homeStartSuffix},
					Key:                  homeStartKey,
				},
			},
		},
		{
			Name: "POD_UID",
			ValueFrom: &corev1.EnvVarSource{
				FieldRef: &corev1.ObjectFieldSelector{FieldPath: "metadata.uid"},
			},
		},
	}
}

// reconcileHome returns what quarantines the Agent's home. An Agent is given
// an empty volume once. From then on it runs only on that volume, and only if
// the volume still holds the Agent's last start.
func (r *Reconciler) reconcileHome(ctx context.Context, agt *agentzv1alpha1.Agent) (*blocker, error) {
	blocked, err := r.reconcileHomeClaim(ctx, agt)
	if err == nil && blocked == nil {
		blocked, err = r.reconcileHomeStart(ctx, agt)
	}
	if err != nil {
		return nil, err
	}
	if blocked != nil {
		blocked.failed = true
		ready := apimeta.FindStatusCondition(agt.Status.Conditions, agentzv1alpha1.ConditionTypeReady.String())
		if ready == nil || ready.Message != blocked.message {
			slog.WarnContext(ctx, "quarantine Agent home",
				slog.String("namespace", agt.Namespace), slog.String("agent", agt.Name),
				slog.String("claim", agt.Name+agentzv1alpha1.AgentHomeSuffix),
				slog.Any("home", agt.Status.Home), slog.String("cause", blocked.message))
		}
	}
	start := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: agt.Name + homeStartSuffix, Namespace: agt.Namespace},
	}
	return blocked, r.apply(ctx, agt, start, resourceLabels(agt), func() error {
		start.Data = map[string]string{homeStartKey: ""}
		if agt.Status.Home != nil {
			start.Data[homeStartKey] = string(agt.Status.Home.LastStart)
		}
		return nil
	})
}

func homeUnavailable(problem string) *blocker {
	return &blocker{
		reason:  agentzv1alpha1.ReasonHomeUnavailable,
		message: problem + " Ask a cluster administrator to reattach the original volume, or delete the agent.",
	}
}

func (r *Reconciler) reconcileHomeClaim(ctx context.Context, agt *agentzv1alpha1.Agent) (*blocker, error) {
	const missing = "This agent's home storage is missing."
	home := agt.Status.Home
	claim := &corev1.PersistentVolumeClaim{}
	err := r.Get(ctx, client.ObjectKey{
		Namespace: agt.Namespace,
		Name:      agt.Name + agentzv1alpha1.AgentHomeSuffix,
	}, claim)
	if client.IgnoreNotFound(err) != nil {
		return nil, fmt.Errorf("get home claim: %w", err)
	}
	if err != nil {
		if home != nil {
			return homeUnavailable(missing), nil
		}
		return nil, r.createHomeClaim(ctx, agt)
	}

	owner := metav1.GetControllerOf(claim)
	switch {
	case owner != nil && owner.UID != agt.UID, owner == nil && home == nil:
		return &blocker{
			reason:  agentzv1alpha1.ReasonHomeUnavailable,
			message: "The storage under this agent's name belongs to something else. Ask a cluster administrator to move it, or delete the agent.",
		}, nil
	case !claim.DeletionTimestamp.IsZero():
		volume, err := r.homeVolume(ctx, claim)
		if err != nil {
			return nil, err
		}
		return &blocker{
			reason:  agentzv1alpha1.ReasonHomeUnavailable,
			message: "This agent's home storage is being deleted. Ask a cluster administrator to retain its volume, or delete the agent.",
			// Once no pod uses the claim, Kubernetes deletes a volume it does not retain.
			hold: home != nil && volume != nil && volume.Spec.PersistentVolumeReclaimPolicy != corev1.PersistentVolumeReclaimRetain,
		}, nil
	case claim.Status.Phase == corev1.ClaimBound:
	case claim.Status.Phase == corev1.ClaimLost || home != nil:
		return homeUnavailable(missing), nil
	default:
		// The skills Job is the first consumer that binds a new claim.
		return nil, r.ownHomeClaim(ctx, agt, claim)
	}

	// A running pod already holds the volume it was verified with.
	ready := apimeta.IsStatusConditionTrue(agt.Status.Conditions, agentzv1alpha1.ConditionTypeReady.String())
	if home == nil || home.VolumeName != claim.Spec.VolumeName || !ready {
		volume, err := r.homeVolume(ctx, claim)
		if err != nil {
			return nil, err
		}
		if volume == nil {
			return homeUnavailable(missing), nil
		}
		if home == nil {
			home = &agentzv1alpha1.AgentHome{VolumeName: volume.Name, VolumeUID: volume.UID}
			if err := r.recordHome(ctx, agt, home); err != nil {
				return nil, err
			}
		}
		if volume.UID != home.VolumeUID {
			return homeUnavailable("This agent's home storage was replaced."), nil
		}
	}
	return nil, r.ownHomeClaim(ctx, agt, claim)
}

// homeVolume returns the volume claim is bound to, or nil without one.
func (r *Reconciler) homeVolume(ctx context.Context, claim *corev1.PersistentVolumeClaim) (*corev1.PersistentVolume, error) {
	if claim.Spec.VolumeName == "" {
		return nil, nil
	}
	volume := &corev1.PersistentVolume{}
	err := r.APIReader.Get(ctx, client.ObjectKey{Name: claim.Spec.VolumeName}, volume)
	if apierrors.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get home volume: %w", err)
	}
	return volume, nil
}

func (r *Reconciler) createHomeClaim(ctx context.Context, agt *agentzv1alpha1.Agent) error {
	// A cached Agent can predate its binding, and must not get a second home.
	latest := &agentzv1alpha1.Agent{}
	if err := r.APIReader.Get(ctx, client.ObjectKeyFromObject(agt), latest); err != nil {
		return fmt.Errorf("get agent: %w", err)
	}
	if latest.UID != agt.UID || latest.Status.Home != nil {
		return errors.New("the agent's home was provisioned during this reconcile")
	}
	claim := &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{
			Name:      agt.Name + agentzv1alpha1.AgentHomeSuffix,
			Namespace: agt.Namespace,
		},
	}
	claim.Spec.AccessModes = []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce}
	if err := r.setHomeClaim(agt, claim); err != nil {
		return err
	}
	if err := r.Create(ctx, claim); client.IgnoreAlreadyExists(err) != nil {
		return fmt.Errorf("create home claim: %w", err)
	}
	return nil
}

func (r *Reconciler) setHomeClaim(agt *agentzv1alpha1.Agent, claim *corev1.PersistentVolumeClaim) error {
	claim.Labels = resourceLabels(agt)
	if agt.Spec.NixStoreSize.Cmp(*claim.Status.Capacity.Storage()) > 0 {
		claim.Spec.Resources.Requests = corev1.ResourceList{corev1.ResourceStorage: agt.Spec.NixStoreSize}
	}
	return ctrl.SetControllerReference(agt, claim, r.Scheme)
}

// ownHomeClaim takes over a verified claim, which an administrator may have
// recreated, so that deleting the Agent deletes it. A claim swapped in since
// it was verified fails the write.
func (r *Reconciler) ownHomeClaim(ctx context.Context, agt *agentzv1alpha1.Agent, claim *corev1.PersistentVolumeClaim) error {
	verified := claim.DeepCopy()
	if err := r.setHomeClaim(agt, claim); err != nil {
		return err
	}
	if apiequality.Semantic.DeepEqual(verified, claim) {
		return nil
	}
	err := r.Patch(ctx, claim, client.MergeFromWithOptions(verified, client.MergeFromWithOptimisticLock{}))
	if err != nil {
		return fmt.Errorf("patch home claim: %w", err)
	}
	return nil
}

func (r *Reconciler) recordHome(ctx context.Context, agt *agentzv1alpha1.Agent, home *agentzv1alpha1.AgentHome) error {
	status := agt.Status.DeepCopy()
	status.Home = home
	if err := ctrlutil.PatchStatus(ctx, r.Client, agt, &agt.Status, status); err != nil {
		return fmt.Errorf("record agent home: %w", err)
	}
	return nil
}

// reconcileHomeStart records the last start home-init confirmed. Once it has
// refused a home, only a request to retry checks the home again.
func (r *Reconciler) reconcileHomeStart(ctx context.Context, agt *agentzv1alpha1.Agent) (*blocker, error) {
	home := agt.Status.Home
	if home == nil {
		return nil, nil
	}
	pods := &corev1.PodList{}
	err := r.List(ctx, pods, client.InNamespace(agt.Namespace), client.MatchingLabels(selectorLabels(agt)))
	if err != nil {
		return nil, fmt.Errorf("list agent pods: %w", err)
	}
	degraded := apimeta.FindStatusCondition(agt.Status.Conditions, agentzv1alpha1.ConditionTypeDegraded.String())
	refused := degraded != nil && degraded.Status == metav1.ConditionTrue && degraded.Reason == agentzv1alpha1.ReasonHomeRegressed
	if refused {
		retried, err := r.wakeRetried(ctx, agt)
		if err != nil {
			return nil, err
		}
		refused = !retried
	}
	for _, pod := range pods.Items {
		if !pod.DeletionTimestamp.IsZero() {
			continue
		}
		for _, init := range pod.Status.InitContainerStatuses {
			ended := cmp.Or(init.State.Terminated, init.LastTerminationState.Terminated)
			if init.Name != homeInitName || ended == nil {
				continue
			}
			refused = refused || ended.ExitCode == homeRefused
			start := types.UID(ended.Message)
			if ended.ExitCode != 0 || start != pod.UID || start == home.LastStart {
				continue
			}
			home = home.DeepCopy()
			home.LastStart, home.LastStartTime = start, &ended.FinishedAt
			if err := r.recordHome(ctx, agt, home); err != nil {
				return nil, err
			}
		}
	}
	if !refused {
		return nil, nil
	}
	message := "This agent's home storage is missing its latest data."
	if home.LastStartTime != nil {
		message = "This agent's home storage predates its last start at " + home.LastStartTime.UTC().Format("2006-01-02 15:04 UTC") + "."
	}
	return &blocker{
		reason:  agentzv1alpha1.ReasonHomeRegressed,
		message: message + " Ask a cluster administrator to restore newer data and wake the agent again, or delete the agent.",
	}, nil
}

// deleteSkillsJob keeps a waiting sync away from a claim that is not the
// Agent's. The Job is created again once the home is verified.
func (r *Reconciler) deleteSkillsJob(ctx context.Context, agt *agentzv1alpha1.Agent) error {
	job := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name:      agt.Name + skillsJobNameSuffix,
			Namespace: agt.Namespace,
		},
	}
	err := r.Delete(ctx, job, client.PropagationPolicy(metav1.DeletePropagationBackground))
	if client.IgnoreNotFound(err) != nil {
		return fmt.Errorf("delete skills job: %w", err)
	}
	return nil
}
