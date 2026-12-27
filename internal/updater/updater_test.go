package updater

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	ociregistry "github.com/google/go-containerregistry/pkg/registry"
	"helm.sh/helm/v4/pkg/action"
	chartcommon "helm.sh/helm/v4/pkg/chart/common"
	chartv2 "helm.sh/helm/v4/pkg/chart/v2"
	"helm.sh/helm/v4/pkg/kube"
	kubefake "helm.sh/helm/v4/pkg/kube/fake"
	"helm.sh/helm/v4/pkg/registry"
	"helm.sh/helm/v4/pkg/release/common"
	release "helm.sh/helm/v4/pkg/release/v1"
	"helm.sh/helm/v4/pkg/storage"
	"helm.sh/helm/v4/pkg/storage/driver"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	clientset "k8s.io/client-go/kubernetes/fake"
	typedcorev1 "k8s.io/client-go/kubernetes/typed/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

const (
	namespace = "agentz-system"
	helmName  = "agentz"
	anyOlder  = ">=0.1.0"
)

// cluster is a worker at version 1.0.0 beside a registry of its releases.
type cluster struct {
	t       *testing.T
	client  client.Client
	secrets *clientset.Clientset
	kube    *kubeClient
	host    string
	// pulling runs before the registry answers.
	pulling func()
}

// kubeClient stands in for the objects Helm writes.
type kubeClient struct {
	kubefake.PrintingKubeClient
	mu      sync.Mutex
	updates int
	err     error
}

func (k *kubeClient) Update(from, to kube.ResourceList, opts ...kube.ClientUpdateOption) (*kube.Result, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.updates++
	if k.err != nil {
		return &kube.Result{}, k.err
	}
	return k.PrintingKubeClient.Update(from, to, opts...)
}

func newCluster(t *testing.T) *cluster {
	t.Helper()
	scheme := runtime.NewScheme()
	err := errors.Join(
		corev1.AddToScheme(scheme), appsv1.AddToScheme(scheme), apiextensionsv1.AddToScheme(scheme),
		agentzv1alpha1.AddToScheme(scheme),
	)
	if err != nil {
		t.Fatal(err)
	}
	c := &cluster{
		t: t,
		client: fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(&agentzv1alpha1.Installation{}).WithObjects(
			&agentzv1alpha1.Installation{
				ObjectMeta: metav1.ObjectMeta{Name: agentzv1alpha1.InstallationName},
				Status: agentzv1alpha1.InstallationStatus{
					Conditions: []metav1.Condition{{
						Type:   agentzv1alpha1.InstallationConditionTierApplied,
						Status: metav1.ConditionTrue,
						Reason: "Applied",
					}},
				},
			},
			deployment("manager", "manager", 1),
			// Offline is no reason to call the worker broken.
			deployment("agentz-connector", "connector", 0),
		).Build(),
		secrets: clientset.NewClientset(),
		kube:    &kubeClient{PrintingKubeClient: kubefake.PrintingKubeClient{Out: io.Discard}},
	}
	images := ociregistry.New(ociregistry.Logger(log.New(io.Discard, "", 0)))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if c.pulling != nil && r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/manifests/") {
			c.pulling()
		}
		images.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	c.host = strings.TrimPrefix(server.URL, "http://")
	c.seed(1, "1.0.0", common.StatusDeployed, "", "Install complete")
	return c
}

func deployment(name, component string, available int32) *appsv1.Deployment {
	return &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: namespace,
			Labels: map[string]string{
				"app.kubernetes.io/instance": helmName,
				"app.kubernetes.io/name":     component,
			},
		},
		Spec: appsv1.DeploymentSpec{Replicas: new(int32(1))},
		Status: appsv1.DeploymentStatus{
			Replicas:          1,
			UpdatedReplicas:   1,
			AvailableReplicas: available,
		},
	}
}

