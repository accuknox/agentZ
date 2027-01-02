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

// Package environment builds environments, the OCI images of the AgentZ
// runtime plus a package list that pods mount at /nix, and publishes them to
// the environment registry. The registry tag is the record that an
// environment exists. Build Jobs are named after the environment, so concurrent
// requests across Sandboxes and tenants share one build.
package environment

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/netip"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/ecr"
	ciliumv2 "github.com/cilium/cilium/pkg/k8s/apis/cilium.io/v2"
	slimv1 "github.com/cilium/cilium/pkg/k8s/slim/k8s/apis/meta/v1"
	ciliumlabels "github.com/cilium/cilium/pkg/labels"
	ciliumapi "github.com/cilium/cilium/pkg/policy/api"
	"github.com/google/go-containerregistry/pkg/authn"
	kauth "github.com/google/go-containerregistry/pkg/authn/kubernetes"
	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/remote/transport"
	"github.com/google/go-containerregistry/pkg/v1/types"
	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	ctrlutil "sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	"github.com/accuknox/agentz/internal/networkpolicy"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// HashLabel carries the environment hash on build Jobs and their pods.
const HashLabel = "agentz.accuknox.com/environment"

const (
	maxActiveBuilds   = 2
	sweepInterval     = 10 * time.Minute
	builderAccessName = "environment-builder"
	registriesFile    = "agentz.conf"
	authFileDir       = "/etc/agentz/registry"
)

var ecrRegistry = regexp.MustCompile(`^\d{12}\.dkr\.ecr(?:-fips)?\.([a-z0-9-]+)\.(amazonaws\.com(?:\.cn)?)$`)

// Config locates the registry, builder and Nix cache used for environments.
type Config struct {
	// Namespace runs the build Jobs, so registry credentials stay in it.
	Namespace string
	// Repository receives the env-<hash> tags.
	Repository string
	// Insecure reaches the registry over plain HTTP.
	Insecure bool
	// AuthSecret names a docker-config Secret in Namespace that can push and
	// delete. Without it, an ECR repository uses workload identity.
	AuthSecret            string
	BuilderImage          string
	BuilderServiceAccount string
	NixCacheEndpoint      string
	// DefaultPackages are layered below the runtime so environments share them.
	DefaultPackages []string
}

// Environment is the state of the environment for one package list. It is
// building until it has an Image or a Failure.
type Environment struct {
	Hash string
	// Image references the multi-arch index by digest.
	Image string
	// Failure is the build error. A failed build is retried once its Job
	// expires an hour after finishing.
	Failure string
}

// Environments builds and publishes environments.
type Environments struct {
	client  client.Client
	reader  client.Reader
	config  Config
	repo    name.Repository
	targets []networkpolicy.Target
	ecr     authn.Authenticator
	// admitting serializes admitBuilds across controllers.
	admitting sync.Mutex
}

// New validates cfg. reader must bypass caches because it counts active builds
// and reads build pods, which the manager does not cache.
func New(ctx context.Context, c client.Client, reader client.Reader, cfg Config) (*Environments, error) {
	var opts []name.Option
	if cfg.Insecure {
		opts = append(opts, name.Insecure)
	}
	repo, err := name.NewRepository(cfg.Repository, opts...)
	if err != nil {
		return nil, fmt.Errorf("parse environment repository: %w", err)
	}
	registry, err := networkpolicy.URLTarget(repo.Scheme() + "://" + repo.RegistryStr())
	if err != nil {
		return nil, fmt.Errorf("parse environment registry: %w", err)
	}
	cache, err := networkpolicy.URLTarget(cfg.NixCacheEndpoint)
	if err != nil {
		return nil, fmt.Errorf("parse nix cache endpoint: %w", err)
	}
	e := &Environments{
		client:  c,
		reader:  reader,
		config:  cfg,
		repo:    repo,
		targets: []networkpolicy.Target{registry, cache},
	}
	match := ecrRegistry.FindStringSubmatch(repo.RegistryStr())
	if match != nil && cfg.AuthSecret == "" {
		region, domain := match[1], match[2]
		e.targets = append(e.targets,
			networkpolicy.Target{Host: "sts." + region + "." + domain, Port: 443},
			networkpolicy.Target{Host: "api.ecr." + region + "." + domain, Port: 443},
		)
		awsCfg, err := awsconfig.LoadDefaultConfig(ctx, awsconfig.WithRegion(region))
		if err != nil {
			return nil, fmt.Errorf("load AWS config for ECR: %w", err)
		}
		e.ecr = &ecrAuth{client: ecr.NewFromConfig(awsCfg)}
	}
	return e, nil
}

