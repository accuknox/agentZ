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
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"time"

	ciliumv2 "github.com/cilium/cilium/pkg/k8s/apis/cilium.io/v2"
	ciliumlabels "github.com/cilium/cilium/pkg/labels"
	ciliumapi "github.com/cilium/cilium/pkg/policy/api"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/accuknox/agentz/internal/controller/ctrlutil"
	"github.com/accuknox/agentz/internal/networkpolicy"
	"github.com/accuknox/agentz/internal/sandboxutil"
	"github.com/accuknox/agentz/internal/sinjector"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

const sinjectorProvisionInterval = 15 * time.Minute

var errOpenBaoUnconfigured = errors.New("openbao provisioner is not configured")

func (r *Reconciler) reconcileSinjector(ctx context.Context, agt *agentzv1alpha1.Agent, tier agentzv1alpha1.TierSpec, replicas int32, allowedHosts []string) error {
	hosts, err := sandboxutil.ParseHostList(allowedHosts, r.Config.Destinations)
	if err != nil {
		return err
	}
	sipLabels := sinjectorLabels(agt)
	sipName := sinjectorName(agt)
	if err := r.reconcileServiceAccount(ctx, agt, sipName, sipLabels); err != nil {
		return err
	}
	if err := r.reconcileSinjectorAccess(ctx, agt); err != nil {
		return err
	}
	if r.Bao == nil {
		return errOpenBaoUnconfigured
	}
	opts := sinjectorOpenBaoOptions(agt)
	last, ok := r.provisioned.Load(opts)
	if !ok || time.Since(last.(time.Time)) >= sinjectorProvisionInterval {
		if err := r.Bao.ProvisionSinjector(ctx, r.Config, opts); err != nil {
			return err
		}
		r.provisioned.Store(opts, time.Now())
	}

	if err := r.reconcileSinjectorService(ctx, agt); err != nil {
		return err
	}
	private, err := r.Config.Destinations.Args(ctx, r.APIReader)
	if err != nil {
		return err
	}
	if err := r.reconcileSinjectorDeployment(ctx, agt, tier, replicas, hosts, private); err != nil {
		return err
	}
	return r.reconcileSinjectorPolicy(ctx, agt, hosts)
}

func (r *Reconciler) cleanupSinjector(ctx context.Context, agt *agentzv1alpha1.Agent) error {
	if r.Bao == nil {
		return errOpenBaoUnconfigured
	}
	opts := sinjectorOpenBaoOptions(agt)
	r.provisioned.Delete(opts)
	return r.Bao.CleanupSinjector(ctx, r.Config, opts)
}

func sinjectorOpenBaoOptions(agt *agentzv1alpha1.Agent) SinjectorOpenBaoOptions {
	baoName := openBaoSinjectorName(agt)
	return SinjectorOpenBaoOptions{
		Namespace:          agt.Namespace,
		ServiceAccountName: sinjectorName(agt),
		RoleName:           baoName,
		PolicyName:         baoName,
		AgentName:          agt.Name,
	}
}

func (r *Reconciler) reconcileServiceAccount(ctx context.Context, agt *agentzv1alpha1.Agent, name string, labels map[string]string) error {
	account := &corev1.ServiceAccount{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: agt.Namespace},
	}
	return r.apply(ctx, agt, account, labels, func() error { return nil })
}

