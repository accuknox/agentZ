package gateway

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	wfv1 "github.com/argoproj/argo-workflows/v4/pkg/apis/workflow/v1alpha1"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/getkin/kin-openapi/openapi3filter"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	nethttpmiddleware "github.com/oapi-codegen/nethttp-middleware"
	corev1 "k8s.io/api/core/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	kueue "sigs.k8s.io/kueue/apis/kueue/v1beta2"

	"github.com/accuknox/agentz/internal/controller/workflowrun"
	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/skill"
	"github.com/accuknox/agentz/internal/steps"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

const stepsURL = "/api/agent/helper/steps/workflow/triage-1"
const uploadDigest = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
const workflowURL = "/api/workflow/helper/triage/run/triage-1/"

type stepsGateway struct {
	k8s    ctrlclient.WithWatch
	svc    *Service
	router http.Handler
	// caller makes every request. session is the OpenCode session the
	// Agent's calls come from.
	caller  *requestAuth
	session string
}

const runSession = "ses_run"

// newStepsGateway serves the orchestration routes for the run triage-1 of
// the Agent helper, which has its step template, signing file URLs for a
// bucket that is never contacted.
func newStepsGateway(t *testing.T, caller requestAuth, objects ...ctrlclient.Object) stepsGateway {
	t.Helper()
	return stepsGatewayIn(t, testWorkspaceNS, caller, objects...)
}

func stepsGatewayIn(t *testing.T, namespaceName string, caller requestAuth, objects ...ctrlclient.Object) stepsGateway {
	t.Helper()
	scheme := runtime.NewScheme()
	builders := []func(*runtime.Scheme) error{
		corev1.AddToScheme,
		agentzv1alpha1.AddToScheme,
		wfv1.AddToScheme,
		kueue.AddToScheme,
	}
	for _, add := range builders {
		if err := add(scheme); err != nil {
			t.Fatal(err)
		}
	}
	run := &agentzv1alpha1.WorkflowRun{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "triage-1",
			Namespace: namespaceName,
			UID:       "run-uid",
		},
		Spec: agentzv1alpha1.WorkflowRunSpec{
			AgentName:    "helper",
			WorkflowName: "triage",
			Definition: apiextensionsv1.JSON{
				Raw: []byte(`{"nodes":[{"name":"collect"},{"name":"report"}],"edges":[]}`),
			},
		},
		Status: agentzv1alpha1.WorkflowRunStatus{
			Phase:     agentzv1alpha1.WorkflowRunPhaseRunning,
			SessionID: runSession,
		},
	}
	template := &wfv1.WorkflowTemplate{
		ObjectMeta: metav1.ObjectMeta{Name: "helper-steps", Namespace: namespaceName},
		Spec: wfv1.WorkflowSpec{
			Templates: []wfv1.Template{
				{
					Name: string(agentzv1alpha1.StepKindScript),
					Metadata: wfv1.Metadata{
						Labels: map[string]string{
							agentzv1alpha1.StepKindTaintKey: string(agentzv1alpha1.StepKindScript),
						},
					},
					Script: &wfv1.ScriptTemplate{
						Container: corev1.Container{
							Image: "agent:v2",
							Resources: corev1.ResourceRequirements{
								Requests: corev1.ResourceList{
									corev1.ResourceCPU:    resource.MustParse("250m"),
									corev1.ResourceMemory: resource.MustParse("256Mi"),
								},
							},
						},
					},
				},
				{
					Name: string(agentzv1alpha1.StepKindSubagent),
					Metadata: wfv1.Metadata{
						Labels: map[string]string{
							agentzv1alpha1.StepKindTaintKey: string(agentzv1alpha1.StepKindSubagent),
						},
					},
					Inputs: wfv1.Inputs{
						Parameters: []wfv1.Parameter{{
							Name:    agentzv1alpha1.StepParamModel,
							Default: wfv1.AnyStringPtr("pool/default"),
							Enum:    []wfv1.AnyString{"pool/default"},
						}},
					},
					Script: &wfv1.ScriptTemplate{Container: corev1.Container{Image: "agent:v2"}},
				},
			},
		},
	}
	namespace := &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			Name:   namespaceName,
			Labels: map[string]string{agentzv1alpha1.TenantOrganizationIDLabel: testOrgNamespace},
		},
	}
	scope := steps.WorkflowOwner(run)
	scope.UID = "steps-" + run.UID
	k8s := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(append(objects, run, scope, template, namespace)...).
		WithStatusSubresource(&agentzv1alpha1.WorkflowRun{}, &agentzv1alpha1.StepRun{}).
		WithIndex(&kueue.Workload{}, workflowrun.WorkloadByBatchIndex, workflowrun.WorkloadBatch).
		WithInterceptorFuncs(interceptor.Funcs{
			Create: func(ctx context.Context, c ctrlclient.WithWatch, obj ctrlclient.Object, opts ...ctrlclient.CreateOption) error {
				if obj.GetUID() == "" {
					obj.SetUID(types.UID(uuid.NewString()))
				}
				return c.Create(ctx, obj, opts...)
			},
		}).
		Build()
	spec, err := gatewayapi.GetSwagger()
	if err != nil {
		t.Fatal(err)
	}
	files := s3.New(s3.Options{
		Region:       "us-east-1",
		BaseEndpoint: new("http://bucket.test"),
		UsePathStyle: true,
		Credentials:  credentials.NewStaticCredentialsProvider("key", "secret", ""),
	})
	svc := &Service{
		kube: kubeClients{client: k8s, cache: k8s, live: k8s},
		storage: objectStorage{
			files:      newMemFiles(),
			fileSigner: s3.NewPresignClient(files),
		},
		cfg: Config{
			InternalK8sTokenAudience: "gateway-aud",
			SkillStore:               skill.Config{Bucket: "agentz"},
		},
	}
	g := stepsGateway{k8s: k8s, svc: svc, caller: &caller, session: runSession}
	router := chi.NewRouter()
	router.Use(nethttpmiddleware.OapiRequestValidatorWithOptions(spec, &nethttpmiddleware.Options{
		Options: openapi3filter.Options{
			AuthenticationFunc: openapi3filter.NoopAuthenticationFunc,
		},
		DoNotValidateServers: true,
	}))
	gatewayapi.HandlerWithOptions(svc, gatewayapi.ChiServerOptions{
		BaseRouter: router,
		Middlewares: []gatewayapi.MiddlewareFunc{func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				auth := *g.caller
				auth.authority = svc.streams.authority.Load()
				ctx := context.WithValue(r.Context(), gatewayLockKey{}, gatewaydb.New(readinessLocks{}))
				next.ServeHTTP(w, r.WithContext(context.WithValue(ctx, authContextKey{}, auth)))
			})
		}},
	})
	g.router = router
	return g
}

