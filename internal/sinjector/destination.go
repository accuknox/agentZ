package sinjector

import (
	"fmt"
	"net"
	"net/netip"
	"slices"
	"syscall"
	"time"

	"github.com/accuknox/agentz/internal/networkpolicy"
)

// destinations are the hosts the Agent's Sandbox allows. The proxy's own
// network policy also reaches OpenBao and the Kubernetes API, so it must never
// tunnel anywhere else.
type destinations []secretHost

func parseDestinations(hosts []string) (destinations, error) {
	out := make(destinations, 0, len(hosts))
	for _, host := range hosts {
		parsed, err := parseSecretHost(host)
		if err != nil {
			return nil, fmt.Errorf("allowed host %q: %w", host, err)
		}
		out = append(out, parsed)
	}
	return out, nil
}

// permits reports whether a CONNECT authority names an allowed host.
func (d destinations) permits(authority string) bool {
	target, err := parseRequestTarget(authority)
	return err == nil && d.match(target)
}

func (d destinations) match(target requestTarget) bool {
	return slices.ContainsFunc(d, func(host secretHost) bool { return host.matches(target) })
}

// control refuses an address outside public space, whatever name resolved to
// it. Sandboxes allow only public destinations.
func (d destinations) control(_, address string, _ syscall.RawConn) error {
	target, err := netip.ParseAddrPort(address)
	if err != nil {
		return err
	}
	if addr := target.Addr().WithZone(""); !networkpolicy.IsPublicAddr(addr) {
		return fmt.Errorf("destination %s is not public", addr)
	}
	return nil
}

func (d destinations) dialer() *net.Dialer {
	return &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second, Control: d.control}
}