func (r *Reconciler) reconcileGatewayAccess(ctx context.Context, agt *agentzv1alpha1.Agent) error {
	name := agt.Name + gatewayRoleNameSuffix
	role := &rbacv1.Role{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: agt.Namespace},
	}
	err := r.apply(ctx, agt, role, resourceLabels(agt), func() error {
		role.Rules = []rbacv1.PolicyRule{{
			APIGroups:     []string{agentzv1alpha1.SchemeGroupVersion.Group},
			Resources:     []string{"agents"},
			ResourceNames: []string{agt.Name},
			Verbs: []string{
				"cancel-steps",
				"cancel-workflow-run",
				"create-dashboard",
				"create-workflow",
				"create-workflow-schedule",
				"delete-dashboard",
				"delete-workflow-schedule",
				"delete-workflows",
				"get-artifact",
				"get-dashboard",
				"get-steps",
				"get-workflow",
				"get-workflow-run",
				"list-dashboards",
				"list-workflow-runs",
				"list-workflow-schedules",
				"list-workflows",
				"publish-dashboard-data",
				"put-artifact",
				"query-dashboard",
				"receive-steps",
				"set-workflowrun-status",
				"start-workflow-run",
				"submit-steps",
				"update-dashboard",
				"update-workflow-schedule",
			},
		}}
		return nil
	})
	if err != nil {
		return err
	}
	binding := &rbacv1.RoleBinding{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: agt.Namespace},
	}
	return r.apply(ctx, agt, binding, resourceLabels(agt), func() error {
		ctrlutil.BindRole(binding, name, agt.Name, agt.Namespace)
		return nil
	})
}

func (r *Reconciler) reconcileSinjectorService(ctx context.Context, agt *agentzv1alpha1.Agent) error {
	service := &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Name: sinjectorName(agt), Namespace: agt.Namespace},
	}
	return r.apply(ctx, agt, service, sinjectorLabels(agt), func() error {
		service.Spec.Type = corev1.ServiceTypeClusterIP
		service.Spec.Selector = sinjectorSelectorLabels(agt)
		service.Spec.Ports = []corev1.ServicePort{{
			Name:       "http",
			Port:       4096,
			TargetPort: intstr.FromInt32(4096),
			Protocol:   corev1.ProtocolTCP,
		}}
		if agt.Spec.Browser.Enabled {
			service.Spec.Ports = append(service.Spec.Ports, corev1.ServicePort{
				Name:       "logins",
				Port:       sinjector.LoginPort,
				TargetPort: intstr.FromInt32(sinjector.LoginPort),
				Protocol:   corev1.ProtocolTCP,
			})
		}
		return nil
	})
}

func (r *Reconciler) reconcileSinjectorDeployment(ctx context.Context, agt *agentzv1alpha1.Agent, tier agentzv1alpha1.TierSpec, replicas int32, hosts []sandboxutil.Host, private []string) error {
	desired := r.buildSinjectorDeployment(agt, tier, replicas, hosts, private)
	_, err := r.applyDeployment(ctx, agt, desired, corev1.TLSCertKey)
	if err != nil {
		return fmt.Errorf("create or patch sinjector deployment: %w", err)
	}
	return nil
}

func (r *Reconciler) reconcileSinjectorAccess(ctx context.Context, agt *agentzv1alpha1.Agent) error {
	name := sinjectorName(agt)
	role := &rbacv1.Role{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: agt.Namespace},
	}
	err := r.apply(ctx, agt, role, sinjectorLabels(agt), func() error {
		role.Rules = []rbacv1.PolicyRule{
			{
				APIGroups: []string{agentzv1alpha1.SchemeGroupVersion.Group},
				Resources: []string{"secrets"},
				Verbs:     []string{"get", "list", "watch"},
			},
			{
				APIGroups: []string{agentzv1alpha1.SchemeGroupVersion.Group},
				Resources: []string{"secrets/status"},
				Verbs:     []string{"get", "update", "patch"},
			},
		}
		return nil
	})
	if err != nil {
		return err
	}
	binding := &rbacv1.RoleBinding{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: agt.Namespace},
	}
	return r.apply(ctx, agt, binding, sinjectorLabels(agt), func() error {
		ctrlutil.BindRole(binding, name, name, agt.Namespace)
		return nil
	})
}

