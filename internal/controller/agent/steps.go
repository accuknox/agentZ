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
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	wfv1 "github.com/argoproj/argo-workflows/v4/pkg/apis/workflow/v1alpha1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	ctrl "sigs.k8s.io/controller-runtime"
	ctrlutil "sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/gateway/steps"
	skillpkg "github.com/accuknox/agentz/internal/skill"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

const (
	stepOutputsVolume = "agentz-outputs"
	// stepRunner times a step's command. It ships in the environment's
	// runtime, which every release rebuilds, so it always understands the
	// template the manager writes.
	stepRunner = "/nix/var/agentz/runtime/bin/agentz"
)

// reconcileSteps keeps the worker ServiceAccount that step pods run as and
// the WorkflowTemplate that this Agent's WorkflowRun step batches reference.
// The template mounts environment, the one the Agent runs on. The gateway
// runs each batch on its run's environment instead.
func (r *Reconciler) reconcileSteps(ctx context.Context, agt *agentzv1alpha1.Agent, tier agentzv1alpha1.TierSpec, envCfg sandboxConfig, environment string) error {
	err := r.reconcileServiceAccount(ctx, agt, agt.Name+agentzv1alpha1.StepWorkerSuffix, resourceLabels(agt))
	if err != nil {
		return err
	}
	desired := r.buildStepTemplate(agt, tier, envCfg, environment)
	current := &wfv1.WorkflowTemplate{}
	current.Name = desired.Name
	current.Namespace = desired.Namespace
	_, err = ctrlutil.CreateOrPatch(ctx, r.Client, current, func() error {
		current.Labels = desired.Labels
		current.Spec = desired.Spec
		return ctrl.SetControllerReference(agt, current, r.Scheme)
	})
	if err != nil {
		return fmt.Errorf("create or patch step WorkflowTemplate: %w", err)
	}
	return nil
}

