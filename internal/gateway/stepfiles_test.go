package gateway

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	wfv1 "github.com/argoproj/argo-workflows/v4/pkg/apis/workflow/v1alpha1"
	"github.com/go-chi/chi/v5"
	"gocloud.dev/blob/memblob"
	authenticationv1 "k8s.io/api/authentication/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	k8sfake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/gateway/steps"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

const runPrefix = "runs/" + testOrgNamespace + "/" + testWorkspaceNS + "/run-uid/"

// batchOf compiles a batch of run and stores it with a UID, as Argo would
// find it. done marks its steps Succeeded.
func batchOf(t *testing.T, g stepsGateway, run *agentzv1alpha1.WorkflowRun, key string, done bool, earlier []wfv1.Workflow, defs ...gatewayapi.StepDefinition) *wfv1.Workflow {
	t.Helper()
	templates := &wfv1.WorkflowTemplate{
		Spec: wfv1.WorkflowSpec{
			Templates: []wfv1.Template{
				{Name: string(agentzv1alpha1.StepKindScript), Script: &wfv1.ScriptTemplate{}},
			},
		},
	}
	b, errs, err := steps.Resolve(
		run,
		gatewayapi.SubmitStepsRequest{BatchKey: key, Rationale: key, Steps: defs},
		[]string{"collect"},
		earlier,
		templates,
	)
	if len(errs) > 0 || err != nil {
		t.Fatal(errs, err)
	}
	wf, err := steps.Compile(run, testOrgNamespace, b, templates, "gateway-aud")
	if err != nil {
		t.Fatal(err)
	}
	wf.UID = types.UID(wf.Name + "-uid")
	if done {
		wf.Status.Nodes = wfv1.Nodes{}
		for _, task := range wf.Spec.Templates[0].DAG.Tasks {
			id := wf.Name + "." + task.Name
			wf.Status.Nodes[id] = wfv1.NodeStatus{ID: id, Name: id, Phase: wfv1.NodeSucceeded}
		}
	}
	if err := g.k8s.Create(t.Context(), wf); err != nil {
		t.Fatal(err)
	}
	return wf
}

// stepPod is the pod Argo runs for task of wf.
func stepPod(t *testing.T, g stepsGateway, wf *wfv1.Workflow, task string) *corev1.Pod {
	t.Helper()
	owner := metav1.OwnerReference{
		APIVersion: "argoproj.io/v1alpha1",
		Kind:       "Workflow",
		Name:       wf.Name,
		UID:        wf.UID,
		Controller: new(true),
	}
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:            wf.Name + "-" + task,
			Namespace:       wf.Namespace,
			UID:             types.UID(wf.Name + "-" + task + "-uid"),
			Annotations:     map[string]string{"workflows.argoproj.io/node-name": wf.Name + "." + task},
			OwnerReferences: []metav1.OwnerReference{owner},
		},
	}
	if err := g.k8s.Create(t.Context(), pod); err != nil {
		t.Fatal(err)
	}
	return pod
}

// podToken is what TokenReview reports for a gateway-audience token of pod.
func podToken(pod *corev1.Pod, uid types.UID) authenticationv1.TokenReviewStatus {
	return authenticationv1.TokenReviewStatus{
		Authenticated: true,
		Audiences:     []string{"gateway-aud"},
		User: authenticationv1.UserInfo{
			Username: "system:serviceaccount:" + pod.Namespace + ":helper-worker",
			Extra: map[string]authenticationv1.ExtraValue{
				"authentication.kubernetes.io/pod-name": {pod.Name},
				"authentication.kubernetes.io/pod-uid":  {string(uid)},
			},
		},
	}
}

func output(name string, typ gatewayapi.StepOutputType) gatewayapi.StepOutput {
	return gatewayapi.StepOutput{Name: name, Type: typ}
}