// Ensure returns the environment for packages, which must be the sorted
// admitted package list, and starts any builds it still needs.
func (e *Environments) Ensure(ctx context.Context, packages []string) (Environment, error) {
	inputs := append([]string{e.config.BuilderImage}, packages...)
	sum := sha256.Sum256([]byte(strings.Join(inputs, "\n")))
	hash := hex.EncodeToString(sum[:16])
	return e.resolve(ctx, hash, func(name, arch string) *batchv1.Job {
		return e.buildJob(name, hash, arch, packages)
	})
}

// Resolve returns the environment hash identifies, which an earlier Ensure
// started. It finishes builds still in progress but cannot start one again,
// so a build that no longer exists has failed.
func (e *Environments) Resolve(ctx context.Context, hash string) (Environment, error) {
	return e.resolve(ctx, hash, nil)
}

// Probe builds a small environment for arch, tagged name. The image is empty
// until the build completes. Sweeps ignore the tag, so callers Unprobe.
func (e *Environments) Probe(ctx context.Context, name, arch string) (string, error) {
	options, err := e.registryOptions(ctx)
	if err != nil {
		return "", err
	}
	descriptor, err := remote.Head(e.repo.Tag(name), options...)
	if err == nil {
		return e.repo.Digest(descriptor.Digest.String()).String(), nil
	}
	if !notFound(err) {
		return "", fmt.Errorf("get %s: %w", name, err)
	}
	failure, err := e.ensureBuild(ctx, name, arch, func(name, arch string) *batchv1.Job {
		job := e.buildJob(name, name, arch, []string{"hello"})
		job.Spec.Suspend = nil
		return job
	})
	if err != nil {
		return "", err
	}
	if failure != "" {
		return "", errors.New(failure)
	}
	return "", nil
}

// Unprobe deletes the image Probe tagged name.
func (e *Environments) Unprobe(ctx context.Context, name string) error {
	options, err := e.registryOptions(ctx)
	if err != nil {
		return err
	}
	descriptor, err := remote.Head(e.repo.Tag(name), options...)
	if err == nil {
		err = remote.Delete(e.repo.Digest(descriptor.Digest.String()), options...)
	}
	if err != nil && !notFound(err) {
		return fmt.Errorf("delete %s: %w", name, err)
	}
	return nil
}

