package gateway

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/accuknox/agentz/internal/custody/custodytest"
	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	secretstore "github.com/accuknox/agentz/internal/secret"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

var errCrashed = errors.New("gateway stopped")

// loginFixture saves logins through a gateway that can be interrupted at any write.
type loginFixture struct {
	svc  *Service
	kube ctrlclient.Client
	bao  *custodytest.OpenBao
	// writes counts down to the one that interrupt runs at. Zero never runs it.
	writes int
	// applied runs interrupt after that write instead of before it.
	applied   bool
	interrupt func()
	// stopped fails every request, as a crash does.
	stopped bool
}

func newLoginFixture(t *testing.T, objects ...ctrlclient.Object) *loginFixture {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := agentzv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	bao, kv := custodytest.New(t)
	f := &loginFixture{bao: bao}
	funcs := interceptor.Funcs{
		Create: func(ctx context.Context, c ctrlclient.WithWatch, obj ctrlclient.Object, opts ...ctrlclient.CreateOption) error {
			return f.write(func() error { return c.Create(ctx, obj, opts...) })
		},
		Patch: func(ctx context.Context, c ctrlclient.WithWatch, obj ctrlclient.Object, patch ctrlclient.Patch, opts ...ctrlclient.PatchOption) error {
			return f.write(func() error { return c.Patch(ctx, obj, patch, opts...) })
		},
		Delete: func(ctx context.Context, c ctrlclient.WithWatch, obj ctrlclient.Object, opts ...ctrlclient.DeleteOption) error {
			return f.write(func() error { return c.Delete(ctx, obj, opts...) })
		},
	}
	f.kube = fake.NewClientBuilder().WithScheme(scheme).WithObjects(objects...).
		WithStatusSubresource(&agentzv1alpha1.Secret{}).WithInterceptorFuncs(funcs).Build()
	bao.Before = func(*http.Request) error {
		return f.before()
	}
	bao.After = func(*http.Request) error {
		return f.after()
	}
	f.svc = &Service{kube: kubeClients{client: f.kube}, baoKV: kv}
	return f
}

func (f *loginFixture) write(apply func() error) error {
	if err := f.before(); err != nil {
		return err
	}
	return cmp.Or(apply(), f.after())
}

func (f *loginFixture) before() error {
	if f.writes > 0 {
		f.writes--
		if f.writes == 0 && !f.applied {
			f.interrupt()
		}
	}
	return f.running()
}

func (f *loginFixture) after() error {
	if f.writes == 0 && f.applied {
		f.applied = false
		f.interrupt()
	}
	return f.running()
}

func (f *loginFixture) running() error {
	if f.stopped {
		return errCrashed
	}
	return nil
}

func (f *loginFixture) save(ctx context.Context, agent, user string, req gatewayapi.CreateSecretRequest) (*agentzv1alpha1.Secret, *apiutil.APIError) {
	tenant := &agentzv1alpha1.Tenant{
		ObjectMeta: metav1.ObjectMeta{Name: "tenant", UID: "tenant"},
	}
	secret, _, apiErr := f.svc.saveLogin(ctx, testWorkspaceNS, tenant, agent, gatewayClaims{UserID: user}, req, false)
	return secret, apiErr
}

// stored returns the stored credentials, and fails if no Secret names one. Only
// named credentials are removed when the Secret is deleted.
func (f *loginFixture) stored(t *testing.T) ([]string, []agentzv1alpha1.Secret) {
	t.Helper()
	list := &agentzv1alpha1.SecretList{}
	if err := f.kube.List(t.Context(), list); err != nil {
		t.Fatal(err)
	}
	var named []string
	for _, secret := range list.Items {
		revisions := slices.Clone(secret.Spec.SupersededRevisions)
		staged := strings.TrimPrefix(secret.Annotations[agentzv1alpha1.SecretStagedRevisionAnnotation], "-")
		revisions = append(revisions, secret.Spec.Revision, staged)
		for _, revision := range revisions {
			named = append(named, secretstore.SecretPath(&secret, revision))
		}
	}
	credentials := strings.Split(strings.TrimSpace(f.bao.Dump()), "\n")
	credentials = slices.DeleteFunc(credentials, func(line string) bool { return line == "" })
	for _, credential := range credentials {
		if !slices.ContainsFunc(named, func(path string) bool { return strings.Contains(credential, path) }) {
			t.Errorf("no secret owns %s", credential)
		}
	}
	return credentials, list.Items
}

func loginRequest(password string, replace bool, hosts ...string) gatewayapi.CreateSecretRequest {
	return gatewayapi.CreateSecretRequest{
		Type:  gatewayapi.SecretTypeLogin,
		Key:   "GITHUB",
		Hosts: hosts,
		Login: &gatewayapi.SecretLogin{
			Username: "me@example.com",
			Password: password,
			Replace:  &replace,
		},
	}
}

