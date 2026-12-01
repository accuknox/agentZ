//go:build kind

// The kind suite runs gateway-compiled batches against real Argo Workflows,
// Kueue and the AgentZ artifact plugin, installed as the self-hosting guide
// installs them next to a running AgentZ gateway (ServiceAccount
// agentz-system/agentz-gateway) and its S3-compatible bucket. It is opt-in:
//
//	KUBECONFIG=... AGENTZ_GATEWAY_AUDIENCE=... go test -tags kind -run TestKind -timeout 20m ./internal/gateway/steps/
//
// It creates and deletes its own namespace, ClusterQueue, LocalQueues and
// the WorkflowRuns owning its batches.
package steps

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	wfv1 "github.com/argoproj/argo-workflows/v4/pkg/apis/workflow/v1alpha1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/config"
	kueue "sigs.k8s.io/kueue/apis/kueue/v1beta2"
	visibility "sigs.k8s.io/kueue/apis/visibility/v1beta2"
	visibilityclient "sigs.k8s.io/kueue/client-go/clientset/versioned/typed/visibility/v1beta2"

	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

type kindCluster struct {
	client.Client
	queues visibilityclient.VisibilityV1beta2Interface
	ns     string
	runs   map[string]*agentzv1alpha1.WorkflowRun
}

// TestKind holds one script pod of quota with a long step, then queues a
// second Agent's step and a step whose deadline is shorter than its queue
// wait. Kueue gates the queued pods, admits the idle Agent first, and the
// short-deadline step fails once after running, never retried.
func TestKind(t *testing.T) {
	c := newKindCluster(t)
	busy := c.submit(t, "alpha", "hold", script("hold", "collect"), "sleep 70", 150)
	c.waitFor(t, "hold running", func(s gatewayapi.GetStepsResponse) bool {
		return step(s, busy, "hold").Status == gatewayapi.StepStatusRunning
	})

	late := c.submit(t, "alpha", "late", script("sleepy", "collect"), "echo started; sleep 60", 10)
	idle := c.submit(t, "beta", "idle", script("quick", "collect"), "echo quick", 60)
	queued := c.waitFor(t, "gated with positions", func(s gatewayapi.GetStepsResponse) bool {
		return step(s, late, "sleepy").QueuePosition != nil && step(s, idle, "quick").QueuePosition != nil
	})
	for _, id := range []string{late + ".sleepy", idle + ".quick"} {
		s := find(queued, id)
		if s.Status != gatewayapi.StepStatusQueued || *s.Reason != "waiting for quota" {
			t.Fatalf("%s = %+v, want queued for quota", id, s)
		}
	}
	gated := c.pods(t, idle)
	if len(gated) != 1 || !slices.ContainsFunc(gated[0].Spec.SchedulingGates, func(g corev1.PodSchedulingGate) bool { return g.Name == admissionGate }) {
		t.Fatalf("queued step pod is not gated by Kueue: %+v", gated)
	}

	done := c.waitFor(t, "every step finished", func(s gatewayapi.GetStepsResponse) bool {
		return !slices.ContainsFunc(s.Steps, func(step gatewayapi.RunStep) bool {
			return step.Status == gatewayapi.StepStatusQueued || step.Status == gatewayapi.StepStatusRunning
		})
	})
	quick, sleepy := find(done, idle+".quick"), find(done, late+".sleepy")
	if quick.StartedAt == nil || sleepy.StartedAt == nil || sleepy.CompletedAt == nil {
		t.Fatalf("finished steps without timings: quick %+v, sleepy %+v", quick, sleepy)
	}
	if quick.Status != gatewayapi.StepStatusSucceeded || quick.ExitCode == nil || *quick.ExitCode != 0 {
		t.Fatalf("quick = %s", show(quick))
	}
	if !quick.StartedAt.Before(*sleepy.StartedAt) {
		t.Fatalf("Kueue admitted the busy Agent first: quick started %s, sleepy %s", quick.StartedAt, sleepy.StartedAt)
	}
	if sleepy.Status != gatewayapi.StepStatusFailed || !strings.Contains(*sleepy.Reason, "deadline") {
		t.Fatalf("sleepy = %+v, want failed on its deadline", sleepy)
	}
	queuedFor := sleepy.StartedAt.Sub(sleepy.CreatedAt)
	ran := sleepy.CompletedAt.Sub(*sleepy.StartedAt)
	if queuedFor < 20*time.Second || ran < 10*time.Second || ran > 40*time.Second {
		t.Fatalf("sleepy queued %s and ran %s; the deadline must count running time only", queuedFor, ran)
	}
	if pods := c.pods(t, late); len(pods) != 1 {
		t.Fatalf("sleepy ran in %d pods, want exactly one: steps never retry", len(pods))
	}
	t.Logf("sleepy queued %s, ran %s: %s", queuedFor.Round(time.Second), ran.Round(time.Second), *sleepy.Reason)
}