func (c *cluster) helm() *action.Configuration {
	c.t.Helper()
	charts, err := registry.NewClient(registry.ClientOptPlainHTTP(), registry.ClientOptWriter(io.Discard))
	if err != nil {
		c.t.Fatal(err)
	}
	cfg := action.NewConfiguration()
	cfg.Releases = storage.Init(driver.NewSecrets(c.secrets.CoreV1().Secrets(namespace)))
	cfg.KubeClient = c.kube
	cfg.Capabilities = chartcommon.DefaultCapabilities
	cfg.RegistryClient = charts
	return cfg
}

// seed stores revision as Helm would have left it.
func (c *cluster) seed(revision int, version string, status common.Status, attempt, description string) {
	c.t.Helper()
	rel := &release.Release{
		Name:      helmName,
		Namespace: namespace,
		Version:   revision,
		Chart: &chartv2.Chart{
			Metadata: &chartv2.Metadata{APIVersion: "v2", Name: chartName, Version: version},
		},
		Config: map[string]any{"tier": map[string]any{"count": 7}},
		Info:   &release.Info{Status: status, Description: description, LastDeployed: time.Now()},
	}
	if attempt != "" {
		rel.Labels = map[string]string{attemptLabel: attempt}
	}
	if err := c.helm().Releases.Create(rel); err != nil {
		c.t.Fatal(err)
	}
}

// publish pushes a release and returns the reference that authorizes it.
func (c *cluster) publish(version, from string) string {
	c.t.Helper()
	var archive bytes.Buffer
	compressed := gzip.NewWriter(&archive)
	files := tar.NewWriter(compressed)
	bodies := map[string]string{
		"Chart.yaml":                "apiVersion: v2\nname: agentz-worker\nversion: " + version + "\nannotations:\n  " + fromAnnotation + ": \"" + from + "\"\n",
		"values.yaml":               "tier: {count: 5}\n",
		"templates/configmap.yaml":  "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: tier}\ndata: {count: \"{{ .Values.tier.count }}\"}\n",
		"crds/installations.yaml":   "apiVersion: apiextensions.k8s.io/v1\nkind: CustomResourceDefinition\nmetadata:\n  name: installations.agentz.accuknox.com\n  annotations: {release: \"" + version + "\"}\n",
		"templates/ignored.tpl":     "",
		"charts/manager/Chart.yaml": "apiVersion: v2\nname: manager\nversion: " + version + "\n",
	}
	for name, body := range bodies {
		header := &tar.Header{Name: chartName + "/" + name, Mode: 0o644, Size: int64(len(body))}
		if err := errors.Join(files.WriteHeader(header), write(files, body)); err != nil {
			c.t.Fatal(err)
		}
	}
	if err := errors.Join(files.Close(), compressed.Close()); err != nil {
		c.t.Fatal(err)
	}
	pushed, err := c.helm().RegistryClient.Push(archive.Bytes(), c.host+"/charts/"+chartName+":"+version)
	if err != nil {
		c.t.Fatal(err)
	}
	return version + "@" + pushed.Manifest.Digest
}

func write(w io.Writer, body string) error {
	_, err := io.WriteString(w, body)
	return err
}

func (c *cluster) updater(authorized, pod string) *Updater {
	return &Updater{
		Config: Config{
			Release:        helmName,
			Namespace:      namespace,
			Chart:          "oci://" + c.host + "/charts/" + chartName,
			Authorized:     authorized,
			PodUID:         pod,
			RolloutTimeout: time.Millisecond,
		},
		Client: c.client,
		Helm:   c.helm(),
	}
}

func (c *cluster) latest() *release.Release {
	c.t.Helper()
	last, err := c.updater("", "").last()
	if err != nil {
		c.t.Fatal(err)
	}
	return last
}

func (c *cluster) condition() metav1.Condition {
	c.t.Helper()
	var installation agentzv1alpha1.Installation
	err := c.client.Get(c.t.Context(), client.ObjectKey{Name: agentzv1alpha1.InstallationName}, &installation)
	if err != nil {
		c.t.Fatal(err)
	}
	if !meta.IsStatusConditionTrue(installation.Status.Conditions, agentzv1alpha1.InstallationConditionTierApplied) {
		c.t.Error("the update dropped another condition")
	}
	found := meta.FindStatusCondition(installation.Status.Conditions, agentzv1alpha1.InstallationConditionUpToDate)
	if found == nil {
		return metav1.Condition{}
	}
	return *found
}