func fileStep(name string, inputs []gatewayapi.StepInput, outputs ...gatewayapi.StepOutput) gatewayapi.StepDefinition {
	step := gatewayapi.StepDefinition{
		Name:           &name,
		NodeName:       new("collect"),
		Kind:           new(agentzv1alpha1.StepKindScript),
		TimeoutSeconds: new(60),
		Script:         &gatewayapi.StepScript{Interpreter: "bash", Source: "true"},
	}
	if inputs != nil {
		step.Inputs = &inputs
	}
	if outputs != nil {
		step.Outputs = &outputs
	}
	return step
}

type artifactCase struct {
	name  string
	token string
	req   steps.ArtifactRequest
	code  int
	key   string
}

func TestStepArtifactAuthorizesThePod(t *testing.T) {
	t.Parallel()
	g := newStepsGateway(t, helperAgent)
	run := &agentzv1alpha1.WorkflowRun{}
	err := g.k8s.Get(t.Context(), ctrlclient.ObjectKey{Namespace: testWorkspaceNS, Name: "triage-1"}, run)
	if err != nil {
		t.Fatal(err)
	}
	report := fileStep("x", nil, output("report", gatewayapi.StepOutputTypeFile))
	gather := batchOf(t, g, run, "gather", true, nil, report)
	x := gather.Name + ".x"
	inputs := []gatewayapi.StepInput{{
		Name: "report",
		From: gatewayapi.ArtifactRef{StepId: &x, Output: new("report")},
	}}
	summarize := fileStep("a", inputs, output("summary", gatewayapi.StepOutputTypeFile))
	use := batchOf(t, g, run, "use", false, []wfv1.Workflow{*gather}, summarize)
	a := stepPod(t, g, use, "a")

	// Another run in the Workspace with its own secret output.
	other := run.DeepCopy()
	other.ObjectMeta = metav1.ObjectMeta{
		Name:      "triage-2",
		Namespace: testWorkspaceNS,
		UID:       "other-uid",
	}
	if err := g.k8s.Create(t.Context(), other); err != nil {
		t.Fatal(err)
	}
	secret := fileStep("z", nil, output("secret", gatewayapi.StepOutputTypeFile))
	foreign := batchOf(t, g, other, "gather", true, nil, secret)
	z := stepPod(t, g, foreign, "z")

	agentPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "helper-0",
			Namespace: testWorkspaceNS,
			UID:       "agent-pod-uid",
		},
	}
	if err := g.k8s.Create(t.Context(), agentPod); err != nil {
		t.Fatal(err)
	}
	unbound := podToken(a, a.UID)
	unbound.User.Extra = nil
	reviews := map[string]authenticationv1.TokenReviewStatus{
		"a":       podToken(a, a.UID),
		"z":       podToken(z, z.UID),
		"stale-a": podToken(a, "recreated-uid"),
		"agent":   podToken(agentPod, agentPod.UID),
		"unbound": unbound,
		// TokenReview authenticates nothing for a token of another audience.
		"wrong-audience": {
			Error: `token audiences ["other"] is invalid for the target audiences ["gateway-aud"]`,
		},
	}
	clientset := k8sfake.NewClientset()
	clientset.PrependReactor("create", "tokenreviews", func(action k8stesting.Action) (bool, runtime.Object, error) {
		review := action.(k8stesting.CreateAction).GetObject().(*authenticationv1.TokenReview)
		review.Status = reviews[review.Spec.Token]
		return true, review, nil
	})
	g.svc.k8s = clientset
	router := chi.NewRouter()
	router.Post(steps.ArtifactRoute, g.svc.stepArtifact)

	input := gather.Name + "/x/outputs/report"
	summary := use.Name + "/a/outputs/summary"
	tests := []artifactCase{
		{
			name:  "its input",
			token: "a",
			req:   steps.ArtifactRequest{Key: input},
			code:  http.StatusOK,
			key:   runPrefix + input,
		},
		{
			name:  "its output",
			token: "a",
			req:   steps.ArtifactRequest{Key: summary, Save: true, Size: 7},
			code:  http.StatusOK,
			key:   runPrefix + summary,
		},
		{
			name:  "its log",
			token: "a",
			req:   steps.ArtifactRequest{Key: use.Name + "/a/main.log", Save: true, Size: 1},
			code:  http.StatusOK,
			key:   runPrefix + use.Name + "/a/main.log",
		},
		{
			name:  "an output over 5 GiB",
			token: "a",
			req:   steps.ArtifactRequest{Key: summary, Save: true, Size: 5<<30 + 1},
			code:  http.StatusRequestEntityTooLarge,
		},
		{
			name:  "another run's file",
			token: "a",
			req:   steps.ArtifactRequest{Key: foreign.Name + "/z/outputs/secret"},
			code:  http.StatusForbidden,
		},
		{
			name:  "an undeclared file of its run",
			token: "a",
			req:   steps.ArtifactRequest{Key: "uploads/report"},
			code:  http.StatusForbidden,
		},
		{
			name:  "overwriting its input",
			token: "a",
			req:   steps.ArtifactRequest{Key: input, Save: true, Size: 1},
			code:  http.StatusForbidden,
		},
		{
			name:  "another run's pod",
			token: "z",
			req:   steps.ArtifactRequest{Key: input},
			code:  http.StatusForbidden,
		},
		{
			name:  "a recreated pod",
			token: "stale-a",
			req:   steps.ArtifactRequest{Key: input},
			code:  http.StatusForbidden,
		},
		{
			name:  "the Agent's pod",
			token: "agent",
			req:   steps.ArtifactRequest{Key: input},
			code:  http.StatusForbidden,
		},
		{
			name:  "a token bound to no pod",
			token: "unbound",
			req:   steps.ArtifactRequest{Key: input},
			code:  http.StatusForbidden,
		},
		{
			name:  "a wrong-audience token",
			token: "wrong-audience",
			req:   steps.ArtifactRequest{Key: input},
			code:  http.StatusUnauthorized,
		},
		{
			name: "no token",
			req:  steps.ArtifactRequest{Key: input},
			code: http.StatusUnauthorized,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			body, _ := json.Marshal(tt.req)
			req := httptest.NewRequest(http.MethodPost, steps.ArtifactRoute, bytes.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			if tt.token != "" {
				req.Header.Set("Authorization", "Bearer "+tt.token)
			}
			res := httptest.NewRecorder()
			router.ServeHTTP(res, req)
			if res.Code != tt.code {
				t.Fatalf("code = %d %s, want %d", res.Code, res.Body, tt.code)
			}
			if tt.code != http.StatusOK {
				return
			}
			signed := signedURL(t, res.Body.Bytes())
			if signed.Path != "/agentz/"+tt.key {
				t.Fatalf("signed %s, want key %s", signed.Path, tt.key)
			}
			headers := signed.Query().Get("X-Amz-SignedHeaders")
			if tt.req.Save != strings.Contains(headers, "content-length") {
				t.Fatalf("signed headers %q: a save must sign its exact length", headers)
			}
		})
	}
}

