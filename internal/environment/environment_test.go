package environment

import (
	"slices"
	"testing"

	ciliumv2 "github.com/cilium/cilium/pkg/k8s/apis/cilium.io/v2"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

// TestBuilderEgress lets builds of an ECR repository reach the region's STS
// and ECR API, so workload identity can mint registry tokens, and nothing
// beyond the registry and the Nix cache otherwise.
func TestBuilderEgress(t *testing.T) {
	t.Parallel()
	cases := map[string][]string{
		"123456789012.dkr.ecr.eu-west-1.amazonaws.com/agentz/environments": {
			"123456789012.dkr.ecr.eu-west-1.amazonaws.com",
			"api.ecr.eu-west-1.amazonaws.com",
			"cache.nixos.org",
			"sts.eu-west-1.amazonaws.com",
		},
		"123456789012.dkr.ecr.cn-north-1.amazonaws.com.cn/agentz/environments": {
			"123456789012.dkr.ecr.cn-north-1.amazonaws.com.cn",
			"api.ecr.cn-north-1.amazonaws.com.cn",
			"cache.nixos.org",
			"sts.cn-north-1.amazonaws.com.cn",
		},
		"registry.example.com/agentz/environments": {
			"cache.nixos.org",
			"registry.example.com",
		},
	}
	for repository, want := range cases {
		t.Run(repository, func(t *testing.T) {
			t.Parallel()
			scheme := runtime.NewScheme()
			utilruntime.Must(corev1.AddToScheme(scheme))
			utilruntime.Must(ciliumv2.AddToScheme(scheme))
			c := fake.NewClientBuilder().WithScheme(scheme).Build()
			e, err := New(t.Context(), c, c, Config{
				Namespace:        "agentz-system",
				Repository:       repository,
				NixCacheEndpoint: "https://cache.nixos.org",
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := e.ensureBuilderAccess(t.Context()); err != nil {
				t.Fatal(err)
			}
			policy := &ciliumv2.CiliumNetworkPolicy{}
			if err := c.Get(t.Context(), client.ObjectKey{Namespace: "agentz-system", Name: builderAccessName}, policy); err != nil {
				t.Fatal(err)
			}
			var hosts []string
			for _, rule := range policy.Spec.Egress {
				for _, fqdn := range rule.ToFQDNs {
					hosts = append(hosts, fqdn.MatchName)
				}
			}
			if !slices.Equal(hosts, want) {
				t.Fatalf("builder egress hosts = %v, want %v", hosts, want)
			}
		})
	}
}
