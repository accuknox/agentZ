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

package preflight

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"runtime"
	"slices"
	"strings"
	"time"

	agw "github.com/agentgateway/agentgateway/controller/api/v1alpha1/agentgateway"
	wfv1 "github.com/argoproj/argo-workflows/v4/pkg/apis/workflow/v1alpha1"
	cmapi "github.com/cert-manager/cert-manager/pkg/apis/certmanager/v1"
	cmmeta "github.com/cert-manager/cert-manager/pkg/apis/meta/v1"
	externalsecretsv1 "github.com/external-secrets/external-secrets/apis/externalsecrets/v1"
	baoapi "github.com/openbao/openbao/api/v2"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/version"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/discovery"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"
	kueue "sigs.k8s.io/kueue/apis/kueue/v1beta2"

	"github.com/accuknox/agentz/internal/controller/ctrlutil"
	sandboxcontroller "github.com/accuknox/agentz/internal/controller/sandbox"
	"github.com/accuknox/agentz/internal/environment"
	"github.com/accuknox/agentz/internal/mcp"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

const (
	runtimeUser = int64(65532)
	queueLabel  = "kueue.x-k8s.io/queue-name"
	stepsName   = "steps"
	// environmentName tags the probe image and names its build.
	environmentName = "preflight"
)

var minKubernetes = version.MajorMinor(1, 36)

func (r *runner) kubernetes(context.Context) (string, error) {
	restCfg, err := ctrl.GetConfig()
	if err != nil {
		return "", err
	}
	api, err := discovery.NewDiscoveryClientForConfig(restCfg)
	if err != nil {
		return "", err
	}
	info, err := api.ServerVersion()
	if err != nil {
		return "", err
	}
	server, err := version.ParseGeneric(info.GitVersion)
	if err != nil {
		return "", err
	}
	if !server.AtLeast(minKubernetes) {
		return "", fmt.Errorf("server is %s, but AgentZ needs %s or later", info.GitVersion, minKubernetes)
	}
	return info.GitVersion, nil
}

func (r *runner) certificates(ctx context.Context) (string, error) {
	certificate := &cmapi.Certificate{
		ObjectMeta: r.probe("certificate"),
		Spec: cmapi.CertificateSpec{
			CommonName:     "agentz-preflight",
			IsCA:           true,
			SecretName:     "certificate",
			SecretTemplate: &cmapi.CertificateSecretTemplate{Labels: map[string]string{probeLabel: "true"}},
			IssuerRef:      cmmeta.IssuerReference{Kind: cmapi.ClusterIssuerKind, Name: r.cfg.ClusterIssuer},
		},
	}
	if err := r.Create(ctx, certificate); err != nil {
		return "", err
	}
	err := r.await(ctx, certificate, func() (string, error) {
		for _, condition := range certificate.Status.Conditions {
			issued := condition.Type == cmapi.CertificateConditionReady && condition.Status == cmmeta.ConditionTrue
			if issued {
				return "", nil
			}
		}
		return "ClusterIssuer " + r.cfg.ClusterIssuer + " has not issued the certificate", nil
	})
	return "ClusterIssuer " + r.cfg.ClusterIssuer + " issued a CA", err
}

func (r *runner) openBao(ctx context.Context) (string, error) {
	cfg := baoapi.DefaultConfig()
	cfg.Address = r.cfg.OpenBaoAddr
	bao, err := baoapi.NewClient(cfg)
	if err != nil {
		return "", err
	}
	health, err := bao.Sys().HealthWithContext(ctx)
	if err != nil {
		return "", err
	}
	if !health.Initialized || health.Sealed {
		return "", fmt.Errorf("%s must be initialized and unsealed", r.cfg.OpenBaoAddr)
	}
	return health.Version + " is unsealed", nil
}

