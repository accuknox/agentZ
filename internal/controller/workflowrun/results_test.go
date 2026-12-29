package workflowrun

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/accuknox/agentz/internal/skill"
	"github.com/accuknox/agentz/internal/workflow/results"
	api "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

func TestWorkerResultRequiredBeforePruning(t *testing.T) {
	ctx := t.Context()
	scheme := runtime.NewScheme()
	if err := api.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	namespace := api.ScopeNamespace(api.ResourceScopeWorkspace, "workspace")
	workspace := &api.Workspace{
		ObjectMeta: metav1.ObjectMeta{Name: namespace, UID: "workspace-uid"},
		Spec: api.WorkspaceSpec{
			WorkspaceID:    "workspace",
			OrganizationID: "org",
			Type:           api.WorkspaceTypeGeneral,
		},
	}
	installation := &api.Installation{
		ObjectMeta: metav1.ObjectMeta{Name: api.InstallationName},
		Spec: api.InstallationSpec{
			Identity: &api.InstallationIdentity{
				InstallationID: uuid.NewString(),
				OrganizationID: "org",
			},
		},
	}
	ended := metav1.Now()
	run := &api.WorkflowRun{
		ObjectMeta: metav1.ObjectMeta{
			Name:       "run",
			Namespace:  namespace,
			UID:        "run-uid",
			Finalizers: []string{api.WorkflowRunSessionFinalizer},
		},
		Spec: api.WorkflowRunSpec{
			AgentName:    "agent",
			WorkflowName: "digest",
			Delivery: &api.WorkflowDelivery{
				WorkspaceUID:     string(workspace.UID),
				AgentUID:         "agent-uid",
				ActorID:          "actor",
				SessionID:        "ses_original",
				SessionCreatedAt: 1,
			},
		},
		Status: api.WorkflowRunStatus{
			Phase:       api.WorkflowRunPhaseSucceeded,
			CompletedAt: &ended,
			Message:     "saved result",
		},
	}
	kube := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(run).WithObjects(workspace, installation, run).Build()
	req := ctrl.Request{NamespacedName: client.ObjectKeyFromObject(run)}
	if err := kube.Delete(ctx, run); err != nil {
		t.Fatal(err)
	}
	var stored []byte
	save := func(ctx context.Context, code int) error {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			conditional := r.Method == "PUT" && r.Header.Get("If-None-Match") == "*"
			if !conditional || !strings.HasSuffix(r.URL.Path, "/workspace-uid/run-uid") {
				t.Errorf("unexpected storage request %s %s", r.Method, r.URL.Path)
			}
			if code == http.StatusOK {
				stored, _ = io.ReadAll(r.Body)
			}
			w.WriteHeader(code)
		}))
		defer server.Close()
		files, err := (skill.Config{
			Endpoint:        server.URL,
			Region:          "test",
			Bucket:          "test",
			AccessKeyID:     "test",
			SecretAccessKey: "test",
		}).S3(ctx)
		if err != nil {
			return err
		}
		r := Reconciler{
			Client:    kube,
			APIReader: kube,
			Results:   &results.Store{Reader: kube, Files: files, Bucket: "test"},
		}
		_, err = r.Reconcile(ctx, req)
		return err
	}
	if err := save(ctx, http.StatusForbidden); err == nil {
		t.Fatal("storage failure accepted")
	}
	var retained api.WorkflowRun
	err := kube.Get(ctx, req.NamespacedName, &retained)
	succeeded := retained.Status.Phase == api.WorkflowRunPhaseSucceeded
	if err != nil || !succeeded || len(retained.Finalizers) == 0 {
		t.Fatalf("failed save lost the run or changed execution status: %v, %v", retained.Status, err)
	}
	if err := save(ctx, http.StatusOK); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(stored), "saved result") {
		t.Fatal("result not stored")
	}
	if err := kube.Get(ctx, req.NamespacedName, &retained); !apierrors.IsNotFound(err) {
		t.Fatalf("pruned run still exists: %v", err)
	}
}
