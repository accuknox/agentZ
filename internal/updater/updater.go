// Package updater upgrades a worker to the one release its cluster
// administrator authorized.
//
// Helm's release history is the only record of attempts. Every check starts by
// reading it, so a check that repeats, overlaps another or was killed halfway
// reaches the same decision.
package updater

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"regexp"
	"strings"
	"time"

	"github.com/Masterminds/semver/v3"
	"helm.sh/helm/v4/pkg/action"
	chartv2 "helm.sh/helm/v4/pkg/chart/v2"
	"helm.sh/helm/v4/pkg/chart/v2/loader"
	"helm.sh/helm/v4/pkg/kube"
	"helm.sh/helm/v4/pkg/registry"
	helmrelease "helm.sh/helm/v4/pkg/release"
	"helm.sh/helm/v4/pkg/release/common"
	release "helm.sh/helm/v4/pkg/release/v1"
	"helm.sh/helm/v4/pkg/storage/driver"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/util/sets"
	"k8s.io/apimachinery/pkg/util/wait"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"

	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

const (
	chartName = "agentz-worker"
	// fromAnnotation is the range of installed versions a release can replace
	// while the cluster keeps accepting work.
	fromAnnotation = "agentz.accuknox.com/unattended-update-from"
	// attemptLabel names the revision and pod of an attempt. Helm copies a
	// release's labels to later ones, so the revision tells whose it is.
	attemptLabel = "agentz.accuknox.com/update-attempt"

	interrupted      = "AgentZ update interrupted"
	maxInterruptions = 3
	maxHistory       = 10
	// manualUpgrade is how long someone else's Helm operation may run before
	// it needs attention.
	manualUpgrade = time.Hour
	rolloutPoll   = 2 * time.Second
)

var digestPattern = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

// Config identifies the installed worker and the release that may replace it.
type Config struct {
	// Release and Namespace name the worker's Helm release.
	Release   string
	Namespace string
	// Chart is the OCI repository of the worker chart, such as
	// oci://registry.example.com/charts/agentz-worker.
	Chart string
	// Authorized is the release the administrator chose, as
	// VERSION@sha256:DIGEST. Empty means none.
	Authorized string
	// PodUID identifies this attempt.
	PodUID string
	// RolloutTimeout bounds the wait for the new release to start.
	RolloutTimeout time.Duration
}

// Updater checks for, and applies, the authorized release.
type Updater struct {
	Config

	// Client must read from the API server, not from a cache.
	Client client.Client
	Helm   *action.Configuration
}

// outcome is what an administrator learns from a check. AgentZ shows the
// message, so details of an error belong in the log. The zero outcome leaves
// the last one in place.
type outcome struct {
	reason  string
	message string
}

// Run performs one check and records its outcome on the Installation. It fails
// only when this check failed, not when an earlier failure still waits for an
// administrator.
func (u *Updater) Run(ctx context.Context) error {
	result, err := u.check(ctx)
	slog.InfoContext(ctx, "checked for a worker update", slog.String("outcome", result.reason), slog.String("message", result.message))
	if result.reason == "" {
		return err
	}
	return errors.Join(err, u.record(ctx, result))
}

func current(format string, args ...any) (outcome, error) {
	return outcome{agentzv1alpha1.InstallationReasonUpdateCurrent, fmt.Sprintf(format, args...)}, nil
}

func deferred(format string, args ...any) (outcome, error) {
	return outcome{agentzv1alpha1.InstallationReasonUpdateDeferred, fmt.Sprintf(format, args...)}, nil
}

func actionRequired(format string, args ...any) (outcome, error) {
	return outcome{agentzv1alpha1.InstallationReasonUpdateActionRequired, fmt.Sprintf(format, args...)}, nil
}

