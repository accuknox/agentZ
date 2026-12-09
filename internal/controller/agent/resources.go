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
	"crypto/rand"
	"encoding/json"
	"fmt"
	"maps"
	"path"
	"slices"
	"strconv"
	"strings"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	apierr "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	ctrlutil "sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	"github.com/accuknox/agentz/internal/skill"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

func (r *Reconciler) reconcileConfigMap(ctx context.Context, agt *agentzv1alpha1.Agent, opencodeCfg string, instructionFiles []opencodeInstructionFile, skills []skill.ManifestSkill) error {
	if opencodeCfg == "" {
		current := &corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{
				Name:      agt.Name,
				Namespace: agt.Namespace,
			},
		}
		err := r.Delete(ctx, current)
		if err != nil && !apierr.IsNotFound(err) {
			return fmt.Errorf("delete configmap: %w", err)
		}
		return nil
	}

	current := &corev1.ConfigMap{}
	current.Name = agt.Name
	current.Namespace = agt.Namespace

	_, err := ctrlutil.CreateOrPatch(ctx, r.Client, current, func() error {
		current.Labels = resourceLabels(agt)
		current.Annotations = agt.Annotations
		current.Data = map[string]string{opencodeConfigKey: opencodeCfg}
		for _, item := range instructionFiles {
			current.Data[path.Base(item.Path)] = item.Content
		}
		raw, err := json.MarshalIndent(
			skill.Manifest{
				Namespace: agt.Namespace,
				Skills:    skills,
			},
			"",
			"  ",
		)
		if err != nil {
			return fmt.Errorf("marshal immutable skills manifest: %w", err)
		}
		current.Data[immutableSkillsManifestKey] = string(append(raw, '\n'))
		tools := agt.Spec.Tools
		if tools == nil {
			tools = []agentzv1alpha1.AgentTool{}
		}
		raw, err = json.Marshal(tools)
		if err != nil {
			return fmt.Errorf("marshal tools manifest: %w", err)
		}
		current.Data[toolsManifestKey] = string(raw)
		return ctrl.SetControllerReference(agt, current, r.Scheme)
	})
	if err != nil {
		return fmt.Errorf("create or patch configmap: %w", err)
	}
	return nil
}

func (r *Reconciler) reconcileService(ctx context.Context, agt *agentzv1alpha1.Agent) error {
	desired := r.buildService(agt)
	current := &corev1.Service{}
	current.Name = desired.Name
	current.Namespace = desired.Namespace

	_, err := ctrlutil.CreateOrPatch(ctx, r.Client, current, func() error {
		current.Labels = desired.Labels
		current.Annotations = desired.Annotations
		current.Spec.Ports = desired.Spec.Ports
		current.Spec.Selector = desired.Spec.Selector
		current.Spec.Type = desired.Spec.Type
		return ctrl.SetControllerReference(agt, current, r.Scheme)
	})
	if err != nil {
		return fmt.Errorf("create or patch service: %w", err)
	}
	return nil
}

func (r *Reconciler) reconcileImmutableSkillsBucketSecret(ctx context.Context, agt *agentzv1alpha1.Agent) error {
	if err := r.Config.SkillStore.Validate(); err != nil {
		return err
	}

	current := &corev1.Secret{}
	current.Name = skill.BucketSecretName
	current.Namespace = agt.Namespace

	_, err := ctrlutil.CreateOrPatch(ctx, r.Client, current, func() error {
		current.Labels = map[string]string{
			"app.kubernetes.io/name":      "agentz-immutable-skills",
			"agentz.accuknox.com/managed": "true",
		}
		current.Type = corev1.SecretTypeOpaque
		current.Data = r.Config.SkillStore.SecretData()
		return nil
	})
	if err != nil {
		return fmt.Errorf("create or patch immutable skills bucket secret: %w", err)
	}
	return nil
}