// TestKindFiles moves a step's file, directory, log and result through the
// artifact plugin, the gateway and the bucket into a later batch's step.
func TestKindFiles(t *testing.T) {
	c := newKindCluster(t)
	produce := c.submit(t, "alpha", "produce", withFiles(script("produce", "collect"), nil,
		gatewayapi.StepOutput{Name: "report", Type: gatewayapi.StepOutputTypeFile},
		gatewayapi.StepOutput{Name: "tree", Type: gatewayapi.StepOutputTypeDirectory}),
		`echo produced; echo hello > $AGENTZ_OUTPUTS/report; mkdir -p $AGENTZ_OUTPUTS/tree/a; echo deep > $AGENTZ_OUTPUTS/tree/a/b; echo '{"n":2}' > $AGENTZ_RESULT`, 120)
	finished := func(batch, name string) func(gatewayapi.GetStepsResponse) bool {
		return func(s gatewayapi.GetStepsResponse) bool {
			status := step(s, batch, name).Status
			return status == gatewayapi.StepStatusSucceeded || status == gatewayapi.StepStatusFailed
		}
	}
	made := step(c.waitFor(t, "produce finished", finished(produce, "produce")), produce, "produce")
	if made.Status != gatewayapi.StepStatusSucceeded || made.Result == nil || *made.Result != `{"n":2}` || len(made.Outputs) != 2 {
		t.Fatalf("produce = %s", show(made))
	}

	id := made.Id
	consume := c.submit(t, "alpha", "consume", withFiles(script("consume", "collect"), []gatewayapi.StepInput{
		{Name: "report", From: gatewayapi.ArtifactRef{StepId: &id, Output: new("report")}},
		{Name: "tree", From: gatewayapi.ArtifactRef{StepId: &id, Output: new("tree")}},
		{Name: "log", From: gatewayapi.ArtifactRef{StepId: &id, Log: new(true)}},
	}), `set -e; ls -R $AGENTZ_INPUTS; test "$(cat $AGENTZ_INPUTS/report)" = hello; test "$(cat $AGENTZ_INPUTS/tree/a/b)" = deep; grep -q produced $AGENTZ_INPUTS/log; echo '{"ok":true}' > $AGENTZ_RESULT`, 120)
	used := step(c.waitFor(t, "consume finished", finished(consume, "consume")), consume, "consume")
	if used.Status != gatewayapi.StepStatusSucceeded || used.Result == nil || *used.Result != `{"ok":true}` {
		t.Fatalf("consume = %s", show(used))
	}
}

