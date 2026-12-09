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
	ctrlutil "sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	"github.com/accuknox/agentz/internal/workflow"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

const (
	workflowScheduleLabel    = "agentz.accuknox.com/workflow-schedule"
	triggerRunAnnotation     = "agentz.accuknox.com/workflow-run-uid"
	scheduleRunnerLabel      = "agentz.accuknox.com/workflow-schedule-runner"
	scheduleRunnerRoleSuffix = "-schedule-runner"
)

func scheduleRunnerName(schedule *agentzv1alpha1.WorkflowSchedule) string {
	return schedule.Name + scheduleRunnerRoleSuffix
}

func scheduleLabels(schedule *agentzv1alpha1.WorkflowSchedule) map[string]string {
	labels := map[string]string{workflowScheduleLabel: schedule.Name}
	maps.Copy(labels, schedule.Labels)
	return labels
}

func (r *Reconciler) reconcileServiceAccount(ctx context.Context, schedule *agentzv1alpha1.WorkflowSchedule) error {
	name := scheduleRunnerName(schedule)
	sa := &corev1.ServiceAccount{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: schedule.Namespace},
	}
	_, err := ctrlutil.CreateOrPatch(ctx, r.Client, sa, func() error {
		sa.Labels = scheduleLabels(schedule)
		sa.Annotations = schedule.Annotations
		return ctrl.SetControllerReference(schedule, sa, r.Scheme)
	})
	if err != nil {
		return fmt.Errorf("create or patch serviceaccount: %w", err)
	}
	return nil
}

func (r *Reconciler) reconcileRole(ctx context.Context, schedule *agentzv1alpha1.WorkflowSchedule) error {
	name := scheduleRunnerName(schedule)
	role := &rbacv1.Role{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: schedule.Namespace},
	}
	_, err := ctrlutil.CreateOrPatch(ctx, r.Client, role, func() error {
		role.Labels = scheduleLabels(schedule)
		role.Annotations = schedule.Annotations
		role.Rules = []rbacv1.PolicyRule{
			{
				APIGroups: []string{"agentz.accuknox.com"},
				Resources: []string{"workflowschedules"},
				Verbs:     []string{"get"},
			},
			{
				APIGroups: []string{"agentz.accuknox.com"},
				Resources: []string{"workflowruns"},
				Verbs:     []string{"create", "get", "list", "watch"},
			},
		}
		return ctrl.SetControllerReference(schedule, role, r.Scheme)
	})
	if err != nil {
		return fmt.Errorf("create or patch role: %w", err)
	}
	return nil
}

func (r *Reconciler) reconcileRoleBinding(ctx context.Context, schedule *agentzv1alpha1.WorkflowSchedule) error {
	name := scheduleRunnerName(schedule)
	roleBinding := &rbacv1.RoleBinding{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: schedule.Namespace},
	}
	_, err := ctrlutil.CreateOrPatch(ctx, r.Client, roleBinding, func() error {
		roleBinding.Labels = scheduleLabels(schedule)
		roleBinding.Annotations = schedule.Annotations
		roleBinding.RoleRef = rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "Role", Name: name}
		roleBinding.Subjects = []rbacv1.Subject{{
			Kind:      rbacv1.ServiceAccountKind,
			Name:      name,
			Namespace: schedule.Namespace,
		}}
		return ctrl.SetControllerReference(schedule, roleBinding, r.Scheme)
	})
	if err != nil {
		return fmt.Errorf("create or patch rolebinding: %w", err)
	}
	return nil
}

func (r *Reconciler) reconcileRunnerPolicy(ctx context.Context, schedule *agentzv1alpha1.WorkflowSchedule) error {
	name := scheduleRunnerName(schedule)
	policy := &ciliumv2.CiliumNetworkPolicy{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: schedule.Namespace},
	}
	_, err := ctrlutil.CreateOrPatch(ctx, r.Client, policy, func() error {
		policy.Labels = scheduleLabels(schedule)
		policy.Annotations = schedule.Annotations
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
				{
					EgressCommonRule: ciliumapi.EgressCommonRule{
						ToEndpoints: []ciliumapi.EndpointSelector{
							ciliumapi.NewESFromLabels(
								ciliumlabels.NewLabel("io.kubernetes.pod.namespace", "kube-system", ciliumlabels.LabelSourceK8s),
								ciliumlabels.NewLabel("k8s-app", "kube-dns", ciliumlabels.LabelSourceK8s),
							),
						},
					},
					ToPorts: []ciliumapi.PortRule{{
						Ports: []ciliumapi.PortProtocol{
							{Port: "53", Protocol: ciliumapi.ProtoUDP},
							{Port: "53", Protocol: ciliumapi.ProtoTCP},
						},
					}},
				},
			},
		}
		return ctrl.SetControllerReference(schedule, policy, r.Scheme)
	})
	if err != nil {
		return fmt.Errorf("create or patch runner policy: %w", err)
	}
	return nil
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
		return nil, fmt.Errorf("workflow inputs are not valid json")
	}

	cronJob := &batchv1.CronJob{
		ObjectMeta: metav1.ObjectMeta{Name: schedule.Name, Namespace: schedule.Namespace},
	}
	_, err = ctrlutil.CreateOrPatch(ctx, r.Client, cronJob, func() error {
		cronJob.Labels = scheduleLabels(schedule)
		cronJob.Annotations = schedule.Annotations
		cronJob.Spec.Schedule = schedule.Spec.Schedule
		cronJob.Spec.TimeZone = nil
		if schedule.Spec.TimeZone != "" {
			cronJob.Spec.TimeZone = &schedule.Spec.TimeZone
		}
		cronJob.Spec.Suspend = &schedule.Spec.Suspend
		cronJob.Spec.ConcurrencyPolicy = batchv1.ForbidConcurrent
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
		deadline := workflow.TriggerDeadline(schedule.Spec.TimeoutSeconds)
		cronJob.Spec.JobTemplate.Spec.ActiveDeadlineSeconds = new(int64(deadline.Seconds()))
		podLabels := scheduleLabels(schedule)
		podLabels[scheduleRunnerLabel] = schedule.Name
		cronJob.Spec.JobTemplate.Spec.Template.Labels = podLabels
		cronJob.Spec.JobTemplate.Spec.Template.Spec.RestartPolicy = corev1.RestartPolicyNever
		cronJob.Spec.JobTemplate.Spec.Template.Spec.ServiceAccountName = scheduleRunnerName(schedule)
		cronJob.Spec.JobTemplate.Spec.Template.Spec.NodeSelector = placement.NodeSelector
		cronJob.Spec.JobTemplate.Spec.Template.Spec.Tolerations = placement.Tolerations
		cronJob.Spec.JobTemplate.Spec.Template.Spec.Containers = []corev1.Container{{
			Name: "workflow-trigger",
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
		return ctrl.SetControllerReference(schedule, cronJob, r.Scheme)
	})
	if err != nil {
		return nil, fmt.Errorf("create or patch cronjob: %w", err)
	}
	return cronJob, nil
}
