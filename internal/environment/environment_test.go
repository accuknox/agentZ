package environment

import (
	"io"
	"log"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strings"
	"testing"

	ciliumv2 "github.com/cilium/cilium/pkg/k8s/apis/cilium.io/v2"
	ciliumapi "github.com/cilium/cilium/pkg/policy/api"
	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/random"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/accuknox/agentz/internal/networkpolicy"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

func TestBuilderEgress(t *testing.T) {
	t.Parallel()
	cases := map[string][]string{
		"123456789012.dkr.ecr.eu-west-1.amazonaws.com/agentz/environments": {
			"123456789012.dkr.ecr.eu-west-1.amazonaws.com",
			"api.ecr.eu-west-1.amazonaws.com",
			"cache.nixos.org",
			"sts.eu-west-1.amazonaws.com",
		},
		"123456789012.dkr.ecr.cn-north-1.amazonaws.com.cn/agentz/environments": {
			"123456789012.dkr.ecr.cn-north-1.amazonaws.com.cn",
			"api.ecr.cn-north-1.amazonaws.com.cn",
			"cache.nixos.org",
			"sts.cn-north-1.amazonaws.com.cn",
		},
		"registry.example.com/agentz/environments":      {"cache.nixos.org", "registry.example.com"},
		"registry.digitalocean.com/agentz/environments": {"cache.nixos.org", "registry.digitalocean.com"},
	}
	for repository, want := range cases {
		t.Run(repository, func(t *testing.T) {
			t.Parallel()
			scheme := runtime.NewScheme()
			utilruntime.Must(corev1.AddToScheme(scheme))
			utilruntime.Must(ciliumv2.AddToScheme(scheme))
			c := fake.NewClientBuilder().WithScheme(scheme).Build()
			e, err := New(t.Context(), c, c, Config{
				Namespace:        "agentz-system",
				Repository:       repository,
				NixCacheEndpoint: "https://cache.nixos.org",
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := e.ensureBuilderAccess(t.Context()); err != nil {
				t.Fatal(err)
			}
			policy := &ciliumv2.CiliumNetworkPolicy{}
			key := client.ObjectKey{Namespace: "agentz-system", Name: builderAccessName}
			if err := c.Get(t.Context(), key, policy); err != nil {
				t.Fatal(err)
			}
			assertBuilderRedirects(t, policy.Spec)
			var hosts []string
			for _, rule := range policy.Spec.Egress {
				for _, fqdn := range rule.ToFQDNs {
					hosts = append(hosts, fqdn.MatchName)
				}
			}
			if !slices.Equal(hosts, want) {
				t.Fatalf("builder egress hosts = %v, want %v", hosts, want)
			}
		})
	}
}

func assertBuilderRedirects(t *testing.T, spec *ciliumapi.Rule) {
	t.Helper()
	dns := networkpolicy.DNSEgress()
	dns.ToPorts[0].Rules = &ciliumapi.L7Rules{DNS: ciliumapi.PortRulesDNS{{MatchPattern: "*"}}}
	if !slices.ContainsFunc(spec.Egress, func(r ciliumapi.EgressRule) bool { return r.DeepEqual(&dns) }) {
		t.Error("builder cannot resolve registry redirects through cluster DNS")
	}

	var cidrs ciliumapi.CIDRRuleSlice
	for _, rule := range spec.Egress {
		if len(rule.ToCIDRSet) == 0 {
			continue
		}
		cidrs = append(cidrs, rule.ToCIDRSet...)
		https := []ciliumapi.PortProtocol{{Port: "443", Protocol: ciliumapi.ProtoTCP}}
		if len(rule.ToPorts) != 1 || !slices.Equal(rule.ToPorts[0].Ports, https) {
			t.Errorf("public egress ports = %v, want only TCP 443", rule.ToPorts)
		}
	}
	v4 := networkpolicy.PublicCIDRRule(netip.MustParsePrefix("0.0.0.0/0"))
	v6 := networkpolicy.PublicCIDRRule(netip.MustParsePrefix("::/0"))
	if len(cidrs) != 2 || !cidrs[0].DeepEqual(&v4) || !cidrs[1].DeepEqual(&v6) {
		t.Errorf("builder CIDRs = %v, want only public IPv4 and IPv6", cidrs)
	}
	deny := spec.EgressDeny
	metadata := networkpolicy.MetadataEgressDeny()
	nodes := ciliumapi.EntitySlice{ciliumapi.EntityKubeAPIServer, ciliumapi.EntityHost, ciliumapi.EntityRemoteNode}
	if len(deny) != 2 || !deny[0].DeepEqual(&metadata[0]) || !slices.Equal(deny[1].ToEntities, nodes) {
		t.Errorf("builder egress denies = %v, want metadata, API server and nodes denied", deny)
	}
}

// TestSweep keeps the environments a Sandbox, an Agent Deployment, an
// unfinished WorkflowRun or a recent build uses, and deletes the rest with
// their queued builds, tolerating manifests a crashed sweep already deleted.
func TestSweep(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(registry.New(registry.Logger(log.New(io.Discard, "", 0))))
	t.Cleanup(server.Close)
	repo, err := name.NewRepository(strings.TrimPrefix(server.URL, "http://")+"/agentz/environments", name.Insecure)
	if err != nil {
		t.Fatal(err)
	}
	scheme := runtime.NewScheme()
	utilruntime.Must(clientgoscheme.AddToScheme(scheme))
	utilruntime.Must(agentzv1alpha1.AddToScheme(scheme))

	tags := []string{
		"env-sandbox", "env-sandbox-amd64",
		"env-deployment", "env-deployment-amd64",
		"env-run-amd64",
		"env-scope-amd64",
		"env-finished-amd64",
		"env-young-amd64",
		"env-unused", "env-unused-amd64", "env-unused-arm64",
	}
	images := map[string]v1.Image{}
	for _, tag := range tags {
		image, err := random.Image(64, 1)
		if err != nil {
			t.Fatal(err)
		}
		images[tag] = image
	}
	images["env-copy-amd64"] = images["env-sandbox-amd64"]
	deployed, err := images["env-deployment"].Digest()
	if err != nil {
		t.Fatal(err)
	}

	build := func(name, hash string, queued bool) *batchv1.Job {
		return &batchv1.Job{
			ObjectMeta: metav1.ObjectMeta{
				Name:      name,
				Namespace: "agentz-system",
				Labels:    map[string]string{HashLabel: hash},
			},
			Spec: batchv1.JobSpec{Suspend: new(queued)},
		}
	}
	run := func(name, hash string, phase agentzv1alpha1.WorkflowRunPhase) *agentzv1alpha1.WorkflowRun {
		return &agentzv1alpha1.WorkflowRun{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "workspace"},
			Status: agentzv1alpha1.WorkflowRunStatus{
				Phase:       phase,
				Environment: agentzv1alpha1.SandboxEnvironment{Hash: hash},
			},
		}
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(
		&agentzv1alpha1.Sandbox{
			ObjectMeta: metav1.ObjectMeta{Name: "sandbox", Namespace: "workspace"},
			Status: agentzv1alpha1.SandboxStatus{
				Environment: agentzv1alpha1.SandboxEnvironment{Hash: "sandbox"},
			},
		},
		&appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: "agent", Namespace: "workspace"},
			Spec: appsv1.DeploymentSpec{
				Template: corev1.PodTemplateSpec{
					Spec: corev1.PodSpec{
						Volumes: []corev1.Volume{{
							Name: agentzv1alpha1.EnvironmentVolume,
							VolumeSource: corev1.VolumeSource{
								Image: &corev1.ImageVolumeSource{Reference: repo.Digest(deployed.String()).String()},
							},
						}},
					},
				},
			},
		},
		&agentzv1alpha1.StepRun{
			ObjectMeta: metav1.ObjectMeta{Name: "chat", Namespace: "workspace"},
			Spec:       agentzv1alpha1.StepRunSpec{Environment: agentzv1alpha1.SandboxEnvironment{Hash: "scope"}},
		},
		run("run", "run", agentzv1alpha1.WorkflowRunPhasePending),
		run("finished", "finished", agentzv1alpha1.WorkflowRunPhaseSucceeded),
		build("env-young-arm64", "young", false),
		build("env-sandbox-arm64", "sandbox", true),
		build("env-unused-s390x", "unused", true),
	).Build()
	e, err := New(t.Context(), c, c, Config{
		Namespace:        "agentz-system",
		Repository:       repo.String(),
		Insecure:         true,
		NixCacheEndpoint: "https://cache.nixos.org",
	})
	if err != nil {
		t.Fatal(err)
	}

	if err := e.sweep(t.Context()); err != nil {
		t.Fatalf("sweep() of an empty repository error = %v", err)
	}
	for tag, image := range images {
		if err := remote.Write(repo.Tag(tag), image); err != nil {
			t.Fatal(err)
		}
	}
	crashed, err := images["env-unused-arm64"].Digest()
	if err != nil {
		t.Fatal(err)
	}
	if err := remote.Delete(repo.Digest(crashed.String())); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := e.sweep(t.Context()); err != nil {
			t.Fatalf("sweep() error = %v", err)
		}
	}

	kept, err := remote.List(repo)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"env-copy-amd64",
		"env-deployment", "env-deployment-amd64",
		"env-run-amd64",
		"env-sandbox", "env-sandbox-amd64",
		"env-scope-amd64",
		"env-young-amd64",
	}
	if !slices.Equal(kept, want) {
		t.Errorf("tags = %v, want %v", kept, want)
	}
	for _, tag := range want {
		if _, err := remote.Image(repo.Tag(tag)); err != nil {
			t.Errorf("pull %s: %v", tag, err)
		}
	}
	jobs := &batchv1.JobList{}
	if err := c.List(t.Context(), jobs); err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(jobs.Items))
	for _, job := range jobs.Items {
		names = append(names, job.Name)
	}
	if want := []string{"env-sandbox-arm64", "env-young-arm64"}; !slices.Equal(names, want) {
		t.Errorf("build Jobs = %v, want %v", names, want)
	}
}

