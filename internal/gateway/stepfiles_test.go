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
	"slices"
	"strings"
	"sync"
	"testing"

	wfv1 "github.com/argoproj/argo-workflows/v4/pkg/apis/workflow/v1alpha1"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/go-chi/chi/v5"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"
	authenticationv1 "k8s.io/api/authentication/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	k8sfake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/steps"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

const runPrefix = "runs/" + testOrgNamespace + "/" + testWorkspaceNS + "/steps-run-uid/"

// memFiles is an in-memory step file bucket.
type memFiles struct {
	mu      sync.Mutex
	objects map[string][]byte
}

func newMemFiles() *memFiles {
	return &memFiles{objects: map[string][]byte{}}
}

func (m *memFiles) write(key, content string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.objects[key] = []byte(content)
}

func (m *memFiles) read(key string) ([]byte, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	content, ok := m.objects[key]
	return content, ok
}

func (m *memFiles) HeadObject(_ context.Context, in *s3.HeadObjectInput, _ ...func(*s3.Options)) (*s3.HeadObjectOutput, error) {
	if _, ok := m.read(*in.Key); !ok {
		return nil, &s3types.NotFound{}
	}
	return &s3.HeadObjectOutput{}, nil
}

func (m *memFiles) GetObject(_ context.Context, in *s3.GetObjectInput, _ ...func(*s3.Options)) (*s3.GetObjectOutput, error) {
	content, ok := m.read(*in.Key)
	if !ok {
		return nil, &s3types.NoSuchKey{}
	}
	return &s3.GetObjectOutput{Body: io.NopCloser(bytes.NewReader(content))}, nil
}

func (m *memFiles) PutObject(_ context.Context, in *s3.PutObjectInput, _ ...func(*s3.Options)) (*s3.PutObjectOutput, error) {
	content, err := io.ReadAll(in.Body)
	if err != nil {
		return nil, err
	}
	m.write(*in.Key, string(content))
	return &s3.PutObjectOutput{}, nil
}

func (m *memFiles) DeleteObject(_ context.Context, in *s3.DeleteObjectInput, _ ...func(*s3.Options)) (*s3.DeleteObjectOutput, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.objects, *in.Key)
	return &s3.DeleteObjectOutput{}, nil
}

// ListObjectsV2 lists keys and common prefixes in S3 order.
func (m *memFiles) ListObjectsV2(_ context.Context, in *s3.ListObjectsV2Input, _ ...func(*s3.Options)) (*s3.ListObjectsV2Output, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	prefix, delimiter := aws.ToString(in.Prefix), aws.ToString(in.Delimiter)
	out := &s3.ListObjectsV2Output{}
	var lastDir string
	for _, key := range slices.Sorted(maps.Keys(m.objects)) {
		rest, ok := strings.CutPrefix(key, prefix)
		if !ok {
			continue
		}
		dir, _, nested := strings.Cut(rest, delimiter)
		if delimiter != "" && nested {
			dir = prefix + dir + delimiter
			if dir == lastDir || dir <= aws.ToString(in.StartAfter) {
				continue
			}
			out.CommonPrefixes = append(out.CommonPrefixes, s3types.CommonPrefix{Prefix: &dir})
			lastDir = dir
			continue
		}
		out.Contents = append(out.Contents, s3types.Object{
			Key:  aws.String(key),
			Size: aws.Int64(int64(len(m.objects[key]))),
		})
	}
	return out, nil
}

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
	scope := steps.WorkflowOwner(run)
	scope.UID = "steps-" + run.UID
	if err := g.k8s.Create(t.Context(), scope); err != nil && !apierrors.IsAlreadyExists(err) {
		t.Fatal(err)
	}
	req := gatewayapi.SubmitStepsRequest{BatchKey: key, Rationale: key, Steps: defs}
	parts, errs, err := steps.Plan(req, earlier, "")
	if err != nil || len(errs) > 0 || len(parts) != 1 {
		t.Fatal(errs, err)
	}
	b, errs := parts[0].Resolve(scope, run, []string{"collect"}, earlier, templates)
	if len(errs) > 0 {
		t.Fatal(errs)
	}
	wf := steps.Compile(scope, testOrgNamespace, b, templates, "gateway-aud")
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
		Spec: corev1.PodSpec{ServiceAccountName: "helper.worker"},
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
			Username: "system:serviceaccount:" + pod.Namespace + ":helper.worker",
			Extra: map[string]authenticationv1.ExtraValue{
				"authentication.kubernetes.io/pod-name": {pod.Name},
				"authentication.kubernetes.io/pod-uid":  {string(uid)},
			},
		},
	}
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