// TestKindCancel cancels a batch with one running and two gated steps the way
// the gateway and manager do: persist the intent and stop the Workflow, then
// sweep its pods. No gated pod ever starts, and every step reads Canceled
// once no pod or Kueue workload of the batch remains.
func TestKindCancel(t *testing.T) {
	c := newKindCluster(t)
	b := Batch{Key: "cancel", Rationale: "cancel"}
	for _, name := range []string{"one", "two", "three"} {
		b.Steps = append(b.Steps, Step{Name: name, Node: "collect", Kind: gatewayapi.Script, Timeout: 600,
			Script: gatewayapi.StepScript{Interpreter: "sh", Source: "sleep 300"}})
	}
	wf := Compile(c.runs["alpha"], b, agentTemplate(c.ns, "alpha").GetTemplateByName(agentzv1alpha1.StepTemplateScript), os.Getenv("AGENTZ_GATEWAY_AUDIENCE"))
	orphan(wf)
	c.create(t, wf)
	c.waitFor(t, "one running, two gated", func(s gatewayapi.GetStepsResponse) bool {
		running, queued := 0, 0
		for _, step := range s.Steps {
			switch {
			case step.Status == gatewayapi.StepStatusRunning:
				running++
			case step.QueuePosition != nil:
				queued++
			}
		}
		return running == 1 && queued == 2
	})
	var gated []types.UID
	for _, pod := range c.pods(t, wf.Name) {
		if len(pod.Spec.SchedulingGates) > 0 {
			gated = append(gated, pod.UID)
		}
	}

	if err := Cancel(t.Context(), c.Client, wf); err != nil {
		t.Fatal(err)
	}
	if err := c.DeleteAllOf(t.Context(), &corev1.Pod{}, client.InNamespace(c.ns), client.MatchingLabels{WorkflowLabel: wf.Name}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Minute)
	for {
		pods := c.pods(t, wf.Name)
		for _, pod := range pods {
			if slices.Contains(gated, pod.UID) && pod.Spec.NodeName != "" {
				t.Fatalf("gated pod %s started after the cancellation", pod.Name)
			}
		}
		workloads := &kueue.WorkloadList{}
		if err := c.List(t.Context(), workloads, client.InNamespace(c.ns)); err != nil {
			t.Fatal(err)
		}
		if err := c.Get(t.Context(), client.ObjectKeyFromObject(wf), wf); err != nil {
			t.Fatal(err)
		}
		if len(pods) == 0 && len(workloads.Items) == 0 && wf.Status.Phase.Completed() {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("cancelled batch kept %d pods and %d workloads, phase %s", len(pods), len(workloads.Items), wf.Status.Phase)
		}
		time.Sleep(time.Second)
	}
	for _, step := range c.status(t).Steps {
		if step.Status != gatewayapi.StepStatusCanceled {
			t.Fatalf("%s = %s", step.Id, show(step))
		}
	}
}

// orphan detaches a batch from its WorkflowRun, which does not exist here:
// cleanup deletes the namespace instead, and an AgentZ manager in the cluster
// leaves the batch alone instead of cancelling it.
func orphan(wf *wfv1.Workflow) {
	wf.OwnerReferences = nil
	delete(wf.Labels, agentzv1alpha1.WorkflowRunUIDLabel)
}

