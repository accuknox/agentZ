package networkpolicy

import (
	"net/netip"
	"testing"
)

func TestCheckCIDR(t *testing.T) {
	t.Parallel()
	prefixes := []string{
		"203.0.113.0/24", "10.0.0.0/8", "2001:db8::/32", "100.64.0.0/11", "0.0.0.0/0", "::/0", "128.0.0.0/1",
	}
	for _, raw := range prefixes {
		if err := CheckCIDR(netip.MustParsePrefix(raw)); err != nil {
			t.Errorf("CheckCIDR(%s) = %v, want nil", raw, err)
		}
	}
	reserved := []string{
		"169.254.169.254/32", "169.254.0.0/16", "127.0.0.1/32", "127.0.0.0/8", "0.0.0.0/8", "224.0.0.0/4",
		"0.0.0.0/32", "224.0.0.1/32", "255.255.255.255/32", "100.100.100.200/32", "fe80::1/128",
		"fd00:ec2::254/128", "::1/128", "::ffff:169.254.169.254/128", "ff02::1/128", "168.63.129.16/32",
		"192.0.0.192/32", "::a9fe:a9fe/128", "64:ff9b::a9fe:a9fe/128", "64:ff9b::/96", "64:ff9b:1::/48",
	}
	for _, raw := range reserved {
		if err := CheckCIDR(netip.MustParsePrefix(raw)); err == nil {
			t.Errorf("CheckCIDR(%s) = nil, want an error", raw)
		}
	}
}

func TestCheckHost(t *testing.T) {
	t.Parallel()
	allowed := []string{
		"api.example.com", "10.0.0.5", "llm.corp.internal", "[2001:db8::1]", "svc.example.com", "a.svc.example.com",
		"kubernetes.default", "xn--bcher-kva.example",
	}
	for _, host := range allowed {
		if err := CheckHost(host); err != nil {
			t.Errorf("CheckHost(%q) = %v, want nil", host, err)
		}
	}
	refused := []string{
		"169.254.169.254", "[fe80::1%eth0]", "fd00:ec2::254", "127.0.0.1", "0.0.0.0", "::", "localhost",
		"api.localhost", "kubernetes", "openbao", "openbao.openbao.svc", "openbao.openbao.svc.cluster.local",
		"OpenBao.OpenBao.SVC.Cluster.Local.", "cluster.local", "a.b.svc.corp.example", "127.1", "0x7f.0x1",
		"10-42-0-5.default.pod",
		"openbao.openbao.\uff53\uff56\uff43",
		"\uff11\uff16\uff19.\uff12\uff15\uff14.\uff11\uff16\uff19.\uff12\uff15\uff14",
		"b\u00fccher.example", "a..example.com",
		"168.63.129.16", "::a9fe:a9fe", "64:ff9b::a9fe:a9fe", "",
	}
	for _, host := range refused {
		if err := CheckHost(host); err == nil {
			t.Errorf("CheckHost(%q) = nil, want an error", host)
		}
	}
}

func TestIsPrivateHost(t *testing.T) {
	t.Parallel()
	private := map[string]bool{
		"api.example.com":          false,
		"203.0.113.7":              false,
		"10.1.2.3":                 true,
		"192.168.1.1":              true,
		"100.64.0.1":               true,
		"fd12::1":                  true,
		"llm.local":                true,
		"llm.corp.internal":        true,
		"kubernetes.default":       true,
		"openbao.openbao":          true,
		"agentz-rw.cnpg-system":    true,
		"metadata.google.internal": true,
		"llm.corp":                 true,
		"pages.github.io":          false,
		"127.0.0.1.nip.io":         false,
		"API.Example.CO.UK.":       false,
		"":                         true,
	}
	for host, want := range private {
		if got := IsPrivateHost(host); got != want {
			t.Errorf("IsPrivateHost(%q) = %v, want %v", host, got, want)
		}
	}
}