func signedURL(t *testing.T, body []byte) *url.URL {
	t.Helper()
	var grant gatewayapi.ArtifactURL
	if err := json.Unmarshal(body, &grant); err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(grant.Url)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

type orchestratorArtifactCase struct {
	name   string
	path   string
	body   string
	code   int
	key    string
	typ    gatewayapi.StepOutputType
	signed bool
}

func TestOrchestratorArtifacts(t *testing.T) {
	t.Parallel()
	g := newStepsGateway(t, helperAgent)
	run := &agentzv1alpha1.WorkflowRun{}
	err := g.k8s.Get(t.Context(), ctrlclient.ObjectKey{Namespace: testWorkspaceNS, Name: "triage-1"}, run)
	if err != nil {
		t.Fatal(err)
	}
	tree := fileStep("x", nil, output("tree", gatewayapi.StepOutputTypeDirectory))
	gather := batchOf(t, g, run, "gather", false, nil, tree)
	other := run.DeepCopy()
	other.ObjectMeta = metav1.ObjectMeta{
		Name:      "triage-2",
		Namespace: testWorkspaceNS,
		UID:       "other-uid",
	}
	if err := g.k8s.Create(t.Context(), other); err != nil {
		t.Fatal(err)
	}
	secret := fileStep("z", nil, output("secret", gatewayapi.StepOutputTypeFile))
	foreign := batchOf(t, g, other, "gather", true, nil, secret)

	tests := []orchestratorArtifactCase{
		{
			name: "a directory output",
			path: "artifacts/download",
			body: `{"step_id":"` + gather.Name + `.x","output":"tree"}`,
			code: http.StatusOK,
			key:  gather.Name + "/x/outputs/tree",
			typ:  gatewayapi.StepOutputTypeDirectory,
		},
		{
			name: "a step log",
			path: "artifacts/download",
			body: `{"step_id":"` + gather.Name + `.x","log":true}`,
			code: http.StatusOK,
			key:  gather.Name + "/x/main.log",
			typ:  gatewayapi.StepOutputTypeFile,
		},
		{
			name: "an upload",
			path: "artifacts/download",
			body: `{"upload":"data"}`,
			code: http.StatusOK,
			key:  "uploads/data",
			typ:  gatewayapi.StepOutputTypeFile,
		},
		{
			name: "another run's step",
			path: "artifacts/download",
			body: `{"step_id":"` + foreign.Name + `.z","output":"secret"}`,
			code: http.StatusBadRequest,
		},
		{
			name:   "a new upload",
			path:   "artifacts/upload",
			body:   `{"name":"data","size":10}`,
			code:   http.StatusOK,
			key:    "uploads/data",
			typ:    gatewayapi.StepOutputTypeFile,
			signed: true,
		},
		{
			name: "an upload over 5 GiB",
			path: "artifacts/upload",
			body: `{"name":"data","size":5368709121}`,
			code: http.StatusBadRequest,
		},
		{
			name: "a path in an upload name",
			path: "artifacts/upload",
			body: `{"name":"../x","size":1}`,
			code: http.StatusBadRequest,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			code, body := g.do(t, http.MethodPost, tt.path, tt.body)
			if code != tt.code {
				t.Fatalf("code = %d %s, want %d", code, body, tt.code)
			}
			if code != http.StatusOK {
				return
			}
			signed := signedURL(t, []byte(body))
			var grant gatewayapi.ArtifactURL
			if err := json.Unmarshal([]byte(body), &grant); err != nil {
				t.Fatal(err)
			}
			if signed.Path != "/agentz/"+runPrefix+tt.key || grant.Type != tt.typ {
				t.Fatalf("signed %s %s, want %s %s", signed.Path, grant.Type, tt.key, tt.typ)
			}
			headers := signed.Query().Get("X-Amz-SignedHeaders")
			if tt.signed != strings.Contains(headers, "content-length") {
				t.Fatalf("signed headers %q", headers)
			}
		})
	}

	other2 := newStepsGateway(t, requestAuth{
		actorType:       requestActorSystem,
		actorName:       "other",
		tenantNamespace: testWorkspaceNS,
	})
	code, body := other2.do(t, http.MethodPost, "artifacts/upload", `{"name":"data","size":1}`)
	if code != http.StatusForbidden {
		t.Fatalf("another Agent = %d %s", code, body)
	}
}