// reconcileOpenCodeSecret keeps an existing password so that the running pod
// and the gateway never disagree.
func (r *Reconciler) reconcileOpenCodeSecret(ctx context.Context, agt *agentzv1alpha1.Agent) error {
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      agt.Name + agentzv1alpha1.OpenCodeSecretSuffix,
			Namespace: agt.Namespace,
		},
	}
	_, err := ctrlutil.CreateOrPatch(ctx, r.Client, secret, func() error {
		if secret.ResourceVersion != "" && !metav1.IsControlledBy(secret, agt) {
			return fmt.Errorf("secret %q already exists and is not controlled by this Agent", secret.Name)
		}
		if len(secret.Data[agentzv1alpha1.OpenCodePasswordKey]) == 0 {
			secret.Data = map[string][]byte{agentzv1alpha1.OpenCodePasswordKey: []byte(rand.Text())}
		}
		service, _ := json.Marshal(map[string]string{
			"password": string(secret.Data[agentzv1alpha1.OpenCodePasswordKey]),
		})
		secret.Data[opencodeServiceKey] = service
		return ctrl.SetControllerReference(agt, secret, r.Scheme)
	})
	if err != nil {
		return fmt.Errorf("reconcile opencode credential: %w", err)
	}
	return nil
}

// reconcileDeployment runs the Agent on its Sandbox's ready environment. While
// a new environment builds, or after its build fails, the Deployment keeps the
// environment it already runs. It returns the environment the Agent runs on,
// or "" when there is none yet.
func (r *Reconciler) reconcileDeployment(ctx context.Context, agt *agentzv1alpha1.Agent, tier agentzv1alpha1.TierSpec, replicas int32, hash string, envCfg sandboxConfig) (string, error) {
	current := &appsv1.Deployment{}
	err := r.Get(ctx, client.ObjectKeyFromObject(agt), current)
	if err != nil && !apierr.IsNotFound(err) {
		return "", fmt.Errorf("get deployment: %w", err)
	}
	environment := envCfg.Environment
	if environment == "" {
		for _, volume := range current.Spec.Template.Spec.Volumes {
			if volume.Name == agentzv1alpha1.EnvironmentVolume && volume.Image != nil {
				environment = volume.Image.Reference
				break
			}
		}
	}
	if environment == "" {
		return "", nil
	}

	desired := r.buildDeployment(agt, tier, replicas, hash, envCfg, environment)
	if err := ctrl.SetControllerReference(agt, desired, r.Scheme); err != nil {
		return "", fmt.Errorf("set controller reference: %w", err)
	}
	if current.Name == "" {
		if err := r.Create(ctx, desired); err != nil {
			return "", fmt.Errorf("create deployment: %w", err)
		}
		return environment, nil
	}

	patch := client.MergeFrom(current.DeepCopy())
	current.Spec = desired.Spec
	if current.Labels == nil {
		current.Labels = map[string]string{}
	}
	if current.Annotations == nil {
		current.Annotations = map[string]string{}
	}
	maps.Copy(current.Labels, desired.Labels)
	maps.Copy(current.Annotations, desired.Annotations)
	if err := r.Patch(ctx, current, patch); err != nil {
		return "", fmt.Errorf("patch deployment: %w", err)
	}
	return environment, podCreateFailure(current)
}

func (r *Reconciler) buildService(agt *agentzv1alpha1.Agent) *corev1.Service {
	service := &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{
			Name:        agt.Name,
			Namespace:   agt.Namespace,
			Labels:      resourceLabels(agt),
			Annotations: agt.Annotations,
		},
		Spec: corev1.ServiceSpec{
			Type:     corev1.ServiceTypeClusterIP,
			Selector: selectorLabels(agt),
			Ports: []corev1.ServicePort{
				{
					Name:       "http",
					Port:       4096,
					TargetPort: intstr.FromInt32(4096),
					Protocol:   corev1.ProtocolTCP,
				},
				{
					Name:       filesystemContainerName,
					Port:       filesystemPort,
					TargetPort: intstr.FromInt32(filesystemPort),
					Protocol:   corev1.ProtocolTCP,
				},
			},
		},
	}
	if agt.Spec.Browser.Enabled {
		service.Spec.Ports = append(service.Spec.Ports, corev1.ServicePort{
			Name:       "browser",
			Port:       agentzv1alpha1.BrowserPort,
			TargetPort: intstr.FromInt32(agentzv1alpha1.BrowserPort),
			Protocol:   corev1.ProtocolTCP,
		})
	}
	return service
}