// resolve returns the environment for hash and starts each missing build
// with build, when given.
func (e *Environments) resolve(ctx context.Context, hash string, build func(name, arch string) *batchv1.Job) (Environment, error) {
	env := Environment{Hash: hash}
	options, err := e.registryOptions(ctx)
	if err != nil {
		return env, err
	}

	nodes := &corev1.NodeList{}
	if err := e.client.List(ctx, nodes); err != nil {
		return env, fmt.Errorf("list nodes: %w", err)
	}
	var arches []string
	for i := range nodes.Items {
		if arch := ReadyArch(&nodes.Items[i]); arch != "" {
			arches = append(arches, arch)
		}
	}
	slices.Sort(arches)
	arches = slices.Compact(arches)

	tag := e.repo.Tag("env-" + env.Hash)
	index, err := remote.Index(tag, options...)
	switch {
	case err == nil:
		manifest, err := index.IndexManifest()
		if err != nil {
			return env, fmt.Errorf("read %s: %w", tag, err)
		}
		covered := map[string]bool{}
		for _, d := range manifest.Manifests {
			if d.Platform != nil {
				covered[d.Platform.Architecture] = true
			}
		}
		missing := slices.ContainsFunc(arches, func(arch string) bool { return !covered[arch] })
		if !missing {
			digest, err := index.Digest()
			if err != nil {
				return env, fmt.Errorf("digest %s: %w", tag, err)
			}
			env.Image = e.repo.Digest(digest.String()).String()
			return env, nil
		}
	case !notFound(err):
		return env, fmt.Errorf("get %s: %w", tag, err)
	}

	built := make([]mutate.IndexAddendum, 0, len(arches))
	for _, arch := range arches {
		name := "env-" + env.Hash + "-" + arch
		image, err := remote.Image(e.repo.Tag(name), options...)
		if err == nil {
			built = append(built, mutate.IndexAddendum{
				Add:        image,
				Descriptor: v1.Descriptor{Platform: &v1.Platform{OS: "linux", Architecture: arch}},
			})
			continue
		}
		if !notFound(err) {
			return env, fmt.Errorf("get %s: %w", name, err)
		}
		failure, err := e.ensureBuild(ctx, name, arch, build)
		if err != nil {
			return env, err
		}
		env.Failure = cmp.Or(env.Failure, failure)
	}
	if len(arches) > 0 && len(built) == len(arches) {
		index := mutate.IndexMediaType(mutate.AppendManifests(empty.Index, built...), types.OCIImageIndex)
		if err := remote.Put(tag, index, options...); err != nil {
			return env, fmt.Errorf("put %s: %w", tag, err)
		}
		digest, err := index.Digest()
		if err != nil {
			return env, fmt.Errorf("digest %s: %w", tag, err)
		}
		env.Image = e.repo.Digest(digest.String()).String()
		return env, nil
	}
	return env, e.admitBuilds(ctx)
}

// registryOptions authenticates with the auth Secret or, for ECR, workload
// identity.
func (e *Environments) registryOptions(ctx context.Context) ([]remote.Option, error) {
	options := []remote.Option{remote.WithContext(ctx)}
	switch {
	case e.config.AuthSecret != "":
		secret := &corev1.Secret{}
		key := client.ObjectKey{Namespace: e.config.Namespace, Name: e.config.AuthSecret}
		if err := e.client.Get(ctx, key, secret); err != nil {
			return nil, fmt.Errorf("get registry auth Secret: %w", err)
		}
		keychain, err := kauth.NewFromPullSecrets(ctx, []corev1.Secret{*secret})
		if err != nil {
			return nil, fmt.Errorf("read registry auth Secret: %w", err)
		}
		options = append(options, remote.WithAuthFromKeychain(keychain))
	case e.ecr != nil:
		options = append(options, remote.WithAuth(e.ecr))
	}
	return options, nil
}

// ReadyArch returns the architecture of node when it is Ready, otherwise "".
// Environments are built for every architecture with a Ready node.
func ReadyArch(node *corev1.Node) string {
	ready := slices.ContainsFunc(node.Status.Conditions, func(c corev1.NodeCondition) bool {
		return c.Type == corev1.NodeReady && c.Status == corev1.ConditionTrue
	})
	if !ready {
		return ""
	}
	return node.Labels[corev1.LabelArchStable]
}

func notFound(err error) bool {
	var transportErr *transport.Error
	return errors.As(err, &transportErr) && transportErr.StatusCode == http.StatusNotFound
}