func TestSweepStepFilesDeletesDeletedRuns(t *testing.T) {
	t.Parallel()
	g := newStepsGateway(t, helperAgent)
	files := memblob.OpenBucket(nil)
	g.svc.files = files
	ctx := t.Context()
	keep := runPrefix + "steps-a/x/outputs/report"
	gone := []string{
		"runs/" + testOrgNamespace + "/" + testWorkspaceNS + "/deleted-uid/uploads/data",
		"runs/" + testOrgNamespace + "/" + testWorkspaceNS + "/deleted-uid/steps-b/y/main.log",
		"runs/org-gone/ws-gone/old-uid/uploads/data",
	}
	for _, key := range append([]string{keep, "org-x/immutable-skills/s/v1/SKILL.md"}, gone...) {
		if err := files.WriteAll(ctx, key, []byte("x"), nil); err != nil {
			t.Fatal(err)
		}
	}
	created := "runs/" + testOrgNamespace + "/" + testWorkspaceNS + "/created-uid/uploads/data"
	g.svc.k8sClient = interceptor.NewClient(g.k8s, interceptor.Funcs{
		List: func(ctx context.Context, c ctrlclient.WithWatch, list ctrlclient.ObjectList, opts ...ctrlclient.ListOption) error {
			if err := c.List(ctx, list, opts...); err != nil {
				return err
			}
			if (&ctrlclient.ListOptions{}).ApplyOptions(opts).Namespace != testWorkspaceNS {
				return nil
			}
			run := &agentzv1alpha1.WorkflowRun{ObjectMeta: metav1.ObjectMeta{
				Name:      "triage-2",
				Namespace: testWorkspaceNS,
				UID:       "created-uid",
			}}
			if err := c.Create(ctx, run); err != nil {
				return err
			}
			return files.WriteAll(ctx, created, []byte("x"), nil)
		},
	})
	if err := g.svc.sweepStepFiles(ctx); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{keep, created, "org-x/immutable-skills/s/v1/SKILL.md"} {
		if ok, _ := files.Exists(ctx, key); !ok {
			t.Fatalf("%s of a live run or another feature was deleted", key)
		}
	}
	for _, key := range gone {
		if ok, _ := files.Exists(ctx, key); ok {
			t.Fatalf("%s of a deleted run survived", key)
		}
	}
}