func (g stepsGateway) do(t *testing.T, method, path, body string) (int, string) {
	t.Helper()
	url := stepsURL
	switch {
	case path == "status" || strings.HasPrefix(path, "nodes/"):
		url = workflowURL + path
	case path == "steps" || strings.HasPrefix(path, "steps?"):
		url += strings.TrimPrefix(path, "steps")
	default:
		url += "/" + path
	}
	req := httptest.NewRequest(method, url, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if g.session != "" {
		req.Header.Set("X-AgentZ-Session-ID", g.session)
	}
	res := httptest.NewRecorder()
	g.router.ServeHTTP(res, req)
	return res.Code, res.Body.String()
}

var helperAgent = requestAuth{
	actorType:       requestActorSystem,
	actorName:       "helper",
	tenantNamespace: testWorkspaceNS,
}

// helperUser is a person who may use the Agent. An API key authorizes them
// without a database.
var helperUser = requestAuth{
	actorType:       requestActorUser,
	apiKeyID:        "key",
	tenantNamespace: testWorkspaceNS,
}

func helperQueue() *kueue.LocalQueue {
	return &kueue.LocalQueue{
		ObjectMeta: metav1.ObjectMeta{Name: "helper", Namespace: testWorkspaceNS},
		Spec:       kueue.LocalQueueSpec{ClusterQueue: "acme"},
	}
}

func tenantQueue(cpu string) *kueue.ClusterQueue {
	compute := []kueue.ResourceQuota{
		{Name: corev1.ResourceCPU, NominalQuota: resource.MustParse(cpu)},
		{Name: corev1.ResourceMemory, NominalQuota: resource.MustParse("4Gi")},
	}
	pods := []kueue.ResourceQuota{{Name: corev1.ResourcePods, NominalQuota: resource.MustParse("2")}}
	groups := []kueue.ResourceGroup{
		{Flavors: []kueue.FlavorQuotas{{Name: "agentz-step", Resources: compute}}},
		{Flavors: []kueue.FlavorQuotas{{Name: "agentz-script", Resources: pods}}},
	}
	return &kueue.ClusterQueue{
		ObjectMeta: metav1.ObjectMeta{Name: "acme"},
		Spec:       kueue.ClusterQueueSpec{ResourceGroups: groups},
	}
}

const threeSteps = `{"batch_key":"fetch","rationale":"fetch sources","steps":[
	{"name":"a","node_name":"collect","kind":"script","script":{"interpreter":"bash","source":"echo a"},"timeout_seconds":30},
	{"name":"b","node_name":"collect","kind":"script","script":{"interpreter":"bash","source":"echo b"},"timeout_seconds":30},
	{"name":"c","node_name":"report","kind":"script","script":{"interpreter":"bash","source":"echo c"},"depends_on":["a","b"],"timeout_seconds":30}]}`

const subagentStep = `{"batch_key":"think","rationale":"delegate","steps":[
	{"name":"s","node_name":"collect","kind":"subagent","subagent":{"prompt":"summarise"},"timeout_seconds":600}]}`

// TestSubmitStepsIsIdempotent answers a resubmitted batch key with the first
// receipt and refuses different steps under it.
func TestSubmitStepsIsIdempotent(t *testing.T) {
	t.Parallel()
	g := newStepsGateway(t, helperAgent, helperQueue(), tenantQueue("4"))

	code, first := g.do(t, http.MethodPost, "batches", threeSteps)
	if code != http.StatusOK {
		t.Fatalf("submit = %d %s", code, first)
	}
	var submitted gatewayapi.SubmitStepsResponse
	if err := json.Unmarshal([]byte(first), &submitted); err != nil {
		t.Fatal(err)
	}
	if len(submitted.Steps) != 3 || submitted.Steps[2].Id != submitted.Steps[0].BatchId+".c" {
		t.Fatalf("submitted = %+v", submitted)
	}

	reworded := strings.Replace(threeSteps, "fetch sources", "gather sources", 1)
	code, again := g.do(t, http.MethodPost, "batches", reworded)
	if code != http.StatusOK || again != first {
		t.Fatalf("resubmit = %d %s, want the first response %s", code, again, first)
	}
	changed := strings.Replace(threeSteps, "echo c", "echo changed", 1)
	code, body := g.do(t, http.MethodPost, "batches", changed)
	if code != http.StatusConflict || !strings.Contains(body, "batch_key_conflict") {
		t.Fatalf("conflicting resubmit = %d %s", code, body)
	}

	code, body = g.do(t, http.MethodGet, "steps?step_id="+submitted.Steps[0].BatchId+".c", "")
	var status gatewayapi.GetStepsResponse
	err := json.Unmarshal([]byte(body), &status)
	if code != http.StatusOK || err != nil {
		t.Fatalf("get_steps = %d %s", code, body)
	}
	if len(status.Batches) != 1 || len(status.Steps) != 1 {
		t.Fatalf("get_steps = %s", body)
	}
	step := status.Steps[0]
	if step.Status != gatewayapi.StepStatusQueued || *step.Reason != "Waiting for a, b" {
		t.Fatalf("get_steps = %s", body)
	}
}

// TestSubmitStepsReleasesRegisteredBatches interrupts a submission before its
// release. A replay registers and releases the same Workflow, and a run that
// ended meanwhile never starts it.
func TestSubmitStepsReleasesRegisteredBatches(t *testing.T) {
	t.Parallel()
	for _, ended := range []bool{false, true} {
		t.Run(fmt.Sprintf("ended=%v", ended), func(t *testing.T) {
			t.Parallel()
			g := newStepsGateway(t, helperAgent, helperQueue(), tenantQueue("4"))
			drop := true
			g.svc.kube.client = interceptor.NewClient(g.k8s, interceptor.Funcs{
				SubResourcePatch: func(ctx context.Context, c ctrlclient.Client, sub string, obj ctrlclient.Object, patch ctrlclient.Patch, opts ...ctrlclient.SubResourcePatchOption) error {
					if _, run := obj.(*agentzv1alpha1.WorkflowRun); run && drop {
						return errors.New("gateway lost the API server")
					}
					return c.SubResource(sub).Patch(ctx, obj, patch, opts...)
				},
			})
			code, body := g.do(t, http.MethodPost, "batches", threeSteps)
			if code < http.StatusInternalServerError {
				t.Fatalf("submit without registration = %d %s", code, body)
			}
			var batches wfv1.WorkflowList
			if err := g.k8s.List(t.Context(), &batches); err != nil || len(batches.Items) != 1 {
				t.Fatalf("batches = %d %v", len(batches.Items), err)
			}
			if !steps.Held(&batches.Items[0]) {
				t.Fatal("an unregistered batch was released")
			}
			drop = false
			if ended {
				run := g.run(t)
				run.Status.Phase = agentzv1alpha1.WorkflowRunPhaseCanceled
				if err := g.k8s.Status().Update(t.Context(), run); err != nil {
					t.Fatal(err)
				}
			}
			code, body = g.do(t, http.MethodPost, "batches", threeSteps)
			if err := g.k8s.List(t.Context(), &batches); err != nil || len(batches.Items) != 1 {
				t.Fatalf("batches after replay = %d %v", len(batches.Items), err)
			}
			wf := &batches.Items[0]
			if ended {
				labeled := wf.Labels[agentzv1alpha1.ArgoInstanceIDLabel] != ""
				if code != http.StatusConflict || labeled || !steps.Settled(wf) {
					t.Fatalf("replay on an ended run = %d %s, labels %v", code, body, wf.Labels)
				}
				return
			}
			unaccepted := code != http.StatusOK || steps.Held(wf)
			if unaccepted || !slices.Contains(g.run(t).Status.Batches, wf.UID) {
				t.Fatalf("replay = %d %s, labels %v, registered %v", code, body, wf.Labels, g.run(t).Status.Batches)
			}
		})
	}
}

// TestSubmitStepsReusesSubsetWithoutGrowingBatch answers steps that match
// finished ones with those attempts and leaves their batch untouched.
func TestSubmitStepsReusesSubsetWithoutGrowingBatch(t *testing.T) {
	t.Parallel()
	g := newStepsGateway(t, helperAgent, helperQueue(), tenantQueue("4"))
	batch := g.submit(t, map[string]wfv1.NodePhase{"a": wfv1.NodeSucceeded})
	annotations := func() map[string]string {
		var wf wfv1.Workflow
		err := g.k8s.Get(t.Context(), ctrlclient.ObjectKey{Namespace: testWorkspaceNS, Name: batch}, &wf)
		if err != nil {
			t.Fatal(err)
		}
		return wf.Annotations
	}
	before := annotations()
	const reuse = `{"batch_key":"reuse","rationale":"check a","steps":[
        {"name":"a","node_name":"collect","kind":"script","script":{"interpreter":"bash","source":"echo a"},"timeout_seconds":30}]}`
	want := gatewayapi.SubmitStepsResponse{
		Steps: []gatewayapi.SubmittedStep{
			{Id: batch + ".a", Name: "a", BatchId: batch, Reused: true},
		},
	}
	for _, key := range []string{"reuse", "second", "third"} {
		got := g.post(t, strings.Replace(reuse, "reuse", key, 1))
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("reuse = %+v, want %+v", got, want)
		}
	}
	if !reflect.DeepEqual(annotations(), before) {
		t.Fatal("reuse-only submissions modified the original batch")
	}
	retry := `{"batch_key":"repair","rationale":"repair a","steps":[{"name":"a","node_name":"collect","retry":true}]}`
	repaired := g.post(t, retry)
	fresh := !repaired.Steps[0].Reused && repaired.Steps[0].Id != batch+".a"
	if !fresh || !reflect.DeepEqual(g.post(t, retry), repaired) {
		t.Fatalf("retry receipt = %+v", repaired)
	}
	if got := g.post(t, reuse); !reflect.DeepEqual(got, want) {
		t.Fatalf("reuse followed the repair = %+v", got)
	}
	changed := strings.Replace(reuse, "echo a", "echo changed", 1)
	if code, body := g.do(t, http.MethodPost, "batches", changed); code != http.StatusConflict {
		t.Fatalf("changed reuse = %d %s", code, body)
	}
}