// ensureBuild creates the build Job named jobName with build, queued, or
// returns the failure of the existing one. A succeeded Job whose image is
// missing has failed too, and so has a missing Job without build.
func (e *Environments) ensureBuild(ctx context.Context, jobName, arch string, build func(name, arch string) *batchv1.Job) (string, error) {
	job := &batchv1.Job{}
	err := e.client.Get(ctx, client.ObjectKey{Namespace: e.config.Namespace, Name: jobName}, job)
	if apierrors.IsNotFound(err) {
		if build == nil {
			return "the build was interrupted", nil
		}
		if err := e.ensureBuilderAccess(ctx); err != nil {
			return "", err
		}
		err := e.client.Create(ctx, build(jobName, arch))
		if err != nil && !apierrors.IsAlreadyExists(err) {
			return "", fmt.Errorf("create build Job %s: %w", jobName, err)
		}
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("get build Job %s: %w", jobName, err)
	}
	for _, condition := range job.Status.Conditions {
		if condition.Status != corev1.ConditionTrue {
			continue
		}
		switch condition.Type {
		case batchv1.JobComplete:
			return "the built image is unavailable", nil
		case batchv1.JobFailed:
			pods := &corev1.PodList{}
			err := e.reader.List(ctx, pods, client.InNamespace(e.config.Namespace), client.MatchingLabels{batchv1.JobNameLabel: jobName})
			if err != nil {
				return "", fmt.Errorf("list build pods of %s: %w", jobName, err)
			}
			for _, pod := range pods.Items {
				for _, status := range pod.Status.ContainerStatuses {
					if status.State.Terminated == nil {
						continue
					}
					message := strings.TrimSpace(status.State.Terminated.Message)
					if message != "" {
						return message, nil
					}
				}
			}
			if condition.Reason == batchv1.JobReasonDeadlineExceeded {
				return "the build timed out", nil
			}
			return "the build failed", nil
		}
	}
	return "", nil
}

// Registry blob requests can redirect to storage hosts unknown at build time.
// Keep exact grants for configured services, private endpoints and custom ports.
func (e *Environments) builderEgress() []ciliumapi.EgressRule {
	dns := networkpolicy.DNSEgress()
	dns.ToPorts[0].Rules = &ciliumapi.L7Rules{DNS: ciliumapi.PortRulesDNS{{MatchPattern: "*"}}}
	https := ciliumapi.EgressRule{
		EgressCommonRule: ciliumapi.EgressCommonRule{
			ToCIDRSet: ciliumapi.CIDRRuleSlice{
				networkpolicy.PublicCIDRRule(netip.MustParsePrefix("0.0.0.0/0")),
				networkpolicy.PublicCIDRRule(netip.MustParsePrefix("::/0")),
			},
		},
		ToPorts: ciliumapi.PortRules{{
			Ports: []ciliumapi.PortProtocol{{Port: "443", Protocol: ciliumapi.ProtoTCP}},
		}},
	}
	return append(networkpolicy.ExternalEgress(slices.Clone(e.targets)), dns, https)
}

