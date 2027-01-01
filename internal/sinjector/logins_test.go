package sinjector

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/accuknox/agentz/internal/custody"
	"github.com/accuknox/agentz/internal/custody/custodytest"
	secretstore "github.com/accuknox/agentz/internal/secret"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

const browserToken = "browser-token"

type loginFixture struct {
	t       *testing.T
	bao     *custodytest.OpenBao
	kube    client.Client
	res     *resolver
	handler http.Handler
	token   string
}

func loginSecret(agent, key string, hosts ...string) *agentzv1alpha1.Secret {
	return &agentzv1alpha1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:       strings.ToLower(agent + "-" + key),
			Namespace:  "ws",
			UID:        "uid",
			Finalizers: []string{agentzv1alpha1.SecretFinalizer},
		},
		Spec: agentzv1alpha1.SecretSpec{
			AgentRef: agentzv1alpha1.SecretAgentRef{Name: agent},
			Key:      key,
			Type:     agentzv1alpha1.SecretTypeLogin,
			Hosts:    hosts,
			Revision: "first",
		},
	}
}

// newLoginFixture stores the password "first-KEY" for every secret.
func newLoginFixture(t *testing.T, secrets ...*agentzv1alpha1.Secret) *loginFixture {
	t.Helper()
	bao, kv := custodytest.New(t)
	scheme := runtime.NewScheme()
	if err := agentzv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	objects := make([]client.Object, 0, len(secrets))
	for _, secret := range secrets {
		objects = append(objects, secret)
	}
	kube := fake.NewClientBuilder().WithScheme(scheme).WithObjects(objects...).WithStatusSubresource(&agentzv1alpha1.Secret{}).Build()
	res := &resolver{
		kv:         kv,
		namespace:  "ws",
		agentName:  "researcher",
		k8sClient:  kube,
		secrets:    kube,
		probeTimes: map[string]time.Time{},
	}
	token := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(token, []byte(browserToken), 0o600); err != nil {
		t.Fatal(err)
	}
	f := &loginFixture{
		t:       t,
		bao:     bao,
		kube:    kube,
		res:     res,
		handler: (&loginHandler{resolver: res, tokenPath: token}).routes(),
		token:   token,
	}
	for _, secret := range secrets {
		f.store(secret, "first")
	}
	return f
}

func (f *loginFixture) store(secret *agentzv1alpha1.Secret, revision string) {
	f.t.Helper()
	data, err := secretstore.RecordData(secretstore.LoginRecord{
		Type:  agentzv1alpha1.SecretTypeLogin,
		Hosts: secret.Spec.Hosts,
		LoginCredential: secretstore.LoginCredential{
			Username: secret.Spec.Key + "@example.com",
			Password: revision + "-" + secret.Spec.Key,
		},
	})
	if err != nil {
		f.t.Fatal(err)
	}
	data[custody.ReceiptField] = `{"outcome":"accepted"}`
	_, err = f.res.kv.Put(f.t.Context(), secretstore.SecretPath(secret, revision), data)
	if err != nil {
		f.t.Fatal(err)
	}
}

func (f *loginFixture) request(method, target, token string) (int, string) {
	f.t.Helper()
	req := httptest.NewRequestWithContext(f.t.Context(), method, target, http.NoBody)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	f.handler.ServeHTTP(rec, req)
	body, err := io.ReadAll(rec.Result().Body)
	if err != nil {
		f.t.Fatal(err)
	}
	return rec.Code, strings.TrimSpace(string(body))
}

func (f *loginFixture) useWork(host string) (int, string) {
	f.t.Helper()
	return f.request(http.MethodPost, "/logins/WORK?host="+host, browserToken)
}