func (r *Reconciler) reconcileSinjectorPolicy(ctx context.Context, agt *agentzv1alpha1.Agent, hosts []sandboxutil.Host) error {
	dnsHosts := slices.Concat(hosts, dnsHostForEndpoint(r.Config.OpenBaoAddr))
	egress := buildHostEgressRules(hosts, uniqueHosts(dnsHosts))
	private, err := r.privateServiceRules(ctx, hosts)
	if err != nil {
		return err
	}
	egress = append(egress, private...)
	egress = append(egress, openBaoEgressRule(), networkpolicy.KubeAPIServerEgress())
	policy := &ciliumv2.CiliumNetworkPolicy{
		ObjectMeta: metav1.ObjectMeta{Name: sinjectorName(agt), Namespace: agt.Namespace},
	}
	return r.apply(ctx, agt, policy, sinjectorLabels(agt), func() error {
		policy.Spec = &ciliumapi.Rule{
			EndpointSelector: ciliumapi.NewESFromLabels(networkpolicy.PodLabel(sinjectorLabel, agt.Name)),
			Ingress: []ciliumapi.IngressRule{
				networkpolicy.TCPIngress([]ciliumapi.EndpointSelector{
					networkpolicy.AgentPods(agt.Namespace, agt.Name, agt.Name),
					networkpolicy.AgentPods(agt.Namespace, agt.Name, agt.Name+agentzv1alpha1.StepWorkerSuffix),
					networkpolicy.AgentPods(agt.Namespace, agt.Name, agt.Name+agentzv1alpha1.ChatWorkerSuffix),
				}, "4096"),
				{
					IngressCommonRule: ciliumapi.IngressCommonRule{
						FromEntities: ciliumapi.EntitySlice{ciliumapi.EntityHost},
					},
					ToPorts: ciliumapi.PortRules{{
						Ports: []ciliumapi.PortProtocol{{Port: "4096", Protocol: ciliumapi.ProtoTCP}},
					}},
				},
			},
			Egress:     egress,
			EgressDeny: egressDenyExceptAPI(),
		}
		if agt.Spec.Browser.Enabled {
			browser := networkpolicy.AgentPods(agt.Namespace, agt.Name, agt.Name)
			logins := networkpolicy.TCPIngress([]ciliumapi.EndpointSelector{browser}, strconv.Itoa(sinjector.LoginPort))
			policy.Spec.Ingress = append(policy.Spec.Ingress, logins)
		}
		return nil
	})
}

func openBaoEgressRule() ciliumapi.EgressRule {
	return ciliumapi.EgressRule{
		EgressCommonRule: ciliumapi.EgressCommonRule{
			ToEndpoints: []ciliumapi.EndpointSelector{
				ciliumapi.NewESFromLabels(
					ciliumlabels.NewLabel("io.kubernetes.pod.namespace", "openbao", ciliumlabels.LabelSourceK8s),
					ciliumlabels.NewLabel("app.kubernetes.io/instance", "openbao", ciliumlabels.LabelSourceK8s),
					ciliumlabels.NewLabel("app.kubernetes.io/name", "openbao", ciliumlabels.LabelSourceK8s),
					ciliumlabels.NewLabel("component", "server", ciliumlabels.LabelSourceK8s),
				),
			},
		},
		ToPorts: ciliumapi.PortRules{{
			Ports: []ciliumapi.PortProtocol{{
				Port:     "8200",
				Protocol: ciliumapi.ProtoTCP,
			}},
		}},
	}
}