func (u *Updater) check(ctx context.Context) (outcome, error) {
	if u.Authorized == "" {
		return current("No update is authorized")
	}
	version, digest, _ := strings.Cut(u.Authorized, "@")
	target, err := semver.StrictNewVersion(version)
	if err != nil || !digestPattern.MatchString(digest) {
		return actionRequired("The authorized release must look like 1.2.3@sha256:DIGEST")
	}

	last, err := u.last()
	if err != nil {
		return outcome{}, err
	}
	if last.Info.Status.IsPending() {
		running, err := u.running(ctx, last)
		if err != nil || running {
			return outcome{}, err
		}
		if !u.attempted(last) {
			return actionRequired(
				"An upgrade started outside of automatic updates did not finish. The cluster's administrator must complete it first",
			)
		}
		last.SetStatus(common.StatusFailed, interrupted)
		if err := u.Helm.Releases.Update(last); err != nil {
			return outcome{}, fmt.Errorf("record interrupted update: %w", err)
		}
	}

	installed := last
	if last.Info.Status == common.StatusFailed {
		retry, err := u.retryable(last, version)
		if err != nil {
			return outcome{}, err
		}
		if !retry {
			return failed(last.Chart.Metadata.Version)
		}
		deployed, err := u.Helm.Releases.Deployed(u.Release)
		if err != nil {
			return outcome{}, fmt.Errorf("read the deployed release: %w", err)
		}
		if installed, err = asRelease(deployed); err != nil {
			return outcome{}, err
		}
	} else if last.Info.Status != common.StatusDeployed {
		return outcome{}, fmt.Errorf("release %s is %s in Helm", u.Release, last.Info.Status)
	}

	from := installed.Chart.Metadata.Version
	running, err := semver.NewVersion(from)
	if err != nil {
		return outcome{}, fmt.Errorf("read the installed version: %w", err)
	}
	if !target.GreaterThan(running) {
		if installed != last {
			return failed(last.Chart.Metadata.Version)
		}
		waiting, err := u.rollout(ctx)
		if err != nil {
			return outcome{}, err
		}
		if waiting != "" {
			return notRunning(from)
		}
		return current("AgentZ %s is installed", from)
	}

	chart, err := u.pull(digest)
	if err != nil {
		result, _ := actionRequired(
			"Worker version %s could not be downloaded. The cluster's administrator can find the cause in the update's log",
			version,
		)
		return result, fmt.Errorf("download the authorized release: %w", err)
	}
	if chart.Name() != chartName || chart.Metadata.Version != version {
		return actionRequired("The authorized digest identifies %s %s. Expected worker version %s", chart.Name(), chart.Metadata.Version, version)
	}
	// An empty range would match every version.
	unattended := chart.Metadata.Annotations[fromAnnotation]
	constraint, err := semver.NewConstraint(unattended)
	if unattended == "" || err != nil || !constraint.Check(running) {
		return actionRequired(
			"Worker version %s cannot replace %s while the cluster accepts work. The cluster's administrator must upgrade it during a maintenance window",
			version, from,
		)
	}
	agents, err := u.awakeAgents(ctx)
	if err != nil {
		return outcome{}, err
	}
	if agents > 0 {
		return deferred("The update to %s is waiting for all agents to sleep. Awake now: %d", version, agents)
	}
	return u.upgrade(ctx, chart, last.Version)
}

func failed(version string) (outcome, error) {
	return actionRequired(
		"The upgrade to %s failed and was not rolled back. The cluster's administrator must complete it or authorize a newer release",
		version,
	)
}

func notRunning(version string) (outcome, error) {
	return actionRequired(
		"Worker version %s was installed, but some components are not running. The update was not rolled back. Ask the cluster's administrator to check the installation",
		version,
	)
}

// retryable reports whether a new attempt may follow the failed release last.
// Interruptions are retried a few times. A real failure waits until the
// administrator authorizes another release.
func (u *Updater) retryable(last *release.Release, target string) (bool, error) {
	version := last.Chart.Metadata.Version
	if !u.attempted(last) {
		return false, nil
	}
	if version != target {
		return true, nil
	}
	history, err := u.Helm.Releases.History(u.Release)
	if err != nil {
		return false, fmt.Errorf("read update history: %w", err)
	}
	interruptions := 0
	for _, entry := range history {
		past, err := asRelease(entry)
		if err != nil {
			return false, err
		}
		if past.Chart.Metadata.Version == version && past.Info.Description == interrupted {
			interruptions++
		}
	}
	return last.Info.Description == interrupted && interruptions < maxInterruptions, nil
}

