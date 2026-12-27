package inference

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/accuknox/agentz/internal/networkpolicy"
	api "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

func TestPrivateCatalog(t *testing.T) {
	const marker = "synthetic-local-provider-key"
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.Host != "model.lab.svc.cluster.local:8080" || r.URL.Path != "/v1/models" || r.Header.Get("authorization") != "Bearer "+marker || r.Header.Get("x-routing") != "blue" {
			t.Error("wrong request destination or missing local authentication")
			w.WriteHeader(403)
			return
		}
		switch calls.Add(1) {
		case 1:
			fmt.Fprint(w, `{"data":[{"id":"b"},{"id":"a"},{"id":"b"}]}`)
		case 2:
			fmt.Fprint(w, `{"data":[]}`)
		case 3:
			http.Error(w, marker, http.StatusServiceUnavailable)
		case 4:
			fmt.Fprintf(w, `{"data":[{"id":"%s"}]}`, marker)
		case 5:
			http.Redirect(w, r, "http://other.invalid", http.StatusFound)
		default:
			t.Error("unexpected request")
		}
	}))
	defer server.Close()
	transport := &http.Transport{
		DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
			if address != "model.lab.svc.cluster.local:8080" {
				return nil, fmt.Errorf("unexpected destination")
			}
			return (&net.Dialer{}).DialContext(ctx, network, server.Listener.Addr().String())
		},
	}
	defer transport.CloseIdleConnections()
	spec := providerSpec(api.InferenceProviderKindOpenAICompatible)
	spec.Models = []api.InferenceModel{}
	cfg := spec.OpenAICompatible
	cfg.BaseURL = "http://model.lab.svc.cluster.local:8080"
	cfg.AllowPrivateEndpoint = true
	cfg.AuthMode = api.CompatibleProviderAuthModeAPIKey
	cfg.AuthHeader = "authorization"
	cfg.AuthPrefix = "Bearer "
	cfg.Headers = []api.InferenceProviderHeader{{Name: "x-routing", Value: "blue"}}
	destinations := networkpolicy.Destinations{
		Private:             true,
		ProtectedNamespaces: []string{"control"},
	}
	data, err := CredentialsForCreate(spec, CredentialValues{APIKey: marker})
	if err != nil {
		t.Fatal(err)
	}
	probe := func(want []string) {
		t.Helper()
		got, err := Discover(t.Context(), transport, spec, data, destinations)
		if want == nil {
			if err == nil || strings.Contains(err.Error(), marker) || got != nil {
				t.Fatalf("unsafe result for failed discovery: %v, %v", got, err)
			}
			return
		}
		if err != nil || got == nil || !slices.Equal(got, want) {
			t.Fatalf("result %v, %v, expected %v. validation issues: %v", got, err, want, ValidateProviderOnTarget(spec, destinations))
		}
	}
	if len(ValidateProvider(spec)) == 0 {
		t.Fatal("Hosted accepted cluster DNS")
	}
	probe([]string{"a", "b"})
	probe([]string{})
	probe(nil)
	probe(nil)
	probe(nil)
	cfg.Headers[0].Name = "authorization"
	probe(nil)
	cfg.Headers[0].Name = "x-routing"
	cfg.BaseURL = "http://model.control.svc.cluster.local:8080"
	probe(nil)
	if calls.Load() != 5 {
		t.Fatalf("unexpected catalog request count %d", calls.Load())
	}
	cfg.BaseURL = "http://model.lab.svc.cluster.local:8080"
	spec.CredentialRevision = "revision"
	p := &api.InferenceProvider{
		ObjectMeta: metav1.ObjectMeta{Name: "private", Namespace: "workspace"},
		Spec:       spec,
	}
	rendered, err := RenderRuntime(p, "store", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(rendered)
	if err != nil || strings.Contains(string(raw), marker) || !strings.Contains(string(raw), CredentialPath(p.Namespace, p.Name, spec.Kind, spec.CredentialRevision)) {
		t.Fatalf("runtime should contain only a credential reference: %v", err)
	}
}

func TestPrivateSharedProvider(t *testing.T) {
	ctx := t.Context()
	scheme := runtime.NewScheme()
	if err := api.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	org := api.ScopeNamespace(api.ResourceScopeOrganisation, "org")
	spec := providerSpec(api.InferenceProviderKindOpenAICompatible)
	spec.OpenAICompatible.AllowPrivateEndpoint = true
	spec.CredentialRevision = "bound"
	p := &api.InferenceProvider{
		ObjectMeta: metav1.ObjectMeta{Name: "private", Namespace: org, UID: "one-provider"},
		Spec:       spec,
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(p).Build()
	for _, name := range []string{"first", "second", "unselected", "foreign"} {
		ns := api.ScopeNamespace(api.ResourceScopeWorkspace, name)
		workspace := &api.Workspace{
			ObjectMeta: metav1.ObjectMeta{Name: ns},
			Spec:       api.WorkspaceSpec{OrganizationID: "org", WorkspaceID: name},
		}
		if name != "unselected" {
			workspace.Spec.SelectedOrganizationResources.InferenceProviders = []string{p.Name}
		}
		if name == "foreign" {
			workspace.Spec.OrganizationID = "other"
		}
		namespace := &corev1.Namespace{
			ObjectMeta: metav1.ObjectMeta{
				Name: ns,
				Labels: map[string]string{
					api.WorkspaceNameLabel:        ns,
					api.TenantOrganizationIDLabel: org,
				},
			},
		}
		if err := c.Create(ctx, workspace); err != nil {
			t.Fatal(err)
		}
		if err := c.Create(ctx, namespace); err != nil {
			t.Fatal(err)
		}
		pool := &api.InferencePool{
			ObjectMeta: metav1.ObjectMeta{Name: "workspace-pool", Namespace: ns},
			Spec: api.InferencePoolSpec{
				Members: []api.InferencePoolMember{{Scope: api.ResourceScopeOrganisation, Provider: p.Name, Model: "model"}},
			},
		}
		resolved, issues, err := ResolvePool(ctx, c, pool)
		if err != nil {
			t.Fatal(err)
		}
		if name == "unselected" || name == "foreign" {
			if len(issues) == 0 {
				t.Fatalf("accepted provider in %s", name)
			}
			continue
		}
		if len(issues) > 0 || len(resolved.Members) != 1 || resolved.Members[0].Provider.UID != p.UID || resolved.Members[0].Provider.Spec.CredentialRevision != "bound" {
			t.Fatalf("workspace %s did not resolve the same binding: %v", name, issues)
		}
		pool.Spec.Members[0].Scope = api.ResourceScopeWorkspace
		if _, issues, err := ResolvePool(ctx, c, pool); err != nil || len(issues) == 0 {
			t.Fatalf("accepted local copy: %v", err)
		}
		pool.Spec.Members[0].Provider = api.InferencePoolProvider
		if _, issues, err := ResolvePool(ctx, c, pool); err != nil || len(issues) == 0 {
			t.Fatalf("accepted nested pool: %v", err)
		}
	}
}
