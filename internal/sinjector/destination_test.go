package sinjector

import (
	"bufio"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestDestinationsPermitOnlySandboxHosts(t *testing.T) {
	t.Parallel()
	hosts := []string{"api.example.com", "*.github.com", "**.example.org", "10.20.0.0/16"}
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
		"10.20.3.4:8443":                         true,
		"10.21.0.1:443":                          false,
		"openbao.openbao.svc.cluster.local:8200": false,
		"10.43.0.1:443":                          false,
		"kubernetes.default:443":                 false,
		"127.0.0.1:4096":                         false,
		"evil.example.com:443":                   false,
		"api.example.com.attacker.net:443":       false,
		"[::1]:443":                              false,
	}
	for authority, want := range permitted {
		if got := allowed.permits(authority); got != want {
			t.Errorf("permits(%q) = %v, want %v", authority, got, want)
		}
	}
}

func TestDestinationsRefuseResolvedClusterAddresses(t *testing.T) {
	t.Parallel()
	allowed, err := parseDestinations([]string{"api.example.com", "203.0.113.0/24"})
	if err != nil {
		t.Fatal(err)
	}
	public := map[string]bool{
		"203.0.113.7:443":         true,
		"[2001:db8::1]:443":       true,
		"10.20.3.4:443":           false,
		"10.42.0.87:8200":         false,
		"10.43.0.1:443":           false,
		"172.18.0.2:6443":         false,
		"127.0.0.1:15000":         false,
		"169.254.169.254:80":      false,
		"[::1]:443":               false,
		"[64:ff9b::a9fe:a9fe]:80": false,
	}
	for address, want := range public {
		if got := allowed.control("tcp", address, nil) == nil; got != want {
			t.Errorf("control(%s) allowed = %v, want %v", address, got, want)
		}
	}
}

// TestProxyRefusesPlatformDestinations covers the CONNECT relay: a host the
// Sandbox does not allow is refused before dialing, and an allowed name that
// resolves to loopback is refused at dial time.
func TestProxyRefusesPlatformDestinations(t *testing.T) {
	t.Parallel()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("reached"))
	}))
	t.Cleanup(upstream.Close)
	_, port, err := net.SplitHostPort(upstream.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	allowed, err := parseDestinations([]string{"localhost"})
	if err != nil {
		t.Fatal(err)
	}
	dialer := allowed.dialer()
	p := &proxy{allowed: allowed, dialer: dialer, transport: newProxyTransport(dialer)}
	server := httptest.NewServer(p)
	t.Cleanup(server.Close)

	statuses := map[string]string{
		upstream.Listener.Addr().String():   "403",
		"openbao.openbao.svc:8200":          "403",
		net.JoinHostPort("localhost", port): "502",
	}
	for authority, want := range statuses {
		conn, err := net.Dial("tcp", server.Listener.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		_, err = conn.Write([]byte("CONNECT " + authority + " HTTP/1.1\r\nHost: " + authority + "\r\n\r\n"))
		if err != nil {
			t.Fatal(err)
		}
		status, err := bufio.NewReader(conn).ReadString('\n')
		_ = conn.Close()
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(status, " "+want+" ") {
			t.Errorf("CONNECT %s status = %q, want %s", authority, status, want)
		}
	}

	req, err := http.NewRequest(http.MethodGet, "http://localhost:"+port, nil)
	if err != nil {
		t.Fatal(err)
	}
	if resp, err := p.transport.RoundTrip(req); err == nil {
		_ = resp.Body.Close()
		t.Fatal("transport reached a loopback upstream")
	}
}