func TestIsPublicSuffix(t *testing.T) {
	t.Parallel()
	suffixes := map[string]bool{
		"com":         true,
		"co.uk":       true,
		"CO.UK.":      true,
		"example.com": false,
		"github.io":   false,
		"nip.io":      false,
		"internal":    false,
	}
	for name, want := range suffixes {
		if got := IsPublicSuffix(name); got != want {
			t.Errorf("IsPublicSuffix(%q) = %v, want %v", name, got, want)
		}
	}
}

func TestIsPublicAddr(t *testing.T) {
	t.Parallel()
	public := map[string]bool{
		"203.0.113.7":      true,
		"2001:db8::1":      true,
		"10.43.0.1":        false,
		"169.254.169.254":  false,
		"127.0.0.1":        false,
		"::1":              false,
		"::ffff:10.0.0.1":  false,
		"::a9fe:a9fe":      false,
		"64:ff9b::808:808": false,
	}
	for raw, want := range public {
		if got := IsPublicAddr(netip.MustParseAddr(raw)); got != want {
			t.Errorf("IsPublicAddr(%s) = %v, want %v", raw, got, want)
		}
	}
}

func TestTenantEgressOpensNoServicesOrReservedAddresses(t *testing.T) {
	t.Parallel()
	rules := TenantEgress([]Target{
		{Host: "API.example.com.", Port: 443},
		{Host: "10.0.0.1", Port: 8080},
		{Host: "openbao.openbao.svc.cluster.local", Port: 8200},
		{Host: "kubernetes.default.svc", Port: 443},
		{Host: "169.254.169.254", Port: 80},
		{Host: "api.example.com", Port: 443},
	})
	assertJSON(t, rules, `[`+
		`{"toCIDRSet":[{"cidr":"10.0.0.1/32"}],"toPorts":[{"ports":[{"port":"8080","protocol":"TCP"}]}]},`+
		`{"toPorts":[{"ports":[{"port":"443","protocol":"TCP"}]}],"toFQDNs":[{"matchName":"api.example.com"}]},`+
		kubeDNS+`,"rules":{"dns":[{"matchName":"api.example.com"}]}}]}`+
		`]`)
}

func TestMetadataEgressDeny(t *testing.T) {
	t.Parallel()
	const metadata = `{"cidr":"169.254.0.0/16"},{"cidr":"100.100.100.200/32"},{"cidr":"168.63.129.16/32"},` +
		`{"cidr":"192.0.0.192/32"},{"cidr":"fe80::/10"},{"cidr":"fd00:ec2::254/128"}`
	const private = `{"cidr":"10.0.0.0/8"},{"cidr":"100.64.0.0/10"},{"cidr":"172.16.0.0/12"},` +
		`{"cidr":"192.168.0.0/16"},{"cidr":"fc00::/7"}`
	assertJSON(t, MetadataEgressDeny(), `[{"toCIDRSet":[`+metadata+`]}]`)
	assertJSON(t, Destinations{}.InferenceEgressDeny(), `[{"toCIDRSet":[`+metadata+`,`+private+`]}]`)
	assertJSON(t, worker().InferenceEgressDeny(), `[{"toCIDRSet":[`+metadata+`]},{"toEntities":["kube-apiserver"]}]`)
}

func TestPublicCIDRRule(t *testing.T) {
	t.Parallel()
	assertJSON(t, PublicCIDRRule(netip.MustParsePrefix("0.0.0.0/0")), `{"cidr":"0.0.0.0/0","except":[`+
		`"0.0.0.0/8","127.0.0.0/8","224.0.0.0/3","169.254.0.0/16","100.100.100.200/32","168.63.129.16/32",`+
		`"192.0.0.192/32","10.0.0.0/8","100.64.0.0/10","172.16.0.0/12","192.168.0.0/16"]}`)
	assertJSON(t, PublicCIDRRule(netip.MustParsePrefix("::/0")), `{"cidr":"::/0","except":[`+
		`"::/96","::ffff:0.0.0.0/96","64:ff9b::/96","64:ff9b:1::/48","ff00::/8","fe80::/10","fd00:ec2::254/128","fc00::/7"]}`)
	assertJSON(t, PublicCIDRRule(netip.MustParsePrefix("10.0.0.5/32")), `{"cidr":"10.0.0.5/32"}`)
}