// TestSubmitStepsRecoversPartialOperation reports the steps a failed create
// left unconfirmed, and a retry completes the batch without duplicating any.
func TestSubmitStepsRecoversPartialOperation(t *testing.T) {
	t.Parallel()
	g := newStepsGateway(t, helperAgent, helperQueue(), tenantQueue("4"))
	batch := g.submit(t, map[string]wfv1.NodePhase{"b": wfv1.NodeFailed})
	const body = `{"batch_key":"partial","rationale":"resume work","steps":[
        {"name":"b","node_name":"collect","retry":true},
        {"name":"a","node_name":"collect","kind":"script","script":{"interpreter":"bash","source":"echo a"},"timeout_seconds":30},
        {"name":"d","node_name":"collect","kind":"script","script":{"interpreter":"bash","source":"echo d"},"timeout_seconds":30}]}`
	creates := 0
	g.svc.kube.client = interceptor.NewClient(g.k8s, interceptor.Funcs{
		Create: func(ctx context.Context, c ctrlclient.WithWatch, obj ctrlclient.Object, opts ...ctrlclient.CreateOption) error {
			creates++
			if creates == 2 {
				return io.ErrUnexpectedEOF
			}
			return c.Create(ctx, obj, opts...)
		},
	})
	partial := g.post(t, body)
	remaining := partial.Remaining != nil && slices.Equal(*partial.Remaining, []string{"d"})
	confirmed := len(partial.Steps) == 2 && !partial.Steps[0].Reused && partial.Steps[1].Reused
	if partial.Error == nil || !remaining || !confirmed || partial.Steps[1].Id != batch+".a" {
		t.Fatalf("partial receipt = %+v", partial)
	}
	complete := g.post(t, body)
	recovered := len(complete.Steps) == 3 && slices.Equal(complete.Steps[:2], partial.Steps) && !complete.Steps[2].Reused
	if !recovered || !reflect.DeepEqual(g.post(t, body), complete) || creates != 3 {
		t.Fatalf("recovered receipt = %+v, %d creates", complete, creates)
	}
}

// TestSubmitStepsAnswersALateRetry repeats a submission whose response was
// lost, after the run stopped Running and the Agent lost its quota and step
// templates. The retry still gets the batch, and other steps under its key
// are still refused.
func TestSubmitStepsAnswersALateRetry(t *testing.T) {
	t.Parallel()
	g := newStepsGateway(t, helperAgent, helperQueue(), tenantQueue("4"))
	ctx := t.Context()
	code, first := g.do(t, http.MethodPost, "batches", threeSteps)
	if code != http.StatusOK {
		t.Fatalf("submit = %d %s", code, first)
	}
	run := g.run(t)
	run.Status.Phase = agentzv1alpha1.WorkflowRunPhaseSucceeded
	if err := g.k8s.Status().Update(ctx, run); err != nil {
		t.Fatal(err)
	}
	templates := &wfv1.WorkflowTemplate{
		ObjectMeta: metav1.ObjectMeta{Name: "helper-steps", Namespace: testWorkspaceNS},
	}
	for _, obj := range []ctrlclient.Object{helperQueue(), templates} {
		if err := g.k8s.Delete(ctx, obj); err != nil {
			t.Fatal(err)
		}
	}

	code, again := g.do(t, http.MethodPost, "batches", threeSteps)
	if code != http.StatusOK || again != first {
		t.Fatalf("retry = %d %s, want the first response %s", code, again, first)
	}
	changed := strings.Replace(threeSteps, "echo c", "echo changed", 1)
	if code, body := g.do(t, http.MethodPost, "batches", changed); code != http.StatusConflict {
		t.Fatalf("other steps = %d %s", code, body)
	}
}

