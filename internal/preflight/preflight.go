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

// Package preflight verifies that a cluster can run an AgentZ worker. Each
// check exercises a prerequisite the way the worker uses it, with disposable
// resources in a dedicated namespace.
package preflight

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"strings"
	"sync"
	"time"

	agw "github.com/agentgateway/agentgateway/controller/api/v1alpha1/agentgateway"
	wfv1 "github.com/argoproj/argo-workflows/v4/pkg/apis/workflow/v1alpha1"
	cmapi "github.com/cert-manager/cert-manager/pkg/apis/certmanager/v1"
	ciliumv2 "github.com/cilium/cilium/pkg/k8s/apis/cilium.io/v2"
	externalsecretsv1 "github.com/external-secrets/external-secrets/apis/externalsecrets/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	"k8s.io/apimachinery/pkg/util/wait"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/apiutil"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"
	kueue "sigs.k8s.io/kueue/apis/kueue/v1beta2"
	"sigs.k8s.io/yaml"

	"github.com/accuknox/agentz/internal/enrollment"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

const (
	checkTimeout = 3 * time.Minute
	// buildTimeout covers pulling the builder and environment images.
	buildTimeout   = 15 * time.Minute
	cleanupTimeout = 2 * time.Minute

	permittedPort = 8443
	deniedPort    = 8444

	// probeLabel marks the Secrets preflight creates among those Helm owns.
	probeLabel = "agentz.accuknox.com/preflight-probe"
)

// Config is the content of preflight.yaml, rendered by the worker chart.
type Config struct {
	Image            string `json:"image"`
	BuilderImage     string `json:"builderImage"`
	ReleaseNamespace string `json:"releaseNamespace"`
	ReleaseName      string `json:"releaseName"`
	// Namespace holds every probe resource. The chart owns it.
	Namespace string `json:"namespace"`
	// Service selects the pod running preflight, in ReleaseNamespace.
	Service string `json:"service"`
	// Placement applies to AgentZ components, and WorkloadPlacement to agents,
	// steps and their proxies.
	Placement              agentzv1alpha1.Placement    `json:"placement"`
	WorkloadPlacement      agentzv1alpha1.Placement    `json:"workloadPlacement"`
	Resources              corev1.ResourceRequirements `json:"resources"`
	PullSecrets            []string                    `json:"pullSecrets"`
	ControlPlane           ControlPlane                `json:"controlPlane"`
	ObjectStore            ObjectStore                 `json:"objectStore"`
	Registry               Registry                    `json:"registry"`
	NixCacheEndpoint       string                      `json:"nixCacheEndpoint"`
	OpenBaoAddr            string                      `json:"openBaoAddr"`
	ClusterIssuer          string                      `json:"clusterIssuer"`
	AgentGatewayRepository string                      `json:"agentGatewayRepository"`
	ObserverVolume         ObserverVolume              `json:"observerVolume"`
	PrivateDestinations    []string                    `json:"privateDestinations"`
	Monitoring             Monitoring                  `json:"monitoring"`
	// Installed is nil when preflight runs before the AgentZ components.
	Installed *Installed `json:"installed"`
}

// ControlPlane locates and authenticates AgentZ.
type ControlPlane struct {
	InvitationFile string `json:"invitationFile"`
	ProxyURL       string `json:"proxyURL"`
}

// ObjectStore locates the bucket for skills, artifacts and results.
type ObjectStore struct {
	Endpoint string `json:"endpoint"`
	Region   string `json:"region"`
	Bucket   string `json:"bucket"`
}

// Registry locates the environment registry.
type Registry struct {
	Repository string `json:"repository"`
	Insecure   bool   `json:"insecure"`
	AuthSecret string `json:"authSecret"`
}

// ObserverVolume describes the volume the observer will claim.
type ObserverVolume struct {
	StorageClassName string `json:"storageClassName"`
	Size             string `json:"size"`
}

// Monitoring holds optional host:port addresses.
type Monitoring struct {
	HubbleRelay    string `json:"hubbleRelay"`
	KubeArmorRelay string `json:"kubeArmorRelay"`
	Prometheus     string `json:"prometheus"`
}

// Installed names the AgentZ resources of this release.
type Installed struct {
	// Deployments run local work. The connector is absent because local work
	// continues without it.
	Deployments []string `json:"deployments"`
	SecretStore string   `json:"secretStore"`
}

// Load reads preflight.yaml at path, rejecting unknown fields.
func Load(path string) (Config, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return Config{}, fmt.Errorf("read preflight config: %w", err)
	}
	var cfg Config
	if err := yaml.UnmarshalStrict(raw, &cfg); err != nil {
		return Config{}, fmt.Errorf("parse preflight config %s: %w", path, err)
	}
	return cfg, nil
}