func newKindCluster(t *testing.T) kindCluster {
	t.Helper()
	cfg, err := config.GetConfig()
	if err != nil {
		t.Fatal(err)
	}
	scheme := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{corev1.AddToScheme, rbacv1.AddToScheme, wfv1.AddToScheme, kueue.AddToScheme, agentzv1alpha1.AddToScheme} {
		utilruntime.Must(add(scheme))
	}
	k8s, err := client.New(cfg, client.Options{Scheme: scheme})
	if err != nil {
		t.Fatal(err)
	}
	queues, err := visibilityclient.NewForConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	c := kindCluster{Client: k8s, queues: queues, ns: fmt.Sprintf("agentz-kind-%d", time.Now().Unix()), runs: map[string]*agentzv1alpha1.WorkflowRun{}}
	ctx := t.Context()
	c.create(t, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: c.ns, Labels: map[string]string{
		agentzv1alpha1.WorkspaceNameLabel:        c.ns,
		agentzv1alpha1.TenantOrganizationIDLabel: c.ns,
	}}})
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("kept namespace %s for inspection", c.ns)
			return
		}
		ctx := context.Background()
		_ = k8s.Delete(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: c.ns}})
		_ = k8s.Delete(ctx, &kueue.ClusterQueue{ObjectMeta: metav1.ObjectMeta{Name: c.ns}})
	})

	for _, kind := range []string{"", agentzv1alpha1.StepKindScript} {
		flavor := &kueue.ResourceFlavor{ObjectMeta: metav1.ObjectMeta{Name: "agentz-step"}}
		if kind != "" {
			flavor.Name = "agentz-" + kind
			flavor.Spec.NodeTaints = []corev1.Taint{{Key: agentzv1alpha1.StepKindTaintKey, Value: kind, Effect: corev1.TaintEffectNoSchedule}}
		}
		if err := k8s.Create(ctx, flavor); err != nil && !strings.Contains(err.Error(), "already exists") {
			t.Fatal(err)
		}
	}
	c.create(t, &kueue.ClusterQueue{
		ObjectMeta: metav1.ObjectMeta{Name: c.ns},
		Spec: kueue.ClusterQueueSpec{
			NamespaceSelector: &metav1.LabelSelector{MatchLabels: map[string]string{agentzv1alpha1.TenantOrganizationIDLabel: c.ns}},
			ResourceGroups: []kueue.ResourceGroup{
				{
					CoveredResources: []corev1.ResourceName{corev1.ResourceCPU, corev1.ResourceMemory},
					Flavors: []kueue.FlavorQuotas{{Name: "agentz-step", Resources: []kueue.ResourceQuota{
						{Name: corev1.ResourceCPU, NominalQuota: resource.MustParse("4")},
						{Name: corev1.ResourceMemory, NominalQuota: resource.MustParse("4Gi")},
					}}},
				},
				{
					CoveredResources: []corev1.ResourceName{corev1.ResourcePods},
					Flavors: []kueue.FlavorQuotas{{Name: "agentz-script", Resources: []kueue.ResourceQuota{
						{Name: corev1.ResourcePods, NominalQuota: resource.MustParse("1")},
					}}},
				},
			},
			AdmissionScope: &kueue.AdmissionScope{AdmissionMode: kueue.UsageBasedAdmissionFairSharing},
		},
	})

	executor := agentzv1alpha1.StepExecutorServiceAccount
	c.create(t, &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: executor, Namespace: c.ns}})
	c.create(t, &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: executor + ".service-account-token", Namespace: c.ns, Annotations: map[string]string{corev1.ServiceAccountNameKey: executor}},
		Type:       corev1.SecretTypeServiceAccountToken,
	})
	for token := (&corev1.Secret{}); len(token.Data[corev1.ServiceAccountTokenKey]) == 0; time.Sleep(time.Second) {
		if err := k8s.Get(ctx, client.ObjectKey{Namespace: c.ns, Name: executor + ".service-account-token"}, token); err != nil {
			t.Fatal(err)
		}
	}
	c.create(t, &rbacv1.Role{
		ObjectMeta: metav1.ObjectMeta{Name: executor, Namespace: c.ns},
		Rules:      []rbacv1.PolicyRule{{APIGroups: []string{"argoproj.io"}, Resources: []string{"workflowtaskresults"}, Verbs: []string{"create", "patch"}}},
	})
	c.create(t, &rbacv1.RoleBinding{
		ObjectMeta: metav1.ObjectMeta{Name: executor, Namespace: c.ns},
		RoleRef:    rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "Role", Name: executor},
		Subjects:   []rbacv1.Subject{{Kind: rbacv1.ServiceAccountKind, Name: executor, Namespace: c.ns}},
	})
	// What the manager grants the gateway in a Workspace to authorize step
	// pods' file transfers.
	c.create(t, &rbacv1.Role{
		ObjectMeta: metav1.ObjectMeta{Name: "agentz-gateway", Namespace: c.ns},
		Rules: []rbacv1.PolicyRule{
			{APIGroups: []string{""}, Resources: []string{"pods"}, Verbs: []string{"get"}},
			{APIGroups: []string{"argoproj.io"}, Resources: []string{"workflows"}, Verbs: []string{"get"}},
		},
	})
	c.create(t, &rbacv1.RoleBinding{
		ObjectMeta: metav1.ObjectMeta{Name: "agentz-gateway", Namespace: c.ns},
		RoleRef:    rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "Role", Name: "agentz-gateway"},
		Subjects:   []rbacv1.Subject{{Kind: rbacv1.ServiceAccountKind, Name: "agentz-gateway", Namespace: "agentz-system"}},
	})
	for _, agent := range []string{"alpha", "beta"} {
		c.create(t, &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: agent + agentzv1alpha1.StepWorkerSuffix, Namespace: c.ns}})
		run := &agentzv1alpha1.WorkflowRun{
			ObjectMeta: metav1.ObjectMeta{Name: "run-" + agent, Namespace: c.ns},
			Spec: agentzv1alpha1.WorkflowRunSpec{AgentName: agent, WorkflowName: "kind", Definition: &apiextensionsv1.JSON{
				Raw: []byte(`{"agent_name":"` + agent + `","workflow_name":"kind","nodes":[{"name":"collect","instruction":"collect"}],"edges":[]}`),
			}},
		}
		c.create(t, run)
		c.runs[agent] = run
		c.create(t, &kueue.LocalQueue{
			ObjectMeta: metav1.ObjectMeta{Name: agent, Namespace: c.ns},
			Spec:       kueue.LocalQueueSpec{ClusterQueue: kueue.ClusterQueueReference(c.ns)},
		})
		c.create(t, agentTemplate(c.ns, agent))
	}
	return c
}