// buildStepTemplate runs steps on the Agent's image, environment and
// sinjector egress, without any of its credentials. Steps are scripts, or
// sub-agents that run OpenCode headless with the Agent's configuration and the
// sandbox's models and skills. Steps mount no claim, so they run on any node
// of the Tenant's placement. The tier sizes and prioritises them. The
// gateway's compiled Workflow supplies pod identity and quota labels.
func (r *Reconciler) buildStepTemplate(agt *agentzv1alpha1.Agent, tier agentzv1alpha1.TierSpec, envCfg sandboxConfig, environment string) *wfv1.WorkflowTemplate {
	image := cmp.Or(agt.Spec.Image, r.Config.AgentDefaultImage)
	param := func(name string) string { return "{{inputs.parameters." + name + "}}" }

	// Argo reads declared outputs and the result from the outputs volume.
	// The environment is in the template, not a pod patch, so that Argo
	// mirrors it into its wait container like every other mount.
	caVolume, caMount := r.sinjectorCA()
	environmentSource, environmentMount := environmentImage(environment)
	outputsMount := corev1.VolumeMount{
		Name:      stepOutputsVolume,
		MountPath: agentzv1alpha1.StepOutputsDir,
	}
	volumes := []corev1.Volume{
		caVolume,
		{
			Name:         stepOutputsVolume,
			VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}},
		},
		environmentSource,
	}
	mounts := []corev1.VolumeMount{caMount, outputsMount, environmentMount}
	stepEnv := []corev1.EnvVar{
		{Name: "AGENTZ_INPUTS", Value: agentzv1alpha1.StepInputsDir},
		{Name: "AGENTZ_OUTPUTS", Value: agentzv1alpha1.StepOutputsDir},
		{Name: "AGENTZ_RESULT", Value: agentzv1alpha1.StepResultFile},
	}

	labels := resourceLabels(agt)
	labels[agentzv1alpha1.ArgoInstanceIDLabel] = agentzv1alpha1.ArgoInstanceID
	parameters := func(names ...string) []wfv1.Parameter {
		names = append(
			[]string{
				agentzv1alpha1.StepParamName,
				agentzv1alpha1.StepParamNode,
				agentzv1alpha1.StepParamTimeout,
			},
			names...,
		)
		params := make([]wfv1.Parameter, len(names))
		for i, name := range names {
			params[i].Name = name
		}
		return params
	}
	// The pod's deadline starts when its node starts it, so queue time never
	// counts. It bounds start-up, and agentz step times the command itself.
	deadline := intstr.FromString(fmt.Sprintf(
		"{{=asInt(inputs.parameters.%s) + %d}}",
		agentzv1alpha1.StepParamTimeout,
		agentzv1alpha1.StepStartupSeconds+agentzv1alpha1.StepStopGraceSeconds,
	))
	timed := func(command ...string) []string {
		return append(
			[]string{
				stepRunner,
				"step",
				"--timeout=" + param(agentzv1alpha1.StepParamTimeout),
				"--",
			},
			command...,
		)
	}
	step := func(kind agentzv1alpha1.StepKind, inputs wfv1.Inputs, volumes []corev1.Volume, script wfv1.ScriptTemplate) wfv1.Template {
		// Argo's wait container, which holds the executor token, reads the
		// result and token count as output parameters, following links. Each
		// exists before the step runs, owned by root in the sticky outputs
		// directory. The step can write it but never replace it with a link.
		files := agentzv1alpha1.StepResultFile
		if kind == agentzv1alpha1.StepKindSubagent {
			files += " " + agentzv1alpha1.StepTokensFile
		}
		touch := "touch " + files + " && chmod 0666 " + files + " && chmod +t " + agentzv1alpha1.StepOutputsDir
		parameterFiles := wfv1.UserContainer{Container: corev1.Container{
			Name:            "outputs-init",
			Image:           image,
			ImagePullPolicy: agt.Spec.ImagePullPolicy,
			Command:         []string{"/bin/sh", "-c", touch},
			Resources:       *r.Config.TenantPods.Init.DeepCopy(),
			SecurityContext: &corev1.SecurityContext{
				AllowPrivilegeEscalation: new(false),
				RunAsUser:                new(int64(0)),
				RunAsGroup:               new(int64(0)),
				RunAsNonRoot:             new(false),
				Capabilities:             &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
			},
			VolumeMounts: []corev1.VolumeMount{outputsMount, environmentMount},
		}}
		script.Image = image
		script.ImagePullPolicy = agt.Spec.ImagePullPolicy
		script.WorkingDir = agentHomeDir
		script.Resources = corev1.ResourceRequirements{
			Requests: corev1.ResourceList{
				corev1.ResourceCPU:    tier.Steps.Request.CPU,
				corev1.ResourceMemory: tier.Steps.Request.Memory,
			},
			Limits: corev1.ResourceList{corev1.ResourceMemory: tier.Steps.Limit.Memory},
		}
		script.SecurityContext = &corev1.SecurityContext{
			AllowPrivilegeEscalation: new(false),
			RunAsUser:                new(agentRuntimeUID),
			RunAsGroup:               new(agentRuntimeGID),
			RunAsNonRoot:             new(true),
			Capabilities:             &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
		}
		return wfv1.Template{
			Name:   string(kind),
			Inputs: inputs,
			Metadata: wfv1.Metadata{
				Labels: map[string]string{
					agentzv1alpha1.StepLabel:        param(agentzv1alpha1.StepParamName),
					agentzv1alpha1.StepKindTaintKey: string(kind),
				},
				Annotations: map[string]string{
					agentzv1alpha1.StepNodeAnnotation: param(agentzv1alpha1.StepParamNode),
				},
			},
			// Kueue meters each kind's pods against its flavor's pod count.
			Tolerations: append([]corev1.Toleration{{
				Key:      agentzv1alpha1.StepKindTaintKey,
				Operator: corev1.TolerationOpEqual,
				Value:    string(kind),
				Effect:   corev1.TaintEffectNoSchedule,
			}}, tier.Placement.Tolerations...),
			NodeSelector:      tier.Placement.NodeSelector,
			PriorityClassName: tier.Steps.PriorityClassName,
			// A template timeout or Workflow deadline would count queue time.
			ActiveDeadlineSeconds: &deadline,
			// Non-root is enforced per container because Argo's executor image runs as root.
			SecurityContext: &corev1.PodSecurityContext{
				FSGroup:             new(agentRuntimeGID),
				FSGroupChangePolicy: new(corev1.FSGroupChangeOnRootMismatch),
				SeccompProfile:      &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault},
			},
			Volumes:        volumes,
			InitContainers: []wfv1.UserContainer{parameterFiles},
			Script:         &script,
		}
	}

	// A sub-agent reads the Agent's OpenCode configuration and instructions,
	// loads the sandbox's skills as inputs, and keeps its home and database
	// in the container's ephemeral filesystem. It gets no gateway token, so
	// the Agent's gateway tools do not load.
	subagentVolumes := append(slices.Clone(volumes), corev1.Volume{
		Name: configVolume,
		VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{
			LocalObjectReference: corev1.LocalObjectReference{Name: agt.Name},
		}},
	})
	models := []wfv1.AnyString{}
	for _, provider := range slices.Sorted(maps.Keys(envCfg.Providers)) {
		for _, model := range slices.Sorted(maps.Keys(envCfg.Providers[provider].Models)) {
			models = append(models, wfv1.AnyString(provider+"/"+model))
		}
	}
	model := wfv1.Parameter{
		Name:    agentzv1alpha1.StepParamModel,
		Default: wfv1.AnyStringPtr(envCfg.Model),
		Enum:    models,
	}
	// The gateway stages each skill version in the run's files, so the step
	// loads it like any other input, through the artifact plugin.
	skills := make([]wfv1.Artifact, len(envCfg.Skills))
	for i, item := range envCfg.Skills {
		version := skillpkg.VersionPrefix(item.Namespace, item.Name, item.Version)
		skills[i] = wfv1.Artifact{
			Name: "skill-" + item.Name,
			Path: opencodeImmutableSkillsPath + "/" + item.Name,
			// Argo makes a plugin input mode 0666 unless told otherwise,
			// which a non-root step cannot enter as a directory.
			Mode:    new(int32(0o755)),
			Archive: &wfv1.ArchiveStrategy{Tar: &wfv1.TarStrategy{}},
			ArtifactLocation: wfv1.ArtifactLocation{Plugin: &wfv1.PluginArtifact{
				Name:          agentzv1alpha1.StepArtifactPlugin,
				Configuration: string(gatewayapi.StepOutputTypeDirectory),
				Key:           steps.SkillsDir + strings.TrimSuffix(version, "/"),
			}},
		}
	}
	scriptInputs := wfv1.Inputs{
		Parameters: parameters(agentzv1alpha1.StepParamInterpreter, agentzv1alpha1.StepParamSource),
	}
	subagentInputs := wfv1.Inputs{
		Parameters: append(parameters(agentzv1alpha1.StepParamPrompt), model),
		Artifacts:  skills,
	}
	subagentMounts := append(slices.Clone(mounts), corev1.VolumeMount{
		Name:      configVolume,
		MountPath: opencodeConfigDir,
		ReadOnly:  true,
	})

	return &wfv1.WorkflowTemplate{
		ObjectMeta: metav1.ObjectMeta{
			Name:      agt.Name + agentzv1alpha1.StepTemplateSuffix,
			Namespace: agt.Namespace,
			Labels:    labels,
		},
		Spec: wfv1.WorkflowSpec{
			ImagePullSecrets: r.Config.ImagePullSecrets,
			Templates: []wfv1.Template{
				step(agentzv1alpha1.StepKindScript, scriptInputs, volumes, wfv1.ScriptTemplate{
					Source: param(agentzv1alpha1.StepParamSource),
					Container: corev1.Container{
						Command:      timed(param(agentzv1alpha1.StepParamInterpreter)),
						Env:          append(r.egressEnv(agt, envCfg.WorkspaceType), stepEnv...),
						VolumeMounts: mounts,
					},
				}),
				// Argo writes the prompt to a file and passes its path last.
				step(agentzv1alpha1.StepKindSubagent, subagentInputs, subagentVolumes, wfv1.ScriptTemplate{
					Source: param(agentzv1alpha1.StepParamPrompt),
					Container: corev1.Container{
						Command: timed(stepRunner, "subagent", "--model="+param(agentzv1alpha1.StepParamModel)),
						Env: slices.Concat(r.runtimeEnv(agt, envCfg), stepEnv, []corev1.EnvVar{
							{
								Name:  "OPENCODE_CONFIG",
								Value: opencodeConfigDir + "/" + opencodeConfigKey,
							},
						}),
						VolumeMounts: subagentMounts,
					},
				}),
			},
		},
	}
}