func (e *Environments) ensureBuilderAccess(ctx context.Context) error {
	policy := &ciliumv2.CiliumNetworkPolicy{
		ObjectMeta: metav1.ObjectMeta{Name: builderAccessName, Namespace: e.config.Namespace},
	}
	_, err := ctrlutil.CreateOrPatch(ctx, e.client, policy, func() error {
		policy.Spec = (&ciliumapi.Rule{
			Description: "Allow environment builds to reach the registry, Nix cache and public HTTPS endpoints.",
			EndpointSelector: ciliumapi.NewESFromK8sLabelSelector(
				ciliumlabels.LabelSourceK8sKeyPrefix,
				&slimv1.LabelSelector{
					MatchExpressions: []slimv1.LabelSelectorRequirement{{
						Key:      HashLabel,
						Operator: slimv1.LabelSelectorOpExists,
					}},
				},
			),
			Egress: e.builderEgress(),
			EgressDeny: append(networkpolicy.MetadataEgressDeny(), ciliumapi.EgressDenyRule{
				EgressCommonRule: ciliumapi.EgressCommonRule{ToEntities: ciliumapi.EntitySlice{
					ciliumapi.EntityKubeAPIServer, ciliumapi.EntityHost, ciliumapi.EntityRemoteNode,
				}},
			}),
		}).WithEnableDefaultDeny(true, true)
		return nil
	})
	if err != nil {
		return fmt.Errorf("reconcile builder network policy: %w", err)
	}
	registries := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: builderAccessName, Namespace: e.config.Namespace},
	}
	_, err = ctrlutil.CreateOrPatch(ctx, e.client, registries, func() error {
		registries.Data = map[string]string{
			registriesFile: fmt.Sprintf("[[registry]]\nlocation = %q\ninsecure = %t\n", e.repo.RegistryStr(), e.config.Insecure),
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("reconcile builder registries: %w", err)
	}
	return nil
}

func (e *Environments) buildJob(name, hash, arch string, packages []string) *batchv1.Job {
	labels := map[string]string{HashLabel: hash}
	env := []corev1.EnvVar{
		{Name: "AGENTZ_PACKAGES", Value: strings.Join(packages, " ")},
		{
			Name:  "AGENTZ_DEFAULT_PACKAGES",
			Value: strings.Join(e.config.DefaultPackages, " "),
		},
		{Name: "AGENTZ_IMAGE", Value: e.repo.Tag(name).String()},
		{Name: "AGENTZ_NIX_CACHE_ENDPOINT", Value: e.config.NixCacheEndpoint},
	}
	mounts := []corev1.VolumeMount{{
		Name:      "registries",
		MountPath: "/etc/containers/registries.conf.d",
		ReadOnly:  true,
	}}
	volumes := []corev1.Volume{{
		Name: "registries",
		VolumeSource: corev1.VolumeSource{
			ConfigMap: &corev1.ConfigMapVolumeSource{
				LocalObjectReference: corev1.LocalObjectReference{Name: builderAccessName},
			},
		},
	}}
	if e.config.AuthSecret != "" {
		env = append(env, corev1.EnvVar{
			Name:  "REGISTRY_AUTH_FILE",
			Value: authFileDir + "/" + corev1.DockerConfigJsonKey,
		})
		mounts = append(mounts, corev1.VolumeMount{
			Name:      "registry-auth",
			MountPath: authFileDir,
			ReadOnly:  true,
		})
		volumes = append(volumes, corev1.Volume{
			Name: "registry-auth",
			VolumeSource: corev1.VolumeSource{
				Secret: &corev1.SecretVolumeSource{SecretName: e.config.AuthSecret},
			},
		})
	}
	return &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: e.config.Namespace, Labels: labels},
		Spec: batchv1.JobSpec{
			Suspend:      new(true),
			BackoffLimit: new(int32(0)),
			// An eviction or a lost node says nothing about the packages, so the
			// build starts again. Any other failure is final.
			PodFailurePolicy: &batchv1.PodFailurePolicy{
				Rules: []batchv1.PodFailurePolicyRule{{
					Action: batchv1.PodFailurePolicyActionIgnore,
					OnPodConditions: []batchv1.PodFailurePolicyOnPodConditionsPattern{{
						Type:   corev1.DisruptionTarget,
						Status: corev1.ConditionTrue,
					}},
				}},
			},
			ActiveDeadlineSeconds:   new(int64(30 * 60)),
			TTLSecondsAfterFinished: new(int32(60 * 60)),
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: labels},
				Spec: corev1.PodSpec{
					RestartPolicy:                corev1.RestartPolicyNever,
					ServiceAccountName:           e.config.BuilderServiceAccount,
					AutomountServiceAccountToken: new(false),
					NodeSelector:                 map[string]string{corev1.LabelArchStable: arch},
					SecurityContext: &corev1.PodSecurityContext{
						SeccompProfile: &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault},
					},
					Containers: []corev1.Container{{
						Name:            "build",
						Image:           e.config.BuilderImage,
						Env:             env,
						SecurityContext: &corev1.SecurityContext{AllowPrivilegeEscalation: new(false)},
						VolumeMounts:    mounts,
					}},
					Volumes: volumes,
				},
			},
		},
	}
}