// secretDelivery relies on External Secrets, which logs in to OpenBao before
// it reports a store ready.
func (r *runner) secretDelivery(ctx context.Context) (string, error) {
	if r.cfg.Installed == nil {
		kind := externalsecretsv1.SchemeGroupVersion.WithKind(externalsecretsv1.ClusterSecretStoreKind)
		_, err := r.RESTMapper().RESTMapping(kind.GroupKind(), kind.Version)
		return "External Secrets is available. Its OpenBao login is checked after installation", err
	}
	store := &externalsecretsv1.ClusterSecretStore{
		ObjectMeta: metav1.ObjectMeta{Name: r.cfg.Installed.SecretStore},
	}
	err := r.await(ctx, store, func() (string, error) {
		reason := "ClusterSecretStore " + store.Name + " has no status"
		for _, condition := range store.Status.Conditions {
			if condition.Type != externalsecretsv1.SecretStoreReady {
				continue
			}
			if condition.Status == corev1.ConditionTrue {
				return "", nil
			}
			reason = condition.Message
		}
		return reason, nil
	})
	return "ClusterSecretStore " + store.Name + " logged in to OpenBao", err
}

func (r *runner) ownsGateway(gateway *gwv1.Gateway, tenants []corev1.Namespace) bool {
	if gateway.Namespace == r.cfg.Namespace {
		return true
	}
	// The worker chart creates a separate gateway for delegated requests.
	release := gateway.Annotations["meta.helm.sh/release-name"]
	namespace := gateway.Annotations["meta.helm.sh/release-namespace"]
	if release != "" && release == r.cfg.ReleaseName && namespace == r.cfg.ReleaseNamespace {
		return true
	}
	return slices.ContainsFunc(tenants, func(ns corev1.Namespace) bool { return ns.Name == gateway.Namespace })
}

// agentGateway needs a controller that serves AgentZ alone, because AgentZ
// installs its own proxy image and cluster-wide configuration in it.
func (r *runner) agentGateway(ctx context.Context) (string, error) {
	const controlPlane = "agentgateway"
	service := &corev1.Service{}
	err := r.Get(ctx, client.ObjectKey{Namespace: "agentgateway-system", Name: controlPlane}, service)
	if err != nil {
		return "", err
	}
	class := &gwv1.GatewayClass{}
	if err := r.Get(ctx, client.ObjectKey{Name: mcp.GatewayClassName}, class); err != nil {
		return "", err
	}
	accepted := apimeta.IsStatusConditionTrue(class.Status.Conditions, string(gwv1.GatewayClassConditionStatusAccepted))
	if !accepted {
		return "", fmt.Errorf("GatewayClass %s is not accepted", class.Name)
	}

	namespaces := &corev1.NamespaceList{}
	managed := client.MatchingLabels{
		agentzv1alpha1.TenantManagedByLabel: agentzv1alpha1.TenantManagedByValue,
	}
	if err := r.List(ctx, namespaces, managed); err != nil {
		return "", err
	}
	gateways := &gwv1.GatewayList{}
	if err := r.List(ctx, gateways); err != nil {
		return "", err
	}
	var foreign []string
	for i := range gateways.Items {
		gateway := &gateways.Items[i]
		if gateway.Spec.GatewayClassName != mcp.GatewayClassName {
			continue
		}
		if !r.ownsGateway(gateway, namespaces.Items) {
			foreign = append(foreign, gateway.Namespace+"/"+gateway.Name)
		}
	}
	if len(foreign) > 0 {
		return "", fmt.Errorf("AgentZ needs a dedicated AgentGateway, but this one serves %s", strings.Join(foreign, ", "))
	}

	deployment, err := sandboxcontroller.ProxyDeployment(r.cfg.WorkloadPlacement)
	if err != nil {
		return "", err
	}
	parameters := &agw.AgentgatewayParameters{ObjectMeta: r.probe(mcp.AgentgatewayParametersName)}
	parameters.Spec.Service = &agw.KubernetesResourceOverlay{
		Spec: &apiextensionsv1.JSON{Raw: []byte(`{"type":"ClusterIP"}`)},
	}
	parameters.Spec.Resources = r.cfg.Resources.DeepCopy()
	parameters.Spec.Deployment = deployment
	if err := r.Create(ctx, parameters); err != nil {
		return "", err
	}
	gateway := mcp.Gateway(r.cfg.Namespace)
	if err := r.Create(ctx, gateway); err != nil {
		return "", err
	}
	err = r.await(ctx, gateway, func() (string, error) {
		condition := apimeta.FindStatusCondition(gateway.Status.Conditions, string(gwv1.GatewayConditionProgrammed))
		if condition == nil {
			return "the Gateway has no status", nil
		}
		if condition.Status == metav1.ConditionTrue {
			return "", nil
		}
		return condition.Message, nil
	})
	if err != nil {
		return "", err
	}
	proxy := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: gateway.Name, Namespace: gateway.Namespace},
	}
	err = r.await(ctx, proxy, func() (string, error) { return unavailable(proxy), nil })
	if err != nil {
		return "", err
	}
	image := proxy.Spec.Template.Spec.Containers[0].Image
	repository := r.cfg.AgentGatewayRepository
	if !strings.HasPrefix(image, repository+":") && !strings.HasPrefix(image, repository+"@") {
		return "", fmt.Errorf("the proxy runs %s, but AgentZ needs an image from %s", image, repository)
	}
	return "dedicated, and its proxy runs " + image, nil
}

