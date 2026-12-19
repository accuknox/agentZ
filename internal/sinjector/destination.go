package sinjector

import (
	"fmt"
	"net/netip"
	"syscall"

	"github.com/accuknox/agentz/internal/networkpolicy"
	"github.com/accuknox/agentz/internal/sandboxutil"
)

// destinations are the hosts the Agent's Sandbox allows. The proxy's own
// network policy also reaches OpenBao and the Kubernetes API, so it must never
// tunnel anywhere else.
type destinations struct {
	hosts         []secretHost
	publicNetwork string
}

func parseDestinations(hosts []string) (destinations, error) {
	var ipv4, ipv6 bool
	allowed := destinations{hosts: make([]secretHost, 0, len(hosts))}
	for _, host := range hosts {
		parsed, err := parseSecretHost(host)
		if err != nil {
			return destinations{}, fmt.Errorf("allowed host %q: %w", host, err)
		}
		allowed.hosts = append(allowed.hosts, parsed)
		switch parsed.raw {
		case "0.0.0.0/0":
			ipv4 = true
		case "::/0":
			ipv6 = true
		}
	}
	switch {
	case ipv4 && ipv6:
		allowed.publicNetwork = "tcp"
	case ipv4:
		allowed.publicNetwork = "tcp4"
	case ipv6:
		allowed.publicNetwork = "tcp6"
	}
	return allowed, nil
}

// Explicit grants take precedence over the address family of a default route.
func (d destinations) network(authority string) string {
	target, err := parseRequestTarget(authority)
	if err != nil || target.addr.Is4In6() {
		return ""
	}
	for _, host := range d.hosts {
		if host.matches(target) {
			return "tcp"
		}
	}
	if d.publicNetwork == "" || target.domain == "" {
		return ""
	}
	if sandboxutil.ValidateDomain(target.domain) != nil {
		return ""
	}
	return d.publicNetwork
}

// Check every resolved address, including fresh resolutions on HTTP redial.
func checkPublicAddress(_, address string, _ syscall.RawConn) error {
	target, err := netip.ParseAddrPort(address)
	if err != nil {
		return err
	}
	if addr := target.Addr().WithZone(""); !networkpolicy.IsPublicAddr(addr) {
		return fmt.Errorf("destination %s is not public", addr)
	}
	return nil
}