type check struct {
	name     string
	optional bool
	timeout  time.Duration
	// run returns what it verified.
	run func(context.Context) (string, error)
}

type runner struct {
	client.Client
	cfg        Config
	invitation enrollment.Invitation
}

// Run performs every check concurrently, prints one line for each and fails
// if a required one failed.
func Run(ctx context.Context, cfg Config) error {
	scheme := runtime.NewScheme()
	utilruntime.Must(clientgoscheme.AddToScheme(scheme))
	utilruntime.Must(agentzv1alpha1.AddToScheme(scheme))
	utilruntime.Must(cmapi.AddToScheme(scheme))
	utilruntime.Must(ciliumv2.AddToScheme(scheme))
	utilruntime.Must(kueue.AddToScheme(scheme))
	utilruntime.Must(wfv1.AddToScheme(scheme))
	utilruntime.Must(externalsecretsv1.AddToScheme(scheme))
	utilruntime.Must(gwv1.Install(scheme))
	utilruntime.Must(agw.Install(scheme))
	restCfg, err := ctrl.GetConfig()
	if err != nil {
		return fmt.Errorf("load Kubernetes config: %w", err)
	}
	c, err := client.New(restCfg, client.Options{Scheme: scheme})
	if err != nil {
		return fmt.Errorf("create Kubernetes client: %w", err)
	}
	invitation, err := enrollment.ReadInvitation(cfg.ControlPlane.InvitationFile)
	if err != nil {
		return err
	}
	r := &runner{Client: c, cfg: cfg, invitation: invitation}

	// The egress probe dials both ports, so only policy can tell them apart.
	for _, port := range []int{permittedPort, deniedPort} {
		listener, err := net.Listen("tcp", fmt.Sprintf(":%d", port))
		if err != nil {
			return fmt.Errorf("listen for the egress probe: %w", err)
		}
		defer listener.Close()
	}
	// An interrupted run leaves its probes behind.
	if err := r.cleanup(ctx); err != nil {
		return fmt.Errorf("remove earlier probes: %w", err)
	}
	if err := r.copySecrets(ctx); err != nil {
		return errors.Join(err, r.cleanup(ctx))
	}
	failed := report(ctx, r.checks())
	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
	defer cancel()
	if err := r.cleanup(cleanupCtx); err != nil {
		return fmt.Errorf("remove probes: %w", err)
	}
	if failed > 0 {
		return fmt.Errorf("%d required checks failed", failed)
	}
	return nil
}

type monitor struct{ name, addr string }

func (r *runner) checks() []check {
	monitoring := r.cfg.Monitoring
	checks := []check{
		{name: "Kubernetes", run: r.kubernetes},
		{name: "Network policy", run: r.networkPolicy},
		{name: "Certificates", run: r.certificates},
		{name: "OpenBao", run: r.openBao},
		{name: "Secret delivery", run: r.secretDelivery},
		{name: "AgentGateway", run: r.agentGateway},
		{name: "Workflow steps", run: r.workflowSteps},
		{name: "Environment builds", timeout: buildTimeout, run: r.environmentBuilds},
		{name: "Object storage", run: r.objectStorage},
		{name: "Observer volume", run: r.observerVolume},
		{
			name: "Enrollment connection",
			run: func(ctx context.Context) (string, error) {
				return r.connect(ctx, r.invitation.SPIREAddress, enrollment.ServerID(r.invitation.TrustDomain))
			},
		},
		{
			name: "Application connection",
			run: func(ctx context.Context) (string, error) {
				return r.connect(ctx, r.invitation.GatewayAddress, enrollment.GatewayID(r.invitation.TrustDomain))
			},
		},
	}
	if r.cfg.Installed != nil {
		checks = append(checks,
			check{name: "AgentZ components", run: r.components},
			check{name: "Admission", run: r.admission},
		)
	}
	monitors := []monitor{
		{"Network visibility", monitoring.HubbleRelay},
		{"Process visibility", monitoring.KubeArmorRelay},
		{"Compute history", monitoring.Prometheus},
	}
	for _, m := range monitors {
		checks = append(checks, check{
			name:     m.name,
			optional: true,
			run: func(ctx context.Context) (string, error) {
				if m.addr == "" {
					return "", errors.New("not configured")
				}
				return "reached " + m.addr, dial(ctx, m.addr)
			},
		})
	}
	return checks
}