// admitBuilds resumes the oldest queued build Jobs while fewer than
// maxActiveBuilds run. It counts from the API server, one caller at a time,
// so concurrent reconciles cannot start more.
func (e *Environments) admitBuilds(ctx context.Context) error {
	e.admitting.Lock()
	defer e.admitting.Unlock()
	jobs := &batchv1.JobList{}
	err := e.reader.List(ctx, jobs, client.InNamespace(e.config.Namespace), client.HasLabels{HashLabel})
	if err != nil {
		return fmt.Errorf("list build Jobs: %w", err)
	}
	var queued []*batchv1.Job
	active := 0
	for i := range jobs.Items {
		job := &jobs.Items[i]
		finished := slices.ContainsFunc(job.Status.Conditions, func(c batchv1.JobCondition) bool {
			return (c.Type == batchv1.JobComplete || c.Type == batchv1.JobFailed) && c.Status == corev1.ConditionTrue
		})
		switch {
		case finished:
		case job.Spec.Suspend != nil && *job.Spec.Suspend:
			queued = append(queued, job)
		default:
			active++
		}
	}
	slices.SortFunc(queued, func(a, b *batchv1.Job) int {
		return cmp.Or(a.CreationTimestamp.Compare(b.CreationTimestamp.Time), strings.Compare(a.Name, b.Name))
	})
	slots := max(maxActiveBuilds-active, 0)
	for _, job := range queued[:min(len(queued), slots)] {
		patch := client.MergeFrom(job.DeepCopy())
		job.Spec.Suspend = new(false)
		if err := e.client.Patch(ctx, job, patch); err != nil {
			return fmt.Errorf("start build Job %s: %w", job.Name, err)
		}
	}
	return nil
}