type workerRequest struct {
	method    string
	path      string
	namespace string
}

// TestWorkerIdentity denies a step pod's worker token every route that acts
// as the Agent, orchestrates or reaches the Agent's OpenCode server: the
// worker account is not the Agent's, and it holds no Organisation access.
func TestWorkerIdentity(t *testing.T) {
	t.Parallel()
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "steps-x-s",
			Namespace: testWorkspaceNS,
			UID:       "pod-uid",
		},
	}
	clientset := k8sfake.NewClientset()
	clientset.PrependReactor("create", "tokenreviews", func(action k8stesting.Action) (bool, runtime.Object, error) {
		review := action.(k8stesting.CreateAction).GetObject().(*authenticationv1.TokenReview)
		review.Status = podToken(pod, pod.UID)
		return true, review, nil
	})
	// The worker account has no RBAC bindings, so every review denies it.
	clientset.PrependReactor("create", "subjectaccessreviews", func(action k8stesting.Action) (bool, runtime.Object, error) {
		return true, action.(k8stesting.CreateAction).GetObject(), nil
	})
	tenant := &agentzv1alpha1.Tenant{
		ObjectMeta: metav1.ObjectMeta{Name: testOrgNamespace},
		Status:     agentzv1alpha1.TenantStatus{Namespace: testOrgNamespace},
	}
	svc := &Service{
		k8sClient: newStepsGateway(t, helperAgent, tenant).k8s,
		k8s:       clientset,
		cfg:       Config{InternalK8sTokenAudience: "gateway-aud"},
	}
	router := chi.NewRouter()
	authenticate := func(w http.ResponseWriter, r *http.Request) {
		if _, err := svc.resolveRequestAuth(r); err != nil {
			var apiErr *apiutil.APIError
			if !errors.As(err, &apiErr) {
				t.Errorf("%s %s: %v", r.Method, r.URL.Path, err)
				return
			}
			apiutil.WriteError(w, r, apiErr)
			return
		}
		w.WriteHeader(http.StatusOK)
	}
	run := "/api/workflow/{agentName}/{workflowName}/run/{runName}"
	patterns := []string{
		run + "/batches",
		run + "/steps",
		run + "/steps/receive",
		run + "/status",
		run + "/artifacts/download",
		"/api/workflow/{agentName}",
		"/api/opencode/{agentName}/*",
	}
	for _, pattern := range patterns {
		router.HandleFunc(pattern, authenticate)
	}

	requests := []workerRequest{
		{
			method: http.MethodPost,
			path:   "/api/workflow/helper/triage/run/triage-1/batches",
		},
		{method: http.MethodGet, path: "/api/workflow/helper/triage/run/triage-1/steps"},
		{
			method: http.MethodPost,
			path:   "/api/workflow/helper/triage/run/triage-1/steps/receive",
		},
		{
			method: http.MethodPatch,
			path:   "/api/workflow/helper/triage/run/triage-1/status",
		},
		{
			method: http.MethodPost,
			path:   "/api/workflow/helper/triage/run/triage-1/artifacts/download",
		},
		{method: http.MethodPost, path: "/api/workflow/helper"},
		{method: http.MethodPost, path: "/api/opencode/helper/api/session"},
		{
			method:    http.MethodPost,
			path:      "/api/workflow/helper/triage/run/triage-1/batches",
			namespace: testOrgNamespace,
		},
	}
	for _, tt := range requests {
		req := httptest.NewRequest(tt.method, tt.path, strings.NewReader("{}"))
		req.Header.Set("Authorization", "Bearer worker")
		if tt.namespace != "" {
			req.Header.Set("X-AgentZ-Tenant-Namespace", tt.namespace)
		}
		res := httptest.NewRecorder()
		router.ServeHTTP(res, req)
		if res.Code != http.StatusForbidden {
			t.Errorf("%s %s (tenant %q) = %d %s, want 403", tt.method, tt.path, tt.namespace, res.Code, res.Body)
		}
	}
}