func (c *cluster) assert(reason string, revision int, version string) {
	c.t.Helper()
	if got := c.condition(); got.Reason != reason {
		c.t.Errorf("reason = %q (%s), want %q", got.Reason, got.Message, reason)
	}
	last := c.latest()
	if last.Version != revision || last.Chart.Metadata.Version != version {
		c.t.Errorf("release = revision %d of %s, want revision %d of %s", last.Version, last.Chart.Metadata.Version, revision, version)
	}
}

func (c *cluster) create(objects ...client.Object) {
	c.t.Helper()
	for _, object := range objects {
		if err := c.client.Create(c.t.Context(), object); err != nil {
			c.t.Fatal(err)
		}
	}
}

func agentPod(phase corev1.PodPhase) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "coder",
			Namespace: "workspace",
			Labels:    map[string]string{agentzv1alpha1.AgentLabel: "coder"},
		},
		Status: corev1.PodStatus{Phase: phase},
	}
}

func updaterPod(uid types.UID, phase corev1.PodPhase) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "updater-" + string(uid),
			Namespace: namespace,
			UID:       uid,
		},
		Status: corev1.PodStatus{Phase: phase},
	}
}

func TestInstallsAuthorizedRelease(t *testing.T) {
	t.Parallel()
	c := newCluster(t)
	authorized := c.publish("1.1.0", anyOlder)
	if err := c.updater(authorized, "a").Run(t.Context()); err != nil {
		t.Fatal(err)
	}
	c.assert(agentzv1alpha1.InstallationReasonUpdateCurrent, 2, "1.1.0")
	last := c.latest()
	if !strings.Contains(last.Manifest, `count: "7"`) {
		t.Errorf("the update lost the administrator's values:\n%s", last.Manifest)
	}
	var crd apiextensionsv1.CustomResourceDefinition
	err := c.client.Get(t.Context(), client.ObjectKey{Name: "installations.agentz.accuknox.com"}, &crd)
	if err != nil {
		t.Fatal(err)
	}
	if crd.Annotations["release"] != "1.1.0" {
		t.Errorf("CRD is from release %q", crd.Annotations["release"])
	}

	if err := c.updater(authorized, "b").Run(t.Context()); err != nil {
		t.Fatal(err)
	}
	c.assert(agentzv1alpha1.InstallationReasonUpdateCurrent, 2, "1.1.0")
}

type workerAloneCase struct {
	authorize func(*cluster) string
	reason    string
	fails     bool
}

func TestLeavesWorkerAlone(t *testing.T) {
	t.Parallel()
	digest := "@sha256:" + strings.Repeat("0", 64)
	cases := map[string]workerAloneCase{
		"nothing authorized": {func(*cluster) string { return "" }, agentzv1alpha1.InstallationReasonUpdateCurrent, false},
		"no digest":          {func(*cluster) string { return "1.1.0" }, agentzv1alpha1.InstallationReasonUpdateActionRequired, false},
		"tag for a version":  {func(*cluster) string { return "latest" + digest }, agentzv1alpha1.InstallationReasonUpdateActionRequired, false},
		"unknown digest":     {func(*cluster) string { return "1.1.0" + digest }, agentzv1alpha1.InstallationReasonUpdateActionRequired, true},
		"already newer":      {func(*cluster) string { return "0.9.0" + digest }, agentzv1alpha1.InstallationReasonUpdateCurrent, false},
		"digest of another version": {func(c *cluster) string {
			_, digest, _ := strings.Cut(c.publish("1.2.0", anyOlder), "@")
			return "1.1.0@" + digest
		}, agentzv1alpha1.InstallationReasonUpdateActionRequired, false},
		"needs a maintenance window": {func(c *cluster) string { return c.publish("2.0.0", ">=1.5.0") }, agentzv1alpha1.InstallationReasonUpdateActionRequired, false},
		"unreviewed release":         {func(c *cluster) string { return c.publish("1.1.0", "") }, agentzv1alpha1.InstallationReasonUpdateActionRequired, false},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := newCluster(t)
			err := c.updater(tc.authorize(c), "a").Run(t.Context())
			if (err != nil) != tc.fails {
				t.Errorf("Run() = %v, want failure %t", err, tc.fails)
			}
			c.assert(tc.reason, 1, "1.0.0")
			var crds apiextensionsv1.CustomResourceDefinitionList
			if err := c.client.List(t.Context(), &crds); err != nil || len(crds.Items) > 0 {
				t.Errorf("CRDs changed: %d, %v", len(crds.Items), err)
			}
		})
	}
}