func unavailable(deployment *appsv1.Deployment) string {
	// The Available condition also holds for a Deployment scaled to zero.
	if deployment.Status.AvailableReplicas > 0 {
		return ""
	}
	return "Deployment " + deployment.Name + " has no available pods"
}

// workflowSteps runs one Argo Workflow that only Kueue can admit.
func (r *runner) workflowSteps(ctx context.Context) (string, error) {
	cluster := metav1.ObjectMeta{Name: r.cfg.Namespace}
	queue := &kueue.ClusterQueue{
		ObjectMeta: cluster,
		Spec: kueue.ClusterQueueSpec{
			NamespaceSelector: &metav1.LabelSelector{
				MatchLabels: map[string]string{agentzv1alpha1.WorkspaceNameLabel: r.cfg.Namespace},
			},
			ResourceGroups: []kueue.ResourceGroup{{
				CoveredResources: []corev1.ResourceName{corev1.ResourceCPU, corev1.ResourceMemory},
				Flavors: []kueue.FlavorQuotas{{
					Name: kueue.ResourceFlavorReference(cluster.Name),
					Resources: []kueue.ResourceQuota{
						{Name: corev1.ResourceCPU, NominalQuota: resource.MustParse("1")},
						{Name: corev1.ResourceMemory, NominalQuota: resource.MustParse("1Gi")},
					},
				}},
			}},
			AdmissionScope: &kueue.AdmissionScope{AdmissionMode: kueue.UsageBasedAdmissionFairSharing},
		},
	}
	local := &kueue.LocalQueue{
		ObjectMeta: r.probe(stepsName),
		Spec:       kueue.LocalQueueSpec{ClusterQueue: kueue.ClusterQueueReference(cluster.Name)},
	}
	workflow := &wfv1.Workflow{
		ObjectMeta: r.probe(stepsName),
		Spec: wfv1.WorkflowSpec{
			Entrypoint:                   stepsName,
			AutomountServiceAccountToken: new(false),
			Executor: &wfv1.ExecutorConfig{
				ServiceAccountName: agentzv1alpha1.StepExecutorServiceAccount,
			},
			ArtifactRepositoryRef: &wfv1.ArtifactRepositoryRef{ConfigMap: "artifact-repositories", Key: stepsName},
			ImagePullSecrets:      r.pullSecrets(),
			PodMetadata:           &wfv1.Metadata{Labels: map[string]string{queueLabel: stepsName}},
			NodeSelector:          r.cfg.WorkloadPlacement.NodeSelector,
			Tolerations:           r.cfg.WorkloadPlacement.Tolerations,
			Templates: []wfv1.Template{{
				Name: stepsName,
				Container: &corev1.Container{
					Image:           r.cfg.Image,
					Command:         []string{"/agentz"},
					Args:            []string{"--help"},
					Resources:       r.cfg.Resources,
					SecurityContext: ctrlutil.RestrictedContainer(new(true), new(runtimeUser), new(runtimeUser)),
				},
			}},
		},
	}
	workflow.Labels[agentzv1alpha1.ArgoInstanceIDLabel] = agentzv1alpha1.ArgoInstanceID
	for _, obj := range []client.Object{&kueue.ResourceFlavor{ObjectMeta: cluster}, queue, local, workflow} {
		if err := r.Create(ctx, obj); err != nil {
			return "", fmt.Errorf("create %T: %w", obj, err)
		}
	}
	err := r.await(ctx, workflow, func() (string, error) {
		switch workflow.Status.Phase {
		case wfv1.WorkflowSucceeded:
			return "", nil
		case wfv1.WorkflowFailed, wfv1.WorkflowError:
			return "", fmt.Errorf("the Workflow ended with %s: %s", workflow.Status.Phase, workflow.Status.Message)
		case wfv1.WorkflowUnknown:
			return "no Argo controller with instance ID " + agentzv1alpha1.ArgoInstanceID + " picked up the Workflow", nil
		}
		reason := "the Workflow is " + string(workflow.Status.Phase)
		for _, node := range workflow.Status.Nodes {
			if node.Message != "" {
				reason += ": " + node.Message
			}
		}
		return reason, nil
	})
	if err != nil {
		return "", err
	}
	workloads := &kueue.WorkloadList{}
	if err := r.List(ctx, workloads, client.InNamespace(r.cfg.Namespace)); err != nil {
		return "", err
	}
	admitted := slices.ContainsFunc(workloads.Items, func(w kueue.Workload) bool {
		return apimeta.IsStatusConditionTrue(w.Status.Conditions, kueue.WorkloadAdmitted)
	})
	if !admitted {
		return "", errors.New(
			"the step ran without Kueue. Enable its pod integration for namespaces labeled " + agentzv1alpha1.WorkspaceNameLabel,
		)
	}
	if err := r.Get(ctx, client.ObjectKeyFromObject(local), local); err != nil {
		return "", err
	}
	if share := local.Status.FairSharing; share == nil || share.AdmissionFairSharingStatus == nil {
		return "", errors.New("step capacity is not shared fairly between agents. Set admissionFairSharing in the Kueue configuration")
	}
	return "Kueue admitted an Argo step and it completed", nil
}

