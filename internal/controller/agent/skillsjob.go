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

package agent

import (
	"context"
	"fmt"
	"maps"
	"strings"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/accuknox/agentz/internal/skill"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// reconcileSkillsJob syncs the Agent's immutable skills into its claim. It
// returns what keeps the Agent from running until the sync completes.
func (r *Reconciler) reconcileSkillsJob(ctx context.Context, agt *agentzv1alpha1.Agent, skills []skill.ManifestSkill) (*blocker, error) {
	syncing := &blocker{reason: agentzv1alpha1.ReasonSkillsSyncing, message: "Waiting for immutable skills to sync"}
	desired, err := r.buildSkillsJob(agt, skills)
	if err != nil {
		return nil, err
	}
	if err := ctrl.SetControllerReference(agt, desired, r.Scheme); err != nil {
		return nil, fmt.Errorf("set controller reference: %w", err)
	}

	current := &batchv1.Job{}
	err = r.Get(ctx, client.ObjectKeyFromObject(desired), current)
	if apierrors.IsNotFound(err) {
		if err := r.Create(ctx, desired); err != nil {
			return nil, fmt.Errorf("create skills job: %w", err)
		}
		return syncing, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get skills job: %w", err)
	}
	if current.Annotations[skillsJobHashAnnotation] != desired.Annotations[skillsJobHashAnnotation] {
		err := r.Delete(ctx, current, client.PropagationPolicy(metav1.DeletePropagationBackground))
		if err != nil && !apierrors.IsNotFound(err) {
			return nil, fmt.Errorf("delete skills job: %w", err)
		}
		return syncing, nil
	}
	if current.DeletionTimestamp != nil {
		return syncing, nil
	}

	failed := findJobCondition(current, batchv1.JobFailed)
	if failed != nil && failed.Status == corev1.ConditionTrue {
		msg := strings.TrimSpace(failed.Message)
		if msg == "" {
			msg = strings.TrimSpace(failed.Reason)
		}
		if msg == "" {
			msg = "immutable skill sync failed"
		}
		return &blocker{reason: agentzv1alpha1.ReasonSkillsSyncFailed, message: msg, failed: true}, nil
	}
	complete := findJobCondition(current, batchv1.JobComplete)
	if complete != nil && complete.Status == corev1.ConditionTrue {
		return nil, nil
	}
	return syncing, nil
}

// buildSkillsJob runs the manager's own image, which ships the agentz CLI and
// needs no environment.
func (r *Reconciler) buildSkillsJob(agt *agentzv1alpha1.Agent, skills []skill.ManifestSkill) (*batchv1.Job, error) {
	hash, err := skillsJobHash(r.Config.SkillStore, skills)
	if err != nil {
		return nil, err
	}
	labels := skillsJobLabels(agt)
	podLabels := make(map[string]string, len(labels))
	maps.Copy(podLabels, labels)

	return &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name:        agt.Name + skillsJobNameSuffix,
			Namespace:   agt.Namespace,
			Labels:      labels,
			Annotations: map[string]string{skillsJobHashAnnotation: hash},
		},
		Spec: batchv1.JobSpec{
			BackoffLimit: new(int32(1)),
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: podLabels},
				Spec: corev1.PodSpec{
					ServiceAccountName:           agt.Name,
					AutomountServiceAccountToken: new(false),
					RestartPolicy:                corev1.RestartPolicyNever,
					SecurityContext: &corev1.PodSecurityContext{
						RunAsNonRoot: new(true),
						FSGroup:      new(agentRuntimeGID),
						SeccompProfile: &corev1.SeccompProfile{
							Type: corev1.SeccompProfileTypeRuntimeDefault,
						},
					},
					Volumes: []corev1.Volume{
						{
							Name: agentClaimVolume,
							VolumeSource: corev1.VolumeSource{
								PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{
									ClaimName: agt.Name + "-nix",
								},
							},
						},
						{
							Name: configVolume,
							VolumeSource: corev1.VolumeSource{
								ConfigMap: &corev1.ConfigMapVolumeSource{
									LocalObjectReference: corev1.LocalObjectReference{Name: agt.Name},
								},
							},
						},
						{
							Name: immutableSkillsBucketVolume,
							VolumeSource: corev1.VolumeSource{
								Secret: &corev1.SecretVolumeSource{SecretName: skill.BucketSecretName},
							},
						},
					},
					Containers: []corev1.Container{{
						Name:            "skills-sync",
						Image:           r.Config.ControllerImage,
						ImagePullPolicy: corev1.PullIfNotPresent,
						Args: []string{
							"skill",
							"sync-immutable",
							"--target-dir=" + claimRootMount + "/" + immutableSkillsSubPath,
						},
						SecurityContext: &corev1.SecurityContext{
							AllowPrivilegeEscalation: new(false),
							ReadOnlyRootFilesystem:   new(true),
							RunAsUser:                new(agentRuntimeUID),
							RunAsGroup:               new(agentRuntimeGID),
							RunAsNonRoot:             new(true),
							Capabilities: &corev1.Capabilities{
								Drop: []corev1.Capability{"ALL"},
							},
						},
						VolumeMounts: []corev1.VolumeMount{
							{Name: agentClaimVolume, MountPath: claimRootMount},
							{Name: configVolume, MountPath: opencodeConfigDir, ReadOnly: true},
							{Name: immutableSkillsBucketVolume, MountPath: immutableSkillsSecretMount, ReadOnly: true},
						},
					}},
				},
			},
		},
	}, nil
}

func findJobCondition(job *batchv1.Job, typ batchv1.JobConditionType) *batchv1.JobCondition {
	for i := range job.Status.Conditions {
		cond := &job.Status.Conditions[i]
		if cond.Type == typ {
			return cond
		}
	}
	return nil
}