// TestWebsiteLogin covers creating and replacing a login on Hosted.
func TestWebsiteLogin(t *testing.T) {
	t.Parallel()
	agent := &agentzv1alpha1.Agent{
		ObjectMeta: metav1.ObjectMeta{Name: "agent", Namespace: testWorkspaceNS},
		Spec:       agentzv1alpha1.AgentSpec{Env: []corev1.EnvVar{{Name: "OTHER", Value: "x"}}},
	}
	f := newLoginFixture(t, agent)
	invalid := []gatewayapi.CreateSecretRequest{
		loginRequest("p", false, "*.example.com"),
		loginRequest("p", false, "203.0.113.0/24"),
		loginRequest("", false, "example.com"),
		loginRequest("two\nlines", false, "example.com"),
		loginRequest("p", true, "example.com"),
	}
	for _, req := range invalid {
		if _, apiErr := f.save(t.Context(), "agent", "first", req); apiErr == nil {
			t.Errorf("saved %v with %q, replace %t", req.Hosts, req.Login.Password, *req.Login.Replace)
		}
	}
	created, apiErr := f.save(t.Context(), "agent", "first", loginRequest(" first ", false, "example.com"))
	if apiErr != nil {
		t.Fatal(apiErr)
	}
	if !strings.Contains(f.bao.Dump(), `" first "`) {
		t.Fatal("the password was changed")
	}
	if err := f.kube.Get(t.Context(), ctrlclient.ObjectKeyFromObject(agent), agent); err != nil {
		t.Fatal(err)
	}
	if len(agent.Spec.Env) != 1 {
		t.Fatalf("a login reached the agent's environment: %v", agent.Spec.Env)
	}
	if item := f.svc.secretListItem(*created, nil); item.Type != gatewayapi.SecretTypeLogin {
		t.Fatalf("listed type = %q", item.Type)
	}

	_, apiErr = f.save(t.Context(), "agent", "second", loginRequest("x", false, "example.com"))
	if apiErr == nil {
		t.Fatal("creating a login replaced another")
	}
	_, apiErr = f.save(t.Context(), "agent", "second", loginRequest("x", true, "evil.test"))
	if apiErr == nil {
		t.Fatal("a replacement moved the login to another website")
	}
	_, apiErr = f.save(t.Context(), "other", "second", loginRequest("x", true, "example.com"))
	if apiErr == nil {
		t.Fatal("a replacement changed another agent's login")
	}
	replaced, apiErr := f.save(t.Context(), "agent", "second", loginRequest("second", true, "example.com"))
	if apiErr != nil {
		t.Fatal(apiErr)
	}
	spec := replaced.Spec
	if replaced.Name != created.Name || !slices.Equal(spec.SupersededRevisions, []string{created.Spec.Revision}) {
		t.Fatalf("after replacement: %+v", spec)
	}
	if spec.CreatedByUserID != "first" || spec.LastModifiedByUserID != "second" {
		t.Fatalf("audit = %+v", spec.ResourceAudit)
	}
	if credentials, _ := f.stored(t); len(credentials) != 2 {
		t.Fatalf("stored credentials = %v, want the current and the replaced one", credentials)
	}
}

// TestInterruptedLogin stops the gateway at every write, with and without that
// write taking effect. Each stored credential must keep an owner, and retries
// must finish without storing more of them.
func TestInterruptedLogin(t *testing.T) {
	t.Parallel()
	for _, replace := range []bool{false, true} {
		for _, applied := range []bool{false, true} {
			interrupted := 0
			for step := 1; ; step++ {
				f := newLoginFixture(t)
				want := 1
				if replace {
					want = 2
					_, apiErr := f.save(t.Context(), "agent", "user", loginRequest("old", false, "example.com"))
					if apiErr != nil {
						t.Fatal(apiErr)
					}
				}
				req := loginRequest("new", replace, "example.com")
				f.writes, f.applied = step, applied
				f.interrupt = func() { f.stopped = true }
				_, apiErr := f.save(t.Context(), "agent", "user", req)
				if !f.stopped {
					break
				}
				interrupted++
				name := fmt.Sprintf("replace %t, write %d, applied %t", replace, step, applied)
				f.stopped = false
				_, secrets := f.stored(t)
				if replace && secrets[0].Spec.Revision == "" {
					t.Errorf("%s: the old password is no longer used", name)
				}

				// Another person's password must not pile up with the first one.
				active := !replace && len(secrets) == 1 && secrets[0].Spec.Revision != ""
				switched := replace && len(secrets[0].Spec.SupersededRevisions) == 1
				if apiErr == nil && !active && !switched {
					t.Errorf("%s: an interrupted save reported success", name)
				}
				if !active && !switched {
					req.Login.Password = "retried"
					if _, apiErr := f.save(t.Context(), "agent", "user", req); apiErr != nil {
						t.Errorf("%s: retry failed: %v", name, apiErr)
					}
				}
				credentials, secrets := f.stored(t)
				if len(credentials) != want || len(secrets) != 1 {
					t.Errorf("%s: %d credentials in %d secrets, want %d in one", name, len(credentials), len(secrets), want)
				}
				path := secretstore.SecretPath(&secrets[0], secrets[0].Spec.Revision)
				used := slices.ContainsFunc(credentials, func(line string) bool {
					return strings.Contains(line, path) && strings.Contains(line, req.Login.Password)
				})
				if !used || secrets[0].Annotations[agentzv1alpha1.SecretStagedRevisionAnnotation] != "" {
					t.Errorf("%s: the login does not use the saved password", name)
				}
			}
			if interrupted < 3 {
				t.Errorf("interrupted %d writes, want at least 3", interrupted)
			}
		}
	}
}