// TestStepArtifactAuthorizesThePod signs a file only for the live pod its
// token names, and only for a file that pod's step declared.
func TestStepArtifactAuthorizesThePod(t *testing.T) {
	t.Parallel()
	g := newStepsGateway(t, helperAgent)
	run := g.run(t)
	report := fileStep("x", nil, gatewayapi.StepOutput{Name: "report", Type: gatewayapi.StepOutputTypeFile})
	gather := batchOf(t, g, run, "gather", true, nil, report)
	x := gather.Name + ".x"
	inputs := []gatewayapi.StepInput{{
		Name: "report",
		From: gatewayapi.ArtifactRef{StepId: &x, Output: new("report")},
	}}
	summarize := fileStep("a", inputs, gatewayapi.StepOutput{Name: "summary", Type: gatewayapi.StepOutputTypeFile})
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
	secret := fileStep("z", nil, gatewayapi.StepOutput{Name: "secret", Type: gatewayapi.StepOutputTypeFile})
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
	g.svc.kube.clientset = clientset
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

// TestOrchestratorArtifacts signs the orchestrator's downloads and uploads of
// its own run's files, and refuses other runs' steps and oversized uploads.
func TestOrchestratorArtifacts(t *testing.T) {
	t.Parallel()
	g := newStepsGateway(t, helperAgent)
	run := g.run(t)
	tree := fileStep("x", nil, gatewayapi.StepOutput{Name: "tree", Type: gatewayapi.StepOutputTypeDirectory})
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
	secret := fileStep("z", nil, gatewayapi.StepOutput{Name: "secret", Type: gatewayapi.StepOutputTypeFile})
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
			body: `{"upload":"` + uploadDigest + `"}`,
			code: http.StatusOK,
			key:  "uploads/" + uploadDigest,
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
			body:   `{"name":"` + uploadDigest + `","size":10}`,
			code:   http.StatusOK,
			key:    "uploads/" + uploadDigest,
			typ:    gatewayapi.StepOutputTypeFile,
			signed: true,
		},
		{
			name: "an upload over 5 GiB",
			path: "artifacts/upload",
			body: `{"name":"` + uploadDigest + `","size":5368709121}`,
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
}

func stepRunClient(t *testing.T, runs ...ctrlclient.Object) ctrlclient.WithWatch {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := agentzv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	return fake.NewClientBuilder().WithScheme(scheme).WithObjects(runs...).Build()
}

// TestSweepStepFilesDeletesDeletedRuns deletes only the files of runs that no
// longer exist, sparing runs created during the sweep and other features.
func TestSweepStepFilesDeletesDeletedRuns(t *testing.T) {
	t.Parallel()
	files := newMemFiles()
	s := &Service{}
	s.storage.files = files
	ctx := t.Context()
	keep := runPrefix + "steps-a/x/outputs/report"
	gone := []string{
		"runs/" + testOrgNamespace + "/" + testWorkspaceNS + "/deleted-uid/uploads/data",
		"runs/" + testOrgNamespace + "/" + testWorkspaceNS + "/deleted-uid/steps-b/y/main.log",
		"runs/org-gone/ws-gone/old-uid/uploads/data",
	}
	for _, key := range append([]string{keep, "org-x/immutable-skills/s/v1/SKILL.md"}, gone...) {
		files.write(key, "x")
	}
	created := "runs/" + testOrgNamespace + "/" + testWorkspaceNS + "/created-uid/uploads/data"
	live := &agentzv1alpha1.StepRun{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "triage-1",
			Namespace: testWorkspaceNS,
			UID:       "steps-run-uid",
		},
	}
	s.kube.client = interceptor.NewClient(stepRunClient(t, live), interceptor.Funcs{
		List: func(ctx context.Context, c ctrlclient.WithWatch, list ctrlclient.ObjectList, opts ...ctrlclient.ListOption) error {
			if err := c.List(ctx, list, opts...); err != nil {
				return err
			}
			if (&ctrlclient.ListOptions{}).ApplyOptions(opts).Namespace != testWorkspaceNS {
				return nil
			}
			run := &agentzv1alpha1.StepRun{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "triage-2",
					Namespace: testWorkspaceNS,
					UID:       "created-uid",
				},
			}
			if err := c.Create(ctx, run); err != nil {
				return err
			}
			files.write(created, "x")
			return nil
		},
	})
	job := &river.Job[stepFileArgs]{JobRow: &rivertype.JobRow{}}
	if err := s.sweepStepFiles(ctx, job); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{keep, created, "org-x/immutable-skills/s/v1/SKILL.md"} {
		if _, ok := files.read(key); !ok {
			t.Fatalf("%s of a live run or another feature was deleted", key)
		}
	}
	for _, key := range gone {
		if _, ok := files.read(key); ok {
			t.Fatalf("%s of a deleted run survived", key)
		}
	}
}