// agentTemplate mirrors the Agent controller's script template on a stock image.
func agentTemplate(ns, agent string) *wfv1.WorkflowTemplate {
	env := []corev1.EnvVar{
		{Name: "AGENTZ_INPUTS", Value: agentzv1alpha1.StepInputsDir},
		{Name: "AGENTZ_OUTPUTS", Value: agentzv1alpha1.StepOutputsDir},
		{Name: "AGENTZ_RESULT", Value: agentzv1alpha1.StepResultFile},
	}
	param := func(name string) string { return "{{inputs.parameters." + name + "}}" }
	timeout := intstr.FromString(param(agentzv1alpha1.StepParamTimeout))
	inputs := make([]wfv1.Parameter, 0, 5)
	for _, name := range []string{agentzv1alpha1.StepParamName, agentzv1alpha1.StepParamNode, agentzv1alpha1.StepParamInterpreter, agentzv1alpha1.StepParamSource, agentzv1alpha1.StepParamTimeout} {
		inputs = append(inputs, wfv1.Parameter{Name: name})
	}
	return &wfv1.WorkflowTemplate{
		ObjectMeta: metav1.ObjectMeta{
			Name: agent + agentzv1alpha1.StepTemplateSuffix, Namespace: ns,
			Labels: map[string]string{agentzv1alpha1.ArgoInstanceIDLabel: agentzv1alpha1.ArgoInstanceID},
		},
		Spec: wfv1.WorkflowSpec{Templates: []wfv1.Template{{
			Name:   agentzv1alpha1.StepTemplateScript,
			Inputs: wfv1.Inputs{Parameters: inputs},
			Metadata: wfv1.Metadata{Labels: map[string]string{
				agentzv1alpha1.StepLabel:        param(agentzv1alpha1.StepParamName),
				agentzv1alpha1.StepKindTaintKey: agentzv1alpha1.StepKindScript,
			}},
			Volumes:               []corev1.Volume{{Name: "outputs", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}}},
			Tolerations:           []corev1.Toleration{{Key: agentzv1alpha1.StepKindTaintKey, Operator: corev1.TolerationOpEqual, Value: agentzv1alpha1.StepKindScript, Effect: corev1.TaintEffectNoSchedule}},
			ActiveDeadlineSeconds: &timeout,
			Script: &wfv1.ScriptTemplate{
				Source: param(agentzv1alpha1.StepParamSource),
				Container: corev1.Container{
					Image:        "busybox:1.37",
					Command:      []string{param(agentzv1alpha1.StepParamInterpreter)},
					Env:          env,
					VolumeMounts: []corev1.VolumeMount{{Name: "outputs", MountPath: agentzv1alpha1.StepOutputsDir}},
					Resources: corev1.ResourceRequirements{Requests: corev1.ResourceList{
						corev1.ResourceCPU:    resource.MustParse("250m"),
						corev1.ResourceMemory: resource.MustParse("64Mi"),
					}},
				},
			},
		}}},
	}
}