func (r *Reconciler) buildSinjectorDeployment(agt *agentzv1alpha1.Agent, tier agentzv1alpha1.TierSpec, replicas int32, hosts []sandboxutil.Host, private []string) *appsv1.Deployment {
	labels := sinjectorLabels(agt)
	baoName := openBaoSinjectorName(agt)

	args := make([]string, 0, 16+2*len(hosts))
	args = append(args,
		"sinjector",
		"serve",
		"--agent-name", agt.Name,
		"--openbao-addr", r.Config.OpenBaoAddr,
		"--openbao-secret-mount-path", r.Config.OpenBaoSecretMountPath,
		"--openbao-k8s-auth-role", baoName,
		"--openbao-k8s-auth-mount-path", r.Config.OpenBaoK8sAuthMountPath,
		"--ca-cert-path", sinjectorCAMountPath+"/tls.crt",
		"--ca-key-path", sinjectorCAMountPath+"/tls.key",
	)
	for _, host := range hosts {
		args = append(args, "--allowed-host", host.Value)
	}
	args = append(args, private...)

	name := sinjectorName(agt)
	container := corev1.Container{
		Name:            "sinjector",
		Image:           r.Config.ControllerImage,
		ImagePullPolicy: agt.Spec.ImagePullPolicy,
		Args:            args,
		Resources:       *r.Config.TenantPods.Sinjector.DeepCopy(),
		Ports:           []corev1.ContainerPort{{Name: "http", ContainerPort: 4096, Protocol: corev1.ProtocolTCP}},
		VolumeMounts: []corev1.VolumeMount{{
			Name:      sinjectorCAVolume,
			MountPath: sinjectorCAMountPath,
			ReadOnly:  true,
		}},
		ReadinessProbe: &corev1.Probe{
			ProbeHandler: corev1.ProbeHandler{
				TCPSocket: &corev1.TCPSocketAction{Port: intstr.FromInt32(4096)},
			},
			PeriodSeconds:  2,
			TimeoutSeconds: 1,
		},
	}
	spec := ctrlutil.CredentialProxy(name, labels, sinjectorSelectorLabels(agt), replicas, tier.Placement, container)
	spec.Template.Annotations = maps.Clone(agt.Annotations)
	spec.Template.Spec.PriorityClassName = tier.Agents.PriorityClassName
	spec.Template.Spec.Volumes = []corev1.Volume{{
		Name: sinjectorCAVolume,
		VolumeSource: corev1.VolumeSource{
			Secret: &corev1.SecretVolumeSource{
				SecretName: r.Config.SinjectorCASecretName,
				Items: []corev1.KeyToPath{
					{Key: "tls.crt", Path: "tls.crt"},
					{Key: "tls.key", Path: "tls.key"},
				},
			},
		},
	}}
	if agt.Spec.Browser.Enabled {
		const volume = "browser-login"
		const tokenDir = "/var/run/agentz/browser"
		const token = agentzv1alpha1.BrowserLoginTokenKey
		pod := &spec.Template.Spec
		pod.Volumes = append(pod.Volumes, corev1.Volume{
			Name: volume,
			VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{
				SecretName: agt.Name + agentzv1alpha1.BrowserSecretSuffix,
				Items:      []corev1.KeyToPath{{Key: token, Path: token}},
			}},
		})
		proxy := &pod.Containers[0]
		// A held image may predate logins. It ignores variables but not flags.
		proxy.Env = append(
			proxy.Env,
			corev1.EnvVar{Name: "AGENTZ_LOGIN_TOKEN_PATH", Value: tokenDir + "/" + token},
			corev1.EnvVar{Name: "AGENTZ_LOGIN_HOST", Value: sinjectorHost(agt)},
		)
		proxy.Ports = append(proxy.Ports, corev1.ContainerPort{
			Name:          "logins",
			ContainerPort: sinjector.LoginPort,
			Protocol:      corev1.ProtocolTCP,
		})
		proxy.VolumeMounts = append(proxy.VolumeMounts, corev1.VolumeMount{
			Name:      volume,
			MountPath: tokenDir,
			ReadOnly:  true,
		})
	}
	return &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Name:        name,
			Namespace:   agt.Namespace,
			Labels:      labels,
			Annotations: agt.Annotations,
		},
		Spec: spec,
	}
}

func (r *Reconciler) sinjectorReady(ctx context.Context, agt *agentzv1alpha1.Agent) (bool, error) {
	dep := &appsv1.Deployment{}
	depKey := types.NamespacedName{Name: sinjectorName(agt), Namespace: agt.Namespace}
	err := r.Get(ctx, depKey, dep)
	if err != nil {
		return false, client.IgnoreNotFound(err)
	}
	if dep.Status.ReadyReplicas > 0 {
		return true, nil
	}
	return false, podCreateFailure(dep)
}