func (r *Reconciler) buildDeployment(agt *agentzv1alpha1.Agent, tier agentzv1alpha1.TierSpec, replicas int32, hash string, envCfg sandboxConfig, environment string) *appsv1.Deployment {
	image := cmp.Or(agt.Spec.Image, r.Config.AgentDefaultImage)
	labels := resourceLabels(agt)
	podLabels := make(map[string]string, len(labels))
	maps.Copy(podLabels, labels)

	podAnnotations := make(map[string]string, len(agt.Annotations)+1)
	maps.Copy(podAnnotations, agt.Annotations)
	podAnnotations["agentz.accuknox.com/config-hash"] = hash

	environmentSource, environmentMount := environmentImage(environment)
	caVolume, caMount := r.sinjectorCA()
	home := corev1.VolumeMount{
		Name:      agentClaimVolume,
		MountPath: agentHomeDir,
		SubPath:   homeSubPath,
	}
	volumes := []corev1.Volume{
		{
			Name: agentClaimVolume,
			VolumeSource: corev1.VolumeSource{
				PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{
					ClaimName: agt.Name + "-nix",
				},
			},
		},
		{
			Name: filesystemTempVolume,
			VolumeSource: corev1.VolumeSource{
				EmptyDir: &corev1.EmptyDirVolumeSource{},
			},
		},
		environmentSource,
		{
			Name: configVolume,
			VolumeSource: corev1.VolumeSource{
				ConfigMap: &corev1.ConfigMapVolumeSource{
					LocalObjectReference: corev1.LocalObjectReference{
						Name: agt.Name,
					},
				},
			},
		},
		caVolume,
		{
			Name: gatewayTokenVolume,
			VolumeSource: corev1.VolumeSource{
				Projected: &corev1.ProjectedVolumeSource{
					Sources: []corev1.VolumeProjection{{
						ServiceAccountToken: &corev1.ServiceAccountTokenProjection{
							Path:              "token",
							Audience:          r.Config.GatewayTokenAudience,
							ExpirationSeconds: new(int64(3600)),
						},
					}},
				},
			},
		},
		{
			Name: opencodeServiceVolume,
			VolumeSource: corev1.VolumeSource{
				Secret: &corev1.SecretVolumeSource{
					SecretName: agt.Name + agentzv1alpha1.OpenCodeSecretSuffix,
					Items: []corev1.KeyToPath{
						{Key: opencodeServiceKey, Path: "opencode/" + opencodeServiceKey},
					},
					DefaultMode: new(int32(0o440)),
				},
			},
		},
	}
	volumeMounts := []corev1.VolumeMount{
		home,
		environmentMount,
		{
			Name:      configVolume,
			MountPath: opencodeConfigDir,
			ReadOnly:  true,
		},
		{
			Name:      agentClaimVolume,
			MountPath: opencodeImmutableSkillsPath,
			SubPath:   immutableSkillsSubPath,
			ReadOnly:  true,
		},
		caMount,
		{
			Name:      gatewayTokenVolume,
			MountPath: gatewayTokenMountPath,
			ReadOnly:  true,
		},
		{
			Name:      opencodeServiceVolume,
			MountPath: opencodeConfigHome,
			ReadOnly:  true,
		},
	}
	initContainers := []corev1.Container{{
		Name:            homeInitName,
		Image:           image,
		ImagePullPolicy: agt.Spec.ImagePullPolicy,
		Command:         []string{"mkdir", "-p", claimRootMount + "/" + homeSubPath},
		Resources:       *r.Config.TenantPods.Init.DeepCopy(),
		SecurityContext: &corev1.SecurityContext{
			AllowPrivilegeEscalation: new(false),
			RunAsUser:                new(agentRuntimeUID),
			RunAsGroup:               new(agentRuntimeGID),
			RunAsNonRoot:             new(true),
			Capabilities: &corev1.Capabilities{
				Drop: []corev1.Capability{"ALL"},
			},
		},
		VolumeMounts: []corev1.VolumeMount{
			{Name: agentClaimVolume, MountPath: claimRootMount},
			environmentMount,
		},
	}}

	podResources := &corev1.ResourceRequirements{
		Requests: corev1.ResourceList{
			corev1.ResourceCPU:    tier.Agents.Request.CPU,
			corev1.ResourceMemory: tier.Agents.Request.Memory,
		},
		Limits: corev1.ResourceList{corev1.ResourceMemory: tier.Agents.Limit.Memory},
	}
	containerResources := agt.Spec.Resources.DeepCopy()
	// An admin override replaces the tier verbatim. The webhook guarantees it
	// has a memory request and limit.
	if !apiequality.Semantic.DeepEqual(agt.Spec.Resources, corev1.ResourceRequirements{}) {
		podResources = &corev1.ResourceRequirements{
			Requests: corev1.ResourceList{},
			Limits:   corev1.ResourceList{},
		}
		for _, name := range []corev1.ResourceName{corev1.ResourceCPU, corev1.ResourceMemory} {
			if quantity, ok := containerResources.Requests[name]; ok {
				podResources.Requests[name] = quantity
				delete(containerResources.Requests, name)
			}
			if quantity, ok := containerResources.Limits[name]; ok {
				podResources.Limits[name] = quantity
				delete(containerResources.Limits, name)
			}
		}
	}

	deployment := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Name:        agt.Name,
			Namespace:   agt.Namespace,
			Labels:      labels,
			Annotations: agt.Annotations,
		},
		Spec: appsv1.DeploymentSpec{
			Replicas: &replicas,
			Selector: &metav1.LabelSelector{
				MatchLabels: selectorLabels(agt),
			},
			Strategy: appsv1.DeploymentStrategy{
				Type: appsv1.RecreateDeploymentStrategyType,
			},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{
					Labels:      podLabels,
					Annotations: podAnnotations,
				},
				Spec: corev1.PodSpec{
					ServiceAccountName:           agt.Name,
					AutomountServiceAccountToken: new(false),
					ImagePullSecrets:             r.Config.ImagePullSecrets,
					PriorityClassName:            tier.Agents.PriorityClassName,
					NodeSelector:                 tier.Placement.NodeSelector,
					Tolerations:                  tier.Placement.Tolerations,
					Resources:                    podResources,
					SecurityContext: &corev1.PodSecurityContext{
						RunAsNonRoot:        new(true),
						FSGroup:             new(agentRuntimeGID),
						FSGroupChangePolicy: new(corev1.FSGroupChangeOnRootMismatch),
						SeccompProfile: &corev1.SeccompProfile{
							Type: corev1.SeccompProfileTypeRuntimeDefault,
						},
					},
					Volumes:        volumes,
					InitContainers: initContainers,
					Containers: []corev1.Container{
						{
							Name:            "agent",
							Image:           image,
							ImagePullPolicy: agt.Spec.ImagePullPolicy,
							WorkingDir:      agentHomeDir,
							// As a service, OpenCode recovers on start the work its
							// previous process left: it settles background jobs and
							// resumes interrupted turns.
							Args: []string{
								"serve",
								"--service",
								"--hostname=0.0.0.0",
								"--port=4096",
							},
							Env:       r.agentEnv(agt, envCfg),
							Resources: *containerResources,
							// OpenCode boots the agent home location on its first request and serves
							// empty agent and model catalogs until that location's plugins activate.
							// It publishes the plugin inventory only once they have.
							StartupProbe: &corev1.Probe{
								ProbeHandler: corev1.ProbeHandler{Exec: &corev1.ExecAction{Command: []string{
									"/bin/bash", "-c",
									`exec 3<>/dev/tcp/127.0.0.1/4096 && printf 'GET /api/plugin HTTP/1.0\r\nAuthorization: Basic %s\r\n\r\n' "$(printf opencode:%s "$OPENCODE_PASSWORD" | base64 -w0)" >&3 && grep -q '"data":\[{' <&3`,
								}}},
								PeriodSeconds:    2,
								TimeoutSeconds:   10,
								FailureThreshold: 300,
							},
							Ports: []corev1.ContainerPort{
								{
									Name:          "http",
									ContainerPort: 4096,
									Protocol:      corev1.ProtocolTCP,
								},
							},
							SecurityContext: &corev1.SecurityContext{
								AllowPrivilegeEscalation: new(false),
								ReadOnlyRootFilesystem:   new(false),
								RunAsUser:                new(agentRuntimeUID),
								RunAsGroup:               new(agentRuntimeGID),
								RunAsNonRoot:             new(true),
								Capabilities: &corev1.Capabilities{
									Drop: []corev1.Capability{"ALL"},
								},
							},
							VolumeMounts: volumeMounts,
						},
						{
							Name:            filesystemContainerName,
							Image:           image,
							Command:         []string{"agentz"},
							ImagePullPolicy: corev1.PullIfNotPresent,
							WorkingDir:      agentHomeDir,
							Args: []string{
								"filesystem",
								"serve",
								"--addr=0.0.0.0:4097",
								"--root=" + agentHomeDir,
							},
							Resources: *r.Config.TenantPods.Filesystem.DeepCopy(),
							Ports: []corev1.ContainerPort{
								{
									Name:          filesystemContainerName,
									ContainerPort: filesystemPort,
									Protocol:      corev1.ProtocolTCP,
								},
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
								home,
								environmentMount,
								{
									Name:      filesystemTempVolume,
									MountPath: "/tmp",
								},
							},
						},
					},
				},
			},
		},
	}
	pod := &deployment.Spec.Template.Spec
	if agt.Spec.Browser.Enabled {
		r.addBrowser(agt, pod)
	}
	// Kubernetes rejects container limits above the pod limit.
	for _, containers := range [][]corev1.Container{pod.InitContainers, pod.Containers} {
		for i := range containers {
			limits := containers[i].Resources.Limits
			for name, podLimit := range podResources.Limits {
				if limit, ok := limits[name]; ok && limit.Cmp(podLimit) > 0 {
					limits[name] = podLimit
				}
			}
		}
	}
	return deployment
}