type downloadCase struct {
	name     string
	body     string
	code     int
	key      string
	filename string
}

func TestRunFileDownload(t *testing.T) {
	t.Parallel()
	g := newStepsGateway(t, helperUser)
	run := &agentzv1alpha1.WorkflowRun{}
	err := g.k8s.Get(t.Context(), ctrlclient.ObjectKey{Namespace: testWorkspaceNS, Name: "triage-1"}, run)
	if err != nil {
		t.Fatal(err)
	}
	outputs := []gatewayapi.StepOutput{
		output("report", gatewayapi.StepOutputTypeFile),
		output("tree", gatewayapi.StepOutputTypeDirectory),
		output("missing", gatewayapi.StepOutputTypeFile),
	}
	gather := batchOf(t, g, run, "gather", true, nil, fileStep("x", nil, outputs...))
	stored := memblob.OpenBucket(nil)
	for _, key := range []string{"x/outputs/report", "x/outputs/tree", "x/main.log"} {
		err := stored.WriteAll(t.Context(), runPrefix+gather.Name+"/"+key, []byte("x"), nil)
		if err != nil {
			t.Fatal(err)
		}
	}
	// Downloads are signed for the public endpoint, never read through it.
	g.svc.downloads, g.svc.files = g.svc.files, stored
	step := `"step_id":"` + gather.Name + `.x"`

	tests := []downloadCase{
		{
			name:     "a file",
			body:     `{` + step + `,"output":"report"}`,
			code:     http.StatusOK,
			key:      "x/outputs/report",
			filename: "report",
		},
		{
			name:     "a directory",
			body:     `{` + step + `,"output":"tree"}`,
			code:     http.StatusOK,
			key:      "x/outputs/tree",
			filename: "tree.tar.gz",
		},
		{
			name:     "a log",
			body:     `{` + step + `,"log":true}`,
			code:     http.StatusOK,
			key:      "x/main.log",
			filename: "x.log",
		},
		{
			name: "a file never stored",
			body: `{` + step + `,"output":"missing"}`,
			code: http.StatusNotFound,
		},
		{
			name: "an undeclared file",
			body: `{` + step + `,"output":"secret"}`,
			code: http.StatusBadRequest,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			code, body := g.do(t, http.MethodPost, "files/download", tt.body)
			if code != tt.code {
				t.Fatalf("code = %d %s, want %d", code, body, tt.code)
			}
			if code != http.StatusOK {
				return
			}
			signed := signedURL(t, []byte(body))
			if signed.Host != "bucket.test" || signed.Path != "/agentz/"+runPrefix+gather.Name+"/"+tt.key {
				t.Fatalf("signed %s%s", signed.Host, signed.Path)
			}
			got := signed.Query().Get("response-content-disposition")
			if got != "attachment; filename="+tt.filename {
				t.Fatalf("content disposition %q", got)
			}
		})
	}
}

