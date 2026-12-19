package sinjector

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestDestinationsPermitOnlySandboxHosts(t *testing.T) {
	t.Parallel()
	hosts := []string{"api.example.com", "*.github.com", "**.example.org", "203.0.113.0/24"}
	allowed, err := parseDestinations(hosts)
	if err != nil {
		t.Fatal(err)
	}
	permitted := map[string]bool{
		"api.example.com:443":                    true,
		"API.Example.com.:443":                   true,
		"raw.github.com:443":                     true,
		"a.b.github.com:443":                     false,
		"a.b.example.org:443":                    true,
		"203.0.113.4:8443":                       true,
		"203.0.114.1:443":                        false,
		"openbao.openbao.svc.cluster.local:8200": false,
		"10.43.0.1:443":                          false,
		"kubernetes.default:443":                 false,
		"127.0.0.1:4096":                         false,
		"evil.example.com:443":                   false,
		"api.example.com.attacker.net:443":       false,
		"[::1]:443":                              false,
	}
	for authority, want := range permitted {
		if got := allowed.network(authority) != ""; got != want {
			t.Errorf("target %q permitted = %v, want %v", authority, got, want)
		}
	}
}

// Both the initial CONNECT and the HTTP redial must reject loopback even
// when the sandbox allows the entire address family.
func TestProxyRefusesPlatformDestinations(t *testing.T) {
	t.Parallel()
	upstream := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(upstream.Close)
	allowed, err := parseDestinations([]string{"0.0.0.0/0", "::/0"})
	if err != nil {
		t.Fatal(err)
	}
	p := newProxy(nil, nil, allowed)
	server := httptest.NewServer(p)
	t.Cleanup(server.Close)

	statuses := map[string]int{
		"openbao.openbao.svc:8200":        http.StatusForbidden,
		upstream.Listener.Addr().String(): http.StatusBadGateway,
	}
	for authority, want := range statuses {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodConnect, server.URL, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Host = authority
		resp, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != want {
			t.Errorf("CONNECT %s = %d, want %d", authority, resp.StatusCode, want)
		}
	}

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, upstream.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	if resp, err := p.transport.RoundTrip(req); err == nil {
		resp.Body.Close()
		t.Fatal("transport reached a loopback upstream")
	}
}

type networkCase struct {
	hosts  []string
	target string
	want   string
}

func TestProxyPublicDomainNetworks(t *testing.T) {
	t.Parallel()
	cases := []networkCase{
		{[]string{"0.0.0.0/0"}, "news.example.com:443", "tcp4"},
		{[]string{"::/0"}, "news.example.com:443", "tcp6"},
		{[]string{"::/0", "0.0.0.0/0"}, "news.example.com:443", "tcp"},
		{[]string{"0.0.0.0/0", "*.example.com"}, "news.example.com:443", "tcp"},
		{[]string{"203.0.113.0/24"}, "news.example.com:443", ""},
		{[]string{"::/0"}, "[::ffff:203.0.113.7]:443", ""},
		{[]string{"0.0.0.0/0"}, "kubernetes.default:443", ""},
		{[]string{"::/0"}, "openbao.openbao.svc.cluster.local:8200", ""},
	}
	for _, tc := range cases {
		allowed, err := parseDestinations(tc.hosts)
		if err != nil {
			t.Fatal(err)
		}
		if got := allowed.network(tc.target); got != tc.want {
			t.Errorf("hosts %v CONNECT %s uses %q, want %q", tc.hosts, tc.target, got, tc.want)
		}
	}
}
