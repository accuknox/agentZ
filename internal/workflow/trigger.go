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
	"encoding/json"
	"fmt"
	"log/slog"
	"time"

	corev1 "k8s.io/api/core/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

const pollInterval = 2 * time.Second

// runSlack covers what a WorkflowRun's budgets do not: its controller noticing
// a run out of time, and a trigger pod starting before it creates its run.
const runSlack = 5 * time.Minute

// runLifetime bounds how long a WorkflowRun stays live once created: its
// timeout to find its Agent ready, its timeout to execute, and the slack for
// its controller to record the end.
func runLifetime(timeoutSeconds int32) time.Duration {
	return 2*time.Duration(timeoutSeconds)*time.Second + runSlack
}

// TriggerDeadline gives a trigger Job time to start before it waits for its run.
func TriggerDeadline(timeoutSeconds int32) time.Duration {
	return runLifetime(timeoutSeconds) + runSlack
}

// Config defines one CronJob-triggered WorkflowRun request.
type Config struct {
	Namespace      string
	JobName        string
	ScheduleName   string
	AgentName      string
	WorkflowName   string
	InputsJSON     string
	TimeoutSeconds int32
}

// RunSchedule creates a WorkflowRun for one schedule tick.
func RunSchedule(ctx context.Context, cfg Config) error {
	slog.InfoContext(
		ctx,
		"starting workflow schedule trigger",
		"namespace",
		cfg.Namespace,
		"schedule",
		cfg.ScheduleName,
		"agent",
		cfg.AgentName,
		"workflow",
		cfg.WorkflowName,
		"timeoutSeconds",
		cfg.TimeoutSeconds,
	)

	rawInputs := json.RawMessage("null")
	if cfg.InputsJSON != "" {
		rawInputs = json.RawMessage(cfg.InputsJSON)
	}
	if !json.Valid(rawInputs) {
		return fmt.Errorf("inputs json is invalid")
	}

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

	schedule := &agentzv1alpha1.WorkflowSchedule{}
	key := types.NamespacedName{Namespace: cfg.Namespace, Name: cfg.ScheduleName}
	err = k8sClient.Get(ctx, key, schedule)
	if err != nil {
		return fmt.Errorf("get workflow schedule: %w", err)
	}

	run := ScheduledRun(schedule, cfg.JobName)
	run.Spec.AgentName = cfg.AgentName
	run.Spec.WorkflowName = cfg.WorkflowName
	run.Spec.Inputs = apiextensionsv1.JSON{Raw: rawInputs}
	run.Spec.TimeoutSeconds = cfg.TimeoutSeconds

	previous, err := activeScheduledRun(ctx, k8sClient, schedule, run)
	if err != nil {
		return err
	}
	if previous != "" {
		slog.InfoContext(ctx, "skipping schedule tick while a workflow run is active", "schedule", schedule.Name, "workflowRun", previous)
		return nil
	}

	err = k8sClient.Create(ctx, run)
	if apierrors.IsAlreadyExists(err) {
		err = k8sClient.Get(ctx, client.ObjectKeyFromObject(run), run)
		if err == nil {
			owner := metav1.GetControllerOf(run)
			if owner == nil || owner.UID != schedule.UID {
				return fmt.Errorf("workflow trigger identity belongs to another schedule")
			}
		}
	}
	if err != nil {
		return fmt.Errorf("create workflow run: %w", err)
	}
	slog.InfoContext(
		ctx,
		"created workflow run",
		"namespace",
		run.Namespace,
		"schedule",
		cfg.ScheduleName,
		"workflowRun",
		run.Name,
	)

	waitCtx, cancel := context.WithTimeout(ctx, runLifetime(cfg.TimeoutSeconds))
	defer cancel()

	run, err = waitForRun(waitCtx, k8sClient, client.ObjectKeyFromObject(run))
	if err != nil {
		return fmt.Errorf("wait for workflow run: %w", err)
	}
	if run.Status.Phase == agentzv1alpha1.WorkflowRunPhaseSucceeded {
		slog.InfoContext(
			ctx,
			"workflow run finished successfully",
			"namespace",
			run.Namespace,
			"schedule",
			cfg.ScheduleName,
			"workflowRun",
			run.Name,
		)
		return nil
	}
	if run.Status.Phase == agentzv1alpha1.WorkflowRunPhaseUnacked {
		msg := run.Status.Message
		if msg == "" {
			msg = "workflow run completed without terminal status update"
		}
		slog.InfoContext(
			ctx,
			"workflow run completed without terminal status update",
			"namespace",
			run.Namespace,
			"schedule",
			cfg.ScheduleName,
			"workflowRun",
			run.Name,
			"phase",
			run.Status.Phase,
			"message",
			msg,
		)
		return nil
	}

	msg := run.Status.Message
	if msg == "" {
		msg = "workflow run failed"
	}
	slog.ErrorContext(
		ctx,
		"workflow run finished unsuccessfully",
		"namespace",
		run.Namespace,
		"schedule",
		cfg.ScheduleName,
		"workflowRun",
		run.Name,
		"phase",
		run.Status.Phase,
		"message",
		msg,
	)
	return nil
}

// activeScheduledRun names a live run of schedule other than next, or returns
// "" when there is none or next already exists. A WorkflowRun can survive its
// trigger Job, so the runs themselves decide, even after a trigger Job was lost
// or timed out.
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
		settled := run.Status.Phase == agentzv1alpha1.WorkflowRunPhaseUnknown && run.Status.CompletedAt != nil
		if !run.Status.Phase.Terminal() && !settled {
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
		if err != nil {
			if apierrors.IsNotFound(err) {
				select {
				case <-ctx.Done():
					return nil, ctx.Err()
				case <-ticker.C:
					continue
				}
			}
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

// ScheduledRun binds one schedule tick to a stable trigger identity and destination.
func ScheduledRun(schedule *agentzv1alpha1.WorkflowSchedule, name string) *agentzv1alpha1.WorkflowRun {
	run := &agentzv1alpha1.WorkflowRun{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: schedule.Namespace,
			Name:      name,
			Labels: map[string]string{
				"agentz.accuknox.com/workflow-schedule": schedule.Name,
			},
			OwnerReferences: []metav1.OwnerReference{
				*metav1.NewControllerRef(
					schedule,
					agentzv1alpha1.SchemeGroupVersion.WithKind("WorkflowSchedule"),
				),
			},
		},
		Spec: agentzv1alpha1.WorkflowRunSpec{
			Delivery:       schedule.Spec.Delivery,
			AgentName:      schedule.Spec.AgentName,
			WorkflowName:   schedule.Spec.WorkflowName,
			Inputs:         schedule.Spec.Inputs,
			TimeoutSeconds: schedule.Spec.TimeoutSeconds,
			ScheduleRef: &corev1.LocalObjectReference{
				Name: schedule.Name,
			},
		},
	}

	if name == "" {
		run.GenerateName = schedule.Name + "-"
	}
	if run.Spec.Delivery != nil {
		run.Finalizers = append(run.Finalizers, agentzv1alpha1.WorkflowRunSessionFinalizer)
	}

	return run
}
