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
	"slices"

	wfv1 "github.com/argoproj/argo-workflows/v4/pkg/apis/workflow/v1alpha1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	ctrl "sigs.k8s.io/controller-runtime"
	ctrlutil "sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

const (
	stepOutputsVolume     = "agentz-outputs"
	stepRunnerVolume      = "agentz-step-runner"
	stepRunnerDir         = "/agentz/step"
	nixRuntimeStoreVolume = "nix-runtime-store"
	nixAgentMount         = "/mnt/nix"
	nixRuntimeStoreMount  = "/nix/store"
	nixRuntimeStageMount  = "/runtime-nix-store"
	nixStoreSubPath       = "nix"
	nixLinkVolume         = "nix-link"
	nixLinkMount          = "/tmp/nix-link"
	nixLinkStage          = "/tmp/nix-link"
	nixInitImage          = "public.ecr.aws/k9v9d5v2/agentz/init:latest"
)

// reconcileSteps keeps the worker ServiceAccount that step pods run as and
// the WorkflowTemplate that this Agent's WorkflowRun step batches reference.
func (r *Reconciler) reconcileSteps(ctx context.Context, agt *agentzv1alpha1.Agent, envCfg sandboxConfig) error {
	err := r.reconcileServiceAccount(ctx, agt, agt.Name+agentzv1alpha1.StepWorkerSuffix, resourceLabels(agt))
	if err != nil {
		return err
	}
	desired := r.buildStepTemplate(agt, envCfg)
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

// buildStepTemplate runs steps on the Agent's image, Nix packages and
// sinjector egress, without any of its credentials: scripts, and sub-agents
// that run OpenCode headless with the Agent's configuration and the
// sandbox's models and skills. The gateway's compiled Workflow supplies pod
// identity and quota labels.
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

	// Argo reads declared outputs and the result from the outputs volume. The
	// step runner comes from the init image, which ships with the manager that
	// writes this template: an Agent pinned to an older image still gets a
	// runner that understands it.
	caVolume, caMount := r.sinjectorCA()
	volumes := []corev1.Volume{
		caVolume,
		{
			Name:         stepOutputsVolume,
			VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}},
		},
		{
			Name:         stepRunnerVolume,
			VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}},
		},
	}
	mounts := []corev1.VolumeMount{
		caMount,
		{Name: stepOutputsVolume, MountPath: agentzv1alpha1.StepOutputsDir},
		{Name: stepRunnerVolume, MountPath: stepRunnerDir, ReadOnly: true},
	}
	inits := []wfv1.UserContainer{{Container: corev1.Container{
		Name:            "step-runner-init",
		Image:           initImage,
		ImagePullPolicy: corev1.PullIfNotPresent,
		Command:         []string{"cp", "/usr/local/bin/agentz", stepRunnerDir + "/agentz"},
		SecurityContext: &corev1.SecurityContext{
			AllowPrivilegeEscalation: new(false),
			RunAsUser:                new(agentRuntimeUID),
			RunAsGroup:               new(agentRuntimeGID),
			RunAsNonRoot:             new(true),
			Capabilities:             &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
		},
		VolumeMounts: []corev1.VolumeMount{{Name: stepRunnerVolume, MountPath: stepRunnerDir}},
	}}}
	stepEnv := []corev1.EnvVar{
		{Name: "AGENTZ_INPUTS", Value: agentzv1alpha1.StepInputsDir},
		{Name: "AGENTZ_OUTPUTS", Value: agentzv1alpha1.StepOutputsDir},
		{Name: "AGENTZ_RESULT", Value: agentzv1alpha1.StepResultFile},
	}
	nix := corev1.Volume{
		Name: agentClaimVolume,
		VolumeSource: corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{
			ClaimName: agt.Name + "-nix",
		}},
	}
	packaged := len(envCfg.Packages) > 0
	if packaged {
		packageVolumes, packageInits, packageMounts := packageRuntime(image, agt.Spec.ImagePullPolicy, initImage)
		volumes = append(append(volumes, nix), packageVolumes...)
		mounts = append(mounts, packageMounts...)
		for _, init := range packageInits {
			inits = append(inits, wfv1.UserContainer{Container: init})
		}
		stepEnv = append(stepEnv, packageEnv...)
	}

	labels := resourceLabels(agt)
	labels[agentzv1alpha1.ArgoInstanceIDLabel] = agentzv1alpha1.ArgoInstanceID
	inputs := func(names ...string) []wfv1.Parameter {
		names = append([]string{agentzv1alpha1.StepParamName, agentzv1alpha1.StepParamNode, agentzv1alpha1.StepParamTimeout}, names...)
		params := make([]wfv1.Parameter, len(names))
		for i, name := range names {
			params[i].Name = name
		}
		return params
	}
	// The pod's deadline starts when its node starts it, so queue time never
	// counts. It bounds start-up; agentz step times the command itself.
	deadline := intstr.FromString(fmt.Sprintf("{{=asInt(inputs.parameters.%s) + %d}}",
		agentzv1alpha1.StepParamTimeout, agentzv1alpha1.StepStartupSeconds+agentzv1alpha1.StepStopGraceSeconds))
	timed := func(command ...string) []string {
		return append([]string{stepRunnerDir + "/agentz", "step", "--timeout=" + param(agentzv1alpha1.StepParamTimeout), "--"}, command...)
	}
	step := func(kind agentzv1alpha1.StepKind, inputs []wfv1.Parameter, volumes []corev1.Volume, script wfv1.ScriptTemplate) wfv1.Template {
		// Argo's wait container, which holds the executor token, reads the
		// result and token count as output parameters, following links. Each
		// exists before the step runs, owned by root in the sticky outputs
		// directory: the step can write it but never replace it with a link.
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
			SecurityContext: &corev1.SecurityContext{
				AllowPrivilegeEscalation: new(false),
				RunAsUser:                new(int64(0)),
				RunAsGroup:               new(int64(0)),
				RunAsNonRoot:             new(false),
				Capabilities:             &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
			},
			VolumeMounts: []corev1.VolumeMount{{Name: stepOutputsVolume, MountPath: agentzv1alpha1.StepOutputsDir}},
		}}
		script.Image = image
		script.ImagePullPolicy = agt.Spec.ImagePullPolicy
		script.WorkingDir = agentHomeDir
		script.Resources = corev1.ResourceRequirements{
			Requests: corev1.ResourceList{
				corev1.ResourceCPU:    resource.MustParse(agentzv1alpha1.StepCPURequest),
				corev1.ResourceMemory: resource.MustParse(agentzv1alpha1.StepMemoryRequest),
			},
			Limits: corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("1Gi")},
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
			Inputs: wfv1.Inputs{Parameters: inputs},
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
			Tolerations: []corev1.Toleration{{
				Key:      agentzv1alpha1.StepKindTaintKey,
				Operator: corev1.TolerationOpEqual,
				Value:    string(kind),
				Effect:   corev1.TaintEffectNoSchedule,
			}},
			// A template timeout or Workflow deadline would count queue time.
			ActiveDeadlineSeconds: &deadline,
			// Non-root is enforced per container: Argo's executor image runs as root.
			SecurityContext: &corev1.PodSecurityContext{
				FSGroup:             new(agentRuntimeGID),
				FSGroupChangePolicy: new(corev1.FSGroupChangeOnRootMismatch),
				SeccompProfile:      &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault},
			},
			Volumes:        volumes,
			InitContainers: append([]wfv1.UserContainer{parameterFiles}, inits...),
			Script:         &script,
		}
	}

	// A sub-agent reads the Agent's OpenCode configuration and instructions
	// and the sandbox's skills, and keeps its home and database in the
	// container's ephemeral filesystem. It gets no gateway token, so the
	// Agent's gateway tools do not load.
	subagentVolumes := append(slices.Clone(volumes), corev1.Volume{
		Name: configVolume,
		VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{
			LocalObjectReference: corev1.LocalObjectReference{Name: agt.Name},
		}},
	})
	if !packaged {
		subagentVolumes = append(subagentVolumes, nix)
	}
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
	scriptInputs := inputs(agentzv1alpha1.StepParamInterpreter, agentzv1alpha1.StepParamSource)
	subagentInputs := append(inputs(agentzv1alpha1.StepParamPrompt), model)
	subagentMounts := append(slices.Clone(mounts),
		corev1.VolumeMount{
			Name:      configVolume,
			MountPath: opencodeConfigDir,
			ReadOnly:  true,
		},
		corev1.VolumeMount{
			Name:      agentClaimVolume,
			MountPath: opencodeImmutableSkillsPath,
			SubPath:   immutableSkillsSubPath,
			ReadOnly:  true,
		},
	)

	return &wfv1.WorkflowTemplate{
		ObjectMeta: metav1.ObjectMeta{
			Name:      agt.Name + agentzv1alpha1.StepTemplateSuffix,
			Namespace: agt.Namespace,
			Labels:    labels,
		},
		Spec: wfv1.WorkflowSpec{Templates: []wfv1.Template{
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
					Command: timed("/bin/agentz", "subagent", "--model="+param(agentzv1alpha1.StepParamModel)),
					Env: slices.Concat(r.runtimeEnv(agt, envCfg), stepEnv, []corev1.EnvVar{
						{Name: "OPENCODE_CONFIG", Value: opencodeConfigDir + "/" + opencodeConfigKey},
					}),
					VolumeMounts: subagentMounts,
				},
			}),
		}},
	}
}