func (u *Updater) upgrade(ctx context.Context, chart *chartv2.Chart, revision int) (outcome, error) {
	version := chart.Metadata.Version
	// The download can outlast an administrator's own upgrade.
	last, err := u.last()
	if err != nil {
		return outcome{}, err
	}
	if last.Version != revision {
		return outcome{}, nil
	}
	if err := u.applyCRDs(ctx, chart); err != nil {
		result, _ := failed(version)
		return result, err
	}

	releases := u.Helm.Releases.Driver
	u.Helm.Releases.Driver = revisionDriver{releases, revision + 1}
	defer func() { u.Helm.Releases.Driver = releases }()
	upgrade := action.NewUpgrade(u.Helm)
	upgrade.Namespace = u.Namespace
	upgrade.ResetThenReuseValues = true
	upgrade.MaxHistory = maxHistory
	// The connector is ready only while AgentZ is reachable, so rollout waits
	// for the rest.
	upgrade.WaitStrategy = kube.HookOnlyStrategy
	upgrade.Timeout = u.RolloutTimeout
	upgrade.Labels = map[string]string{attemptLabel: u.attempt(revision + 1)}
	if _, err := upgrade.RunWithContext(ctx, u.Release, chart, map[string]any{}); err != nil {
		last, lastErr := u.last()
		if lastErr == nil && last.Version > revision && last.Labels[attemptLabel] != u.attempt(last.Version) {
			slog.InfoContext(ctx, "another upgrade started first")
			return outcome{}, nil
		}
		result, _ := failed(version)
		return result, fmt.Errorf("upgrade to %s: %w", version, err)
	}

	var waiting string
	err = wait.PollUntilContextTimeout(ctx, rolloutPoll, u.RolloutTimeout, true, func(ctx context.Context) (bool, error) {
		var err error
		waiting, err = u.rollout(ctx)
		if err != nil {
			slog.WarnContext(ctx, "check rollout", slog.Any("err", err))
		}
		return err == nil && waiting == "", nil
	})
	if err != nil {
		result, _ := notRunning(version)
		return result, fmt.Errorf("wait for Deployment %q to run %s: %w", waiting, version, err)
	}
	return current("AgentZ %s is installed", version)
}

// revisionDriver creates only the given revision. Helm numbers a release after
// the last one it reads, which may be newer than the one a check decided on.
type revisionDriver struct {
	driver.Driver
	revision int
}

func (d revisionDriver) Create(key string, rel helmrelease.Releaser) error {
	created, err := asRelease(rel)
	if err != nil {
		return err
	}
	if created.Version != d.revision {
		return driver.ErrReleaseExists
	}
	return d.Driver.Create(key, rel)
}

// Delete reports a record that another upgrade pruned first the way Helm
// expects. Helm's driver does so only if the record was gone before its read.
func (d revisionDriver) Delete(key string) (helmrelease.Releaser, error) {
	rel, err := d.Driver.Delete(key)
	if apierrors.IsNotFound(err) {
		return nil, driver.ErrReleaseNotFound
	}
	return rel, err
}

func (u *Updater) attempt(revision int) string { return fmt.Sprintf("%d.%s", revision, u.PodUID) }

// attempted reports whether an Updater, and not an administrator, created rel.
func (u *Updater) attempted(rel *release.Release) bool {
	return strings.HasPrefix(rel.Labels[attemptLabel], fmt.Sprintf("%d.", rel.Version))
}

// running reports whether someone may still be working on a pending release.
func (u *Updater) running(ctx context.Context, rel *release.Release) (bool, error) {
	if !u.attempted(rel) {
		return time.Since(rel.Info.LastDeployed) < manualUpgrade, nil
	}
	var pods corev1.PodList
	if err := u.Client.List(ctx, &pods, client.InNamespace(u.Namespace)); err != nil {
		return false, fmt.Errorf("list update pods: %w", err)
	}
	for _, pod := range pods.Items {
		if rel.Labels[attemptLabel] == fmt.Sprintf("%d.%s", rel.Version, pod.UID) && !finished(&pod) {
			return true, nil
		}
	}
	return false, nil
}

func finished(pod *corev1.Pod) bool {
	return pod.Status.Phase == corev1.PodSucceeded || pod.Status.Phase == corev1.PodFailed
}

func (u *Updater) last() (*release.Release, error) {
	last, err := u.Helm.Releases.Last(u.Release)
	if err != nil {
		return nil, fmt.Errorf("read Helm release %s: %w", u.Release, err)
	}
	return asRelease(last)
}