// TestBuildFailure reports the build pod's termination message, which only
// the uncached reader sees, rather than the Job's backoff condition.
func TestBuildFailure(t *testing.T) {
	t.Parallel()
	scheme := runtime.NewScheme()
	utilruntime.Must(clientgoscheme.AddToScheme(scheme))
	job := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{Name: "env-bad-amd64", Namespace: "agentz-system"},
		Status: batchv1.JobStatus{
			Conditions: []batchv1.JobCondition{{
				Type:    batchv1.JobFailed,
				Status:  corev1.ConditionTrue,
				Message: "Job has reached the specified backoff limit",
			}},
		},
	}
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "env-bad-amd64-x",
			Namespace: "agentz-system",
			Labels:    map[string]string{batchv1.JobNameLabel: job.Name},
		},
		Status: corev1.PodStatus{
			ContainerStatuses: []corev1.ContainerStatus{{
				State: corev1.ContainerState{
					Terminated: &corev1.ContainerStateTerminated{
						Message: "unknown nix packages: thispackagedoesnotexist123\n",
					},
				},
			}},
		},
	}
	cached := fake.NewClientBuilder().WithScheme(scheme).WithObjects(job).Build()
	reader := fake.NewClientBuilder().WithScheme(scheme).WithObjects(job, pod).Build()
	e, err := New(t.Context(), cached, reader, Config{
		Namespace:        "agentz-system",
		Repository:       "registry.example.com/agentz/environments",
		NixCacheEndpoint: "https://cache.nixos.org",
	})
	if err != nil {
		t.Fatal(err)
	}
	failure, err := e.ensureBuild(t.Context(), job.Name, "amd64", nil)
	if err != nil {
		t.Fatal(err)
	}
	if want := "unknown nix packages: thispackagedoesnotexist123"; failure != want {
		t.Fatalf("ensureBuild() failure = %q, want %q", failure, want)
	}
}