func TestWaitsForAwakeAgents(t *testing.T) {
	t.Parallel()
	c := newCluster(t)
	authorized := c.publish("1.1.0", anyOlder)
	pod := agentPod(corev1.PodPending)
	c.create(pod)
	if err := c.updater(authorized, "a").Run(t.Context()); err != nil {
		t.Fatal(err)
	}
	c.assert(agentzv1alpha1.InstallationReasonUpdateDeferred, 1, "1.0.0")

	pod.Status.Phase = corev1.PodSucceeded
	if err := c.client.Status().Update(t.Context(), pod); err != nil {
		t.Fatal(err)
	}
	if err := c.updater(authorized, "b").Run(t.Context()); err != nil {
		t.Fatal(err)
	}
	c.assert(agentzv1alpha1.InstallationReasonUpdateCurrent, 2, "1.1.0")
}

func TestFailureWaitsForAdministrator(t *testing.T) {
	t.Parallel()
	c := newCluster(t)
	authorized := c.publish("1.1.0", anyOlder)
	c.kube.err = errors.New("webhook refused https://internal.example")
	if err := c.updater(authorized, "a").Run(t.Context()); err == nil {
		t.Fatal("a failed upgrade reported success")
	}
	c.assert(agentzv1alpha1.InstallationReasonUpdateActionRequired, 2, "1.1.0")
	if message := c.condition().Message; strings.Contains(message, "internal.example") {
		t.Errorf("the message exposes the error: %s", message)
	}

	c.kube.err = nil
	if err := c.updater(authorized, "b").Run(t.Context()); err != nil {
		t.Fatalf("reported the same failure again: %v", err)
	}
	c.assert(agentzv1alpha1.InstallationReasonUpdateActionRequired, 2, "1.1.0")
	if c.kube.updates != 1 {
		t.Errorf("upgraded %d times, want no retry or rollback", c.kube.updates)
	}

	if err := c.updater(c.publish("1.1.1", anyOlder), "c").Run(t.Context()); err != nil {
		t.Fatal(err)
	}
	c.assert(agentzv1alpha1.InstallationReasonUpdateCurrent, 3, "1.1.1")
}

func TestReportsReleaseThatDoesNotStart(t *testing.T) {
	t.Parallel()
	c := newCluster(t)
	runtimeDeployment := deployment("agentz-runtime", "runtime", 0)
	c.create(runtimeDeployment)
	authorized := c.publish("1.1.0", anyOlder)
	if err := c.updater(authorized, "a").Run(t.Context()); err == nil {
		t.Fatal("a release that does not start reported success")
	}
	c.assert(agentzv1alpha1.InstallationReasonUpdateActionRequired, 2, "1.1.0")
	if err := c.updater(authorized, "b").Run(t.Context()); err != nil {
		t.Fatalf("reported the same failure again: %v", err)
	}
	c.assert(agentzv1alpha1.InstallationReasonUpdateActionRequired, 2, "1.1.0")

	runtimeDeployment.Status.AvailableReplicas = 1
	if err := c.client.Status().Update(t.Context(), runtimeDeployment); err != nil {
		t.Fatal(err)
	}
	if err := c.updater(authorized, "c").Run(t.Context()); err != nil {
		t.Fatal(err)
	}
	c.assert(agentzv1alpha1.InstallationReasonUpdateCurrent, 2, "1.1.0")
}

