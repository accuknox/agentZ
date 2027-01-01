package sinjector

import (
	"cmp"
	"context"
	"crypto/subtle"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"slices"
	"strings"

	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"

	secretstore "github.com/accuknox/agentz/internal/secret"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// loginName is the part of a website login that the Agent may see.
type loginName struct {
	Name     string `json:"name"`
	Username string `json:"username"`
}

// loginHandler gives website logins to the Agent's browser. The Agent shares
// the browser's network, so only the token tells them apart.
type loginHandler struct {
	resolver  *resolver
	tokenPath string
}

// newLoginServer serves h only over TLS, as host, with a certificate that the
// workspace CA signs.
func newLoginServer(h *loginHandler, host string, ca tls.Certificate) (*http.Server, error) {
	cert, err := signHost(ca, []string{host})
	if err != nil {
		return nil, fmt.Errorf("sign login certificate: %w", err)
	}
	return &http.Server{
		Addr:              fmt.Sprintf(":%d", LoginPort),
		Handler:           h.routes(),
		TLSConfig:         &tls.Config{Certificates: []tls.Certificate{*cert}, MinVersion: tls.VersionTLS13},
		ReadHeaderTimeout: defaultReadTimeout,
		WriteTimeout:      defaultReadTimeout,
		IdleTimeout:       defaultIdleTimeout,
		MaxHeaderBytes:    defaultHeaderBytes,
	}, nil
}

func (h *loginHandler) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /logins", h.list)
	mux.HandleFunc("POST /logins/{name}", h.get)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !h.authorized(r) {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		mux.ServeHTTP(w, r)
	})
}

func (h *loginHandler) authorized(r *http.Request) bool {
	token, err := os.ReadFile(h.tokenPath)
	if err != nil || len(token) == 0 {
		slog.ErrorContext(r.Context(), "browser login token is unavailable", slog.Any("err", err))
		return false
	}
	given, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	return ok && subtle.ConstantTimeCompare([]byte(given), token) == 1
}

func (h *loginHandler) list(w http.ResponseWriter, r *http.Request) {
	host := r.URL.Query().Get("host")
	secrets, err := h.resolver.loginsFor(r.Context(), h.resolver.secrets, host)
	if err != nil {
		loginsUnavailable(w, r, err)
		return
	}
	logins := []loginName{}
	var failure error
	for i := range secrets {
		login, err := h.resolver.login(r.Context(), &secrets[i], host)
		if err != nil {
			failure = fmt.Errorf("login %q: %w", secrets[i].Spec.Key, err)
			slog.WarnContext(r.Context(), "read website login", slog.Any("err", failure))
			continue
		}
		logins = append(logins, loginName{Name: secrets[i].Spec.Key, Username: login.Username})
	}
	if len(logins) == 0 && failure != nil {
		loginsUnavailable(w, r, failure)
		return
	}
	writeJSON(w, r, logins)
}

// get reads the API server, because a cache can still hold a revoked login.
func (h *loginHandler) get(w http.ResponseWriter, r *http.Request) {
	name, host := r.PathValue("name"), r.URL.Query().Get("host")
	secrets, err := h.resolver.loginsFor(r.Context(), h.resolver.k8sClient, host)
	if err != nil {
		loginsUnavailable(w, r, err)
		return
	}
	i := slices.IndexFunc(secrets, func(s agentzv1alpha1.Secret) bool { return s.Spec.Key == name })
	if i < 0 {
		http.Error(w, "no login has that name on this website", http.StatusNotFound)
		return
	}
	login, err := h.resolver.login(r.Context(), &secrets[i], host)
	if err != nil {
		loginsUnavailable(w, r, err)
		return
	}
	slog.InfoContext(r.Context(), "website login used", slog.String("name", name), slog.String("host", host))
	writeJSON(w, r, login)
}

// loginsFor returns the Agent's active logins for exactly host.
func (r *resolver) loginsFor(ctx context.Context, reader ctrlclient.Reader, host string) ([]agentzv1alpha1.Secret, error) {
	list := &agentzv1alpha1.SecretList{}
	if err := reader.List(ctx, list, ctrlclient.InNamespace(r.namespace)); err != nil {
		return nil, fmt.Errorf("list secrets: %w", err)
	}
	logins := slices.DeleteFunc(list.Items, func(s agentzv1alpha1.Secret) bool {
		login := s.Spec.AgentRef.Name == r.agentName && s.Spec.Type == agentzv1alpha1.SecretTypeLogin
		active := s.DeletionTimestamp.IsZero() && s.Spec.Revision != ""
		return !login || !active || !slices.Contains(s.Spec.Hosts, host)
	})
	slices.SortFunc(logins, func(a, b agentzv1alpha1.Secret) int { return cmp.Compare(a.Spec.Key, b.Spec.Key) })
	return logins, nil
}

// login reads the credential in use. The record names the hosts it was saved
// for, so changing the Secret cannot send it elsewhere.
func (r *resolver) login(ctx context.Context, secret *agentzv1alpha1.Secret, host string) (secretstore.LoginCredential, error) {
	raw, err := r.kv.Get(ctx, secretstore.SecretPath(secret, secret.Spec.Revision))
	if err != nil {
		return secretstore.LoginCredential{}, fmt.Errorf("read openbao login: %w", err)
	}
	record, err := decodeLogin(raw.Data)
	if err != nil {
		return secretstore.LoginCredential{}, err
	}
	if !slices.Contains(record.Hosts, host) {
		return secretstore.LoginCredential{}, fmt.Errorf("login was not saved for %q", host)
	}
	return record.LoginCredential, nil
}

func decodeLogin(data map[string]any) (secretstore.LoginRecord, error) {
	record, err := secretstore.DecodeRecord[secretstore.LoginRecord](data)
	if err != nil {
		return record, err
	}
	if record.Type != agentzv1alpha1.SecretTypeLogin {
		return record, fmt.Errorf("runtime record type %q is not a login", record.Type)
	}
	return record, record.Validate()
}

func loginsUnavailable(w http.ResponseWriter, r *http.Request, err error) {
	slog.ErrorContext(r.Context(), "read website logins", slog.Any("err", err))
	http.Error(w, "website logins are unavailable", http.StatusServiceUnavailable)
}

func writeJSON(w http.ResponseWriter, r *http.Request, value any) {
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(value); err != nil {
		slog.WarnContext(r.Context(), "write website logins", slog.Any("err", err))
	}
}