// Start sweeps every sweepInterval until ctx ends.
func (e *Environments) Start(ctx context.Context) error {
	ticker := time.NewTicker(sweepInterval)
	defer ticker.Stop()
	for {
		if err := e.sweep(ctx); err != nil {
			slog.ErrorContext(ctx, "sweep environments", slog.Any("err", err))
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}

// sweep deletes the environments no Sandbox, Agent Deployment, unfinished
// WorkflowRun or retained StepRun uses, and their queued builds. An environment
// with any other build Job is young, so it is kept. Image age is unknown because
// nix2container stamps images with a fixed creation time and registries record
// no push time. Build Jobs live an hour after finishing, so they mark recent
// builds.
func (e *Environments) sweep(ctx context.Context) error {
	used := map[string]bool{}
	sandboxes := &agentzv1alpha1.SandboxList{}
	if err := e.client.List(ctx, sandboxes); err != nil {
		return fmt.Errorf("list Sandboxes: %w", err)
	}
	for _, sandbox := range sandboxes.Items {
		used[sandbox.Status.Environment.Hash] = true
	}
	runs := &agentzv1alpha1.WorkflowRunList{}
	if err := e.client.List(ctx, runs); err != nil {
		return fmt.Errorf("list WorkflowRuns: %w", err)
	}
	for _, run := range runs.Items {
		if !run.Status.Phase.Terminal() {
			used[run.Status.Environment.Hash] = true
		}
	}

	stepRuns := &agentzv1alpha1.StepRunList{}
	if err := e.client.List(ctx, stepRuns); err != nil {
		return fmt.Errorf("list StepRuns: %w", err)
	}
	for _, run := range stepRuns.Items {
		used[run.Spec.Environment.Hash] = true
	}

	young := map[string]bool{}
	jobs := &batchv1.JobList{}
	err := e.client.List(ctx, jobs, client.InNamespace(e.config.Namespace), client.HasLabels{HashLabel})
	if err != nil {
		return fmt.Errorf("list build Jobs: %w", err)
	}
	for _, job := range jobs.Items {
		hash := job.Labels[HashLabel]
		switch {
		case used[hash]:
		case job.Spec.Suspend != nil && *job.Spec.Suspend:
			err := e.client.Delete(ctx, &job, client.PropagationPolicy(metav1.DeletePropagationBackground))
			if client.IgnoreNotFound(err) != nil {
				return fmt.Errorf("delete build Job %s: %w", job.Name, err)
			}
		default:
			young[hash] = true
		}
	}

	running := map[string]bool{}
	deployments := &appsv1.DeploymentList{}
	if err := e.client.List(ctx, deployments); err != nil {
		return fmt.Errorf("list Deployments: %w", err)
	}
	for _, deployment := range deployments.Items {
		for _, volume := range deployment.Spec.Template.Spec.Volumes {
			if volume.Name == agentzv1alpha1.EnvironmentVolume && volume.Image != nil {
				running[volume.Image.Reference] = true
			}
		}
	}

	options, err := e.registryOptions(ctx)
	if err != nil {
		return err
	}
	tags, err := remote.List(e.repo, options...)
	if notFound(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("list %s: %w", e.repo, err)
	}
	tagsByHash := map[string][]string{}
	for _, tag := range tags {
		if rest, ok := strings.CutPrefix(tag, "env-"); ok {
			hash, _, _ := strings.Cut(rest, "-")
			tagsByHash[hash] = append(tagsByHash[hash], tag)
		}
	}
	// Identical images share a digest across environments, so a digest any
	// kept tag points at stays.
	digests := map[string]v1.Hash{}
	kept := map[v1.Hash]bool{}
	for hash, tags := range tagsByHash {
		keep := used[hash] || young[hash]
		for _, tag := range tags {
			descriptor, err := remote.Head(e.repo.Tag(tag), options...)
			if notFound(err) {
				continue
			}
			if err != nil {
				return fmt.Errorf("get %s: %w", tag, err)
			}
			digests[tag] = descriptor.Digest
			if !keep && tag == "env-"+hash {
				keep = running[e.repo.Digest(descriptor.Digest.String()).String()]
			}
		}
		if !keep {
			continue
		}
		for _, tag := range tags {
			if digest, ok := digests[tag]; ok {
				kept[digest] = true
			}
		}
	}
	for tag, digest := range digests {
		if kept[digest] {
			continue
		}
		err := remote.Delete(e.repo.Digest(digest.String()), options...)
		if err != nil && !notFound(err) {
			return fmt.Errorf("delete %s: %w", tag, err)
		}
		// Most registries untag a deleted manifest, but others keep the tag.
		_, err = remote.Head(e.repo.Tag(tag), options...)
		if err == nil {
			err = remote.Delete(e.repo.Tag(tag), options...)
		}
		if err != nil && !notFound(err) {
			return fmt.Errorf("delete %s: %w", tag, err)
		}
	}
	return nil
}

// ecrAuth exchanges workload identity for ECR tokens, which last 12 hours.
type ecrAuth struct {
	client *ecr.Client
	mu     sync.Mutex
	config authn.AuthConfig
	expiry time.Time
}

// Authorization implements authn.Authenticator. Registry requests use
// AuthorizationContext instead.
func (a *ecrAuth) Authorization() (*authn.AuthConfig, error) {
	return a.AuthorizationContext(context.Background())
}

// AuthorizationContext implements authn.ContextAuthenticator, renewing the
// token an hour before it expires.
func (a *ecrAuth) AuthorizationContext(ctx context.Context) (*authn.AuthConfig, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if time.Until(a.expiry) < time.Hour {
		out, err := a.client.GetAuthorizationToken(ctx, &ecr.GetAuthorizationTokenInput{})
		if err != nil {
			return nil, fmt.Errorf("get ECR authorization token: %w", err)
		}
		if len(out.AuthorizationData) == 0 {
			return nil, errors.New("get ECR authorization token: no authorization data")
		}
		data := out.AuthorizationData[0]
		token, err := base64.StdEncoding.DecodeString(aws.ToString(data.AuthorizationToken))
		if err != nil {
			return nil, fmt.Errorf("decode ECR authorization token: %w", err)
		}
		user, password, _ := strings.Cut(string(token), ":")
		a.config = authn.AuthConfig{Username: user, Password: password}
		a.expiry = aws.ToTime(data.ExpiresAt)
	}
	config := a.config
	return &config, nil
}
