/*
Copyright 2026 AccuKnox Inc.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package workflow

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

const pollInterval = 2 * time.Second

// RunUnsuccessfulExitCode is the schedule trigger's exit code for a run that
// finished without succeeding. Retrying cannot change a finished run, so the
// trigger's Job fails at once on it.
const RunUnsuccessfulExitCode = 3

// ErrRunUnsuccessful reports a scheduled run that finished without succeeding.
var ErrRunUnsuccessful = errors.New("workflow run did not succeed")

// runSlack covers the controller noticing a run out of time, and a trigger pod
// starting before it creates its run.
const runSlack = 5 * time.Minute

// runLifetime bounds how long a WorkflowRun stays live: its timeout to find its
// Agent ready, then its timeout to execute, plus slack to record the end.
func runLifetime(timeoutSeconds int32) time.Duration {
	return 2*time.Duration(timeoutSeconds)*time.Second + runSlack
}

// TriggerDeadline bounds a trigger Job in seconds: it starts, then waits for
// its run. A run without a timeout leaves its trigger unbounded too.
func TriggerDeadline(timeoutSeconds int32) *int64 {
	if timeoutSeconds == 0 {
		return nil
	}
	return new(int64((runLifetime(timeoutSeconds) + runSlack).Seconds()))
}

// Config defines one CronJob-triggered WorkflowRun request.
type Config struct {
	Namespace    string
	JobName      string
	ScheduleName string
	// ScheduleUID stops a trigger left by a deleted schedule from starting a run
	// of one that reuses its name.
	ScheduleUID string
}

// RunSchedule creates a WorkflowRun for one schedule tick.
func RunSchedule(ctx context.Context, cfg Config) error {
	slog.InfoContext(ctx, "starting workflow schedule trigger",
		"namespace", cfg.Namespace, "schedule", cfg.ScheduleName)

	scheme := runtime.NewScheme()
	err := agentzv1alpha1.AddToScheme(scheme)
	if err != nil {
		return fmt.Errorf("add agentz scheme: %w", err)
	}

	restCfg, err := ctrl.GetConfig()
	if err != nil {
		return fmt.Errorf("get kubernetes config: %w", err)
	}
	k8sClient, err := client.New(restCfg, client.Options{Scheme: scheme})
	if err != nil {
		return fmt.Errorf("create kubernetes client: %w", err)
	}

	return runTick(ctx, k8sClient, cfg)
}

// runTick admits a tick from one read of its schedule, so the run never mixes
// two versions of it.
func runTick(ctx context.Context, k8sClient client.Client, cfg Config) error {
	schedule := &agentzv1alpha1.WorkflowSchedule{}
	key := types.NamespacedName{Namespace: cfg.Namespace, Name: cfg.ScheduleName}
	err := k8sClient.Get(ctx, key, schedule)
	if err != nil {
		return fmt.Errorf("get workflow schedule: %w", err)
	}

	if string(schedule.UID) != cfg.ScheduleUID {
		slog.InfoContext(ctx, "schedule was replaced", "schedule", schedule.Name, "job", cfg.JobName)
		return nil
	}

	run := TickRun(schedule, cfg.JobName, TickTime(schedule.Name, cfg.JobName))
	if schedule.Spec.Suspend || schedule.Spec.RunAt != nil || !schedule.DeletionTimestamp.IsZero() {
		err := k8sClient.Get(ctx, client.ObjectKeyFromObject(run), &agentzv1alpha1.WorkflowRun{})
		if apierrors.IsNotFound(err) {
			slog.InfoContext(ctx, "schedule no longer runs on this tick", "schedule", schedule.Name, "job", cfg.JobName)
			return nil
		}
		if err != nil {
			return fmt.Errorf("get workflow run: %w", err)
		}
	}

	previous, err := activeScheduledRun(ctx, k8sClient, schedule, run)
	if err != nil {
		return err
	}
	if previous != "" {
		slog.InfoContext(ctx, "skipping schedule tick while a workflow run is active", "schedule", schedule.Name, "workflowRun", previous)
		return recordSkip(ctx, k8sClient, schedule, run, fmt.Sprintf(
			"Skipped this run because the previous run, %s, was still going when it was due. Space the schedule out so each run can finish before the next is due.",
			previous,
		))
	}

	err = k8sClient.Create(ctx, run)
	if apierrors.IsAlreadyExists(err) {
		err = k8sClient.Get(ctx, client.ObjectKeyFromObject(run), run)
		if err == nil {
			owner := metav1.GetControllerOf(run)
			if owner == nil || owner.UID != schedule.UID {
				return errors.New("workflow trigger identity belongs to another schedule")
			}
		}
	}
	if err != nil {
		return fmt.Errorf("create workflow run: %w", err)
	}
	slog.InfoContext(ctx, "created workflow run", "namespace", run.Namespace, "schedule", cfg.ScheduleName, "workflowRun", run.Name)

	waitCtx := ctx
	if timeout := run.Spec.TimeoutSeconds; timeout > 0 {
		var cancel context.CancelFunc
		waitCtx, cancel = context.WithTimeout(ctx, runLifetime(timeout))
		defer cancel()
	}
	run, err = waitForRun(waitCtx, k8sClient, client.ObjectKeyFromObject(run))
	if err != nil {
		return fmt.Errorf("wait for workflow run: %w", err)
	}
	if run.Status.Phase == agentzv1alpha1.WorkflowRunPhaseSucceeded {
		slog.InfoContext(ctx, "workflow run finished successfully",
			"namespace", run.Namespace, "schedule", cfg.ScheduleName, "workflowRun", run.Name)
		return nil
	}
	msg := run.Status.Message
	if msg == "" {
		msg = "workflow run failed"
	}
	return fmt.Errorf("%w: %s %s: %s: %s", ErrRunUnsuccessful, run.Namespace, run.Name, run.Status.Phase, msg)
}

// recordSkip records run as skipped for reason. While the schedule's newest
// run is already a skip, the record goes without a notice: one notice covers a
// streak of skipped ticks.
func recordSkip(ctx context.Context, k8sClient client.Client, schedule *agentzv1alpha1.WorkflowSchedule, run *agentzv1alpha1.WorkflowRun, reason string) error {
	runs := &agentzv1alpha1.WorkflowRunList{}
	err := k8sClient.List(ctx, runs, client.InNamespace(schedule.Namespace), client.MatchingLabels(run.Labels))
	if err != nil {
		return fmt.Errorf("list scheduled workflow runs: %w", err)
	}
	if LatestSkip(schedule, runs.Items) != nil {
		run.Spec.Delivery = nil
		run.Finalizers = nil
	}
	run.Annotations[agentzv1alpha1.WorkflowRunAnnotationSkipped] = reason
	err = client.IgnoreAlreadyExists(k8sClient.Create(ctx, run))
	if err != nil {
		return fmt.Errorf("record skipped workflow run: %w", err)
	}
	return nil
}

// LatestSkip returns the newest of schedule's runs when it is a skip recorded
// since the schedule last changed.
func LatestSkip(schedule *agentzv1alpha1.WorkflowSchedule, runs []agentzv1alpha1.WorkflowRun) *agentzv1alpha1.WorkflowRun {
	var latest *agentzv1alpha1.WorkflowRun
	for i := range runs {
		run := &runs[i]
		if !metav1.IsControlledBy(run, schedule) {
			continue
		}
		if latest == nil || run.CreationTimestamp.After(latest.CreationTimestamp.Time) {
			latest = run
		}
	}
	if latest == nil {
		return nil
	}
	skipped := latest.Annotations[agentzv1alpha1.WorkflowRunAnnotationSkipped] != ""
	generation := latest.Annotations[agentzv1alpha1.WorkflowRunAnnotationScheduleGeneration]
	if !skipped || generation != strconv.FormatInt(schedule.Generation, 10) {
		return nil
	}
	return latest
}

// activeScheduledRun names a live run of schedule other than next, or returns
// "" when there is none or next already exists. Runs can outlive their trigger
// Job, so the runs decide rather than the Jobs.
func activeScheduledRun(ctx context.Context, reader client.Reader, schedule *agentzv1alpha1.WorkflowSchedule, next *agentzv1alpha1.WorkflowRun) (string, error) {
	runs := &agentzv1alpha1.WorkflowRunList{}
	err := reader.List(ctx, runs, client.InNamespace(schedule.Namespace), client.MatchingLabels(next.Labels))
	if err != nil {
		return "", fmt.Errorf("list scheduled workflow runs: %w", err)
	}
	previous := ""
	for i := range runs.Items {
		run := &runs.Items[i]
		if !metav1.IsControlledBy(run, schedule) {
			continue
		}
		if run.Name == next.Name {
			return "", nil
		}
		// A skip record is still live until the run controller ends it.
		if !run.Status.Phase.Terminal() && run.Annotations[agentzv1alpha1.WorkflowRunAnnotationSkipped] == "" {
			previous = run.Name
		}
	}
	return previous, nil
}

func waitForRun(ctx context.Context, k8sClient client.Client, key types.NamespacedName) (*agentzv1alpha1.WorkflowRun, error) {
	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()

	for {
		run := &agentzv1alpha1.WorkflowRun{}
		err := k8sClient.Get(ctx, key, run)
		// A deleted run fails the Job at once, because a retried pod would
		// create the run again under the same name.
		if apierrors.IsNotFound(err) {
			return nil, fmt.Errorf("%w: %s was deleted", ErrRunUnsuccessful, key)
		}
		if err != nil {
			return nil, fmt.Errorf("get workflow run: %w", err)
		}
		if run.Status.Phase.Terminal() {
			return run, nil
		}

		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-ticker.C:
		}
	}
}

// TickRun is the run of schedule's occurrence at, or of an occurrence whose
// time is unknown when at is zero.
func TickRun(schedule *agentzv1alpha1.WorkflowSchedule, name string, at time.Time) *agentzv1alpha1.WorkflowRun {
	run := ScheduledRun(schedule, name)
	if !at.IsZero() {
		run.Annotations[agentzv1alpha1.WorkflowRunAnnotationScheduledFor] = at.UTC().Format(time.RFC3339)
	}
	return run
}

// ScheduledRun binds one run of schedule to a stable trigger identity and destination.
func ScheduledRun(schedule *agentzv1alpha1.WorkflowSchedule, name string) *agentzv1alpha1.WorkflowRun {
	run := &agentzv1alpha1.WorkflowRun{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: schedule.Namespace,
			Name:      name,
			Labels:    map[string]string{"agentz.accuknox.com/workflow-schedule": schedule.Name},
			Annotations: map[string]string{
				agentzv1alpha1.WorkflowRunAnnotationScheduleGeneration: strconv.FormatInt(schedule.Generation, 10),
			},
			OwnerReferences: []metav1.OwnerReference{
				*metav1.NewControllerRef(schedule, agentzv1alpha1.SchemeGroupVersion.WithKind("WorkflowSchedule")),
			},
		},
		Spec: agentzv1alpha1.WorkflowRunSpec{
			Delivery:       schedule.Spec.Delivery,
			AgentName:      schedule.Spec.AgentName,
			WorkflowName:   schedule.Spec.WorkflowName,
			Inputs:         schedule.Spec.Inputs,
			TimeoutSeconds: schedule.Spec.TimeoutSeconds,
			ScheduleRef:    &corev1.LocalObjectReference{Name: schedule.Name},
			Baseline:       schedule.Status.Observation,
		},
	}

	if owner := metav1.GetControllerOf(schedule); owner != nil {
		run.Spec.WorkflowUID = string(owner.UID)
	}
	if key := schedule.Status.ObservationKey; key != "" {
		run.Annotations[agentzv1alpha1.WorkflowRunAnnotationBaselineKey] = key
	}
	if name == "" {
		run.GenerateName = schedule.Name + "-"
	}
	if run.Spec.Delivery != nil {
		run.Finalizers = append(run.Finalizers, agentzv1alpha1.WorkflowRunSessionFinalizer)
	}

	return run
}