// TestSweepStepFilesResumesAtSiblings skips the completed part of the walk,
// including late uploads, then picks those up on the next full sweep.
func TestSweepStepFilesResumesAtSiblings(t *testing.T) {
	t.Parallel()
	files := newMemFiles()
	s := &Service{}
	s.storage.files = files
	s.kube.client = stepRunClient(t)
	late := []string{"runs/a/ws/old/x", "runs/b/aa/old/x", "runs/b/bb/first/x"}
	remaining := []string{"runs/b/bb/second/x", "runs/b/cc/old/x", "runs/c/dd/old/x"}
	for _, key := range slices.Concat(late, remaining) {
		files.write(key, "x")
	}
	row := &rivertype.JobRow{
		Metadata: []byte(`{"output":{"after":"runs/b/bb/first/"}}`),
	}
	job := &river.Job[stepFileArgs]{JobRow: row}
	if err := s.sweepStepFiles(t.Context(), job); err != nil {
		t.Fatal(err)
	}
	if got := slices.Sorted(maps.Keys(files.objects)); !slices.Equal(got, late) {
		t.Fatalf("remaining after resume = %v, want %v", got, late)
	}
	row.Metadata = nil
	if err := s.sweepStepFiles(t.Context(), job); err != nil {
		t.Fatal(err)
	}
	if len(files.objects) != 0 {
		t.Fatal("missed late uploads on the next sweep")
	}
}

type faultyStepFiles struct{ *memFiles }

// ListObjectsV2 simulates an incomplete listing and an object outside the requested run.
func (m faultyStepFiles) ListObjectsV2(ctx context.Context, in *s3.ListObjectsV2Input, opts ...func(*s3.Options)) (*s3.ListObjectsV2Output, error) {
	out, err := m.memFiles.ListObjectsV2(ctx, in, opts...)
	if err != nil {
		return nil, err
	}
	switch aws.ToString(in.Prefix) {
	case "runs/a/partial/":
		if in.ContinuationToken != nil {
			return nil, errors.New("page unavailable")
		}
		out.CommonPrefixes = out.CommonPrefixes[:1]
		out.IsTruncated = new(true)
		out.NextContinuationToken = aws.String("more")
	case "runs/a/wrong/old/":
		out.Contents = []s3types.Object{{Key: aws.String("org-b/immutable-skills/file")}}
	}
	return out, nil
}