// packageRuntime stages the Sandbox's Nix package closures next to the closures
// of image. The caller provides the Agent's Nix volume.
func packageRuntime(image string, pullPolicy corev1.PullPolicy, agentInitImage string) ([]corev1.Volume, []corev1.Container, []corev1.VolumeMount) {
	volumes := []corev1.Volume{
		{
			Name:         nixLinkVolume,
			VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}},
		},
		{
			Name:         nixRuntimeStoreVolume,
			VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}},
		},
	}
	initContainers := []corev1.Container{
		{
			Name:            "nix-store-init",
			Image:           image,
			ImagePullPolicy: pullPolicy,
			Command: []string{
				"/bin/sh",
				"-lc",
				// Seed the runtime store with the agent image's own closures
				// before the runtime init links prepared package closures into
				// the same namespace. The shell runs as PID 1, which ignores
				// SIGTERM without a trap: a step that cannot start in time would
				// otherwise hold its pod for the whole grace period.
				"trap 'exit 143' TERM; cp -a /nix/store/. " + nixRuntimeStageMount + "/ & wait $!",
			},
			SecurityContext: &corev1.SecurityContext{
				AllowPrivilegeEscalation: new(false),
				RunAsUser:                new(int64(0)),
				RunAsGroup:               new(int64(0)),
				RunAsNonRoot:             new(false),
				Capabilities:             &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
			},
			VolumeMounts: []corev1.VolumeMount{{Name: nixRuntimeStoreVolume, MountPath: nixRuntimeStageMount}},
		},
		{
			Name:            "nix-runtime-init",
			Image:           agentInitImage,
			ImagePullPolicy: corev1.PullIfNotPresent,
			Args:            []string{"stage-runtime"},
			SecurityContext: &corev1.SecurityContext{
				AllowPrivilegeEscalation: new(false),
				RunAsUser:                new(int64(0)),
				RunAsGroup:               new(int64(0)),
				RunAsNonRoot:             new(false),
				Capabilities:             &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
			},
			VolumeMounts: []corev1.VolumeMount{
				{Name: agentClaimVolume, MountPath: claimRootMount},
				{Name: agentClaimVolume, MountPath: nixAgentMount, SubPath: nixStoreSubPath},
				{Name: nixLinkVolume, MountPath: nixLinkStage},
				{Name: nixRuntimeStoreVolume, MountPath: nixRuntimeStageMount},
			},
		},
	}
	// The init containers stage a runnable profile at nixLinkMount so the
	// agent can reach installed tools while /nix/store itself is backed by the
	// shared runtime store volume.
	volumeMounts := []corev1.VolumeMount{
		{
			Name:      agentClaimVolume,
			MountPath: nixAgentMount,
			SubPath:   nixStoreSubPath,
			ReadOnly:  true,
		},
		{Name: nixLinkVolume, MountPath: nixLinkMount},
		{Name: nixRuntimeStoreVolume, MountPath: nixRuntimeStoreMount},
	}
	return volumes, initContainers, volumeMounts
}

// packageEnv puts the staged package profile on PATH.
var packageEnv = []corev1.EnvVar{
	{Name: "NIX_PROFILES", Value: nixLinkMount + "/profile"},
	{
		Name:  "PATH",
		Value: nixLinkMount + "/profile/bin:/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin",
	},
}
