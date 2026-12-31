package sandboxutil

import (
	"testing"

	"github.com/accuknox/agentz/internal/networkpolicy"
)

func TestParseHost(t *testing.T) {
	t.Parallel()
	valid := map[string]Host{
		"Example.COM":      {Kind: HostKindDomain, Value: "example.com"},
		"*.github.com":     {Kind: HostKindWildcard, Value: "*.github.com"},
		"**.example.co.uk": {Kind: HostKindDeepWildcard, Value: "**.example.co.uk"},
		"*.github.io":      {Kind: HostKindWildcard, Value: "*.github.io"},
		"203.0.113.7/24":   {Kind: HostKindCIDR, Value: "203.0.113.0/24"},
		"2001:db8::/32":    {Kind: HostKindCIDR, Value: "2001:db8::/32"},
		"0.0.0.0/0":        {Kind: HostKindCIDR, Value: "0.0.0.0/0"},
		"::/0":             {Kind: HostKindCIDR, Value: "::/0"},
		"8.0.0.0/6":        {Kind: HostKindCIDR, Value: "8.0.0.0/6"},
	}
	for raw, want := range valid {
		if got, err := ParseHost(raw, networkpolicy.Destinations{}); err != nil || got != want {
			t.Errorf("ParseHost(%q) = %+v, %v, want %+v", raw, got, err, want)
		}
	}
	invalid := map[string]string{
		"169.254.169.254/32":                "must not reach loopback, unspecified, link-local, metadata, multicast or translated addresses",
		"127.0.0.0/8":                       "must not reach loopback, unspecified, link-local, metadata, multicast or translated addresses",
		"224.0.0.0/4":                       "must not reach loopback, unspecified, link-local, metadata, multicast or translated addresses",
		"fe80::/64":                         "must not reach loopback, unspecified, link-local, metadata, multicast or translated addresses",
		"10.0.0.1":                          "must include a cidr prefix length",
		"10.42.0.0/16":                      "must not reach private networks",
		"0.0.0.0/8":                         "must not reach loopback, unspecified, link-local, metadata, multicast or translated addresses",
		"172.18.0.0/16":                     "must not reach private networks",
		"192.168.1.0/24":                    "must not reach private networks",
		"100.65.0.0/16":                     "must not reach private networks",
		"fd12:3456::/32":                    "must not reach private networks",
		"10.0.0.0/33":                       "must be a valid ipv4 or ipv6 cidr",
		"HTTPS://Example.COM/path":          "must be a domain name, wildcard or cidr, not a url",
		"example.com/path":                  "must be a domain name, wildcard or cidr, not a url",
		"*.com":                             "wildcards must not cover a public suffix",
		"**.com":                            "wildcards must not cover a public suffix",
		"*.co.uk":                           "wildcards must not cover a public suffix",
		"kubernetes.default":                "must be a public domain name under an icann top-level domain",
		"*.openbao.openbao":                 "must be a public domain name under an icann top-level domain",
		"metadata.google.internal":          "must be a public domain name under an icann top-level domain",
		"10-42-0-5.default.pod":             "must not be an internal service name",
		"64:ff9b::/96":                      "must not reach loopback, unspecified, link-local, metadata, multicast or translated addresses",
		"168.63.129.16/32":                  "must not reach loopback, unspecified, link-local, metadata, multicast or translated addresses",
		"localhost":                         "must not be localhost",
		"api.localhost":                     "must not be localhost",
		"intranet":                          "must be a fully qualified domain name",
		"*.svc.cluster.local":               "must not be an internal service name",
		"openbao.openbao.svc.cluster.local": "must not be an internal service name",
		"openbao.openbao.svc":               "must not be an internal service name",
		"a*.example.com":                    "wildcards must use leading *.|**. form",
		"exa_mple.com":                      "must be a valid dns domain",
	}
	for raw, want := range invalid {
		_, err := ParseHost(raw, networkpolicy.Destinations{})
		if err == nil || err.Error() != want {
			t.Errorf("ParseHost(%q) error = %v, want %q", raw, err, want)
		}
	}
}

// TestParseHostOnCustomerCluster admits what Hosted refuses, except for the
// cluster's own infrastructure and names too broad to be explicit.
func TestParseHostOnCustomerCluster(t *testing.T) {
	t.Parallel()
	allowed := networkpolicy.Destinations{
		Private:             true,
		ProtectedNamespaces: []string{"openbao"},
	}
	valid := map[string]Host{
		"api.example.com":            {Kind: HostKindDomain, Value: "api.example.com"},
		"LLM.corp.internal":          {Kind: HostKindDomain, Value: "llm.corp.internal"},
		"*.corp.internal":            {Kind: HostKindWildcard, Value: "*.corp.internal"},
		"10.20.0.9/16":               {Kind: HostKindCIDR, Value: "10.20.0.0/16"},
		"api.team.svc.cluster.local": {Kind: HostKindService, Value: "api.team.svc.cluster.local"},
	}
	for raw, want := range valid {
		if got, err := ParseHost(raw, allowed); err != nil || got != want {
			t.Errorf("ParseHost(%q) = %+v, %v, want %+v", raw, got, err, want)
		}
	}
	invalid := []string{
		"*.internal", "*.team.svc.cluster.local", "*.api.team.svc.cluster.local", "**.svc.cluster.local", "api.team.svc",
		"openbao.openbao.svc.cluster.local", "kubernetes.default.svc.cluster.local", "kube-dns.kube-system.svc.cluster.local",
		"169.254.169.254/32", "127.0.0.0/8", "localhost", "10.0.0.1",
	}
	for _, raw := range invalid {
		if got, err := ParseHost(raw, allowed); err == nil {
			t.Errorf("ParseHost(%q) = %+v, want an error", raw, got)
		}
	}
}