// TestSubmitStepsAnswersAConcurrentRetryAfterDefaultsChange answers a retry
// that lost the create race with the batch the winner submitted, though the
// run's Running node changed in between.
func TestSubmitStepsAnswersAConcurrentRetryAfterDefaultsChange(t *testing.T) {
	t.Parallel()
	g := newStepsGateway(t, helperAgent, helperQueue(), tenantQueue("4"))
	run := g.run(t)
	run.Status.Nodes = []agentzv1alpha1.WorkflowRunNodeStatus{
		{Name: "collect", Phase: agentzv1alpha1.WorkflowRunNodePhaseRunning},
	}
	if err := g.k8s.Status().Update(t.Context(), run); err != nil {
		t.Fatal(err)
	}
	body := strings.Replace(threeSteps, `"node_name":"collect",`, "", 1)
	var accepted string
	g.svc.kube.client = interceptor.NewClient(g.k8s, interceptor.Funcs{
		Create: func(ctx context.Context, c ctrlclient.WithWatch, obj ctrlclient.Object, opts ...ctrlclient.CreateOption) error {
			if _, batch := obj.(*wfv1.Workflow); !batch {
				return c.Create(ctx, obj, opts...)
			}
			// A second submission wins the create after the run advances to report.
			g.svc.kube.client = g.k8s
			run.Status.Nodes[0].Name = "report"
			if err := c.Status().Update(ctx, run); err != nil {
				t.Fatal(err)
			}
			code, response := g.do(t, http.MethodPost, "batches", body)
			if code != http.StatusOK {
				t.Fatalf("concurrent submit = %d %s", code, response)
			}
			accepted = response
			return c.Create(ctx, obj, opts...)
		},
	})
	code, response := g.do(t, http.MethodPost, "batches", body)
	if code != http.StatusOK || accepted == "" || response != accepted {
		t.Fatalf("submit = %d %s, want the accepted response %s", code, response, accepted)
	}
}

type submitRejection struct {
	name    string
	caller  requestAuth
	objects []ctrlclient.Object
	body    string
	code    int
	error   string
}

// TestSubmitStepsRejects refuses invalid steps, missing or exceeded quota and
// the Agent's worker without creating any Workflow.
func TestSubmitStepsRejects(t *testing.T) {
	t.Parallel()
	quota := func(cpu string) []ctrlclient.Object {
		return []ctrlclient.Object{helperQueue(), tenantQueue(cpu)}
	}
	worker := requestAuth{
		actorType:       requestActorSystem,
		actorName:       "helper.worker",
		tenantNamespace: testWorkspaceNS,
	}
	rawPodField := strings.Replace(threeSteps, `"timeout_seconds":30}]`, `"timeout_seconds":30,"image":"evil"}]`, 1)
	tests := []submitRejection{
		{
			name:    "an unknown node",
			caller:  helperAgent,
			objects: quota("4"),
			body:    strings.Replace(threeSteps, `"report"`, `"deploy"`, 1),
			code:    http.StatusBadRequest,
			error:   `steps.2.node_name`,
		},
		{
			name:    "a raw pod field",
			caller:  helperAgent,
			objects: quota("4"),
			body:    rawPodField,
			code:    http.StatusBadRequest,
			error:   "image",
		},
		{
			name:    "no LocalQueue",
			caller:  helperAgent,
			objects: nil,
			body:    threeSteps,
			code:    http.StatusConflict,
			error:   "no_quota",
		},
		{
			name:    "a step larger than the whole quota",
			caller:  helperAgent,
			objects: quota("200m"),
			body:    threeSteps,
			code:    http.StatusConflict,
			error:   "exceeds_quota",
		},
		{
			name:    "the Agent's worker",
			caller:  worker,
			objects: quota("4"),
			body:    threeSteps,
			code:    http.StatusForbidden,
			error:   "only the run's Agent",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			g := newStepsGateway(t, tt.caller, tt.objects...)
			code, body := g.do(t, http.MethodPost, "batches", tt.body)
			if code != tt.code || !strings.Contains(body, tt.error) {
				t.Fatalf("submit = %d %s, want %d containing %q", code, body, tt.code, tt.error)
			}
			list := &wfv1.WorkflowList{}
			if err := g.k8s.List(t.Context(), list); err != nil || len(list.Items) != 0 {
				t.Fatalf("rejected batch created Workflows: %v %d", err, len(list.Items))
			}
		})
	}
}

type runAccessCase struct {
	name    string
	caller  requestAuth
	session string
	allowed []string
}

type runRequest struct {
	method string
	path   string
	body   string
}

// TestRunAccess lets people who may use the run's Agent read the run's steps,
// and only the run's own session orchestrate them and report the run's
// progress. TestAgentReadsActForAParticipant covers the Agent's other sessions.
func TestRunAccess(t *testing.T) {
	t.Parallel()
	requests := []runRequest{
		{http.MethodGet, "steps", ""},
		{http.MethodPost, "artifacts/download", `{"upload":"` + uploadDigest + `"}`},
		{http.MethodPost, "batches", threeSteps},
		{http.MethodPost, "receive", `{"step_ids":["steps-0.a"]}`},
		{http.MethodPost, "batches/steps-0/cancel", ""},
		{
			method: http.MethodPost,
			path:   "artifacts/upload",
			body:   `{"name":"` + uploadDigest + `","size":1}`,
		},
		{http.MethodPatch, "nodes/collect/status", `{"phase":"Running"}`},
		{http.MethodPatch, "status", `{"phase":"Failed"}`},
	}
	other := requestAuth{
		actorType:       requestActorSystem,
		actorName:       "other",
		tenantNamespace: testWorkspaceNS,
	}
	tests := []runAccessCase{
		{
			name:    "another session of the Agent",
			caller:  helperAgent,
			session: "ses_chat",
		},
		{
			name:    "a person",
			caller:  helperUser,
			session: runSession,
			allowed: []string{"steps"},
		},
		{name: "another Agent", caller: other, session: runSession},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			g := newStepsGateway(t, tt.caller, helperQueue(), tenantQueue("4"))
			g.session = tt.session
			for _, req := range requests {
				want := http.StatusForbidden
				if slices.Contains(tt.allowed, req.path) {
					want = http.StatusOK
				}
				if code, body := g.do(t, req.method, req.path, req.body); code != want {
					t.Errorf("%s %s = %d %s, want %d", req.method, req.path, code, body, want)
				}
			}
		})
	}
}

