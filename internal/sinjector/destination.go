package sinjector

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"syscall"
	"time"

	"github.com/accuknox/agentz/internal/networkpolicy"
	"github.com/accuknox/agentz/internal/sandboxutil"
)

// destinations are the hosts the Agent's Sandbox allows. The proxy's own
// network policy also reaches OpenBao and the Kubernetes API, so it must never
// tunnel anywhere else.
type destinations struct {
	networkpolicy.Destinations
	hosts         []secretHost
	publicNetwork string
}

// route is how the proxy may dial an allowed authority.
type route struct {
	network string
	allowed networkpolicy.Destinations
}

func parseDestinations(hosts []string, private networkpolicy.Destinations) (destinations, error) {
	var ipv4, ipv6 bool
	allowed := destinations{Destinations: private, hosts: make([]secretHost, 0, len(hosts))}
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
// Only a grant that names a private destination may reach one: a wider range
// such as 0.0.0.0/0 stays public, as in the Agent's network policy.
func (d destinations) route(authority string) (route, bool) {
	target, err := parseRequestTarget(authority)
	if err != nil || target.addr.Is4In6() {
		return route{}, false
	}
	var public bool
	for _, host := range d.hosts {
		if !host.matches(target) {
			continue
		}
		if host.kind != hostCIDR || networkpolicy.CheckPublicCIDR(host.prefix) != nil {
			return route{network: "tcp", allowed: d.Destinations}, true
		}
		public = true
	}
	if public {
		return route{network: "tcp"}, true
	}
	if d.publicNetwork == "" || target.domain == "" {
		return route{}, false
	}
	if sandboxutil.ValidateDomain(target.domain, networkpolicy.Destinations{}) != nil {
		return route{}, false
	}
	return route{network: d.publicNetwork}, true
}

func (d destinations) dial(ctx context.Context, authority string) (net.Conn, error) {
	route, ok := d.route(authority)
	if !ok {
		return nil, errors.New("destination is not allowed by the sandbox")
	}
	dialer := &net.Dialer{
		Timeout:   30 * time.Second,
		KeepAlive: 30 * time.Second,
		// Check every resolved address, including fresh resolutions on HTTP redial.
		Control: func(_, address string, _ syscall.RawConn) error {
			target, err := netip.ParseAddrPort(address)
			if err != nil {
				return err
			}
			return route.allowed.CheckDial(stripPort(authority), target)
		},
	}
	return dialer.DialContext(ctx, route.network, authority)
}