func (r *Reconciler) agentEnv(agt *agentzv1alpha1.Agent, envCfg sandboxConfig) []corev1.EnvVar {
	memoryEnabled := agt.Spec.Memory.Enabled && envCfg.WorkspaceType != agentzv1alpha1.WorkspaceTypeCoding
	forced := slices.Concat(
		[]corev1.EnvVar{
			// Pinned so that a build channel change cannot start the Agent on an empty database.
			{Name: "OPENCODE_DB", Value: "opencode.db"},
			{
				Name: "OPENCODE_PASSWORD",
				ValueFrom: &corev1.EnvVarSource{SecretKeyRef: &corev1.SecretKeySelector{
					LocalObjectReference: corev1.LocalObjectReference{
						Name: agt.Name + agentzv1alpha1.OpenCodeSecretSuffix,
					},
					Key: agentzv1alpha1.OpenCodePasswordKey,
				}},
			},
			{Name: "OPENCODE_CONFIG", Value: opencodeConfigDir + "/" + opencodeConfigKey},
			{Name: "XDG_CONFIG_HOME", Value: opencodeConfigHome},
		},
		r.runtimeEnv(agt, envCfg),
		[]corev1.EnvVar{
			{Name: "AGENTZ_TOOLS_PATH", Value: opencodeConfigDir + "/" + toolsManifestKey},
			{Name: "AGENTZ_AGENT_NAME", Value: agt.Name},
			{Name: "AGENTZ_WORKSPACE_TYPE", Value: string(envCfg.WorkspaceType)},
			{Name: "AGENTZ_MEMORY_ENABLED", Value: strconv.FormatBool(memoryEnabled)},
			{Name: "AGENTZ_GATEWAY_URL", Value: r.Config.GatewayURL},
			{Name: "AGENTZ_GATEWAY_TOKEN_PATH", Value: gatewayTokenPath},
		},
	)

	forcedNames := make(map[string]struct{}, len(forced))
	for _, item := range forced {
		forcedNames[item.Name] = struct{}{}
	}
	env := forced
	for _, item := range agt.Spec.Env {
		if _, ok := forcedNames[item.Name]; ok {
			continue
		}
		env = append(env, item)
	}
	return env
}