// report runs checks, prints their results in order and counts the required
// failures.
func report(ctx context.Context, checks []check) int {
	lines := make([]string, len(checks))
	failures := make([]bool, len(checks))
	var group sync.WaitGroup
	for i, c := range checks {
		group.Go(func() {
			timeout := c.timeout
			if timeout == 0 {
				timeout = checkTimeout
			}
			ctx, cancel := context.WithTimeout(ctx, timeout)
			defer cancel()
			detail, err := c.run(ctx)
			status := "PASS"
			switch {
			case err != nil && c.optional:
				status, detail = "WARN", err.Error()
			case err != nil:
				status, detail = "FAIL", err.Error()
				failures[i] = true
			}
			lines[i] = fmt.Sprintf("%s  %-22s  %s", status, c.name, strings.ReplaceAll(detail, "\n", ". "))
		})
	}
	group.Wait()
	failed := 0
	for i, line := range lines {
		fmt.Println(line)
		if failures[i] {
			failed++
		}
	}
	return failed
}

// await polls obj until pending returns an empty reason. On timeout the error
// is the last reason.
func (r *runner) await(ctx context.Context, obj client.Object, pending func() (string, error)) error {
	var reason string
	err := wait.PollUntilContextCancel(ctx, time.Second, true, func(ctx context.Context) (bool, error) {
		err := r.Get(ctx, client.ObjectKeyFromObject(obj), obj)
		if apierrors.IsNotFound(err) {
			reason = err.Error()
			return false, nil
		}
		if err != nil {
			return false, err
		}
		reason, err = pending()
		return reason == "", err
	})
	if ctx.Err() != nil && reason != "" {
		return fmt.Errorf("timed out: %s", reason)
	}
	return err
}

// copySecrets gives probe pods the registry credentials that Workspaces and
// builds use.
func (r *runner) copySecrets(ctx context.Context) error {
	names := r.cfg.PullSecrets
	if auth := r.cfg.Registry.AuthSecret; auth != "" {
		names = append([]string{auth}, names...)
	}
	copied := map[string]bool{}
	for _, name := range names {
		if copied[name] {
			continue
		}
		copied[name] = true
		source := &corev1.Secret{}
		err := r.Get(ctx, client.ObjectKey{Namespace: r.cfg.ReleaseNamespace, Name: name}, source)
		if err != nil {
			return fmt.Errorf("get registry Secret: %w", err)
		}
		secret := &corev1.Secret{ObjectMeta: r.probe(name), Type: source.Type, Data: source.Data}
		if err := r.Create(ctx, secret); err != nil {
			return fmt.Errorf("copy registry Secret %s: %w", name, err)
		}
	}
	return nil
}

func (r *runner) probe(name string) metav1.ObjectMeta {
	return metav1.ObjectMeta{
		Name:      name,
		Namespace: r.cfg.Namespace,
		Labels:    map[string]string{probeLabel: "true"},
	}
}

// cleanup deletes every probe and waits until they are gone. Kinds whose
// operator is missing have none.
func (r *runner) cleanup(ctx context.Context) error {
	cluster := metav1.ObjectMeta{Name: r.cfg.Namespace}
	for _, obj := range []client.Object{&kueue.ClusterQueue{ObjectMeta: cluster}, &kueue.ResourceFlavor{ObjectMeta: cluster}} {
		if err := r.Delete(ctx, obj); client.IgnoreNotFound(err) != nil && !apimeta.IsNoMatchError(err) {
			return fmt.Errorf("delete %T: %w", obj, err)
		}
	}
	inNamespace := client.InNamespace(r.cfg.Namespace)
	background := client.PropagationPolicy(metav1.DeletePropagationBackground)
	probes := client.HasLabels{probeLabel}
	kinds := []client.Object{
		&wfv1.Workflow{}, &batchv1.Job{}, &cmapi.Certificate{}, &gwv1.Gateway{}, &agw.AgentgatewayParameters{},
		&corev1.Pod{}, &corev1.PersistentVolumeClaim{}, &corev1.Secret{}, &ciliumv2.CiliumNetworkPolicy{}, &kueue.LocalQueue{},
	}
	for _, kind := range kinds {
		var opts []client.DeleteAllOfOption
		var list []client.ListOption
		if _, ok := kind.(*corev1.Secret); ok {
			opts, list = append(opts, probes), append(list, probes)
		}
		err := r.DeleteAllOf(ctx, kind, append(opts, inNamespace, background)...)
		if apimeta.IsNoMatchError(err) {
			continue
		}
		if err != nil {
			return fmt.Errorf("delete %T probes: %w", kind, err)
		}
		gvk, err := apiutil.GVKForObject(kind, r.Scheme())
		if err != nil {
			return err
		}
		remaining := &metav1.PartialObjectMetadataList{}
		remaining.SetGroupVersionKind(gvk)
		err = wait.PollUntilContextTimeout(ctx, time.Second, cleanupTimeout, true, func(ctx context.Context) (bool, error) {
			err := r.List(ctx, remaining, append(list, inNamespace)...)
			return len(remaining.Items) == 0, err
		})
		if err != nil {
			return fmt.Errorf("wait for %d deleted %s: %w", len(remaining.Items), gvk.Kind, err)
		}
	}
	return nil
}