func TestResumesInterruptedUpdate(t *testing.T) {
	t.Parallel()
	c := newCluster(t)
	authorized := c.publish("1.1.0", anyOlder)
	c.seed(2, "1.1.0", common.StatusPendingUpgrade, "2.lost", "Preparing upgrade")
	pod := updaterPod("lost", corev1.PodRunning)
	c.create(pod)
	if err := c.updater(authorized, "a").Run(t.Context()); err != nil {
		t.Fatal(err)
	}
	c.assert("", 2, "1.1.0")
	if status := c.latest().Info.Status; status != common.StatusPendingUpgrade {
		t.Fatalf("a running update became %s", status)
	}

	if err := c.client.Delete(t.Context(), pod); err != nil {
		t.Fatal(err)
	}
	if err := c.updater(authorized, "b").Run(t.Context()); err != nil {
		t.Fatal(err)
	}
	c.assert(agentzv1alpha1.InstallationReasonUpdateCurrent, 3, "1.1.0")
	if !strings.Contains(c.latest().Manifest, `count: "7"`) {
		t.Error("resuming lost the administrator's values")
	}
}

func TestStopsAfterRepeatedInterruptions(t *testing.T) {
	t.Parallel()
	c := newCluster(t)
	authorized := c.publish("1.1.0", anyOlder)
	c.seed(2, "1.1.0", common.StatusFailed, "2.x", interrupted)
	c.seed(3, "1.1.0", common.StatusFailed, "3.y", interrupted)
	c.seed(4, "1.1.0", common.StatusPendingUpgrade, "4.z", "Preparing upgrade")
	if err := c.updater(authorized, "a").Run(t.Context()); err != nil {
		t.Fatal(err)
	}
	c.assert(agentzv1alpha1.InstallationReasonUpdateActionRequired, 4, "1.1.0")
	if c.kube.updates != 0 {
		t.Error("tried again")
	}
}

// Helm copies labels to later releases, so an administrator's upgrade carries
// the label of the last automatic one.
func TestNeverTakesOverManualUpgrade(t *testing.T) {
	t.Parallel()
	statuses := map[string]common.Status{
		"unfinished": common.StatusPendingUpgrade,
		"failed":     common.StatusFailed,
	}
	for name, status := range statuses {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := newCluster(t)
			authorized := c.publish("1.1.0", anyOlder)
			c.seed(2, "1.0.5", status, "1.old", "Preparing upgrade")
			if err := c.updater(authorized, "a").Run(t.Context()); err != nil {
				t.Fatal(err)
			}
			reason := ""
			if status == common.StatusFailed {
				reason = agentzv1alpha1.InstallationReasonUpdateActionRequired
			}
			c.assert(reason, 2, "1.0.5")
			if got := c.latest().Info.Status; got != status {
				t.Errorf("status = %s, want %s", got, status)
			}
		})
	}
}

func TestYieldsToUpgradeDuringDownload(t *testing.T) {
	t.Parallel()
	c := newCluster(t)
	authorized := c.publish("1.1.0", anyOlder)
	c.pulling = sync.OnceFunc(func() { c.seed(2, "1.2.0", common.StatusDeployed, "", "Upgrade complete") })
	if err := c.updater(authorized, "a").Run(t.Context()); err != nil {
		t.Fatal(err)
	}
	c.assert("", 2, "1.2.0")
}

// reachableHook runs after the updater's last look at the release and before
// Helm's first.
type reachableHook struct {
	*kubeClient
	run func()
}

func (h reachableHook) IsReachable() error {
	h.run()
	return h.kubeClient.IsReachable()
}

func TestYieldsToUpgradeBeforeHelmStarts(t *testing.T) {
	t.Parallel()
	for name, version := range map[string]string{"another check": "1.1.0", "administrator": "1.2.0"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := newCluster(t)
			update := c.updater(c.publish("1.1.0", anyOlder), "a")
			update.Helm.KubeClient = reachableHook{c.kube, func() {
				if err := c.updater(c.publish(version, anyOlder), "b").Run(t.Context()); err != nil {
					t.Error(err)
				}
			}}
			if err := update.Run(t.Context()); err != nil {
				t.Fatal(err)
			}
			c.assert(agentzv1alpha1.InstallationReasonUpdateCurrent, 2, version)
			if c.kube.updates != 1 {
				t.Errorf("upgraded %d times, want once", c.kube.updates)
			}
		})
	}
}

