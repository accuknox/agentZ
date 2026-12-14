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

package workflowschedule

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"

	ciliumv2 "github.com/cilium/cilium/pkg/k8s/apis/cilium.io/v2"
	ciliumlabels "github.com/cilium/cilium/pkg/labels"
	ciliumapi "github.com/cilium/cilium/pkg/policy/api"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	"github.com/accuknox/agentz/internal/controller/ctrlutil"
	"github.com/accuknox/agentz/internal/networkpolicy"
	"github.com/accuknox/agentz/internal/workflow"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

const (
	workflowScheduleLabel    = "agentz.accuknox.com/workflow-schedule"
	triggerRunAnnotation     = "agentz.accuknox.com/workflow-run-uid"
	scheduleRunnerLabel      = "agentz.accuknox.com/workflow-schedule-runner"
	scheduleRunnerRoleSuffix = "-schedule-runner"
)

// startingDeadlineSeconds makes a schedule start its slots on time or skip
// them. Without it the CronJob controller starts the latest slot missed since
// its last run as soon as the schedule is edited or resumed.
const startingDeadlineSeconds = 60

func scheduleRunnerName(schedule *agentzv1alpha1.WorkflowSchedule) string {
	return schedule.Name + scheduleRunnerRoleSuffix
}

func scheduleLabels(schedule *agentzv1alpha1.WorkflowSchedule) map[string]string {
	labels := map[string]string{workflowScheduleLabel: schedule.Name}
	maps.Copy(labels, schedule.Labels)
	return labels
}

func (r *Reconciler) reconcileServiceAccount(ctx context.Context, schedule *agentzv1alpha1.WorkflowSchedule) error {
	account := &corev1.ServiceAccount{
		ObjectMeta: metav1.ObjectMeta{
			Name:      scheduleRunnerName(schedule),
			Namespace: schedule.Namespace,
		},
	}
	return r.apply(ctx, schedule, account, func() {})
}

func (r *Reconciler) reconcileRole(ctx context.Context, schedule *agentzv1alpha1.WorkflowSchedule) error {
	role := &rbacv1.Role{
		ObjectMeta: metav1.ObjectMeta{
			Name:      scheduleRunnerName(schedule),
			Namespace: schedule.Namespace,
		},
	}
	return r.apply(ctx, schedule, role, func() {
		role.Rules = []rbacv1.PolicyRule{
			{
				APIGroups: []string{agentzv1alpha1.SchemeGroupVersion.Group},
				Resources: []string{"workflowschedules"},
				Verbs:     []string{"get"},
			},
			{
				APIGroups: []string{agentzv1alpha1.SchemeGroupVersion.Group},
				Resources: []string{"workflowruns"},
				Verbs:     []string{"create", "get", "list", "watch"},
			},
		}
	})
}

func (r *Reconciler) reconcileRoleBinding(ctx context.Context, schedule *agentzv1alpha1.WorkflowSchedule) error {
	name := scheduleRunnerName(schedule)
	binding := &rbacv1.RoleBinding{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: schedule.Namespace},
	}
	return r.apply(ctx, schedule, binding, func() {
		ctrlutil.BindRole(binding, name, name, schedule.Namespace)
	})
}

func (r *Reconciler) reconcileRunnerPolicy(ctx context.Context, schedule *agentzv1alpha1.WorkflowSchedule) error {
	name := scheduleRunnerName(schedule)
	policy := &ciliumv2.CiliumNetworkPolicy{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: schedule.Namespace},
	}
	return r.apply(ctx, schedule, policy, func() {
		policy.Spec = &ciliumapi.Rule{
			EndpointSelector: ciliumapi.NewESFromLabels(
				ciliumlabels.NewLabel(scheduleRunnerLabel, schedule.Name, ciliumlabels.LabelSourceK8s),
			),
			Egress: []ciliumapi.EgressRule{
				{
					EgressCommonRule: ciliumapi.EgressCommonRule{
						ToEntities: ciliumapi.EntitySlice{ciliumapi.EntityKubeAPIServer},
					},
				},
				networkpolicy.DNSEgress(),
			},
		}
	})
}

