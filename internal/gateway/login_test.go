package gateway

import (
	"context"
	"slices"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/accuknox/agentz/internal/custody/custodytest"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// TestWebsiteLogin covers creating and replacing a login on Hosted.
func TestWebsiteLogin(t *testing.T) {
	t.Parallel()
	scheme := runtime.NewScheme()
	if err := agentzv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	agent := &agentzv1alpha1.Agent{
		ObjectMeta: metav1.ObjectMeta{Name: "agent", Namespace: testWorkspaceNS},
		Spec:       agentzv1alpha1.AgentSpec{Env: []corev1.EnvVar{{Name: "OTHER", Value: "x"}}},
	}
	var patchErr error
	funcs := interceptor.Funcs{
		Patch: func(ctx context.Context, c ctrlclient.WithWatch, obj ctrlclient.Object, patch ctrlclient.Patch, opts ...ctrlclient.PatchOption) error {
			if patchErr != nil {
				return patchErr
			}
			return c.Patch(ctx, obj, patch, opts...)
		},
	}
	kube := fake.NewClientBuilder().WithScheme(scheme).WithObjects(agent).WithInterceptorFuncs(funcs).Build()
	bao, kv := custodytest.New(t)
	svc := &Service{kube: kubeClients{client: kube}, baoKV: kv}
	tenant := &agentzv1alpha1.Tenant{
		ObjectMeta: metav1.ObjectMeta{Name: "tenant", UID: "tenant"},
	}
	request := func(password string, hosts ...string) gatewayapi.CreateSecretRequest {
		return gatewayapi.CreateSecretRequest{
			Type:  gatewayapi.SecretTypeLogin,
			Key:   "GITHUB",
			Hosts: hosts,
			Login: &gatewayapi.SecretLogin{Username: "me@example.com", Password: password},
		}
	}
	create := func(req gatewayapi.CreateSecretRequest) (*agentzv1alpha1.Secret, error) {
		claims := gatewayClaims{UserID: "first"}
		secret, _, apiErr := svc.newAgentSecret(t.Context(), testWorkspaceNS, tenant, "agent", claims, req, false)
		if apiErr != nil {
			return nil, apiErr
		}
		return secret, nil
	}

	for _, hosts := range [][]string{{"*.example.com"}, {"203.0.113.0/24"}} {
		if _, err := create(request("p", hosts...)); err == nil {
			t.Errorf("a login was created for %v", hosts)
		}
	}
	for _, password := range []string{"", "two\nlines"} {
		if _, err := create(request(password, "example.com")); err == nil {
			t.Errorf("a login was created with password %q", password)
		}
	}
	created, err := create(request(" first ", "example.com"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := create(request("again", "example.com")); err == nil {
		t.Fatal("creating a login replaced another")
	}
	if !strings.Contains(bao.Dump(), `" first "`) {
		t.Fatal("the password was changed")
	}
	if err := kube.Get(t.Context(), ctrlclient.ObjectKeyFromObject(agent), agent); err != nil {
		t.Fatal(err)
	}
	if len(agent.Spec.Env) != 1 {
		t.Fatalf("a login reached the agent's environment: %v", agent.Spec.Env)
	}
	if item := svc.secretListItem(*created, nil); item.Type != gatewayapi.SecretTypeLogin {
		t.Fatalf("listed type = %q", item.Type)
	}

	_, apiErr := svc.replaceLogin(t.Context(), testWorkspaceNS, "agent", "second", request("x", "evil.test"))
	if apiErr == nil {
		t.Fatal("a replacement moved the login to another website")
	}
	_, apiErr = svc.replaceLogin(t.Context(), testWorkspaceNS, "other", "second", request("x", "example.com"))
	if apiErr == nil {
		t.Fatal("a replacement changed another agent's login")
	}
	patchErr = apierrors.NewConflict(schema.GroupResource{Resource: "secrets"}, created.Name, nil)
	_, apiErr = svc.replaceLogin(t.Context(), testWorkspaceNS, "agent", "second", request("refused", "example.com"))
	if apiErr == nil {
		t.Fatal("a conflicting replacement succeeded")
	}
	if strings.Contains(bao.Dump(), "refused") {
		t.Fatal("a refused password was kept")
	}
	patchErr = nil

	replaced, apiErr := svc.replaceLogin(t.Context(), testWorkspaceNS, "agent", "second", request("second", "example.com"))
	if apiErr != nil {
		t.Fatal(apiErr)
	}
	saved := &agentzv1alpha1.Secret{}
	if err := kube.Get(t.Context(), ctrlclient.ObjectKeyFromObject(created), saved); err != nil {
		t.Fatal(err)
	}
	spec := saved.Spec
	inPlace := saved.UID == created.UID && spec.Revision == replaced.Spec.Revision && spec.Revision != created.Spec.Revision
	if !inPlace || !slices.Equal(spec.SupersededRevisions, []string{created.Spec.Revision}) {
		t.Fatalf("after replacement: %+v", spec)
	}
	if spec.CreatedByUserID != "first" || spec.LastModifiedByUserID != "second" {
		t.Fatalf("audit = %+v", spec.ResourceAudit)
	}
}