// TestRunFileDownloadIsForPeople keeps Agent tokens off the people's download
// route. Agents have their own.
func TestRunFileDownloadIsForPeople(t *testing.T) {
	t.Parallel()
	run := "/api/workflow/{agentName}/{workflowName}/run/{runName}"
	agentAccess := map[string]bool{
		run + "/artifacts/download": true,
		run + "/files/download":     false,
	}
	for pattern, want := range agentAccess {
		routes := chi.NewRouteContext()
		routes.URLParams.Add("agentName", "helper")
		routes.RoutePatterns = []string{pattern}
		req := httptest.NewRequest(http.MethodPost, "/", nil)
		req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, routes))
		if _, _, ok := agentRequestAccess(req); ok != want {
			t.Errorf("Agent access to %s = %v, want %v", pattern, ok, want)
		}
	}
}

// TestSubmitStagesSkills archives each skill a batch's sub-agents load into
// the run's files once, as one directory Argo unpacks, and lets the step's
// plugin load it from there.
func TestSubmitStagesSkills(t *testing.T) {
	t.Parallel()
	queue := tenantQueue("4")
	queue.Spec.ResourceGroups[1].Flavors[0].Name = "agentz-subagent"
	g := newStepsGateway(t, helperAgent, helperQueue(), queue)
	files := memblob.OpenBucket(nil)
	g.svc.files = files
	ctx := t.Context()
	stored := map[string]string{
		"SKILL.md":         "---\nname: pdf\n---\n",
		"scripts/split.sh": "echo split",
	}
	for name, content := range stored {
		err := files.WriteAll(ctx, "org-acme/immutable-skills/pdf/v3/"+name, []byte(content), nil)
		if err != nil {
			t.Fatal(err)
		}
	}
	templates := &wfv1.WorkflowTemplate{}
	err := g.k8s.Get(ctx, ctrlclient.ObjectKey{Namespace: testWorkspaceNS, Name: "helper-steps"}, templates)
	if err != nil {
		t.Fatal(err)
	}
	key := steps.SkillsDir + "org-acme/immutable-skills/pdf/v3"
	subagent := &templates.Spec.Templates[1]
	subagent.Inputs.Artifacts = wfv1.Artifacts{{
		Name:    "skill-pdf",
		Path:    "/var/lib/agentz/skills/immutable/pdf",
		Archive: &wfv1.ArchiveStrategy{Tar: &wfv1.TarStrategy{}},
		ArtifactLocation: wfv1.ArtifactLocation{
			Plugin: &wfv1.PluginArtifact{
				Name:          agentzv1alpha1.StepArtifactPlugin,
				Configuration: "directory",
				Key:           key,
			},
		},
	}}
	if err := g.k8s.Update(ctx, templates); err != nil {
		t.Fatal(err)
	}

	for range 2 {
		code, body := g.do(t, http.MethodPost, "batches", subagentStep(""))
		if code != http.StatusOK {
			t.Fatalf("submit = %d %s", code, body)
		}
	}
	archive, err := files.ReadAll(ctx, runPrefix+key)
	if err != nil {
		t.Fatalf("staged skill: %v", err)
	}
	zr, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(zr)
	unpacked := map[string]string{}
	for {
		header, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		content, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		name, ok := strings.CutPrefix(header.Name, "skill/")
		if !ok || header.Mode != 0o644 {
			t.Fatalf("entry %s mode %o, want files of one directory", header.Name, header.Mode)
		}
		unpacked[name] = string(content)
	}
	if !maps.Equal(unpacked, stored) {
		t.Fatalf("staged skill holds %v, want %v", unpacked, stored)
	}
}
