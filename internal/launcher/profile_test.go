package launcher

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// writeConfig isolates the user configuration directory and returns the path
// of an AgentZ configuration file inside it.
func writeConfig(t *testing.T, config string) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", home)
	t.Setenv("AppData", home)
	path := filepath.Join(home, "config.yaml")
	if err := os.WriteFile(path, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

type originCase struct {
	name   string
	server string
}

// TestServerURLMustBeHTTPSOrigin keeps upstream credentials on TLS. Plain HTTP
// is accepted only on loopback addresses, for local development.
func TestServerURLMustBeHTTPSOrigin(t *testing.T) {
	cases := []originCase{
		{name: "plain HTTP", server: "http://a.invalid"},
		{name: "path", server: "https://a.invalid/x"},
		{name: "userinfo", server: "https://u@a.invalid"},
		{name: "query", server: "https://a.invalid?x=1"},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			config := "externalAgents: [{a: {provider: claude, clientID: id, serverUrl: '" + test.server + "'}}]"
			_, err := loadProfile(t.Context(), writeConfig(t, config), "", "")
			if err == nil || !strings.HasPrefix(err.Error(), "serverURL must be an HTTPS origin") {
				t.Fatalf("error = %v, want an HTTPS origin error", err)
			}
		})
	}
}

// TestLoadProfileIdentity pins the values that running relays, desktop
// setup files and stored credentials depend on across client upgrades.
func TestLoadProfileIdentity(t *testing.T) {
	config := writeConfig(t, "serverURL: http://localhost:8080/\nexternalAgents: [{a: {provider: claude, clientID: id}}]")
	p, err := loadProfile(t.Context(), config, "", "")
	if err != nil {
		t.Fatal(err)
	}
	root, err := os.UserConfigDir()
	if err != nil {
		t.Fatal(err)
	}
	directory := filepath.Join(root, "agentz", "profiles", "c524e70a7edf39c1")
	if p.address != "http://127.0.0.1:40468" || p.dir != directory {
		t.Fatalf("identity = %s, %s", p.address, p.dir)
	}
	again, err := loadProfile(t.Context(), config, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if again.ownerKey != p.ownerKey {
		t.Fatal("relay key changed between launches")
	}
	const want = "09cd6280a7d61cb0c8c7df8276dbe2e26ac307813a07f64348d3714cb420ec22"
	if got := clientKey([]byte("owner")); got != want {
		t.Fatalf("client key = %s", got)
	}
}