// submit submits threeSteps and moves their Argo nodes to phases.
func (g stepsGateway) submit(t *testing.T, phases map[string]wfv1.NodePhase) string {
	t.Helper()
	submitted := g.post(t, threeSteps)
	wf := &wfv1.Workflow{}
	key := ctrlclient.ObjectKey{
		Namespace: testWorkspaceNS,
		Name:      submitted.Steps[0].BatchId,
	}
	err := g.k8s.Get(t.Context(), key, wf)
	if err != nil {
		t.Fatal(err)
	}
	wf.Status.Nodes = wfv1.Nodes{}
	for name, phase := range phases {
		id := wf.Name + "-" + name
		wf.Status.Nodes[id] = wfv1.NodeStatus{ID: id, Name: wf.Name + "." + name, Phase: phase}
	}
	if err := g.k8s.Update(t.Context(), wf); err != nil {
		t.Fatal(err)
	}
	return submitted.Steps[0].BatchId
}

// TestStepReadRejectsStaleController hides a batch whose controller is no
// longer the run's StepRun.
func TestStepReadRejectsStaleController(t *testing.T) {
	t.Parallel()
	g := newStepsGateway(t, helperAgent, helperQueue(), tenantQueue("4"))
	name := g.submit(t, nil)
	var batch wfv1.Workflow
	err := g.k8s.Get(t.Context(), ctrlclient.ObjectKey{Namespace: testWorkspaceNS, Name: name}, &batch)
	if err != nil {
		t.Fatal(err)
	}
	batch.OwnerReferences[0].UID = "old-step-run"
	if err := g.k8s.Update(t.Context(), &batch); err != nil {
		t.Fatal(err)
	}
	for _, step := range g.steps(t) {
		if step.BatchId == name {
			t.Fatalf("read step %s from a replaced owner", step.Id)
		}
	}
}

// run reads the run triage-1.
func (g stepsGateway) run(t *testing.T) *agentzv1alpha1.WorkflowRun {
	t.Helper()
	run := &agentzv1alpha1.WorkflowRun{}
	err := g.k8s.Get(t.Context(), ctrlclient.ObjectKey{Namespace: testWorkspaceNS, Name: "triage-1"}, run)
	if err != nil {
		t.Fatal(err)
	}
	return run
}

// TestReceiveStepsClaimsFinishedSteps returns finished steps inline unless a
// notification claimed them first, even when it claims them mid-request.
func TestReceiveStepsClaimsFinishedSteps(t *testing.T) {
	t.Parallel()
	g := newStepsGateway(t, helperAgent, helperQueue(), tenantQueue("4"))
	batch := g.submit(t, map[string]wfv1.NodePhase{"a": wfv1.NodeSucceeded, "b": wfv1.NodeFailed})
	// The reconciler claims b for a notification while the request runs.
	raced := false
	g.svc.kube.client = interceptor.NewClient(g.k8s, interceptor.Funcs{
		SubResourcePatch: func(ctx context.Context, c ctrlclient.Client, sub string, obj ctrlclient.Object, patch ctrlclient.Patch, opts ...ctrlclient.SubResourcePatchOption) error {
			if !raced {
				raced = true
				run := &agentzv1alpha1.WorkflowRun{}
				if err := c.Get(ctx, ctrlclient.ObjectKeyFromObject(obj), run); err != nil {
					return err
				}
				claim := agentzv1alpha1.StepDelivery{
					Step:    batch + ".b",
					State:   agentzv1alpha1.StepDeliveryPending,
					Message: "msg_b",
				}
				run.Status.Deliveries = append(run.Status.Deliveries, claim)
				if err := c.Status().Update(ctx, run); err != nil {
					return err
				}
			}
			return c.SubResource(sub).Patch(ctx, obj, patch, opts...)
		},
	})

	body := `{"step_ids":["` + batch + `.a","` + batch + `.b","` + batch + `.c","steps-unknown.x"]}`
	code, res := g.do(t, http.MethodPost, "receive", body)
	var received gatewayapi.ReceiveStepsResponse
	err := json.Unmarshal([]byte(res), &received)
	if code != http.StatusOK || err != nil {
		t.Fatalf("receive = %d %s", code, res)
	}
	if !raced || len(received.Steps) != 3 || len(received.Notified) != 1 || received.Notified[0] != batch+".b" {
		t.Fatalf("raced %v, receive = %s", raced, res)
	}
	want := []agentzv1alpha1.StepDelivery{
		{
			Step:    batch + ".b",
			State:   agentzv1alpha1.StepDeliveryPending,
			Message: "msg_b",
		},
		{Step: batch + ".a", State: agentzv1alpha1.StepDeliveryInline},
	}
	if got := g.run(t).Status.Deliveries; !slices.Equal(got, want) {
		t.Fatalf("ledger = %v, want %v", got, want)
	}

	// Receiving again returns the same steps without claiming anything new.
	code, again := g.do(t, http.MethodPost, "receive", body)
	if code != http.StatusOK || again != res {
		t.Fatalf("receive again = %d %s, want %s", code, again, res)
	}
	if got := g.run(t).Status.Deliveries; !slices.Equal(got, want) {
		t.Fatalf("ledger after retry = %v", got)
	}
}

// TestNodeSucceededWaitsForSteps rejects a node success that its own
// unfinished steps contradict.
func TestNodeSucceededWaitsForSteps(t *testing.T) {
	t.Parallel()
	g := newStepsGateway(t, helperAgent, helperQueue(), tenantQueue("4"))
	batch := g.submit(t, map[string]wfv1.NodePhase{"a": wfv1.NodeSucceeded, "b": wfv1.NodeRunning})
	// Admission must see the new batch even before its informer catches up.
	g.svc.kube.cache = fake.NewClientBuilder().WithScheme(g.k8s.Scheme()).Build()
	node := func(name, phase string) (int, string) {
		return g.do(t, http.MethodPatch, "nodes/"+name+"/status", `{"phase":"`+phase+`"}`)
	}
	if code, body := node("collect", "Running"); code != http.StatusNoContent {
		t.Fatalf("collect Running = %d %s", code, body)
	}
	code, body := node("collect", "Succeeded")
	if code != http.StatusConflict || !strings.Contains(body, batch+".b") {
		t.Fatalf("collect Succeeded with b running = %d %s", code, body)
	}
	g.submit(t, map[string]wfv1.NodePhase{"a": wfv1.NodeSucceeded, "b": wfv1.NodeFailed})
	if code, body := node("collect", "Succeeded"); code != http.StatusNoContent {
		t.Fatalf("collect Succeeded with its steps finished = %d %s", code, body)
	}
}

