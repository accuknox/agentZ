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
	"encoding/json"
	"fmt"
	"maps"
	"path"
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

	"github.com/accuknox/agentz/internal/scope"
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

	_, err := ctrlutil.CreateOrPatch(
		ctx,
		r.Client,
		current,
		func() error {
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
		},
	)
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

	_, err := ctrlutil.CreateOrPatch(
		ctx,
		r.Client,
		current,
		func() error {
			current.Labels = desired.Labels
			current.Annotations = desired.Annotations
			current.Spec.Ports = desired.Spec.Ports
			current.Spec.Selector = desired.Spec.Selector
			current.Spec.Type = desired.Spec.Type
			return ctrl.SetControllerReference(agt, current, r.Scheme)
		},
	)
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

	_, err := ctrlutil.CreateOrPatch(
		ctx,
		r.Client,
		current,
		func() error {
			current.Labels = map[string]string{
				"app.kubernetes.io/name":      "agentz-immutable-skills",
				"agentz.accuknox.com/managed": "true",
			}
			current.Type = corev1.SecretTypeOpaque
			current.Data = r.Config.SkillStore.SecretData()
			return nil
		},
	)
	if err != nil {
		return fmt.Errorf("create or patch immutable skills bucket secret: %w", err)
	}
	return nil
}

func (r *Reconciler) resolveTier(ctx context.Context, agt *agentzv1alpha1.Agent) (agentzv1alpha1.TierSpec, error) {
	tenantName, err := scope.Namespace(ctx, r.Client, agt.Namespace, agentzv1alpha1.ResourceScopeOrganisation)
	if err != nil {
		return agentzv1alpha1.TierSpec{}, fmt.Errorf("resolve Agent Tenant: %w", err)
	}
	var tenant agentzv1alpha1.Tenant
	if err := r.Get(ctx, client.ObjectKey{Name: tenantName}, &tenant); err != nil {
		return agentzv1alpha1.TierSpec{}, fmt.Errorf("get Tenant: %w", err)
	}
	return r.Config.Tiers.For(&tenant)
}

func (r *Reconciler) reconcileDeployment(ctx context.Context, agt *agentzv1alpha1.Agent, tier agentzv1alpha1.TierSpec, hash string, envCfg sandboxConfig, mountConfig bool) error {
	desired := r.buildDeployment(agt, tier, hash, envCfg, mountConfig)
	if err := ctrl.SetControllerReference(agt, desired, r.Scheme); err != nil {
		return fmt.Errorf("set controller reference: %w", err)
	}

	current := &appsv1.Deployment{}
	err := r.Get(ctx, client.ObjectKeyFromObject(desired), current)
	if err != nil {
		if apierr.IsNotFound(err) {
			err = r.Create(ctx, desired)
			if err != nil {
				return fmt.Errorf("create deployment: %w", err)
			}
			return nil
		}
		return fmt.Errorf("get deployment: %w", err)
	}

	patch := client.MergeFrom(current.DeepCopy())
	current.Name = desired.Name
	current.Namespace = desired.Namespace
	current.Spec = desired.Spec
	if current.Labels == nil {
		current.Labels = map[string]string{}
	}
	if current.Annotations == nil {
		current.Annotations = map[string]string{}
	}
	maps.Copy(current.Labels, desired.Labels)
	maps.Copy(current.Annotations, desired.Annotations)

	err = r.Patch(ctx, current, patch)
	if err != nil {
		return fmt.Errorf("patch deployment: %w", err)
	}
	return podCreateFailure(current)
}

func (r *Reconciler) deleteDeployment(ctx context.Context, agt *agentzv1alpha1.Agent) error {
	deployment := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Name:      agt.Name,
			Namespace: agt.Namespace,
		},
	}
	err := r.Delete(ctx, deployment)
	if err != nil && !apierr.IsNotFound(err) {
		return fmt.Errorf("delete deployment: %w", err)
	}
	return nil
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

