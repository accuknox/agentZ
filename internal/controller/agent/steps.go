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

	wfv1 "github.com/argoproj/argo-workflows/v4/pkg/apis/workflow/v1alpha1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	ctrl "sigs.k8s.io/controller-runtime"
	ctrlutil "sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

const stepOutputsVolume = "agentz-outputs"

// reconcileStepTemplate keeps the WorkflowTemplate that WorkflowRun step
// batches of this Agent reference.
func (r *Reconciler) reconcileStepTemplate(ctx context.Context, agt *agentzv1alpha1.Agent, envCfg sandboxConfig) error {
	desired := r.buildStepTemplate(agt, envCfg)
	current := &wfv1.WorkflowTemplate{}
	current.Name = desired.Name
	current.Namespace = desired.Namespace
	_, err := ctrlutil.CreateOrPatch(ctx, r.Client, current, func() error {
		current.Labels = desired.Labels
		current.Spec = desired.Spec
		return ctrl.SetControllerReference(agt, current, r.Scheme)
	})
	if err != nil {
		return fmt.Errorf("create or patch step WorkflowTemplate: %w", err)
	}
	return nil
}

// buildStepTemplate runs script steps on the Agent's image, Nix packages and
// sinjector egress, without any of its credentials. The gateway's compiled
// Workflow supplies pod identity and quota labels.
func (r *Reconciler) buildStepTemplate(agt *agentzv1alpha1.Agent, envCfg sandboxConfig) *wfv1.WorkflowTemplate {
	image := agt.Spec.Image
	if image == "" {
		image = r.Config.AgentDefaultImage
	}
	initImage := r.Config.AgentInitImage
	if initImage == "" {
		initImage = nixInitImage
	}
	param := func(name string) string { return "{{inputs.parameters." + name + "}}" }

	caVolume, caMount := r.sinjectorCA()
	// Argo reads declared outputs and the result from this volume.
	volumes := []corev1.Volume{caVolume, {Name: stepOutputsVolume, VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}}}
	mounts := []corev1.VolumeMount{caMount, {Name: stepOutputsVolume, MountPath: agentzv1alpha1.StepOutputsDir}}
	var inits []wfv1.UserContainer
	env := append(r.egressEnv(agt),
		corev1.EnvVar{Name: "AGENTZ_INPUTS", Value: agentzv1alpha1.StepInputsDir},
		corev1.EnvVar{Name: "AGENTZ_OUTPUTS", Value: agentzv1alpha1.StepOutputsDir},
		corev1.EnvVar{Name: "AGENTZ_RESULT", Value: agentzv1alpha1.StepResultFile},
	)
	if len(envCfg.Packages) > 0 {
		volumes = append(volumes, corev1.Volume{
			Name: nixAgentVolume,
			VolumeSource: corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{
				ClaimName: agt.Name + "-nix",
			}},
		})
		packageVolumes, packageInits, packageMounts := packageRuntime(image, agt.Spec.ImagePullPolicy, initImage)
		volumes = append(volumes, packageVolumes...)
		mounts = append(mounts, packageMounts...)
		for _, init := range packageInits {
			inits = append(inits, wfv1.UserContainer{Container: init})
		}
		env = append(env, packageEnv...)
	}

	labels := resourceLabels(agt)
	labels[agentzv1alpha1.ArgoInstanceIDLabel] = agentzv1alpha1.ArgoInstanceID
	inputs := make([]wfv1.Parameter, 0, 5)
	for _, name := range []string{
		agentzv1alpha1.StepParamName,
		agentzv1alpha1.StepParamNode,
		agentzv1alpha1.StepParamInterpreter,
		agentzv1alpha1.StepParamSource,
		agentzv1alpha1.StepParamTimeout,
	} {
		inputs = append(inputs, wfv1.Parameter{Name: name})
	}
	timeout := intstr.FromString(param(agentzv1alpha1.StepParamTimeout))

	return &wfv1.WorkflowTemplate{
		ObjectMeta: metav1.ObjectMeta{
			Name:      agt.Name + agentzv1alpha1.StepTemplateSuffix,
			Namespace: agt.Namespace,
			Labels:    labels,
		},
		Spec: wfv1.WorkflowSpec{Templates: []wfv1.Template{{
			Name:   agentzv1alpha1.StepTemplateScript,
			Inputs: wfv1.Inputs{Parameters: inputs},
			Metadata: wfv1.Metadata{
				Labels: map[string]string{
					agentzv1alpha1.StepLabel:        param(agentzv1alpha1.StepParamName),
					agentzv1alpha1.StepKindTaintKey: agentzv1alpha1.StepKindScript,
				},
				Annotations: map[string]string{agentzv1alpha1.StepNodeAnnotation: param(agentzv1alpha1.StepParamNode)},
			},
			// Kueue meters script pods against the script flavor's pod count.
			Tolerations: []corev1.Toleration{{
				Key:      agentzv1alpha1.StepKindTaintKey,
				Operator: corev1.TolerationOpEqual,
				Value:    agentzv1alpha1.StepKindScript,
				Effect:   corev1.TaintEffectNoSchedule,
			}},
			// The pod's deadline starts when it is scheduled, so queue time
			// never counts; a template timeout or Workflow deadline would.
			ActiveDeadlineSeconds: &timeout,
			// Non-root is enforced per container: Argo's executor image runs as root.
			SecurityContext: &corev1.PodSecurityContext{
				FSGroup:             new(agentRuntimeGID),
				FSGroupChangePolicy: new(corev1.FSGroupChangeOnRootMismatch),
				SeccompProfile:      &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault},
			},
			Volumes:        volumes,
			InitContainers: inits,
			Script: &wfv1.ScriptTemplate{
				Source: param(agentzv1alpha1.StepParamSource),
				Container: corev1.Container{
					Image:           image,
					ImagePullPolicy: agt.Spec.ImagePullPolicy,
					Command:         []string{param(agentzv1alpha1.StepParamInterpreter)},
					WorkingDir:      agentHomeDir,
					Env:             env,
					Resources: corev1.ResourceRequirements{
						Requests: corev1.ResourceList{
							corev1.ResourceCPU:    resource.MustParse(agentzv1alpha1.StepCPURequest),
							corev1.ResourceMemory: resource.MustParse(agentzv1alpha1.StepMemoryRequest),
						},
						Limits: corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("1Gi")},
					},
					SecurityContext: &corev1.SecurityContext{
						AllowPrivilegeEscalation: new(false),
						RunAsUser:                new(agentRuntimeUID),
						RunAsGroup:               new(agentRuntimeGID),
						RunAsNonRoot:             new(true),
						Capabilities:             &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
					},
					VolumeMounts: mounts,
				},
			},
		}}},
	}
}