func (g stepsGateway) post(t *testing.T, body string) gatewayapi.SubmitStepsResponse {
	t.Helper()
	code, raw := g.do(t, http.MethodPost, "batches", body)
	var submitted gatewayapi.SubmitStepsResponse
	err := json.Unmarshal([]byte(raw), &submitted)
	if code != http.StatusOK || err != nil {
		t.Fatalf("submit = %d %s", code, raw)
	}
	return submitted
}

func (g stepsGateway) steps(t *testing.T) map[string]gatewayapi.RunStep {
	t.Helper()
	code, raw := g.do(t, http.MethodGet, "steps", "")
	var status gatewayapi.GetStepsResponse
	err := json.Unmarshal([]byte(raw), &status)
	if code != http.StatusOK || err != nil {
		t.Fatalf("get_steps = %d %s", code, raw)
	}
	byID := map[string]gatewayapi.RunStep{}
	for _, step := range status.Steps {
		byID[step.Id] = step
	}
	return byID
}

// TestSubmitStepsReadsSiblings runs a pipeline as one batch on the Running
// node, and reports what each step reads and which finished steps the
// session already received.
func TestSubmitStepsReadsSiblings(t *testing.T) {
	t.Parallel()
	g := newStepsGateway(t, helperAgent, helperQueue(), tenantQueue("4"))
	pipeline := `{"batch_key":"pipeline","rationale":"report","steps":[
	{"name":"extract","kind":"script","script":{"interpreter":"bash","source":"true"},"outputs":[{"name":"errors.txt","type":"file"}],"timeout_seconds":30},
	{"name":"report","kind":"script","script":{"interpreter":"bash","source":"true"},"timeout_seconds":30,
	 "inputs":[{"name":"errors.txt","from":{"step":"extract","output":"errors.txt"}},{"name":"upload","from":{"upload":"` + uploadDigest + `"}}]}]}`
	code, body := g.do(t, http.MethodPatch, "nodes/collect/status", `{"phase":"Running"}`)
	if code != http.StatusNoContent {
		t.Fatalf("collect Running = %d %s", code, body)
	}
	submitted := g.post(t, pipeline)
	extract, report := submitted.Steps[0].BatchId+".extract", submitted.Steps[0].BatchId+".report"
	steps := g.steps(t)
	got := steps[report]
	wantInputs := []gatewayapi.StepInput{
		{
			Name: "errors.txt",
			From: gatewayapi.ArtifactRef{StepId: &extract, Output: new("errors.txt")},
		},
		{Name: "upload", From: gatewayapi.ArtifactRef{Upload: new(uploadDigest)}},
	}
	placed := got.NodeName == "collect" && slices.Equal(got.DependsOn, []string{"extract"})
	if !placed || !reflect.DeepEqual(*got.Inputs, wantInputs) {
		t.Fatalf("report = %+v, want it on collect, after extract, reading its output", got)
	}

	wf := &wfv1.Workflow{}
	key := ctrlclient.ObjectKey{
		Namespace: testWorkspaceNS,
		Name:      submitted.Steps[0].BatchId,
	}
	err := g.k8s.Get(t.Context(), key, wf)
	if err != nil {
		t.Fatal(err)
	}
	wf.Status.Nodes = wfv1.Nodes{
		extract: wfv1.NodeStatus{ID: extract, Name: extract, Phase: wfv1.NodeSucceeded},
	}
	if err := g.k8s.Update(t.Context(), wf); err != nil {
		t.Fatal(err)
	}
	code, body = g.do(t, http.MethodPost, "receive", `{"step_ids":["`+extract+`"]}`)
	if code != http.StatusOK {
		t.Fatalf("receive = %d %s", code, body)
	}
	steps = g.steps(t)
	if !*steps[extract].Delivered || *steps[report].Delivered {
		t.Fatalf("delivered = %v %v, want only the received extract", *steps[extract].Delivered, *steps[report].Delivered)
	}
}

// TestRedoStep redoes a failed step in place on the current node, and refuses
// stale predecessors and other runs' steps.
func TestRedoStep(t *testing.T) {
	t.Parallel()
	task := wfv1.DAGTask{
		Name:        "a",
		TemplateRef: &wfv1.TemplateRef{Name: "helper-steps", Template: "script"},
	}
	foreign := &wfv1.Workflow{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "steps-foreign",
			Namespace: testWorkspaceNS,
			Labels:    map[string]string{agentzv1alpha1.StepRunUIDLabel: "other-run"},
		},
		Spec: wfv1.WorkflowSpec{
			Templates: []wfv1.Template{{DAG: &wfv1.DAGTemplate{Tasks: []wfv1.DAGTask{task}}}},
		},
	}
	g := newStepsGateway(t, helperAgent, helperQueue(), tenantQueue("4"), foreign)
	original := g.submit(t, map[string]wfv1.NodePhase{"c": wfv1.NodeFailed}) + ".c"

	code, body := g.do(t, http.MethodPatch, "nodes/report/status", `{"phase":"Running"}`)
	if code != http.StatusNoContent {
		t.Fatalf("report Running = %d %s", code, body)
	}
	again := g.post(t, `{"batch_key":"again","rationale":"redo c","steps":[{"retry_of":"`+original+`"}]}`)
	steps := g.steps(t)
	redo := steps[again.Steps[0].Id]
	unchanged := redo.NodeName == "report" && len(redo.DependsOn) == 0 && redo.TimeoutSeconds == 30
	if redo.RetryOf == nil || *redo.RetryOf != original || !unchanged {
		t.Fatalf("unchanged redo = %+v", redo)
	}
	if by := steps[original].RetriedBy; by == nil || !slices.Equal(*by, []string{redo.Id}) {
		t.Fatalf("original retried_by = %v", by)
	}
	stale := `{"batch_key":"stale","rationale":"fix c","steps":[{"retry_of":"` + original + `"}]}`
	code, body = g.do(t, http.MethodPost, "batches", stale)
	if code != http.StatusBadRequest || !strings.Contains(body, "stale predecessor") {
		t.Fatalf("stale retry = %d %s", code, body)
	}

	stolen := `{"batch_key":"stolen","rationale":"r","steps":[{"retry_of":"steps-foreign.a"}]}`
	code, body = g.do(t, http.MethodPost, "batches", stolen)
	if code != http.StatusBadRequest || !strings.Contains(body, `no step \"steps-foreign.a\" in this run`) {
		t.Fatalf("redo of another run's step = %d %s", code, body)
	}
}