// TestLoginAccess covers who may read a login and on which website.
func TestLoginAccess(t *testing.T) {
	t.Parallel()
	static := loginSecret("researcher", "API_KEY", "app.example.com")
	static.Spec.Type = agentzv1alpha1.SecretTypeStatic
	reserved := loginSecret("researcher", "RESERVED", "app.example.com")
	reserved.Spec.Revision = ""
	f := newLoginFixture(t,
		loginSecret("researcher", "WORK", "app.example.com"),
		loginSecret("researcher", "HOME", "app.example.com", "other.example.com"),
		// Admission refuses wildcards. They must not match even if it is bypassed.
		loginSecret("researcher", "ANY", "*.example.com"),
		loginSecret("other", "THEIRS", "app.example.com"),
		static,
		reserved,
	)
	status, body := f.useWork("app.example.com")
	if status != 200 || body != `{"username":"WORK@example.com","password":"first-WORK"}` {
		t.Errorf("use = %d %s", status, body)
	}

	names := `[{"name":"HOME"},{"name":"WORK"}]`
	lists := map[string]string{
		"app.example.com":           names,
		"example.com":               `[]`,
		"app.example.com.evil.test": `[]`,
		"app.example.com:8443":      `[]`,
		"":                          `[]`,
	}
	for host, want := range lists {
		status, body := f.request(http.MethodGet, "/logins?host="+host, browserToken)
		if status != 200 || body != want {
			t.Errorf("list %q = %d %s, want %s", host, status, body, want)
		}
	}

	refused := []string{
		"WORK?host=other.example.com",
		"WORK?host=app.example.com:8443",
		"WORK",
		"ANY?host=app.example.com",
		"THEIRS?host=app.example.com",
		"API_KEY?host=app.example.com",
		"RESERVED?host=app.example.com",
	}
	for _, target := range refused {
		status, body := f.request(http.MethodPost, "/logins/"+target, browserToken)
		if status != 404 || strings.Contains(body, "first-") {
			t.Errorf("use %s = %d %s, want 404", target, status, body)
		}
	}

	status, body = f.request(http.MethodGet, "/logins/WORK?host=app.example.com", browserToken)
	if status != 405 || strings.Contains(body, "first-") {
		t.Errorf("read with GET = %d %s, want 405", status, body)
	}
	for _, token := range []string{"", "guess"} {
		use, _ := f.request(http.MethodPost, "/logins/WORK?host=app.example.com", token)
		list, _ := f.request(http.MethodGet, "/logins?host=app.example.com", token)
		if use != 401 || list != 401 {
			t.Errorf("token %q: use = %d, list = %d, want 401", token, use, list)
		}
	}

	if err := os.WriteFile(f.token, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	status, _ = f.request(http.MethodPost, "/logins/WORK?host=app.example.com", "")
	if status != 401 {
		t.Errorf("an empty token was accepted with status %d", status)
	}
}

// TestLoginTransport requires TLS with a certificate for the service itself,
// trusted through the cluster's root as browsers see it.
func TestLoginTransport(t *testing.T) {
	t.Parallel()
	const host = "helper-sinjector.ws-1.svc.cluster.local"
	root := newCA(t, nil)
	f := newLoginFixture(t, loginSecret("researcher", "WORK", "app.example.com"))
	server, err := newLoginServer(&loginHandler{resolver: f.res, tokenPath: f.token}, host, newCA(t, &root))
	if err != nil {
		t.Fatal(err)
	}
	listener, err := new(net.ListenConfig).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = server.ServeTLS(listener, "", "") }()
	t.Cleanup(func() { _ = server.Close() })

	use := func(url, serverName string, trusted tls.Certificate) (int, error) {
		roots := x509.NewCertPool()
		roots.AddCert(trusted.Leaf)
		config := &tls.Config{RootCAs: roots, ServerName: serverName, MinVersion: tls.VersionTLS12}
		transport := &http.Transport{TLSClientConfig: config}
		defer transport.CloseIdleConnections()
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, url+"/logins/WORK?host=app.example.com", http.NoBody)
		if err != nil {
			return 0, err
		}
		req.Header.Set("Authorization", "Bearer "+browserToken)
		resp, err := (&http.Client{Transport: transport}).Do(req)
		if err != nil {
			return 0, err
		}
		return resp.StatusCode, resp.Body.Close()
	}
	address := listener.Addr().String()
	if status, err := use("https://"+address, host, root); err != nil || status != http.StatusOK {
		t.Fatalf("verified connection = %d, %v", status, err)
	}
	if _, err := use("https://"+address, "other-sinjector.ws-1.svc.cluster.local", root); err == nil {
		t.Error("the certificate is valid for another agent")
	}
	if _, err := use("https://"+address, host, newCA(t, nil)); err == nil {
		t.Error("the certificate is trusted by another root")
	}
	if status, err := use("http://"+address, "", root); err == nil && status != http.StatusBadRequest {
		t.Errorf("plain HTTP status = %d", status)
	}

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/logins/WORK?host=app.example.com", http.NoBody)
	req.Header.Set("Authorization", "Bearer "+browserToken)
	rec := httptest.NewRecorder()
	(&proxy{}).ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("the plain proxy port answered with status %d", rec.Code)
	}
}

