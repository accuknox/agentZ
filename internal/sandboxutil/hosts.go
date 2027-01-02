package sandboxutil

import (
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/util/validation"

	"github.com/accuknox/agentz/internal/networkpolicy"
)

// HostKind identifies a canonical sandbox host entry.
type HostKind string

const (
	// HostKindCIDR identifies an IPv4 or IPv6 CIDR entry.
	HostKindCIDR HostKind = "cidr"
	// HostKindDomain identifies an exact DNS name entry.
	HostKindDomain HostKind = "domain"
	// HostKindWildcard identifies a single-label DNS wildcard entry.
	HostKindWildcard HostKind = "wildcard"
	// HostKindDeepWildcard identifies a multi-label DNS wildcard entry.
	HostKindDeepWildcard HostKind = "deep_wildcard"
	// HostKindService identifies an in-cluster Service entry.
	HostKindService HostKind = "service"
)

var errEmptyHost = errors.New("must not be empty")

// Host is a canonical sandbox egress destination.
type Host struct {
	// Kind is the parsed host category used for policy generation.
	Kind HostKind
	// Value is the canonical host value.
	Value string
}

// ParseHost validates one sandbox host entry and returns its canonical form.
// Only a sandbox on a customer cluster may name a private destination.
func ParseHost(raw string, allowed networkpolicy.Destinations) (Host, error) {
	value := strings.TrimSpace(raw)
	if value == "" {
		return Host{}, errEmptyHost
	}

	if addr, _, found := strings.Cut(value, "/"); found {
		if _, err := netip.ParseAddr(addr); err != nil {
			return Host{}, errors.New("must be a domain name, wildcard or cidr, not a url")
		}
		prefix, err := netip.ParsePrefix(value)
		if err != nil {
			return Host{}, errors.New("must be a valid ipv4 or ipv6 cidr")
		}
		check := networkpolicy.CheckPublicCIDR
		if allowed.Private {
			check = networkpolicy.CheckCIDR
		}
		if err := check(prefix); err != nil {
			return Host{}, err
		}
		return Host{Kind: HostKindCIDR, Value: prefix.Masked().String()}, nil
	}

	if _, err := netip.ParseAddr(value); err == nil {
		return Host{}, errors.New("must include a cidr prefix length")
	}

	value = strings.ToLower(value)
	if after, ok := strings.CutPrefix(value, "**."); ok {
		if err := validateWildcard(after, allowed); err != nil {
			return Host{}, err
		}
		return Host{Kind: HostKindDeepWildcard, Value: "**." + after}, nil
	}
	if after, ok := strings.CutPrefix(value, "*."); ok {
		if err := validateWildcard(after, allowed); err != nil {
			return Host{}, err
		}
		return Host{Kind: HostKindWildcard, Value: "*." + after}, nil
	}
	if strings.Contains(value, "*") {
		return Host{}, errors.New("wildcards must use leading *.|**. form")
	}
	if _, _, service := networkpolicy.ServiceHost(value); service && allowed.Private {
		if err := allowed.CheckHost(value); err != nil {
			return Host{}, err
		}
		return Host{Kind: HostKindService, Value: value}, nil
	}
	if err := ValidateDomain(value, allowed); err != nil {
		return Host{}, err
	}
	return Host{Kind: HostKindDomain, Value: value}, nil
}

func validateWildcard(suffix string, allowed networkpolicy.Destinations) error {
	if networkpolicy.IsPublicSuffix(suffix) {
		return errors.New("wildcards must not cover a public suffix")
	}
	return ValidateDomain(suffix, allowed)
}

// ValidateDomain checks whether a DNS name outside the cluster can be a sandbox
// destination.
func ValidateDomain(value string, allowed networkpolicy.Destinations) error {
	if len(validation.IsDNS1123Subdomain(value)) > 0 {
		return errors.New("must be a valid dns domain")
	}
	if err := networkpolicy.CheckHost(value); err != nil {
		return err
	}
	if !allowed.Private && networkpolicy.IsPrivateHost(value) {
		return errors.New("must be a public domain name under an icann top-level domain")
	}
	return nil
}

// ParseHostList parses host entries into their canonical forms, dropping
// duplicates and sorting by value.
func ParseHostList(raw []string, allowed networkpolicy.Destinations) ([]Host, error) {
	hosts := make([]Host, 0, len(raw))
	seen := make(map[string]struct{}, len(raw))
	for i, entry := range raw {
		host, err := ParseHost(entry, allowed)
		if err != nil {
			return nil, fmt.Errorf("allowedHosts[%d]: %w", i, err)
		}
		if _, ok := seen[host.Value]; ok {
			continue
		}
		seen[host.Value] = struct{}{}
		hosts = append(hosts, host)
	}
	slices.SortFunc(hosts, func(a, b Host) int {
		return strings.Compare(a.Value, b.Value)
	})
	return hosts, nil
}