// TestCancelStepBatch drives the gateway's cancel route and the manager's
// batch controller together: the batch is reported cancelled only once no pod
// or Kueue workload of it remains, and cancelling again repeats the answer.
func TestCancelStepBatch(t *testing.T) {
	synctest.Test(t, testCancelStepBatch)
}

func testCancelStepBatch(t *testing.T) {
	g := newStepsGateway(t, helperAgent, helperQueue(), tenantQueue("4"))
	batch := g.post(t, threeSteps)
	wf := &wfv1.Workflow{}
	key := ctrlclient.ObjectKey{Namespace: testWorkspaceNS, Name: batch.Steps[0].BatchId}
	if err := g.k8s.Get(t.Context(), key, wf); err != nil {
		t.Fatal(err)
	}
	// Argo ran a and b. b waits for quota, and c waits for both.
	wf.Status.Phase = wfv1.WorkflowRunning
	wf.Status.Nodes = wfv1.Nodes{}
	for _, task := range []string{"a", "b"} {
		id := batch.Steps[0].BatchId + "-" + task
		wf.Status.Nodes[id] = wfv1.NodeStatus{
			ID:    id,
			Name:  batch.Steps[0].BatchId + "." + task,
			Type:  wfv1.NodeTypePod,
			Phase: wfv1.NodeRunning,
		}
		pod := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name:      batch.Steps[0].BatchId + "-script-" + task,
				Namespace: testWorkspaceNS,
				UID:       types.UID("pod-" + task),
				Labels: map[string]string{
					agentzv1alpha1.ArgoWorkflowLabel: batch.Steps[0].BatchId,
					agentzv1alpha1.StepRunUIDLabel:   "steps-run-uid",
				},
				Annotations: map[string]string{"workflows.argoproj.io/node-id": id},
			},
		}
		owner := metav1.OwnerReference{
			APIVersion: "v1",
			Kind:       "Pod",
			Name:       pod.Name,
			UID:        pod.UID,
			Controller: new(true),
		}
		workload := &kueue.Workload{
			ObjectMeta: metav1.ObjectMeta{
				Name:            "pod-" + pod.Name,
				Namespace:       testWorkspaceNS,
				OwnerReferences: []metav1.OwnerReference{owner},
			},
		}
		for _, obj := range []ctrlclient.Object{pod, workload} {
			if err := g.k8s.Create(t.Context(), obj); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := g.k8s.Update(t.Context(), wf); err != nil {
		t.Fatal(err)
	}

	cancel := func() (int, gatewayapi.CancelStepBatchResponse) {
		t.Helper()
		code, raw := g.do(t, http.MethodPost, "batches/"+batch.Steps[0].BatchId+"/cancel", "")
		var body gatewayapi.CancelStepBatchResponse
		if err := json.Unmarshal([]byte(raw), &body); err != nil {
			t.Fatal(err)
		}
		return code, body
	}
	all := []string{batch.Steps[0].BatchId + ".a", batch.Steps[0].BatchId + ".b", batch.Steps[0].BatchId + ".c"}

	code, body := cancel()
	if code != http.StatusAccepted || !slices.Equal(body.Steps, all) {
		t.Fatalf("cancel before cleanup = %d %+v, want 202 with every step", code, body)
	}
	if err := g.k8s.Get(t.Context(), key, wf); err != nil {
		t.Fatal(err)
	}
	requested := wf.Annotations["agentz.accuknox.com/cancel-requested-at"]
	if wf.Spec.Shutdown != wfv1.ShutdownStrategyStop || requested == "" {
		t.Fatalf("cancel did not stop the batch: shutdown %q, annotations %v", wf.Spec.Shutdown, wf.Annotations)
	}
	for _, step := range g.steps(t) {
		if step.Status == gatewayapi.StepStatusCanceled || *step.Reason != "Its batch is being canceled" {
			t.Fatalf("step %s = %s (%s) before the manager confirmed, want still being cancelled", step.Id, step.Status, *step.Reason)
		}
	}

	manager := &workflowrun.BatchReconciler{Client: g.k8s, APIReader: g.k8s}
	reconcile := func() ctrl.Result {
		t.Helper()
		result, err := manager.Reconcile(t.Context(), ctrl.Request{NamespacedName: key})
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	if result := reconcile(); result.RequeueAfter == 0 {
		t.Fatal("confirmed a cancellation while workloads remained")
	}
	pods := &corev1.PodList{}
	err := g.k8s.List(t.Context(), pods, ctrlclient.InNamespace(testWorkspaceNS))
	if err != nil || len(pods.Items) != 0 {
		t.Fatalf("cancelled batch kept %d pods: %v", len(pods.Items), err)
	}
	// Kueue's garbage collection follows the pods, and Argo then fails the batch.
	err = g.k8s.DeleteAllOf(t.Context(), &kueue.Workload{}, ctrlclient.InNamespace(testWorkspaceNS))
	if err != nil {
		t.Fatal(err)
	}
	if result := reconcile(); result.RequeueAfter == 0 {
		t.Fatal("confirmed a cancellation before Argo finished the batch")
	}
	if err := g.k8s.Get(t.Context(), key, wf); err != nil {
		t.Fatal(err)
	}
	wf.Status.Phase = wfv1.WorkflowFailed
	if err := g.k8s.Update(t.Context(), wf); err != nil {
		t.Fatal(err)
	}
	if result := reconcile(); result.RequeueAfter != 0 {
		t.Fatalf("clean batch not confirmed: %+v", result)
	}

	for range 2 {
		code, body = cancel()
		if code != http.StatusOK || !slices.Equal(body.Steps, all) {
			t.Fatalf("cancel after cleanup = %d %+v, want 200 with every step", code, body)
		}
	}
	for _, step := range g.steps(t) {
		if step.Status != gatewayapi.StepStatusCanceled {
			t.Fatalf("step %s = %s after the manager confirmed, want Canceled", step.Id, step.Status)
		}
	}
	err = g.k8s.Get(t.Context(), key, wf)
	if err != nil || wf.Annotations["agentz.accuknox.com/cancel-requested-at"] != requested {
		t.Fatalf("repeating the cancel changed its record: %v %v", wf.Annotations, err)
	}
}

// TestCancelStepBatchRejects leaves another run's batch running.
func TestCancelStepBatchRejects(t *testing.T) {
	t.Parallel()
	foreign := &wfv1.Workflow{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "steps-foreign",
			Namespace: testWorkspaceNS,
			Labels:    map[string]string{agentzv1alpha1.StepRunUIDLabel: "other-run"},
		},
	}
	g := newStepsGateway(t, helperAgent, foreign)
	code, body := g.do(t, http.MethodPost, "batches/steps-foreign/cancel", "")
	if code != http.StatusNotFound {
		t.Fatalf("cancel of another run's batch = %d %s, want 404", code, body)
	}
	err := g.k8s.Get(t.Context(), ctrlclient.ObjectKeyFromObject(foreign), foreign)
	if err != nil || foreign.Spec.Shutdown != "" {
		t.Fatalf("another run's batch was stopped: %q %v", foreign.Spec.Shutdown, err)
	}
}