// TestSweepStepFilesPartialFailure preserves unverified objects while letting
// healthy workspaces and tenants make progress.
func TestSweepStepFilesPartialFailure(t *testing.T) {
	t.Parallel()
	files := newMemFiles()
	s := &Service{}
	s.storage.files = faultyStepFiles{files}
	keep := []string{
		"org-b/immutable-skills/file",
		"runs/a/blocked/unknown/x",
		"runs/a/partial/unknown/x",
		"runs/a/wrong/old/x",
	}
	healthy := []string{"runs/a/partial/known/x", "runs/a/zzz/old/x", "runs/b/gone/old/x"}
	for _, key := range slices.Concat(keep, healthy) {
		files.write(key, "x")
	}
	kube := stepRunClient(t)
	s.kube.client = interceptor.NewClient(kube, interceptor.Funcs{
		List: func(ctx context.Context, c ctrlclient.WithWatch, list ctrlclient.ObjectList, opts ...ctrlclient.ListOption) error {
			if (&ctrlclient.ListOptions{}).ApplyOptions(opts).Namespace == "blocked" {
				return errors.New("list failed")
			}
			return c.List(ctx, list, opts...)
		},
	})
	job := &river.Job[stepFileArgs]{JobRow: &rivertype.JobRow{}}
	if err := s.sweepStepFiles(t.Context(), job); err == nil {
		t.Fatal("partial sweep succeeded")
	}
	if got := slices.Sorted(maps.Keys(files.objects)); !slices.Equal(got, keep) {
		t.Fatalf("remaining after partial sweep = %v, want %v", got, keep)
	}
	s.storage.files = files
	s.kube.client = kube
	if err := s.sweepStepFiles(t.Context(), job); err != nil {
		t.Fatal(err)
	}
	if len(files.objects) != 1 || files.objects[keep[0]] == nil {
		t.Fatalf("remaining after retry = %v, want only %s", files.objects, keep[0])
	}
}