func (r *Reconciler) reconcileCronJob(ctx context.Context, schedule *agentzv1alpha1.WorkflowSchedule, placement agentzv1alpha1.Placement) (*batchv1.CronJob, error) {
	err := workflow.ValidateCronSchedule(schedule.Spec.Schedule)
	if err != nil {
		return nil, err
	}
	err = workflow.ValidateTimeZone(schedule.Spec.TimeZone)
	if err != nil {
		return nil, err
	}

	inputsJSON := "null"
	if len(schedule.Spec.Inputs.Raw) > 0 {
		inputsJSON = string(schedule.Spec.Inputs.Raw)
	}
	if !json.Valid([]byte(inputsJSON)) {
		return nil, errors.New("workflow inputs are not valid json")
	}

	cronJob := &batchv1.CronJob{
		ObjectMeta: metav1.ObjectMeta{Name: schedule.Name, Namespace: schedule.Namespace},
	}
	err = r.apply(ctx, schedule, cronJob, func() {
		cronJob.Spec.Schedule = schedule.Spec.Schedule
		cronJob.Spec.TimeZone = nil
		if schedule.Spec.TimeZone != "" {
			cronJob.Spec.TimeZone = &schedule.Spec.TimeZone
		}
		cronJob.Spec.Suspend = &schedule.Spec.Suspend
		cronJob.Spec.ConcurrencyPolicy = batchv1.ForbidConcurrent
		cronJob.Spec.StartingDeadlineSeconds = new(int64(startingDeadlineSeconds))
		cronJob.Spec.SuccessfulJobsHistoryLimit = new(int32(1))
		cronJob.Spec.FailedJobsHistoryLimit = new(int32(1))
		cronJob.Spec.JobTemplate.Labels = scheduleLabels(schedule)
		cronJob.Spec.JobTemplate.Spec.BackoffLimit = new(int32(2))
		cronJob.Spec.JobTemplate.Spec.PodFailurePolicy = &batchv1.PodFailurePolicy{
			Rules: []batchv1.PodFailurePolicyRule{
				{
					Action: batchv1.PodFailurePolicyActionFailJob,
					OnExitCodes: &batchv1.PodFailurePolicyOnExitCodesRequirement{
						ContainerName: new("workflow-trigger"),
						Operator:      batchv1.PodFailurePolicyOnExitCodesOpIn,
						Values:        []int32{workflow.RunUnsuccessfulExitCode},
					},
				},
				// Drains and evictions must not use up the trigger's retries.
				// A replacement pod waits on the same run.
				{
					Action: batchv1.PodFailurePolicyActionIgnore,
					OnPodConditions: []batchv1.PodFailurePolicyOnPodConditionsPattern{{
						Type:   corev1.DisruptionTarget,
						Status: corev1.ConditionTrue,
					}},
				},
			},
		}
		cronJob.Spec.JobTemplate.Spec.ActiveDeadlineSeconds = workflow.TriggerDeadline(schedule.Spec.TimeoutSeconds)
		podLabels := scheduleLabels(schedule)
		podLabels[scheduleRunnerLabel] = schedule.Name
		cronJob.Spec.JobTemplate.Spec.Template.Labels = podLabels
		cronJob.Spec.JobTemplate.Spec.Template.Spec.RestartPolicy = corev1.RestartPolicyNever
		cronJob.Spec.JobTemplate.Spec.Template.Spec.ServiceAccountName = scheduleRunnerName(schedule)
		cronJob.Spec.JobTemplate.Spec.Template.Spec.NodeSelector = placement.NodeSelector
		cronJob.Spec.JobTemplate.Spec.Template.Spec.Tolerations = placement.Tolerations
		cronJob.Spec.JobTemplate.Spec.Template.Spec.SecurityContext = &corev1.PodSecurityContext{
			SeccompProfile: &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault},
		}
		cronJob.Spec.JobTemplate.Spec.Template.Spec.Containers = []corev1.Container{{
			Name:            "workflow-trigger",
			SecurityContext: ctrlutil.RestrictedContainer(new(true), new(int64(65532)), new(int64(65532))),
			Env: []corev1.EnvVar{{
				Name: "AGENTZ_WORKFLOW_JOB_NAME",
				ValueFrom: &corev1.EnvVarSource{FieldRef: &corev1.ObjectFieldSelector{
					FieldPath: "metadata.labels['batch.kubernetes.io/job-name']",
				}},
			}},
			Image:           r.ControllerImage,
			ImagePullPolicy: corev1.PullIfNotPresent,
			Resources:       *r.TriggerResources.DeepCopy(),
			Args: []string{
				"workflow",
				"run-schedule",
				"--namespace=" + schedule.Namespace,
				"--schedule-name=" + schedule.Name,
				"--agent-name=" + schedule.Spec.AgentName,
				"--workflow-name=" + schedule.Spec.WorkflowName,
				fmt.Sprintf("--timeout-seconds=%d", schedule.Spec.TimeoutSeconds),
				"--inputs-json=" + inputsJSON,
			},
		}}
	})
	if err != nil {
		return nil, err
	}
	return cronJob, nil
}

// apply creates or patches obj, which schedule controls, labelled and
// annotated like schedule, after mutate sets the rest of it.
func (r *Reconciler) apply(ctx context.Context, schedule *agentzv1alpha1.WorkflowSchedule, obj client.Object, mutate func()) error {
	_, err := controllerutil.CreateOrPatch(ctx, r.Client, obj, func() error {
		obj.SetLabels(scheduleLabels(schedule))
		obj.SetAnnotations(schedule.Annotations)
		mutate()
		return ctrl.SetControllerReference(schedule, obj, r.Scheme)
	})
	if err != nil {
		return fmt.Errorf("create or patch %T %s: %w", obj, obj.GetName(), err)
	}
	return nil
}