func (r *Reconciler) buildDeployment(agt *agentzv1alpha1.Agent, tier agentzv1alpha1.TierSpec, hash string, envCfg sandboxConfig, mountConfig bool) *appsv1.Deployment {
	image := agt.Spec.Image
	if image == "" {
		image = r.Config.AgentDefaultImage
	}
	packages := envCfg.Packages

	labels := resourceLabels(agt)
	podLabels := make(map[string]string, len(labels))
	maps.Copy(podLabels, labels)

	podAnnotations := make(map[string]string, len(agt.Annotations)+1)
	maps.Copy(podAnnotations, agt.Annotations)
	podAnnotations["agentz.accuknox.com/config-hash"] = hash

	var volumes []corev1.Volume
	var volumeMounts []corev1.VolumeMount
	var initContainers []corev1.Container

	agentInitImage := r.Config.AgentInitImage
	if agentInitImage == "" {
		agentInitImage = nixInitImage
	}

	volumes = append(
		volumes,
		corev1.Volume{
			Name: nixAgentVolume,
			VolumeSource: corev1.VolumeSource{
				PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{
					ClaimName: agt.Name + "-nix",
				},
			},
		},
	)
	volumes = append(
		volumes,
		corev1.Volume{
			Name: filesystemTempVolume,
			VolumeSource: corev1.VolumeSource{
				EmptyDir: &corev1.EmptyDirVolumeSource{},
			},
		},
	)
	volumeMounts = append(
		volumeMounts,
		corev1.VolumeMount{
			Name:      nixAgentVolume,
			MountPath: agentHomeDir,
			SubPath:   homeStoreSubPath,
		},
	)
	initContainers = append(
		initContainers,
		corev1.Container{
			Name:            homeInitName,
			Image:           agentInitImage,
			ImagePullPolicy: corev1.PullIfNotPresent,
			Args:            []string{"prepare-home"},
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
			VolumeMounts: []corev1.VolumeMount{{
				Name:      nixAgentVolume,
				MountPath: nixVolumeRootMount,
			}},
		},
	)

	if mountConfig {
		volumes = append(
			volumes,
			corev1.Volume{
				Name: configVolume,
				VolumeSource: corev1.VolumeSource{
					ConfigMap: &corev1.ConfigMapVolumeSource{
						LocalObjectReference: corev1.LocalObjectReference{
							Name: agt.Name,
						},
					},
				},
			},
		)
		volumeMounts = append(
			volumeMounts,
			corev1.VolumeMount{
				Name:      configVolume,
				MountPath: opencodeConfigDir,
				ReadOnly:  true,
			},
		)
	}

	volumeMounts = append(
		volumeMounts,
		corev1.VolumeMount{
			Name:      nixAgentVolume,
			MountPath: opencodeImmutableSkillsPath,
			SubPath:   immutableSkillsSubPath,
			ReadOnly:  true,
		},
	)

	bundleKey := r.Config.SinjectorCASecretBundleKey
	volumes = append(
		volumes,
		corev1.Volume{
			Name: sinjectorCAVolume,
			VolumeSource: corev1.VolumeSource{
				Secret: &corev1.SecretVolumeSource{
					SecretName: r.Config.SinjectorCASecretName,
					Items: []corev1.KeyToPath{{
						Key:  bundleKey,
						Path: "ca.crt",
					}},
				},
			},
		},
	)
	volumeMounts = append(
		volumeMounts,
		corev1.VolumeMount{
			Name:      sinjectorCAVolume,
			MountPath: sinjectorCAMountPath,
			ReadOnly:  true,
		},
	)
	volumes = append(
		volumes,
		corev1.Volume{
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
	)
	volumeMounts = append(
		volumeMounts,
		corev1.VolumeMount{
			Name:      gatewayTokenVolume,
			MountPath: gatewayTokenMountPath,
			ReadOnly:  true,
		},
	)

	if len(packages) > 0 {
		volumes = append(
			volumes,
			corev1.Volume{
				Name: nixLinkVolume,
				VolumeSource: corev1.VolumeSource{
					EmptyDir: &corev1.EmptyDirVolumeSource{},
				},
			},
			corev1.Volume{
				Name: nixRuntimeStoreVolume,
				VolumeSource: corev1.VolumeSource{
					EmptyDir: &corev1.EmptyDirVolumeSource{},
				},
			},
		)
		initContainers = append(initContainers, corev1.Container{
			Name:            "nix-store-init",
			Image:           image,
			ImagePullPolicy: agt.Spec.ImagePullPolicy,
			Command: []string{
				"/bin/sh",
				"-lc",
				// Seed the runtime store with the agent image's own closures
				// before the runtime init links prepared package closures into
				// the same namespace.
				"cp -a /nix/store/. " + nixRuntimeStageMount + "/",
			},
			Resources: *r.Config.TenantPods.Init.DeepCopy(),
			SecurityContext: &corev1.SecurityContext{
				AllowPrivilegeEscalation: new(false),
				RunAsUser:                new(int64(0)),
				RunAsGroup:               new(int64(0)),
				RunAsNonRoot:             new(false),
				Capabilities: &corev1.Capabilities{
					Drop: []corev1.Capability{"ALL"},
				},
			},
			VolumeMounts: []corev1.VolumeMount{{
				Name:      nixRuntimeStoreVolume,
				MountPath: nixRuntimeStageMount,
			}},
		})
		initContainers = append(
			initContainers,
			corev1.Container{
				Name:            "nix-runtime-init",
				Image:           agentInitImage,
				ImagePullPolicy: corev1.PullIfNotPresent,
				Args:            []string{"stage-runtime"},
				Resources:       *r.Config.TenantPods.Init.DeepCopy(),
				SecurityContext: &corev1.SecurityContext{
					AllowPrivilegeEscalation: new(false),
					RunAsUser:                new(int64(0)),
					RunAsGroup:               new(int64(0)),
					RunAsNonRoot:             new(false),
					Capabilities: &corev1.Capabilities{
						Drop: []corev1.Capability{"ALL"},
					},
				},
				VolumeMounts: []corev1.VolumeMount{
					{Name: nixAgentVolume, MountPath: nixVolumeRootMount},
					{Name: nixAgentVolume, MountPath: nixAgentMount, SubPath: nixStoreSubPath},
					{Name: nixLinkVolume, MountPath: nixLinkStage},
					{Name: nixRuntimeStoreVolume, MountPath: nixRuntimeStageMount},
				},
			},
		)

		volumeMounts = append(
			volumeMounts,
			corev1.VolumeMount{
				Name:      nixAgentVolume,
				MountPath: nixAgentMount,
				SubPath:   nixStoreSubPath,
				ReadOnly:  true,
			},
			corev1.VolumeMount{
				// The init container stages a runnable profile here so the agent can
				// reach installed tools while /nix/store itself is backed by the
				// shared runtime store volume prepared by the init containers.
				Name:      nixLinkVolume,
				MountPath: nixLinkMount,
			},
			corev1.VolumeMount{
				Name:      nixRuntimeStoreVolume,
				MountPath: nixRuntimeStoreMount,
			},
		)
	}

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
		podResources = &corev1.ResourceRequirements{Requests: corev1.ResourceList{}, Limits: corev1.ResourceList{}}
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
			Replicas: new(int32(1)),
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
					PriorityClassName:            tier.Agents.PriorityClassName,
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
							Args: []string{
								"serve",
								"--hostname=0.0.0.0",
								"--port=4096",
							},
							Env:       r.agentEnv(agt, envCfg, mountConfig),
							Resources: *containerResources,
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
							Command:         []string{"/bin/agentz"},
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
								{
									Name:      nixAgentVolume,
									MountPath: agentHomeDir,
									SubPath:   homeStoreSubPath,
								},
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
	for i := range pod.Containers {
		limits := pod.Containers[i].Resources.Limits
		for name, podLimit := range podResources.Limits {
			if limit, ok := limits[name]; ok && limit.Cmp(podLimit) > 0 {
				limits[name] = podLimit
			}
		}
	}
	return deployment
}

func (r *Reconciler) agentEnv(agt *agentzv1alpha1.Agent, envCfg sandboxConfig, mountConfig bool) []corev1.EnvVar {
	proxy := r.proxyAddress(agt)
	proxy = strings.TrimPrefix(proxy, "https://")
	proxy = strings.TrimPrefix(proxy, "http://")
	proxy = "http://" + proxy
	telemetryEndpoint := strings.TrimPrefix(agt.Spec.Telemetry.TraceEndpoint, "https://")
	telemetryEndpoint = strings.TrimPrefix(telemetryEndpoint, "http://")

	var forced []corev1.EnvVar
	if envCfg.WorkspaceType == agentzv1alpha1.WorkspaceTypeCoding {
		// OpenCode registers native plan approval only for the CLI client.
		forced = append(forced,
			corev1.EnvVar{Name: "OPENCODE_EXPERIMENTAL_PLAN_MODE", Value: "true"},
			corev1.EnvVar{Name: "OPENCODE_CLIENT", Value: "cli"},
		)
	}
	noProxy := r.agentNoProxyHosts(agt)
	if mountConfig {
		forced = append(
			forced,
			corev1.EnvVar{
				Name:  "OPENCODE_CONFIG",
				Value: opencodeConfigDir + "/" + opencodeConfigKey,
			},
		)
	}
	noProxyValue := strings.Join(noProxy, ",")
	forced = append(
		forced,
		corev1.EnvVar{Name: "https_proxy", Value: proxy},
		corev1.EnvVar{Name: "HTTPS_PROXY", Value: proxy},
		corev1.EnvVar{Name: "no_proxy", Value: noProxyValue},
		corev1.EnvVar{Name: "NO_PROXY", Value: noProxyValue},
		corev1.EnvVar{Name: "SSL_CERT_FILE", Value: r.Config.AgentCABundlePath},
		corev1.EnvVar{Name: "REQUESTS_CA_BUNDLE", Value: r.Config.AgentCABundlePath},
		corev1.EnvVar{Name: "CURL_CA_BUNDLE", Value: r.Config.AgentCABundlePath},
		corev1.EnvVar{Name: "NODE_EXTRA_CA_CERTS", Value: r.Config.AgentCABundlePath},
		corev1.EnvVar{Name: "OPENCODE_DISABLE_SHARE", Value: "1"},
		corev1.EnvVar{
			Name:  "AGENTZ_IMMUTABLE_SKILLS_PATH",
			Value: opencodeImmutableSkillsPath,
		},
		corev1.EnvVar{
			Name:  "AGENTZ_TOOLS_PATH",
			Value: opencodeConfigDir + "/" + toolsManifestKey,
		},
	)
	var telemetryURL string
	if telemetryEndpoint != "" {
		telemetryURL = "http://" + telemetryEndpoint
	}
	resourceAttributes := "agentz.agent_name=" + agt.Name + ",agentz.tenant_namespace=" + agt.Namespace
	memoryEnabled := agt.Spec.Memory.Enabled && envCfg.WorkspaceType != agentzv1alpha1.WorkspaceTypeCoding
	forced = append(
		forced,
		corev1.EnvVar{
			Name:  "OPENCODE_ENABLE_TELEMETRY",
			Value: strconv.FormatBool(agt.Spec.Telemetry.Enabled),
		},
		corev1.EnvVar{Name: "OPENCODE_OTLP_PROTOCOL", Value: "grpc"},
		corev1.EnvVar{Name: "OPENCODE_OTLP_ENDPOINT", Value: telemetryURL},
		corev1.EnvVar{Name: "AGENTZ_AGENT_NAME", Value: agt.Name},
		corev1.EnvVar{
			Name:  "AGENTZ_WORKSPACE_TYPE",
			Value: string(envCfg.WorkspaceType),
		},
		corev1.EnvVar{
			Name:  "AGENTZ_MEMORY_ENABLED",
			Value: strconv.FormatBool(memoryEnabled),
		},
		corev1.EnvVar{
			Name:  "OPENCODE_RESOURCE_ATTRIBUTES",
			Value: resourceAttributes,
		},
		corev1.EnvVar{
			Name:  "OTEL_RESOURCE_ATTRIBUTES",
			Value: resourceAttributes,
		},
		corev1.EnvVar{Name: "AGENTZ_GATEWAY_URL", Value: r.Config.GatewayURL},
		corev1.EnvVar{Name: "AGENTZ_GATEWAY_TOKEN_PATH", Value: gatewayTokenPath},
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

	forcedNames := make(map[string]struct{}, len(forced))
	for _, item := range forced {
		forcedNames[item.Name] = struct{}{}
	}

	env := append([]corev1.EnvVar{}, forced...)

	for _, item := range agt.Spec.Env {
		if _, ok := forcedNames[item.Name]; ok {
			continue
		}
		env = append(env, item)
	}

	if len(envCfg.Packages) > 0 {
		env = append(
			env,
			corev1.EnvVar{
				Name:  "NIX_PROFILES",
				Value: nixLinkMount + "/profile",
			},
			corev1.EnvVar{
				Name:  "PATH",
				Value: nixLinkMount + "/profile/bin:/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin",
			},
		)
	}

	return env
}
