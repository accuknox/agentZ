package oauth_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/accuknox/agentz/internal/networkpolicy"
	"github.com/accuknox/agentz/internal/oauth"
)

type allowedServerCase struct {
	allowed networkpolicy.Destinations
	url     string
}

func TestHTTPClientReachesOnlyAllowedServers(t *testing.T) {
	var reached atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached.Add(1) }))
	defer server.Close()
	hosted, worker := networkpolicy.Destinations{}, networkpolicy.Destinations{
		Private:             true,
		ProtectedNamespaces: []string{"agentz"},
	}
	tests := map[string]allowedServerCase{
		"loopback from Hosted":          {hosted, server.URL},
		"loopback from a cluster":       {worker, server.URL},
		"a private network from Hosted": {hosted, "https://10.0.0.1/token"},
		"a Service from Hosted":         {hosted, "https://sso.identity.svc.cluster.local/token"},
		"a protected Service":           {worker, "https://openbao.agentz.svc.cluster.local/token"},
		"the metadata service":          {worker, "https://169.254.169.254/token"},
		"plain HTTP":                    {worker, "http://sso.example.com/token"},
	}
	for name, test := range tests {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, test.url, strings.NewReader("refresh_token=synthetic"))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := oauth.Do(oauth.NewHTTPClient(test.allowed), req); err == nil || strings.Contains(err.Error(), test.url) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if reached.Load() != 0 {
		t.Error("a refused server was contacted")
	}
}

func TestCredentialsNeverFollowRedirects(t *testing.T) {
	var followed atomic.Int32
	other := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { followed.Add(1) }))
	defer other.Close()
	server := httptest.NewTLSServer(http.RedirectHandler(other.URL, http.StatusTemporaryRedirect))
	defer server.Close()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, server.URL, strings.NewReader("refresh_token=synthetic"))
	if err != nil {
		t.Fatal(err)
	}
	answer, err := oauth.Do(server.Client(), req)
	if err != nil || answer.Status != http.StatusTemporaryRedirect || followed.Load() != 0 {
		t.Fatalf("status = %d, followed = %d, %v", answer.Status, followed.Load(), err)
	}
}
