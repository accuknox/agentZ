/*
Copyright 2026 AccuKnox Inc.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package networkpolicy

import (
	"cmp"
	"errors"
	"net/netip"
	"slices"
	"strconv"
	"strings"

	ciliumapi "github.com/cilium/cilium/pkg/policy/api"
	"golang.org/x/net/publicsuffix"
	"k8s.io/apimachinery/pkg/util/validation"
)

// metadataPrefixes hold link-local and cloud instance metadata services.
var metadataPrefixes = []netip.Prefix{
	netip.MustParsePrefix("169.254.0.0/16"),
	netip.MustParsePrefix("100.100.100.200/32"),
	netip.MustParsePrefix("168.63.129.16/32"),
	netip.MustParsePrefix("192.0.0.192/32"),
	netip.MustParsePrefix("fe80::/10"),
	netip.MustParsePrefix("fd00:ec2::254/128"),
}

var reservedPrefixes = append([]netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("127.0.0.0/8"),
	netip.MustParsePrefix("224.0.0.0/3"),
	netip.MustParsePrefix("::/96"),
	netip.MustParsePrefix("::ffff:0:0/96"),
	netip.MustParsePrefix("64:ff9b::/96"),
	netip.MustParsePrefix("64:ff9b:1::/48"),
	netip.MustParsePrefix("ff00::/8"),
}, metadataPrefixes...)

var privatePrefixes = []netip.Prefix{
	netip.MustParsePrefix("10.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("172.16.0.0/12"),
	netip.MustParsePrefix("192.168.0.0/16"),
	netip.MustParsePrefix("fc00::/7"),
}

var errReservedAddress = errors.New(
	"must not reach loopback, unspecified, link-local, metadata, multicast or translated addresses",
)

var hostedInferenceDenyPrefixes = slices.Concat(metadataPrefixes, privatePrefixes)

// CheckCIDR rejects a tenant-supplied range that lies within reserved
// addresses. A wider range is admitted, and PublicCIDRRule carves them out of it.
func CheckCIDR(prefix netip.Prefix) error {
	if slices.ContainsFunc(reservedPrefixes, func(reserved netip.Prefix) bool { return within(prefix, reserved) }) {
		return errReservedAddress
	}
	return nil
}

// CheckPublicCIDR rejects a range that lies within reserved or private addresses.
func CheckPublicCIDR(prefix netip.Prefix) error {
	if err := CheckCIDR(prefix); err != nil {
		return err
	}
	if slices.ContainsFunc(privatePrefixes, func(private netip.Prefix) bool { return within(prefix, private) }) {
		return errors.New("must not reach private networks")
	}
	return nil
}

// PublicCIDRRule permits prefix except the reserved and private ranges inside
// it, so 0.0.0.0/0 reaches only the public internet.
func PublicCIDRRule(prefix netip.Prefix) ciliumapi.CIDRRule {
	rule := ciliumapi.CIDRRule{Cidr: ciliumapi.CIDR(prefix.String())}
	for _, except := range slices.Concat(reservedPrefixes, privatePrefixes) {
		if except.Bits() > prefix.Bits() && within(except, prefix) {
			rule.ExceptCIDRs = append(rule.ExceptCIDRs, ciliumapi.CIDR(except.String()))
		}
	}
	return rule
}

func within(inner, outer netip.Prefix) bool {
	return outer.Bits() <= inner.Bits() && outer.Contains(inner.Addr())
}

// CheckHost rejects a tenant-supplied host that may never be a destination:
// a reserved address, localhost, or a name that resolves inside the cluster.
func CheckHost(host string) error {
	host = canonicalHost(host)
	if addr, err := netip.ParseAddr(host); err == nil {
		return CheckCIDR(netip.PrefixFrom(addr.WithZone(""), addr.BitLen()))
	}
	if len(validation.IsDNS1123Subdomain(host)) > 0 {
		return errors.New("must be a valid ip address or ascii domain name, with internationalized names in punycode")
	}
	labels := strings.Split(host, ".")
	last := labels[len(labels)-1]
	clusterDomain := host == "cluster.local" || strings.HasSuffix(host, ".cluster.local")
	serviceName := last == "svc" || last == "pod" || len(labels) > 2 && labels[2] == "svc"
	switch {
	case last == "localhost":
		return errors.New("must not be localhost")
	case len(labels) == 1:
		return errors.New("must be a fully qualified domain name")
	case clusterDomain || serviceName:
		return errors.New("must not be an internal service name")
	}
	if _, err := strconv.ParseUint(last, 0, 64); err == nil {
		return errors.New("must be a valid ip address or domain name")
	}
	return nil
}

// IsPrivateHost reports whether host addresses a private network. A name is
// public only under an ICANN top-level domain. Any other name may resolve
// through the cluster's DNS search path, as kubernetes.default does.
func IsPrivateHost(host string) bool {
	host = canonicalHost(host)
	if addr, err := netip.ParseAddr(host); err == nil {
		return slices.ContainsFunc(privatePrefixes, func(p netip.Prefix) bool { return p.Contains(addr.WithZone("")) })
	}
	_, icann := publicsuffix.PublicSuffix(host[strings.LastIndexByte(host, '.')+1:])
	return !icann
}

// IsPublicSuffix reports whether name is an ICANN public suffix, such as com
// or co.uk, under which anyone can register a domain.
func IsPublicSuffix(name string) bool {
	name = canonicalHost(name)
	suffix, icann := publicsuffix.PublicSuffix(name)
	return icann && suffix == name
}

// IsPublicAddr reports whether addr is neither reserved nor private.
func IsPublicAddr(addr netip.Addr) bool {
	addr = addr.WithZone("")
	contains := func(p netip.Prefix) bool { return p.Contains(addr) }
	return !slices.ContainsFunc(reservedPrefixes, contains) && !slices.ContainsFunc(privatePrefixes, contains)
}

func canonicalHost(host string) string {
	return strings.TrimSuffix(strings.ToLower(strings.Trim(host, "[]")), ".")
}

// TenantEgress permits tenant-supplied destinations. Unlike ExternalEgress it
// never opens a Kubernetes Service, and it drops destinations CheckHost refuses.
// Pair it with MetadataEgressDeny, which also covers names resolving to them.
func TenantEgress(targets []Target) []ciliumapi.EgressRule {
	admitted := make([]Target, 0, len(targets))
	for _, target := range targets {
		if CheckHost(target.Host) == nil {
			admitted = append(admitted, Target{Host: canonicalHost(target.Host), Port: target.Port})
		}
	}
	slices.SortFunc(admitted, func(a, b Target) int {
		return cmp.Or(strings.Compare(a.Host, b.Host), cmp.Compare(a.Port, b.Port))
	})
	return externalEgress(slices.Compact(admitted), false)
}

// MetadataEgressDeny denies link-local and cloud metadata addresses, however a
// tenant-supplied name resolves.
func MetadataEgressDeny() []ciliumapi.EgressDenyRule {
	return denyCIDRs(metadataPrefixes)
}

func denyCIDRs(prefixes []netip.Prefix) []ciliumapi.EgressDenyRule {
	cidrs := make(ciliumapi.CIDRRuleSlice, 0, len(prefixes))
	for _, prefix := range prefixes {
		cidrs = append(cidrs, ciliumapi.CIDRRule{Cidr: ciliumapi.CIDR(prefix.String())})
	}
	return []ciliumapi.EgressDenyRule{{EgressCommonRule: ciliumapi.EgressCommonRule{ToCIDRSet: cidrs}}}
}
