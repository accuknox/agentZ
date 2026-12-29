package sinjector

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	baoapi "github.com/openbao/openbao/api/v2"
	"golang.org/x/oauth2"

	"github.com/accuknox/agentz/internal/custody/custodytest"
	"github.com/accuknox/agentz/internal/networkpolicy"
	"github.com/accuknox/agentz/internal/oauth"
	"github.com/accuknox/agentz/internal/oauth/oauthtest"
	secretstore "github.com/accuknox/agentz/internal/secret"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

type sandboxRenewalCase struct {
	host    string
	hosts   []string
	private bool
	renews  bool
}

// TestRenewalFollowsTheSandbox renews a token only when the Sandbox allows the
// provider's token host, and otherwise names the host to add.
func TestRenewalFollowsTheSandbox(t *testing.T) {
	const public, private = "sso.example.com", "sso.identity.svc.cluster.local"
	tests := map[string]sandboxRenewalCase{
		"allowed by name":           {host: public, hosts: []string{"api.example.com", public}, renews: true},
		"allowed by all public":     {host: public, hosts: []string{"0.0.0.0/0", "::/0"}, renews: true},
		"another host only":         {host: public, hosts: []string{"api.example.com"}},
		"no hosts":                  {host: public},
		"private, allowed by name":  {host: private, hosts: []string{private}, private: true, renews: true},
		"private, only all public":  {host: private, hosts: []string{"0.0.0.0/0", "::/0"}, private: true},
		"private, not a customer's": {host: private, hosts: []string{"0.0.0.0/0", "::/0"}},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			provider := oauthtest.New(t)
			provider.KeepRefreshToken = true
			client := provider.Client()
			real, err := url.Parse(provider.URL)
			if err != nil {
				t.Fatal(err)
			}
			client.Transport = &rename{next: client.Transport, host: real.Host}
			_, kv := custodytest.New(t)
			allowed, err := parseDestinations(test.hosts, networkpolicy.Destinations{Private: test.private})
			if err != nil {
				t.Fatal(err)
			}
			r := &resolver{kv: kv, http: client, allowed: allowed}
			secret := &agentzv1alpha1.Secret{}
			secret.Name, secret.Namespace = "secret-1", "ws-1"
			secret.Spec = agentzv1alpha1.SecretSpec{
				AgentRef: agentzv1alpha1.SecretAgentRef{Name: "researcher"},
				Key:      "TOKEN",
				Revision: "revision-1",
				Type:     agentzv1alpha1.SecretTypeOAuth,
			}
			record := secretstore.OAuthRecord{
				Type:       agentzv1alpha1.SecretTypeOAuth,
				SecretName: secret.Name,
				Hosts:      []string{"api.example.com"},
				Config:     secretstore.OAuthConfig{TokenEndpoint: "https://" + test.host + "/token"},
				Record: oauth.Record{
					ClientID:   "client",
					AuthMethod: "none",
					Token: &oauth2.Token{
						AccessToken:  "old",
						RefreshToken: provider.IssueRefreshToken(),
						Expiry:       time.Now().Add(time.Hour),
					},
				},
			}
			save := func(cas int) {
				data, err := secretstore.RecordData(record)
				if err != nil {
					t.Fatal(err)
				}
				_, err = kv.Put(t.Context(), secretstore.SecretPath(secret, "revision-1"), data, baoapi.WithCheckAndSet(cas))
				if err != nil {
					t.Fatal(err)
				}
			}
			save(0)
			early := r.secretRuntimeStatus(t.Context(), secret)
			warned := early.reason == agentzv1alpha1.SecretReasonTokenHostNotAllowed && strings.Contains(early.message, test.host)
			if early.state != agentzv1alpha1.SecretStateReady || warned == test.renews {
				t.Errorf("status before expiry = %+v", early)
			}

			record.Token.Expiry = time.Now().Add(-time.Minute)
			save(1)
			late := r.secretRuntimeStatus(t.Context(), secret)
			if test.renews {
				renewed := late.state == agentzv1alpha1.SecretStateReady
				if !renewed || provider.Requests("refresh_token") != 1 {
					t.Errorf("status = %+v after %d requests", late, provider.Requests("refresh_token"))
				}
				return
			}
			blocked := late.reason == agentzv1alpha1.SecretReasonTokenHostNotAllowed && strings.Contains(
				late.message, "Add it to the sandbox's allowed hosts",
			)
			degraded := late.state == agentzv1alpha1.SecretStateDegraded && blocked
			if !degraded || provider.Requests("refresh_token") != 0 {
				t.Errorf("status = %+v after %d requests", late, provider.Requests("refresh_token"))
			}
			// Nothing was spent, so allowing the host is enough to recover.
			r.allowed, err = parseDestinations([]string{test.host}, networkpolicy.Destinations{Private: true})
			if err != nil {
				t.Fatal(err)
			}
			again := r.secretRuntimeStatus(t.Context(), secret)
			recovered := again.state == agentzv1alpha1.SecretStateReady && again.reason == agentzv1alpha1.SecretReasonReady
			if !recovered {
				t.Errorf("status after allowing the host = %+v", again)
			}
		})
	}
}

// rename sends requests for any host to the synthetic provider.
type rename struct {
	next http.RoundTripper
	host string
}

func (r *rename) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	req.URL.Host, req.Host = r.host, r.host
	return r.next.RoundTrip(req)
}