func (c kindCluster) create(t *testing.T, obj client.Object) {
	t.Helper()
	if err := c.Create(t.Context(), obj); err != nil {
		t.Fatalf("create %T %s: %v", obj, obj.GetName(), err)
	}
}

// submit compiles a one-step batch for agent exactly as the gateway does.
func (c kindCluster) submit(t *testing.T, agent, key string, step gatewayapi.StepDefinition, source string, timeout int) string {
	t.Helper()
	step.Script = &gatewayapi.StepScript{Interpreter: "sh", Source: source}
	step.TimeoutSeconds = &timeout
	earlier := &wfv1.WorkflowList{}
	if err := c.List(t.Context(), earlier, client.InNamespace(c.ns)); err != nil {
		t.Fatal(err)
	}
	req := request(step)
	req.BatchKey, req.Rationale = key, key
	b, errs := Resolve(req, []string{"collect"}, earlier.Items)
	if len(errs) > 0 {
		t.Fatal(errs)
	}
	wf := Compile(c.runs[agent], b, agentTemplate(c.ns, agent).GetTemplateByName(agentzv1alpha1.StepTemplateScript), os.Getenv("AGENTZ_GATEWAY_AUDIENCE"))
	c.create(t, wf)
	return wf.Name
}

func (c kindCluster) pods(t *testing.T, batch string) []corev1.Pod {
	t.Helper()
	pods := &corev1.PodList{}
	if err := c.List(t.Context(), pods, client.InNamespace(c.ns), client.MatchingLabels{"workflows.argoproj.io/workflow": batch}); err != nil {
		t.Fatal(err)
	}
	return pods.Items
}

// status reads every batch as get_steps does.
func (c kindCluster) status(t *testing.T) gatewayapi.GetStepsResponse {
	t.Helper()
	ctx := t.Context()
	wfs := &wfv1.WorkflowList{}
	pods := &corev1.PodList{}
	if err := c.List(ctx, wfs, client.InNamespace(c.ns)); err != nil {
		t.Fatal(err)
	}
	if err := c.List(ctx, pods, client.InNamespace(c.ns)); err != nil {
		t.Fatal(err)
	}
	var pending []visibility.PendingWorkload
	for _, agent := range []string{"alpha", "beta"} {
		summary, err := c.queues.LocalQueues(c.ns).GetPendingWorkloadsSummary(ctx, agent, metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		pending = append(pending, summary.Items...)
	}
	return Status(wfs.Items, pods.Items, pending)
}

func (c kindCluster) waitFor(t *testing.T, what string, done func(gatewayapi.GetStepsResponse) bool) gatewayapi.GetStepsResponse {
	t.Helper()
	deadline := time.Now().Add(5 * time.Minute)
	for {
		s := c.status(t)
		if done(s) {
			return s
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s: %+v", what, s.Steps)
		}
		time.Sleep(2 * time.Second)
	}
}

func step(s gatewayapi.GetStepsResponse, batch, name string) gatewayapi.RunStep {
	return find(s, batch+"."+name)
}

func show(step gatewayapi.RunStep) string {
	raw, _ := json.Marshal(step)
	return string(raw)
}

func find(s gatewayapi.GetStepsResponse, id string) gatewayapi.RunStep {
	for _, step := range s.Steps {
		if step.Id == id {
			return step
		}
	}
	return gatewayapi.RunStep{}
}