// environmentBuilds builds and pushes an environment as Sandboxes do, then
// runs it from an image volume.
func (r *runner) environmentBuilds(ctx context.Context) (detail string, err error) {
	environments, err := environment.New(ctx, r.Client, r.Client, environment.Config{
		Namespace:             r.cfg.Namespace,
		Repository:            r.cfg.Registry.Repository,
		Insecure:              r.cfg.Registry.Insecure,
		AuthSecret:            r.cfg.Registry.AuthSecret,
		BuilderImage:          r.cfg.BuilderImage,
		BuilderServiceAccount: "environment-builder",
		NixCacheEndpoint:      r.cfg.NixCacheEndpoint,
	})
	if err != nil {
		return "", err
	}
	if err := environments.Unprobe(ctx, environmentName); err != nil {
		return "", err
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
		defer cancel()
		err = errors.Join(err, environments.Unprobe(ctx, environmentName))
	}()
	var image string
	err = wait.PollUntilContextCancel(ctx, 5*time.Second, true, func(ctx context.Context) (bool, error) {
		var err error
		image, err = environments.Probe(ctx, environmentName, runtime.GOARCH)
		return image != "", err
	})
	if ctx.Err() != nil {
		return "", fmt.Errorf("timed out building with %s", r.cfg.BuilderImage)
	}
	if err != nil {
		return "", err
	}
	pod := r.pod("environment", r.cfg.WorkloadPlacement, corev1.Container{
		Name:         "environment",
		Command:      []string{"/nix/var/agentz/sandbox/bin/hello"},
		VolumeMounts: []corev1.VolumeMount{{Name: "environment", MountPath: "/nix", SubPath: "nix", ReadOnly: true}},
	}, corev1.Volume{
		Name: "environment",
		VolumeSource: corev1.VolumeSource{
			Image: &corev1.ImageVolumeSource{Reference: image},
		},
	})
	pod.Spec.NodeSelector[corev1.LabelArchStable] = runtime.GOARCH
	return "built, pushed and mounted an environment image", r.complete(ctx, pod)
}

func (r *runner) components(ctx context.Context) (string, error) {
	for _, name := range r.cfg.Installed.Deployments {
		deployment := &appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: r.cfg.ReleaseNamespace},
		}
		err := r.await(ctx, deployment, func() (string, error) { return unavailable(deployment), nil })
		if err != nil {
			return "", err
		}
	}
	return strings.Join(r.cfg.Installed.Deployments, " and ") + " available", nil
}