// runtimeEnv configures OpenCode in Agent and sub-agent pods alike: egress
// through the sinjector, skills, telemetry to the observer and inference
// provider quirks. It carries no credential.
func (r *Reconciler) runtimeEnv(agt *agentzv1alpha1.Agent, envCfg sandboxConfig) []corev1.EnvVar {
	resourceAttributes := "agentz.agent_name=" + agt.Name + ",agentz.tenant_namespace=" + agt.Namespace
	env := append(
		r.egressEnv(agt, envCfg.WorkspaceType),
		corev1.EnvVar{
			Name:  "AGENTZ_IMMUTABLE_SKILLS_PATH",
			Value: opencodeImmutableSkillsPath,
		},
		corev1.EnvVar{
			Name:  "OPENCODE_RESOURCE_ATTRIBUTES",
			Value: resourceAttributes,
		},
		corev1.EnvVar{
			Name:  "OTEL_RESOURCE_ATTRIBUTES",
			Value: resourceAttributes,
		},
		corev1.EnvVar{Name: "AGENTZ_ATTACHMENT_MODEL", Value: envCfg.AttachmentModel},
		corev1.EnvVar{
			Name:  "AGENTZ_OPENAI_CODEX_PROVIDER_IDS",
			Value: strings.Join(envCfg.OpenAICodexProviderIDs, ","),
		},
		corev1.EnvVar{
			Name:  "AGENTZ_OPENAI_CODEX_POOL_IDS",
			Value: strings.Join(envCfg.OpenAICodexPoolIDs, ","),
		},
	)
	if !agt.Spec.Telemetry.Enabled {
		return env
	}
	telemetryEndpoint := strings.TrimPrefix(agt.Spec.Telemetry.TraceEndpoint, "https://")
	telemetryEndpoint = strings.TrimPrefix(telemetryEndpoint, "http://")
	var telemetryURL string
	if telemetryEndpoint != "" {
		telemetryURL = "http://" + telemetryEndpoint
	}
	// The otel plugin enables on any non-empty OPENCODE_ENABLE_TELEMETRY, and
	// the observer only receives traces, so logs and every metric stay off.
	return append(env,
		corev1.EnvVar{Name: "OPENCODE_ENABLE_TELEMETRY", Value: "true"},
		corev1.EnvVar{Name: "OPENCODE_OTLP_PROTOCOL", Value: "grpc"},
		corev1.EnvVar{Name: "OPENCODE_OTLP_ENDPOINT", Value: telemetryURL},
		corev1.EnvVar{Name: "OPENCODE_DISABLE_LOGS", Value: "true"},
		corev1.EnvVar{
			Name: "OPENCODE_DISABLE_METRICS",
			Value: "session.count,subtask.count,retry.count,session.duration,session.token.total,session.cost.total," +
				"message.count,model.usage,token.usage,cost.usage,cache.count,commit.count,tool.duration",
		},
	)
}