// TestWatchWorkflowRun follows a run's stream: everything first, then only
// the step Argo moved on.
func TestWatchWorkflowRun(t *testing.T) {
	t.Parallel()
	g := newStepsGateway(t, helperAgent, helperQueue(), tenantQueue("4"))
	batch := g.post(t, threeSteps)
	next := g.watch(t)

	first := next()
	if first.Run == nil || first.Run.Name != "triage-1" || len(first.Batches) != 1 || len(first.Steps) != 3 {
		t.Fatalf("first event = %+v", first)
	}

	wf := &wfv1.Workflow{}
	err := g.k8s.Get(t.Context(), ctrlclient.ObjectKey{Namespace: testWorkspaceNS, Name: batch.Steps[0].BatchId}, wf)
	if err != nil {
		t.Fatal(err)
	}
	id := batch.Steps[0].BatchId + "-a"
	wf.Status.Nodes = wfv1.Nodes{
		id: {
			ID:    id,
			Name:  batch.Steps[0].BatchId + ".a",
			Type:  wfv1.NodeTypePod,
			Phase: wfv1.NodeRunning,
		},
	}
	if err := g.k8s.Update(t.Context(), wf); err != nil {
		t.Fatal(err)
	}
	g.svc.kube.resolver.runs.publish(g.run(t), false)

	second := next()
	if second.Run != nil || len(second.Batches) != 0 || len(second.Steps) != 1 {
		t.Fatalf("second event = %+v, want only step a Running", second)
	}
	step := second.Steps[0]
	if step.Id != batch.Steps[0].BatchId+".a" || step.Status != gatewayapi.StepStatusRunning {
		t.Fatalf("second event = %+v, want only step a Running", second)
	}
}

// watch follows the run's stream as a person and returns its next event.
func (g stepsGateway) watch(t *testing.T) func() gatewayapi.WatchWorkflowRunEvent {
	t.Helper()
	g.svc.kube.resolver = &resolver{}
	g.svc.streams.resetAuthority(t.Context())
	g.svc.ctx = t.Context()
	*g.caller = helperUser
	server := httptest.NewServer(g.router)
	t.Cleanup(server.Close)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	t.Cleanup(cancel)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+workflowURL+"watch", nil)
	if err != nil {
		t.Fatal(err)
	}
	res, err := server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = res.Body.Close() })
	return runEvents(t, res.Body)
}

func runEvents(t *testing.T, body io.Reader) func() gatewayapi.WatchWorkflowRunEvent {
	lines := bufio.NewScanner(body)
	return func() gatewayapi.WatchWorkflowRunEvent {
		t.Helper()
		for lines.Scan() {
			if data, ok := strings.CutPrefix(lines.Text(), "data: "); ok {
				var event gatewayapi.WatchWorkflowRunEvent
				if err := json.Unmarshal([]byte(data), &event); err != nil {
					t.Fatal(err)
				}
				return event
			}
		}
		t.Fatalf("stream ended: %v", lines.Err())
		return gatewayapi.WatchWorkflowRunEvent{}
	}
}

// finish ends the run ago, before its orchestrator tokens are recorded.
func (g stepsGateway) finish(t *testing.T, ago time.Duration) *agentzv1alpha1.WorkflowRun {
	t.Helper()
	run := g.run(t)
	run.Status.Phase = agentzv1alpha1.WorkflowRunPhaseSucceeded
	run.Status.CompletedAt = new(metav1.NewTime(time.Now().Add(-ago)))
	if err := g.k8s.Status().Update(t.Context(), run); err != nil {
		t.Fatal(err)
	}
	return run
}

// TestWatchWorkflowRunFollowsOrchestratorTokens keeps a finished run's
// stream open until its orchestrator tokens are recorded.
func TestWatchWorkflowRunFollowsOrchestratorTokens(t *testing.T) {
	t.Parallel()
	g := newStepsGateway(t, helperAgent)
	run := g.finish(t, 0)
	next := g.watch(t)

	first := next()
	if first.Run == nil || first.Run.OrchestratorTokensPending == nil {
		t.Fatalf("first event = %+v, want orchestrator tokens pending", first.Run)
	}
	run.Status.OrchestratorTokens = new(int64(1200))
	if err := g.k8s.Status().Update(t.Context(), run); err != nil {
		t.Fatal(err)
	}
	g.svc.kube.resolver.runs.publish(run, false)

	second := next()
	recorded := second.Run != nil && second.Run.OrchestratorTokens != nil && *second.Run.OrchestratorTokens == 1200
	if !recorded || second.Run.OrchestratorTokensPending != nil {
		t.Fatalf("second event = %+v, want the recorded tokens", second.Run)
	}
}

// TestWatchWorkflowRunEndsTokenWait stops waiting for orchestrator tokens
// once the token window has passed.
func TestWatchWorkflowRunEndsTokenWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := newStepsGateway(t, helperUser)
		g.finish(t, agentzv1alpha1.WorkflowRunTokenWindow-time.Second)
		g.svc.kube.resolver = &resolver{}
		g.svc.streams.resetAuthority(t.Context())
		g.svc.ctx = t.Context()
		ctx, cancel := context.WithTimeout(t.Context(), stepRefresh+time.Second)
		defer cancel()
		req := httptest.NewRequestWithContext(ctx, http.MethodGet, workflowURL+"watch", nil)
		res := httptest.NewRecorder()
		g.router.ServeHTTP(res, req)
		next := runEvents(t, res.Body)
		if first := next(); first.Run == nil || first.Run.OrchestratorTokensPending == nil {
			t.Fatalf("first event = %+v, want orchestrator tokens pending", first.Run)
		}
		if second := next(); second.Run == nil || second.Run.OrchestratorTokensPending != nil {
			t.Fatalf("second event = %+v, want the wait over", second.Run)
		}
	})
}