// TestSweepStepFilesRejectsInvalidCheckpoint prevents a stored cursor from
// redirecting cleanup outside the run hierarchy.
func TestSweepStepFilesRejectsInvalidCheckpoint(t *testing.T) {
	t.Parallel()
	s := &Service{}
	row := &rivertype.JobRow{
		Metadata: []byte(`{"output":{"after":"runs/../immutable-skills/version/"}}`),
	}
	job := &river.Job[stepFileArgs]{JobRow: row}
	if err := s.sweepStepFiles(t.Context(), job); err == nil {
		t.Fatal("accepted a cursor outside the run hierarchy")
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
		Spec: corev1.PodSpec{ServiceAccountName: "helper.worker"},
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
		kube: kubeClients{
			client:    newStepsGateway(t, helperAgent, tenant).k8s,
			clientset: clientset,
		},
		cfg: Config{InternalK8sTokenAudience: "gateway-aud"},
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
	router.HandleFunc("/api/agent/{agentName}/steps/{scope}/{scopeId}/batches", authenticate)
	router.HandleFunc("/api/opencode/{agentName}/*", authenticate)

	requests := []workerRequest{
		{
			method: http.MethodPost,
			path:   "/api/agent/helper/steps/workflow/triage-1/batches",
		},
		{method: http.MethodPost, path: "/api/opencode/helper/api/session"},
		{
			method:    http.MethodPost,
			path:      "/api/agent/helper/steps/workflow/triage-1/batches",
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

// TestRunFileDownload signs a public attachment URL for a stored file, and
// refuses files never stored or never declared.
func TestRunFileDownload(t *testing.T) {
	t.Parallel()
	g := newStepsGateway(t, helperUser)
	run := g.run(t)
	outputs := []gatewayapi.StepOutput{
		{Name: "report", Type: gatewayapi.StepOutputTypeFile},
		{Name: "tree", Type: gatewayapi.StepOutputTypeDirectory},
		{Name: "missing", Type: gatewayapi.StepOutputTypeFile},
	}
	gather := batchOf(t, g, run, "gather", true, nil, fileStep("x", nil, outputs...))
	stored := newMemFiles()
	for _, key := range []string{"x/outputs/report", "x/outputs/tree", "x/main.log"} {
		stored.write(runPrefix+gather.Name+"/"+key, "x")
	}
	g.svc.storage.files = stored
	g.svc.cfg.FilesPublicEndpoint = "https://downloads.test"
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
			path := "/agentz/" + runPrefix + gather.Name + "/" + tt.key
			if signed.Host != "downloads.test" || signed.Scheme != "https" || signed.Path != path {
				t.Fatalf("signed %s%s", signed.Host, signed.Path)
			}
			got := signed.Query().Get("response-content-disposition")
			if got != "attachment; filename="+tt.filename {
				t.Fatalf("content disposition %q", got)
			}
		})
	}
}

type agentRouteCase struct {
	method  string
	pattern string
	verb    string
}

// TestAgentRunRoutes lets an Agent start, read and cancel its runs and
// download their files, but keeps it off the people's download and delete
// routes.
func TestAgentRunRoutes(t *testing.T) {
	t.Parallel()
	run := "/api/workflow/{agentName}/{workflowName}/run"
	tests := []agentRouteCase{
		{http.MethodGet, run, "list-workflow-runs"},
		{http.MethodPost, run, "start-workflow-run"},
		{http.MethodGet, run + "/{runName}", "get-workflow-run"},
		{http.MethodPost, run + "/{runName}/cancel", "cancel-workflow-run"},
		{http.MethodPost, "/api/workflow/{agentName}/{workflowName}/schedule/{scheduleName}/run", "start-workflow-run"},
		{
			method:  http.MethodPost,
			pattern: "/api/agent/{agentName}/steps/{scope}/{scopeId}/artifacts/download",
			verb:    "get-artifact",
		},
		{http.MethodDelete, run + "/{runName}", ""},
		{
			method:  http.MethodPost,
			pattern: "/api/agent/{agentName}/steps/{scope}/{scopeId}/files/download",
		},
	}
	for _, tt := range tests {
		routes := chi.NewRouteContext()
		routes.URLParams.Add("agentName", "helper")
		routes.RoutePatterns = []string{tt.pattern}
		req := httptest.NewRequest(tt.method, "/", nil)
		req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, routes))
		if _, verb, _ := agentRequestAccess(req); verb != tt.verb {
			t.Errorf("Agent %s %s = %q, want %q", tt.method, tt.pattern, verb, tt.verb)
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
	files := newMemFiles()
	g.svc.storage.files = files
	ctx := t.Context()
	stored := map[string]string{
		"SKILL.md":         "---\nname: pdf\n---\n",
		"scripts/split.sh": "echo split",
	}
	for name, content := range stored {
		files.write("org-acme/immutable-skills/pdf/v3/"+name, content)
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
		code, body := g.do(t, http.MethodPost, "batches", subagentStep)
		if code != http.StatusOK {
			t.Fatalf("submit = %d %s", code, body)
		}
	}
	archive, ok := files.read(runPrefix + key)
	if !ok {
		t.Fatal("skill was not staged")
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

// TestSharedBucketSweepKeepsOtherClustersFiles deletes the files of runs this
// cluster deleted, and no files of a Workspace it does not have.
func TestSharedBucketSweepKeepsOtherClustersFiles(t *testing.T) {
	t.Parallel()
	scheme := runtime.NewScheme()
	if err := errors.Join(corev1.AddToScheme(scheme), agentzv1alpha1.AddToScheme(scheme)); err != nil {
		t.Fatal(err)
	}
	files := newMemFiles()
	s := &Service{}
	s.storage.files = files
	s.kube.client = fake.NewClientBuilder().WithScheme(scheme).WithObjects(
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: testWorkspaceNS}},
		&agentzv1alpha1.StepRun{
			ObjectMeta: metav1.ObjectMeta{Name: "run", Namespace: testWorkspaceNS, UID: "steps-run-uid"},
		},
	).Build()
	deleted := "runs/" + testOrgNamespace + "/" + testWorkspaceNS + "/deleted-uid/x"
	elsewhere := "runs/" + testOrgNamespace + "/ws-elsewhere/live-uid/x"
	for _, key := range []string{runPrefix + "x", deleted, elsewhere} {
		files.write(key, "x")
	}
	sweep := stepFileSweep{shared: true}
	if done, err := sweep.advance(t.Context(), s); err != nil || !done || sweep.Failed != 0 {
		t.Fatalf("sweep = %v, %v with %d failures", done, err, sweep.Failed)
	}
	for key, want := range map[string]bool{runPrefix + "x": true, deleted: false, elsewhere: true} {
		if _, ok := files.read(key); ok != want {
			t.Errorf("%s kept = %v, want %v", key, ok, want)
		}
	}
}
