package resources

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/api/resource"
)

const valid = `
tenantPods:
  sinjector: {requests: {cpu: 5m, memory: 32Mi}, limits: {memory: 128Mi}}
  extauth: {requests: {cpu: 5m, memory: 32Mi}, limits: {memory: 128Mi}}
  proxy: {requests: {cpu: 5m, memory: 16Mi}, limits: {memory: 128Mi}}
  nixJob: {requests: {cpu: 100m, memory: 256Mi}, limits: {memory: 2Gi}}
  workflowTrigger: {requests: {cpu: 5m, memory: 16Mi}, limits: {memory: 64Mi}}
  filesystem: {requests: {memory: 16Mi}, limits: {memory: 64Mi}}
  browser: {requests: {memory: 128Mi}, limits: {memory: 1Gi}}
  init: {requests: {memory: 16Mi}, limits: {memory: 64Mi}}
`

func write(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "resources.yaml")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestLoad(t *testing.T) {
	t.Parallel()
	cfg, err := Load(write(t, valid))
	if err != nil {
		t.Fatal(err)
	}
	got := cfg.TenantPods.NixJob.Limits.Memory()
	if !got.Equal(resource.MustParse("2Gi")) {
		t.Fatalf("nix Job memory limit = %s, want 2Gi", got)
	}
}

func TestLoadRejects(t *testing.T) {
	t.Parallel()
	cases := map[string]struct{ content, want string }{
		"unknown pod": {
			content: valid + "  sinjecter: {}\n",
			want:    `unknown field "sinjecter"`,
		},
		"unknown top-level field": {
			content: valid + "tenantPod: {}\n",
			want:    `unknown field "tenantPod"`,
		},
		"missing pod": {
			content: strings.Replace(valid, "  init:", "  #init:", 1),
			want:    "tenantPods.init needs a positive memory request and limit",
		},
		"request above limit": {
			content: strings.Replace(valid, "memory: 256Mi}, limits: {memory: 2Gi", "memory: 4Gi}, limits: {memory: 2Gi", 1),
			want:    "tenantPods.nixJob memory request exceeds its limit",
		},
		"CPU limit": {
			content: strings.Replace(valid, "limits: {memory: 1Gi}", "limits: {cpu: 1, memory: 1Gi}", 1),
			want:    "tenantPods.browser must not set a CPU limit",
		},
		"empty": {
			content: "",
			want:    "tenantPods.sinjector needs a positive memory request and limit",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := Load(write(t, tc.content))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Load() error = %v, want %q", err, tc.want)
			}
		})
	}
	if _, err := Load(filepath.Join(t.TempDir(), "missing.yaml")); err == nil {
		t.Fatal("Load() accepted a missing file")
	}
}