// admission sends dry runs that only the AgentZ policies change or reject.
func (r *runner) admission(ctx context.Context) (string, error) {
	secret := &agentzv1alpha1.Secret{
		ObjectMeta: r.probe("admission"),
		Spec: agentzv1alpha1.SecretSpec{
			ResourceAudit: agentzv1alpha1.ResourceAudit{
				CreatedByUserID:      "preflight",
				LastModifiedByUserID: "preflight",
			},
			AgentRef: agentzv1alpha1.SecretAgentRef{Name: "preflight"},
			Key:      " PREFLIGHT ",
			Type:     agentzv1alpha1.SecretTypeStatic,
			Hosts:    []string{"example.com"},
		},
	}
	if err := r.Create(ctx, secret, client.DryRunAll); err != nil {
		return "", fmt.Errorf("the API server cannot use the AgentZ webhooks: %w", err)
	}
	if secret.Spec.Key != "PREFLIGHT" {
		return "", errors.New("the AgentZ webhooks are not registered")
	}
	unqueued := r.pod("admission", r.cfg.Placement, corev1.Container{Name: "unqueued"})
	unqueued.Labels[agentzv1alpha1.ArgoWorkflowLabel] = "preflight"
	err := r.Create(ctx, unqueued, client.DryRunAll)
	if err == nil {
		return "", errors.New("a step pod without a queue was admitted")
	}
	if !strings.Contains(err.Error(), "must name a Kueue queue") {
		return "", err
	}
	return "webhooks and step policies are enforced", nil
}

func (r *runner) pullSecrets() []corev1.LocalObjectReference {
	refs := make([]corev1.LocalObjectReference, len(r.cfg.PullSecrets))
	for i, name := range r.cfg.PullSecrets {
		refs[i].Name = name
	}
	return refs
}

// pod runs container with the AgentZ image and no Kubernetes credentials.
func (r *runner) pod(name string, placement agentzv1alpha1.Placement, container corev1.Container, volumes ...corev1.Volume) *corev1.Pod {
	container.Image = r.cfg.Image
	container.Resources = r.cfg.Resources
	container.TerminationMessagePolicy = corev1.TerminationMessageFallbackToLogsOnError
	container.SecurityContext = ctrlutil.RestrictedContainer(new(true), new(runtimeUser), new(runtimeUser))
	nodeSelector := map[string]string{corev1.LabelOSStable: "linux"}
	maps.Copy(nodeSelector, placement.NodeSelector)
	return &corev1.Pod{
		ObjectMeta: r.probe(name),
		Spec: corev1.PodSpec{
			RestartPolicy:                 corev1.RestartPolicyNever,
			AutomountServiceAccountToken:  new(false),
			EnableServiceLinks:            new(false),
			TerminationGracePeriodSeconds: new(int64(5)),
			ImagePullSecrets:              r.pullSecrets(),
			NodeSelector:                  nodeSelector,
			Tolerations:                   placement.Tolerations,
			SecurityContext: &corev1.PodSecurityContext{
				FSGroup:        new(runtimeUser),
				SeccompProfile: &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault},
			},
			Containers: []corev1.Container{container},
			Volumes:    volumes,
		},
	}
}

// complete creates pod and waits for it to succeed.
func (r *runner) complete(ctx context.Context, pod *corev1.Pod) error {
	if err := r.Create(ctx, pod); err != nil {
		return err
	}
	return r.awaitPhase(ctx, pod, corev1.PodSucceeded)
}

// awaitPhase waits until pod reaches phase, or fails.
func (r *runner) awaitPhase(ctx context.Context, pod *corev1.Pod, phase corev1.PodPhase) error {
	return r.await(ctx, pod, func() (string, error) {
		switch pod.Status.Phase {
		case phase:
			return "", nil
		case corev1.PodFailed:
			return "", errors.New(podReason(pod))
		}
		return podReason(pod), nil
	})
}

func podReason(pod *corev1.Pod) string {
	for _, condition := range pod.Status.Conditions {
		if condition.Type == corev1.PodScheduled && condition.Status == corev1.ConditionFalse {
			return "pod " + pod.Name + " cannot be scheduled: " + condition.Message
		}
	}
	for _, status := range slices.Concat(pod.Status.InitContainerStatuses, pod.Status.ContainerStatuses) {
		if state := status.State.Waiting; state != nil && state.Message != "" {
			return "pod " + pod.Name + " is waiting: " + state.Message
		}
		if state := status.State.Terminated; state != nil && state.ExitCode != 0 {
			return "pod " + pod.Name + " failed: " + strings.TrimSpace(state.Message)
		}
	}
	return "pod " + pod.Name + " is " + string(pod.Status.Phase)
}