// environmentImage mounts the environment image at /nix. The reference is an
// index digest, so a node pulls it at most once.
func environmentImage(reference string) (corev1.Volume, corev1.VolumeMount) {
	return corev1.Volume{
		Name: agentzv1alpha1.EnvironmentVolume,
		VolumeSource: corev1.VolumeSource{
			Image: &corev1.ImageVolumeSource{
				Reference:  reference,
				PullPolicy: corev1.PullIfNotPresent,
			},
		},
	}, corev1.VolumeMount{
		Name:      agentzv1alpha1.EnvironmentVolume,
		MountPath: "/nix",
		SubPath:   "nix",
		ReadOnly:  true,
	}
}

// sinjectorCA mounts the Workspace CA that the Agent's sinjector presents.
func (r *Reconciler) sinjectorCA() (corev1.Volume, corev1.VolumeMount) {
	return corev1.Volume{
		Name: sinjectorCAVolume,
		VolumeSource: corev1.VolumeSource{
			Secret: &corev1.SecretVolumeSource{
				SecretName: r.Config.SinjectorCASecretName,
				Items: []corev1.KeyToPath{{
					Key:  r.Config.SinjectorCASecretBundleKey,
					Path: "ca.crt",
				}},
			},
		},
	}, corev1.VolumeMount{
		Name:      sinjectorCAVolume,
		MountPath: sinjectorCAMountPath,
		ReadOnly:  true,
	}
}

// egressEnv sends HTTPS through the Agent's sinjector and trusts its CA.
func (r *Reconciler) egressEnv(agt *agentzv1alpha1.Agent, workspace agentzv1alpha1.WorkspaceType) []corev1.EnvVar {
	proxy := r.proxyAddress(agt)
	noProxy := strings.Join(r.agentNoProxyHosts(agt, workspace), ",")
	return []corev1.EnvVar{
		{Name: "https_proxy", Value: proxy},
		{Name: "HTTPS_PROXY", Value: proxy},
		{Name: "no_proxy", Value: noProxy},
		{Name: "NO_PROXY", Value: noProxy},
		{Name: "SSL_CERT_FILE", Value: r.Config.AgentCABundlePath},
		{Name: "REQUESTS_CA_BUNDLE", Value: r.Config.AgentCABundlePath},
		{Name: "CURL_CA_BUNDLE", Value: r.Config.AgentCABundlePath},
		{Name: "NODE_EXTRA_CA_CERTS", Value: r.Config.AgentCABundlePath},
	}
}
