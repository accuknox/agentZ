package gateway

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/accuknox/agentz/internal/custody/custodytest"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// loginFixture holds one login of one agent, with the password "old".
type loginFixture struct {
	svc   *Service
	kube  ctrlclient.Client
	bao   *custodytest.OpenBao
	login *agentzv1alpha1.Secret
}

func loginRequest(password, host string) gatewayapi.CreateSecretRequest {
	return gatewayapi.CreateSecretRequest{
		Type:  gatewayapi.SecretTypeLogin,
		Key:   "GITHUB",
		Hosts: []string{host},
		Login: &gatewayapi.SecretLogin{Username: "me@example.com", Password: password},
	}
}

func newLoginFixture(t *testing.T) *loginFixture {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := agentzv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	agent := &agentzv1alpha1.Agent{
		ObjectMeta: metav1.ObjectMeta{Name: "agent", Namespace: testWorkspaceNS},
	}
	kube := fake.NewClientBuilder().WithScheme(scheme).WithObjects(agent).
		WithStatusSubresource(&agentzv1alpha1.Secret{}).Build()
	bao, kv := custodytest.New(t)
	f := &loginFixture{
		svc:  &Service{kube: kubeClients{client: kube}, baoKV: kv},
		kube: kube,
		bao:  bao,
	}
	tenant := &agentzv1alpha1.Tenant{ObjectMeta: metav1.ObjectMeta{Name: "tenant", UID: "tenant"}}
	req := loginRequest("old", "example.com")
	login, record, apiErr := f.svc.secretFromRequest(t.Context(), testWorkspaceNS, tenant, "agent", req)
	if apiErr != nil {
		t.Fatal(apiErr)
	}
	if err := f.svc.putAgentSecretRuntime(t.Context(), login, record); err != nil {
		t.Fatal(err)
	}
	if apiErr := f.svc.createAgentSecret(t.Context(), "agent", login); apiErr != nil {
		t.Fatal(apiErr)
	}
	if err := kube.Get(t.Context(), ctrlclient.ObjectKeyFromObject(agent), agent); err != nil {
		t.Fatal(err)
	}
	if len(agent.Spec.Env) != 0 {
		t.Fatalf("a login reached the agent's environment: %v", agent.Spec.Env)
	}
	f.login = login
	return f
}

// TestReplaceLogin keeps the old password until the agent's proxy uses the new
// one, and never moves a login to another website or agent.
func TestReplaceLogin(t *testing.T) {
	t.Parallel()
	f := newLoginFixture(t)
	_, otherHost := f.svc.replaceLogin(t.Context(), testWorkspaceNS, "agent", "user", loginRequest("x", "evil.test"))
	_, otherAgent := f.svc.replaceLogin(t.Context(), testWorkspaceNS, "other", "user", loginRequest("x", "example.com"))
	if otherHost == nil || otherAgent == nil {
		t.Fatalf("another website = %v, another agent = %v, want errors", otherHost, otherAgent)
	}

	replaced, apiErr := f.svc.replaceLogin(t.Context(), testWorkspaceNS, "agent", "user", loginRequest(" new ", "example.com"))
	if apiErr != nil {
		t.Fatal(apiErr)
	}
	if !slices.Equal(replaced.Spec.SupersededRevisions, []string{f.login.Spec.Revision}) {
		t.Fatalf("superseded = %v, want %s", replaced.Spec.SupersededRevisions, f.login.Spec.Revision)
	}
	dump := f.bao.Dump()
	if !strings.Contains(dump, `"old"`) || !strings.Contains(dump, `" new "`) {
		t.Fatalf("want both passwords unchanged, got %s", dump)
	}
}

// TestReplaceDeletedLogin removes a password whose login was deleted while it
// was being stored.
func TestReplaceDeletedLogin(t *testing.T) {
	t.Parallel()
	f := newLoginFixture(t)
	f.bao.After = func(r *http.Request) error {
		if r.Method == http.MethodDelete {
			return nil
		}
		return f.kube.Delete(t.Context(), f.login)
	}
	_, apiErr := f.svc.replaceLogin(t.Context(), testWorkspaceNS, "agent", "user", loginRequest("refused", "example.com"))
	if apiErr == nil || strings.Contains(f.bao.Dump(), "refused") {
		t.Fatalf("replace = %v, stored %s", apiErr, f.bao.Dump())
	}
}