// TestConcurrentLogins runs a second save at every write of the first, as when
// the first lost its lock. A save that reports success must have used its own
// password, and the login must always have one.
func TestConcurrentLogins(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{"create", "replace", "replace after an interrupted attempt"} {
		for _, applied := range []bool{false, true} {
			for step := 1; ; step++ {
				f := newLoginFixture(t)
				name := fmt.Sprintf("%s, write %d, applied %t", scenario, step, applied)
				if scenario != "create" {
					_, apiErr := f.save(t.Context(), "agent", "user", loginRequest("old", false, "example.com"))
					if apiErr != nil {
						t.Fatal(apiErr)
					}
				}
				if scenario == "replace after an interrupted attempt" {
					// Stop once the password is stored but not in use.
					f.writes, f.applied = 2, true
					f.interrupt = func() { f.stopped = true }
					_, _ = f.save(t.Context(), "agent", "user", loginRequest("interrupted", true, "example.com"))
					f.stopped = false
				}

				overlapped := false
				saved := map[string]*agentzv1alpha1.Secret{}
				save := func(password string, replace bool) {
					secret, apiErr := f.save(t.Context(), "agent", "user", loginRequest(password, replace, "example.com"))
					if apiErr == nil {
						saved[password] = secret
					}
				}
				f.writes, f.applied = step, applied
				f.interrupt = func() {
					overlapped = true
					save("second", scenario != "create")
				}
				save("first", scenario != "create")
				if !overlapped {
					break
				}

				if len(saved) == 0 {
					t.Errorf("%s: neither save succeeded", name)
				}
				credentials, secrets := f.stored(t)
				holds := func(secret *agentzv1alpha1.Secret, password string) bool {
					path := secretstore.SecretPath(secret, secret.Spec.Revision)
					return slices.ContainsFunc(credentials, func(line string) bool {
						return strings.Contains(line, path) && strings.Contains(line, `"`+password+`"`)
					})
				}
				for password, secret := range saved {
					if !holds(secret, password) {
						t.Errorf("%s: the %s save reported success without its password", name, password)
					}
				}
				for _, secret := range secrets {
					used := holds(&secret, "first") || holds(&secret, "second")
					if !used {
						t.Errorf("%s: login %s has no password", name, secret.Name)
					}
				}
				if strings.Contains(f.bao.Dump(), "interrupted") {
					t.Errorf("%s: the abandoned password was kept", name)
				}
			}
		}
	}
}

// TestLoginChangedWhileSaving allows status reports during a save, but never
// uses a password after the login was deleted.
func TestLoginChangedWhileSaving(t *testing.T) {
	t.Parallel()
	f := newLoginFixture(t)
	created, apiErr := f.save(t.Context(), "agent", "user", loginRequest("old", false, "example.com"))
	if apiErr != nil {
		t.Fatal(apiErr)
	}
	// Run change once the new password is stored.
	during := func(change func(*agentzv1alpha1.Secret) error) {
		f.bao.After = func(r *http.Request) error {
			if r.Method == http.MethodDelete {
				return nil
			}
			live := &agentzv1alpha1.Secret{}
			if err := f.kube.Get(t.Context(), ctrlclient.ObjectKeyFromObject(created), live); err != nil {
				return err
			}
			return change(live)
		}
	}
	during(func(live *agentzv1alpha1.Secret) error {
		live.Status.State = agentzv1alpha1.SecretStateReady
		return f.kube.Status().Update(t.Context(), live)
	})
	_, apiErr = f.save(t.Context(), "agent", "user", loginRequest("new", true, "example.com"))
	if apiErr != nil {
		t.Fatalf("a status report refused the new password: %v", apiErr)
	}
	during(func(live *agentzv1alpha1.Secret) error { return f.kube.Delete(t.Context(), live) })
	_, apiErr = f.save(t.Context(), "agent", "user", loginRequest("refused", true, "example.com"))
	if apiErr == nil || apiErr.Status != http.StatusConflict {
		t.Fatalf("saving a deleted login = %v, want a conflict", apiErr)
	}
	if strings.Contains(f.bao.Dump(), "refused") {
		t.Fatal("a refused password was kept")
	}
}