func asRelease(rel any) (*release.Release, error) {
	typed, ok := rel.(*release.Release)
	if !ok {
		return nil, fmt.Errorf("unsupported Helm release %T", rel)
	}
	return typed, nil
}

func (u *Updater) pull(digest string) (*chartv2.Chart, error) {
	pulled, err := u.Helm.RegistryClient.Pull(strings.TrimPrefix(u.Chart, registry.OCIScheme+"://") + "@" + digest)
	if err != nil {
		return nil, err
	}
	return loader.LoadArchive(bytes.NewReader(pulled.Chart.Data))
}

// applyCRDs does what Helm leaves to the administrator on every upgrade.
func (u *Updater) applyCRDs(ctx context.Context, chart *chartv2.Chart) error {
	for _, crd := range chart.CRDObjects() {
		decoder := utilyaml.NewYAMLOrJSONDecoder(bytes.NewReader(crd.File.Data), 4096)
		for {
			object := &unstructured.Unstructured{}
			err := decoder.Decode(&object.Object)
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				return fmt.Errorf("read %s: %w", crd.Filename, err)
			}
			if len(object.Object) == 0 {
				continue
			}
			// The guide applies CRDs as kubectl. A second owner would keep
			// fields that a release removes.
			err = u.Client.Apply(
				ctx, client.ApplyConfigurationFromUnstructured(object), client.FieldOwner("kubectl"),
				client.ForceOwnership,
			)
			if err != nil {
				return fmt.Errorf("apply %s: %w", object.GetName(), err)
			}
		}
	}
	return nil
}

// awakeAgents counts Agents with a pod. Agents stay awake while anything they
// started, such as a workflow or a step, is in progress.
func (u *Updater) awakeAgents(ctx context.Context) (int, error) {
	var pods corev1.PodList
	if err := u.Client.List(ctx, &pods, client.HasLabels{agentzv1alpha1.AgentLabel}); err != nil {
		return 0, fmt.Errorf("list agent pods: %w", err)
	}
	awake := sets.Set[client.ObjectKey]{}
	for _, pod := range pods.Items {
		if !finished(&pod) {
			awake.Insert(client.ObjectKey{
				Namespace: pod.Namespace,
				Name:      pod.Labels[agentzv1alpha1.AgentLabel],
			})
		}
	}
	return awake.Len(), nil
}

// rollout names a Deployment that does not run its current version yet.
func (u *Updater) rollout(ctx context.Context) (string, error) {
	var deployments appsv1.DeploymentList
	err := u.Client.List(ctx, &deployments, client.InNamespace(u.Namespace), client.MatchingLabels{"app.kubernetes.io/instance": u.Release})
	if err != nil {
		return "", fmt.Errorf("list worker Deployments: %w", err)
	}
	for _, dep := range deployments.Items {
		if dep.Labels["app.kubernetes.io/name"] == "connector" || dep.Spec.Replicas == nil {
			continue
		}
		want, status := *dep.Spec.Replicas, dep.Status
		if status.ObservedGeneration < dep.Generation || status.UpdatedReplicas < want || status.AvailableReplicas < want || status.Replicas > want {
			return dep.Name, nil
		}
	}
	return "", nil
}

func (u *Updater) record(ctx context.Context, result outcome) error {
	status := metav1.ConditionFalse
	if result.reason == agentzv1alpha1.InstallationReasonUpdateCurrent {
		status = metav1.ConditionTrue
	}
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var installation agentzv1alpha1.Installation
		err := u.Client.Get(ctx, client.ObjectKey{Name: agentzv1alpha1.InstallationName}, &installation)
		if err != nil {
			return err
		}
		before := installation.DeepCopy()
		installation.Status.SetCondition(metav1.Condition{
			Type:               agentzv1alpha1.InstallationConditionUpToDate,
			Status:             status,
			Reason:             result.reason,
			Message:            result.message,
			ObservedGeneration: installation.Generation,
		})
		// The manager writes other conditions in the same list.
		return u.Client.Status().Patch(ctx, &installation, client.MergeFromWithOptions(before, client.MergeFromWithOptimisticLock{}))
	})
	if err != nil {
		return fmt.Errorf("record the update on the Installation: %w", err)
	}
	return nil
}