// fillHistory stores as many revisions as Helm keeps, so that the next upgrade
// deletes the oldest.
func (c *cluster) fillHistory() {
	c.t.Helper()
	for revision := 2; revision < maxHistory; revision++ {
		c.seed(revision, "1.0.0", common.StatusSuperseded, "", "Upgrade complete")
	}
	c.seed(maxHistory, "1.0.0", common.StatusDeployed, "", "Rollback to 1")
}

// pruneHook runs after Helm read the record it deletes and before it does so.
type pruneHook struct {
	typedcorev1.SecretInterface
	run func(name string) error
}

func (h pruneHook) Delete(ctx context.Context, name string, opts metav1.DeleteOptions) error {
	if err := h.run(name); err != nil {
		return err
	}
	return h.SecretInterface.Delete(ctx, name, opts)
}

type fullHistoryCase struct {
	prune    func(*cluster, string) error
	reason   string
	revision int
	version  string
}

func TestPrunesFullHistory(t *testing.T) {
	t.Parallel()
	secrets := schema.GroupResource{Resource: "secrets"}
	tests := map[string]fullHistoryCase{
		"another check deleted the same record": {func(c *cluster, name string) error {
			return c.secrets.CoreV1().Secrets(namespace).Delete(c.t.Context(), name, metav1.DeleteOptions{})
		}, agentzv1alpha1.InstallationReasonUpdateCurrent, maxHistory + 1, "1.1.0"},
		"refused": {func(_ *cluster, name string) error {
			return apierrors.NewForbidden(secrets, name, errors.New("no access"))
		}, agentzv1alpha1.InstallationReasonUpdateActionRequired, maxHistory, "1.0.0"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := newCluster(t)
			c.fillHistory()
			update := c.updater(c.publish("1.1.0", anyOlder), "a")
			update.Helm.Releases.Driver = driver.NewSecrets(pruneHook{
				c.secrets.CoreV1().Secrets(namespace), func(name string) error { return tc.prune(c, name) },
			})
			err := update.Run(t.Context())
			failed := tc.reason == agentzv1alpha1.InstallationReasonUpdateActionRequired
			if (err != nil) != failed {
				t.Errorf("Run() = %v, want failure %t", err, failed)
			}
			c.assert(tc.reason, tc.revision, tc.version)
		})
	}
}

func TestDuplicateChecksInstallOnce(t *testing.T) {
	t.Parallel()
	t.Run("short history", func(t *testing.T) {
		t.Parallel()
		installOnce(t, newCluster(t))
	})
	t.Run("full history", func(t *testing.T) {
		t.Parallel()
		c := newCluster(t)
		c.fillHistory()
		installOnce(t, c)
	})
}

func installOnce(t *testing.T, c *cluster) {
	t.Helper()
	installed := c.latest().Version
	authorized := c.publish("1.1.0", anyOlder)
	// Every check decides before any of them upgrades.
	var ready sync.WaitGroup
	const checks = 4
	ready.Add(checks)
	var checking sync.WaitGroup
	for i := range checks {
		pod := string(rune('a' + i))
		c.create(updaterPod(types.UID(pod), corev1.PodRunning))
		update := c.updater(authorized, pod)
		chart, err := update.pull(authorized[strings.Index(authorized, "@")+1:])
		if err != nil {
			t.Fatal(err)
		}
		checking.Go(func() {
			ready.Done()
			ready.Wait()
			if _, err := update.upgrade(t.Context(), chart, installed); err != nil {
				t.Errorf("check %s: %v", pod, err)
			}
		})
	}
	checking.Wait()
	last := c.latest()
	if last.Version != installed+1 || last.Info.Status != common.StatusDeployed || c.kube.updates != 1 {
		t.Errorf("revision %d is %s after %d upgrades, want one", last.Version, last.Info.Status, c.kube.updates)
	}
}
