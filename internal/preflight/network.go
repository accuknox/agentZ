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

package preflight

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"time"

	ciliumv2 "github.com/cilium/cilium/pkg/k8s/apis/cilium.io/v2"
	slimv1 "github.com/cilium/cilium/pkg/k8s/slim/k8s/apis/meta/v1"
	ciliumlabels "github.com/cilium/cilium/pkg/labels"
	ciliumapi "github.com/cilium/cilium/pkg/policy/api"
	"github.com/spiffe/go-spiffe/v2/bundle/x509bundle"
	"github.com/spiffe/go-spiffe/v2/spiffeid"
	"github.com/spiffe/go-spiffe/v2/spiffetls/tlsconfig"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/util/wait"

	"github.com/accuknox/agentz/internal/networkpolicy"
)

const (
	dialTimeout = 3 * time.Second
	// policyTimeout covers the delay before Cilium enforces a new policy.
	policyTimeout = time.Minute
)

// networkPolicy dials from a pod that may reach only the permitted port and
// the configured private destinations.
func (r *runner) networkPolicy(ctx context.Context) (string, error) {
	host := r.cfg.Service + "." + r.cfg.ReleaseNamespace + ".svc.cluster.local"
	allowed := append([]string{net.JoinHostPort(host, strconv.Itoa(permittedPort))}, r.cfg.PrivateDestinations...)
	denied := []string{
		net.JoinHostPort(host, strconv.Itoa(deniedPort)),
		net.JoinHostPort(os.Getenv("KUBERNETES_SERVICE_HOST"), os.Getenv("KUBERNETES_SERVICE_PORT")),
	}
	targets := make([]networkpolicy.Target, len(allowed))
	args := make([]string, 0, len(allowed)+len(denied))
	for i, addr := range allowed {
		target, err := networkpolicy.URLTarget("https://" + addr)
		if err != nil {
			return "", fmt.Errorf("parse private destination %s: %w", addr, err)
		}
		targets[i] = target
		args = append(args, "--allowed="+addr)
	}
	for _, addr := range denied {
		args = append(args, "--denied="+addr)
	}
	pod := r.pod("egress", r.cfg.WorkloadPlacement, corev1.Container{
		Name:    "egress",
		Command: []string{"/agentz", "preflight", "egress"},
		Args:    args,
	})
	pod.Labels[probeLabel] = "egress"
	policy := &ciliumv2.CiliumNetworkPolicy{ObjectMeta: r.probe("egress")}
	policy.Spec = (&ciliumapi.Rule{
		EndpointSelector: ciliumapi.NewESFromK8sLabelSelector(ciliumlabels.LabelSourceK8sKeyPrefix, &slimv1.LabelSelector{
			MatchLabels: map[string]slimv1.MatchLabelsValue{probeLabel: "egress"},
		}),
		Egress: networkpolicy.ExternalEgress(targets),
	}).WithEnableDefaultDeny(true, true)
	if err := r.Create(ctx, policy); err != nil {
		return "", err
	}
	detail := "default-deny egress reached only the permitted service"
	if len(r.cfg.PrivateDestinations) > 0 {
		detail += " and private destinations"
	}
	return detail, r.complete(ctx, pod)
}

// Egress runs in a probe pod. It waits until every allowed address accepts
// connections and every denied one does not.
func Egress(ctx context.Context, allowed, denied []string) error {
	var reason error
	err := wait.PollUntilContextTimeout(ctx, time.Second, policyTimeout, true, func(ctx context.Context) (bool, error) {
		var problems error
		for _, addr := range allowed {
			if err := dial(ctx, addr); err != nil {
				problems = errors.Join(problems, fmt.Errorf("permitted destination is unreachable: %w", err))
			}
		}
		for _, addr := range denied {
			if dial(ctx, addr) == nil {
				problems = errors.Join(problems, fmt.Errorf("default-deny egress did not block %s", addr))
			}
		}
		// Expiry interrupts dials, so this attempt proves nothing.
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		reason = problems
		return reason == nil, nil
	})
	if reason != nil {
		return reason
	}
	return err
}

func dial(ctx context.Context, addr string) error {
	dialer := net.Dialer{Timeout: dialTimeout}
	conn, err := dialer.DialContext(ctx, "tcp", addr)
	if err != nil {
		return err
	}
	return conn.Close()
}

// connect completes a TLS handshake with addr, through the proxy when one is
// set, and verifies its SPIFFE identity. The server may then reject the
// request, because the worker has no identity before enrollment.
func (r *runner) connect(ctx context.Context, addr string, identity spiffeid.ID) (string, error) {
	bundle, err := x509bundle.Parse(r.invitation.TrustDomain, []byte(r.invitation.TrustBundle))
	if err != nil {
		return "", err
	}
	verified := false
	tlsConfig := tlsconfig.TLSClientConfig(bundle, tlsconfig.AuthorizeID(identity))
	tlsConfig.VerifyConnection = func(state tls.ConnectionState) error {
		if state.NegotiatedProtocol != "h2" {
			return errors.New("the connection does not support HTTP/2")
		}
		verified = true
		return nil
	}
	transport := &http.Transport{
		ForceAttemptHTTP2: true,
		DisableKeepAlives: true,
		TLSClientConfig:   tlsConfig,
	}
	via := "directly"
	if r.cfg.ControlPlane.ProxyURL != "" {
		proxy, err := url.Parse(r.cfg.ControlPlane.ProxyURL)
		if err != nil {
			return "", err
		}
		transport.Proxy = http.ProxyURL(proxy)
		via = "through " + proxy.Host
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+addr, nil)
	if err != nil {
		return "", err
	}
	resp, err := transport.RoundTrip(req)
	if err == nil {
		resp.Body.Close()
	}
	if !verified {
		return "", fmt.Errorf("reach %s %s: %w", addr, via, err)
	}
	return "verified " + identity.String() + " " + via, nil
}