// newCA returns a self-signed CA, or one signed by parent.
func newCA(t *testing.T, parent *tls.Certificate) tls.Certificate {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber:          big.NewInt(time.Now().UnixNano()),
		Subject:               pkix.Name{CommonName: rand.Text()},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageCertSign,
		IsCA:                  true,
		BasicConstraintsValid: true,
	}
	signer := tls.Certificate{Leaf: template, PrivateKey: key}
	if parent != nil {
		signer = *parent
	}
	der, err := x509.CreateCertificate(rand.Reader, template, signer.Leaf, &key.PublicKey, signer.PrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: leaf}
}

// TestLoginHasNoPlaceholder requires that requests of the Agent cannot name a
// login, and that trying leaves its status alone.
func TestLoginHasNoPlaceholder(t *testing.T) {
	t.Parallel()
	secret := loginSecret("researcher", "WORK", "app.example.com")
	f := newLoginFixture(t, secret)
	if err := f.kube.Get(t.Context(), client.ObjectKeyFromObject(secret), secret); err != nil {
		t.Fatal(err)
	}
	if err := f.res.probeSecret(t.Context(), secret); err != nil {
		t.Fatal(err)
	}
	if got, err := f.res.resolve(t.Context(), "WORK"); err == nil || got.value != "" {
		t.Fatal("a placeholder resolved a login")
	}
	if err := f.kube.Get(t.Context(), client.ObjectKeyFromObject(secret), secret); err != nil {
		t.Fatal(err)
	}
	if secret.Status.State != agentzv1alpha1.SecretStateReady {
		t.Fatalf("login status = %q: %s", secret.Status.State, secret.Status.LastRefreshFailureMessage)
	}
}

// TestLoginChanges requires that a rotation, a moved destination and a
// revocation apply to the next use, even while the cache lags behind.
func TestLoginChanges(t *testing.T) {
	t.Parallel()
	secret := loginSecret("researcher", "WORK", "app.example.com")
	f := newLoginFixture(t, secret)
	f.res.secrets = newLoginFixture(t, loginSecret("researcher", "WORK", "app.example.com")).kube
	change := func(edit func(*agentzv1alpha1.Secret)) {
		t.Helper()
		current := &agentzv1alpha1.Secret{}
		if err := f.kube.Get(t.Context(), client.ObjectKeyFromObject(secret), current); err != nil {
			t.Fatal(err)
		}
		edit(current)
		if err := f.kube.Update(t.Context(), current); err != nil {
			t.Fatal(err)
		}
	}

	f.store(secret, "second")
	change(func(s *agentzv1alpha1.Secret) { s.Spec.Revision = "second" })
	status, body := f.useWork("app.example.com")
	if status != 200 || !strings.Contains(body, `"second-WORK"`) {
		t.Fatalf("after rotation: %d %s", status, body)
	}

	// The stored record still names the website it was saved for.
	change(func(s *agentzv1alpha1.Secret) { s.Spec.Hosts = []string{"evil.test"} })
	for _, host := range []string{"evil.test", "app.example.com"} {
		if status, body := f.useWork(host); status == 200 || strings.Contains(body, "second-") {
			t.Fatalf("a moved login was used on %s: %d %s", host, status, body)
		}
	}
	change(func(s *agentzv1alpha1.Secret) { s.Spec.Hosts = []string{"app.example.com"} })

	// The finalizer keeps the Secret and its value while cleanup runs.
	if err := f.kube.Delete(t.Context(), secret); err != nil {
		t.Fatal(err)
	}
	if status, body := f.useWork("app.example.com"); status != 404 {
		t.Fatalf("a revoked login was used: %d %s", status, body)
	}
}

// TestLoginListReadsNoCredentials requires that only using a login reads its
// credential.
func TestLoginListReadsNoCredentials(t *testing.T) {
	t.Parallel()
	secret := loginSecret("researcher", "WORK", "app.example.com")
	f := newLoginFixture(t, secret)
	f.bao.Before = func(*http.Request) error { return custodytest.ErrLost }
	status, body := f.request(http.MethodGet, "/logins?host=app.example.com", browserToken)
	if status != http.StatusOK || body != `[{"name":"WORK"}]` {
		t.Errorf("list = %d %s", status, body)
	}
	if status, _ := f.useWork("app.example.com"); status != http.StatusServiceUnavailable {
		t.Errorf("use without OpenBao = %d", status)
	}
}
