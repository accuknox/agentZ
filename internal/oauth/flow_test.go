package oauth_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	baoapi "github.com/openbao/openbao/api/v2"
	"golang.org/x/oauth2"

	"github.com/accuknox/agentz/internal/custody/custodytest"
	"github.com/accuknox/agentz/internal/oauth"
	"github.com/accuknox/agentz/internal/oauth/oauthtest"
)

const (
	flowPath = "ws-1/oauth-flows/flow-1"
	binding  = "user-1/ws-1/connection-uid-1"
	redirect = "https://agentz.example.com/mcps/oauth/callback"
)

type signIn struct {
	provider *oauthtest.Provider
	bao      *custodytest.OpenBao
	kv       *baoapi.KVv2
	flows    oauth.Flows
	code     oauth.CodeProvider
	stored   []oauth.Record
}

func newSignIn(t *testing.T) *signIn {
	t.Helper()
	provider := oauthtest.New(t)
	bao, kv := custodytest.New(t)
	return &signIn{
		provider: provider,
		bao:      bao,
		kv:       kv,
		flows:    oauth.Flows{KV: kv},
		code:     oauth.CodeProvider{HTTP: provider.Client()},
	}
}

func (s *signIn) begin(t *testing.T) url.Values {
	t.Helper()
	server, err := oauth.Discover(t.Context(), s.provider.Client(), s.provider.URL+"/mcp", oauth.Settings{})
	if err != nil {
		t.Fatal(err)
	}
	flow := oauth.Flow{Binding: binding, RedirectURL: redirect, Server: server}
	challenge, err := s.flows.Begin(t.Context(), flowPath, flow, s.code)
	if err != nil {
		t.Fatal(err)
	}
	again, err := s.flows.Begin(t.Context(), flowPath, flow, s.code)
	if err != nil || again.URL != challenge.URL {
		t.Fatalf("repeating Begin changed the challenge: %v", err)
	}
	return s.provider.Approve(t, challenge.URL)
}

func (s *signIn) keep(_ context.Context, grant any) error {
	s.stored = append(s.stored, grant.(oauth.Record))
	return nil
}

func callback(query url.Values) oauth.Callback {
	return oauth.Callback{
		State:  query.Get("state"),
		Code:   query.Get("code"),
		Issuer: query.Get("iss"),
		Error:  query.Get("error"),
	}
}

func TestSignInStoresTokensOnce(t *testing.T) {
	s := newSignIn(t)
	answer := callback(s.begin(t))
	if err := s.flows.Complete(t.Context(), flowPath, binding, answer, s.code, s.keep); err != nil {
		t.Fatal(err)
	}
	refreshable := len(s.stored) == 1 && s.stored[0].Token.RefreshToken != ""
	if !refreshable || s.stored[0].AuthMethod != "client_secret_post" {
		t.Fatalf("stored %d grants", len(s.stored))
	}
	err := s.flows.Complete(t.Context(), flowPath, binding, answer, s.code, s.keep)
	if !errors.Is(err, oauth.ErrFlowUsed) {
		t.Fatalf("reused state returned %v", err)
	}
	if found := oauthtest.Leaks(s.bao.Dump()); len(found) > 0 {
		t.Errorf("a finished flow still holds %v", found)
	}
	phase, err := s.flows.Status(t.Context(), flowPath, binding)
	if err != nil || phase != oauth.PhaseDone {
		t.Errorf("status = %s, %v", phase, err)
	}
}

type foreignCallbackCase struct {
	binding string
	change  func(*oauth.Callback)
}

func TestSignInRefusesForeignCallbacks(t *testing.T) {
	tests := map[string]foreignCallbackCase{
		"another user or resource": {binding: "user-2/ws-1/connection-uid-1"},
		"a replaced resource":      {binding: "user-1/ws-1/connection-uid-2"},
		"another state":            {change: func(c *oauth.Callback) { c.State = "state-2" }},
		"another issuer":           {change: func(c *oauth.Callback) { c.Issuer = "https://attacker.example.com" }},
		"a missing issuer":         {change: func(c *oauth.Callback) { c.Issuer = "" }},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			s := newSignIn(t)
			answer := callback(s.begin(t))
			used := binding
			if test.binding != "" {
				used = test.binding
			}
			if test.change != nil {
				test.change(&answer)
			}
			err := s.flows.Complete(t.Context(), flowPath, used, answer, s.code, s.keep)
			if !errors.Is(err, oauth.ErrFlowForeign) {
				t.Fatalf("error = %v", err)
			}
			if s.provider.Requests("authorization_code") != 0 || len(s.stored) != 0 {
				t.Fatal("the code was sent to the provider")
			}
		})
	}
}

func TestSignInNeverRepeatsALostExchange(t *testing.T) {
	s := newSignIn(t)
	answer := callback(s.begin(t))
	s.provider.Intercept = oauthtest.Drop
	err := s.flows.Complete(t.Context(), flowPath, binding, answer, s.code, s.keep)
	if !errors.Is(err, oauth.ErrOutcomeUnknown) {
		t.Fatalf("error = %v", err)
	}
	s.provider.Intercept = nil
	_, err = s.flows.Status(t.Context(), flowPath, binding)
	if !errors.Is(err, oauth.ErrOutcomeUnknown) {
		t.Fatalf("status = %v", err)
	}
	err = s.flows.Complete(t.Context(), flowPath, binding, answer, s.code, s.keep)
	if !errors.Is(err, oauth.ErrFlowUsed) {
		t.Fatalf("second attempt returned %v", err)
	}
	if sent := s.provider.Requests("authorization_code"); sent != 1 {
		t.Errorf("the code was sent %d times", sent)
	}
	if found := oauthtest.Leaks(s.bao.Dump()); len(found) > 0 {
		t.Errorf("an interrupted flow still holds %v", found)
	}
}

// TestUnrecordedLostExchangeTimesOut also loses the record of the lost answer,
// as a restart would.
func TestUnrecordedLostExchangeTimesOut(t *testing.T) {
	s := newSignIn(t)
	answer := callback(s.begin(t))
	s.provider.Intercept = func(w http.ResponseWriter, form url.Values) bool {
		s.bao.Before = func(*http.Request) error { return custodytest.ErrLost }
		return oauthtest.Drop(w, form)
	}
	err := s.flows.Complete(t.Context(), flowPath, binding, answer, s.code, s.keep)
	if !errors.Is(err, oauth.ErrOutcomeUnknown) {
		t.Fatalf("error = %v", err)
	}
	s.provider.Intercept, s.bao.Before = nil, nil
	phase, err := s.flows.Status(t.Context(), flowPath, binding)
	if err != nil || phase != oauth.PhaseExchanging {
		t.Fatalf("status = %s, %v", phase, err)
	}
	err = s.flows.Complete(t.Context(), flowPath, binding, answer, s.code, s.keep)
	if !errors.Is(err, oauth.ErrFlowUsed) {
		t.Fatalf("second attempt returned %v", err)
	}
	raw, err := json.Marshal(oauth.Flow{
		Binding:   binding,
		Phase:     oauth.PhaseExchanging,
		StartedAt: time.Now().Add(-time.Minute),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.kv.Put(t.Context(), flowPath, map[string]any{"flow": string(raw)}); err != nil {
		t.Fatal(err)
	}
	_, err = s.flows.Status(t.Context(), flowPath, binding)
	if !errors.Is(err, oauth.ErrOutcomeUnknown) {
		t.Fatalf("status after the time limit = %v", err)
	}
}

func TestConcurrentCallbacksExchangeOnce(t *testing.T) {
	s := newSignIn(t)
	answer := callback(s.begin(t))
	var mu sync.Mutex
	var succeeded int
	var group sync.WaitGroup
	for range 8 {
		group.Go(func() {
			err := s.flows.Complete(t.Context(), flowPath, binding, answer, s.code, func(ctx context.Context, grant any) error {
				mu.Lock()
				defer mu.Unlock()
				return s.keep(ctx, grant)
			})
			mu.Lock()
			defer mu.Unlock()
			if err == nil {
				succeeded++
			}
		})
	}
	group.Wait()
	if succeeded != 1 || len(s.stored) != 1 || s.provider.Requests("authorization_code") != 1 {
		t.Fatalf("%d succeeded, %d stored, %d sent", succeeded, len(s.stored), s.provider.Requests("authorization_code"))
	}
}

func TestWithdrawnSignInIsRevoked(t *testing.T) {
	s := newSignIn(t)
	answer := callback(s.begin(t))
	err := s.flows.Complete(t.Context(), flowPath, binding, answer, s.code, func(context.Context, any) error { return oauth.ErrWithdrawn })
	if !errors.Is(err, oauth.ErrWithdrawn) || len(s.provider.Revoked()) != 1 {
		t.Fatalf("error = %v, revoked = %v", err, s.provider.Revoked())
	}
}

func TestUncertainStorageIsNotRevoked(t *testing.T) {
	s := newSignIn(t)
	answer := callback(s.begin(t))
	timeout := func(context.Context, any) error { return errors.New("timeout") }
	err := s.flows.Complete(t.Context(), flowPath, binding, answer, s.code, timeout)
	if err == nil || len(s.provider.Revoked()) != 0 {
		t.Fatalf("error = %v, revoked = %v", err, s.provider.Revoked())
	}
}

func TestHeldGrantHasOneTaker(t *testing.T) {
	s := newSignIn(t)
	answer := callback(s.begin(t))
	if err := s.flows.Complete(t.Context(), flowPath, binding, answer, s.code, nil); err != nil {
		t.Fatal(err)
	}
	_, err := s.flows.Held(t.Context(), flowPath, "someone else")
	if !errors.Is(err, oauth.ErrFlowForeign) {
		t.Fatalf("foreign read returned %v", err)
	}
	unavailable := errors.New("storage is down")
	fail := func(json.RawMessage) error { return unavailable }
	keep := func(json.RawMessage) error { return nil }
	err = s.flows.Take(t.Context(), flowPath, binding, "save-1", fail)
	if !errors.Is(err, unavailable) {
		t.Fatalf("error = %v", err)
	}
	err = s.flows.Take(t.Context(), flowPath, binding, "save-2", keep)
	if !errors.Is(err, oauth.ErrFlowUsed) {
		t.Fatalf("a second taker got %v", err)
	}
	for range 2 {
		if err := s.flows.Take(t.Context(), flowPath, binding, "save-1", keep); err != nil {
			t.Fatal(err)
		}
	}
	if found := oauthtest.Leaks(s.bao.Dump()); len(found) > 0 {
		t.Errorf("a taken flow still holds %v", found)
	}
}

func TestCanceledSignInCannotFinish(t *testing.T) {
	s := newSignIn(t)
	answer := callback(s.begin(t))
	if err := s.flows.Cancel(t.Context(), flowPath, binding, s.code); err != nil {
		t.Fatal(err)
	}
	err := s.flows.Complete(t.Context(), flowPath, binding, answer, s.code, s.keep)
	if !errors.Is(err, oauth.ErrFlowUsed) {
		t.Fatalf("error = %v", err)
	}
	if s.provider.Requests("authorization_code") != 0 {
		t.Error("a canceled code was exchanged")
	}
}

func TestManualClientIsRequiredWithoutRegistration(t *testing.T) {
	s := newSignIn(t)
	s.provider.NoRegistration = true
	server, err := oauth.Discover(t.Context(), s.provider.Client(), s.provider.URL+"/mcp", oauth.Settings{})
	if err != nil {
		t.Fatal(err)
	}
	flow := oauth.Flow{Binding: binding, RedirectURL: redirect, Server: server}
	_, err = s.flows.Begin(t.Context(), flowPath, flow, s.code)
	if !errors.Is(err, oauth.ErrClientRequired) {
		t.Fatalf("error = %v", err)
	}
	flow.Client = oauth.Record{ClientID: "manual", ClientSecret: "synthetic-client-secret"}
	if _, err := s.flows.Begin(t.Context(), flowPath, flow, s.code); err != nil {
		t.Fatal(err)
	}
}

func renewable(s *signIn) oauth.Stored[oauth.Record] {
	return oauth.Stored[oauth.Record]{
		Decode: func(data map[string]any) (oauth.Record, error) {
			raw, _ := json.Marshal(data)
			var record oauth.Record
			return record, json.Unmarshal(raw, &record)
		},
		Encode: func(record oauth.Record) (map[string]any, error) {
			raw, err := json.Marshal(record)
			if err != nil {
				return nil, err
			}
			data := map[string]any{}
			return data, json.Unmarshal(raw, &data)
		},
		Token:   func(record oauth.Record) *oauth2.Token { return record.Token },
		Renewal: func(record *oauth.Record) **oauth.Renewal { return &record.Renewal },
		Exchange: func(ctx context.Context, record oauth.Record) (oauth.Record, error) {
			token, _, err := oauth.Refresh(ctx, s.provider.Client(), oauth.AuthConfig{TokenEndpoint: s.provider.URL + "/token"}, record)
			if err == nil {
				record.Token = token
			}
			return record, err
		},
		Revoke: func(ctx context.Context, record oauth.Record) error {
			return oauth.Revoke(ctx, s.provider.Client(), record)
		},
	}
}

const credentialPath = "ws-1/mcp-connections/files/revision-1"

func expired(t *testing.T, s *signIn) oauth.Stored[oauth.Record] {
	t.Helper()
	return expiresIn(t, s, -time.Minute)
}

func expiresIn(t *testing.T, s *signIn, remaining time.Duration) oauth.Stored[oauth.Record] {
	t.Helper()
	answer := callback(s.begin(t))
	if err := s.flows.Complete(t.Context(), flowPath, binding, answer, s.code, s.keep); err != nil {
		t.Fatal(err)
	}
	record := s.stored[0]
	record.Token.Expiry = time.Now().Add(remaining)
	stored := renewable(s)
	data, err := stored.Encode(record)
	if err != nil {
		t.Fatal(err)
	}
	data["receipt"] = "kept"
	_, err = s.kv.Put(t.Context(), credentialPath, data, baoapi.WithCheckAndSet(0))
	if err != nil {
		t.Fatal(err)
	}
	return stored
}

func TestConcurrentRenewalsSpendTheRefreshTokenOnce(t *testing.T) {
	s := newSignIn(t)
	stored := expired(t, s)
	var group sync.WaitGroup
	for range 8 {
		group.Go(func() {
			record, _, err := stored.Renew(t.Context(), s.kv, credentialPath)
			if err != nil || !oauth.TokenUsable(record.Token, time.Now()) {
				t.Errorf("renew: %v", err)
			}
		})
	}
	group.Wait()
	if sent := s.provider.Requests("refresh_token"); sent != 1 {
		t.Errorf("%d refresh requests", sent)
	}
	secret, err := s.kv.Get(t.Context(), credentialPath)
	if err != nil || secret.Data["receipt"] != "kept" {
		t.Errorf("the receipt was lost: %v", err)
	}
}

func TestLostRenewalNeedsANewSignIn(t *testing.T) {
	s := newSignIn(t)
	stored := expired(t, s)
	s.provider.Intercept = oauthtest.Drop
	_, _, err := stored.Renew(t.Context(), s.kv, credentialPath)
	if !errors.Is(err, oauth.ErrUnknown) {
		t.Fatalf("error = %v", err)
	}
	s.provider.Intercept = nil
	age(t, s, stored)
	_, _, err = stored.Renew(t.Context(), s.kv, credentialPath)
	if !errors.Is(err, oauth.ErrUnknown) || !oauth.NeedsSignIn(err) {
		t.Fatalf("error = %v", err)
	}
	if replayed := s.provider.Replayed(); len(replayed) != 0 {
		t.Errorf("a refresh token was sent again: %d", len(replayed))
	}
}

func TestLostEarlyRenewalKeepsCurrentAccessUntilExpiry(t *testing.T) {
	s := newSignIn(t)
	stored := expiresIn(t, s, 30*time.Second)
	s.provider.Intercept = oauthtest.Drop
	var group sync.WaitGroup
	for range 6 {
		group.Go(func() {
			record, attempted, err := stored.Renew(t.Context(), s.kv, credentialPath)
			current := record.Token != nil && record.Token.AccessToken == s.stored[0].Token.AccessToken
			if err != nil || !attempted || !current {
				t.Errorf("expected the current access token after early renewal, got %v", err)
			}
		})
	}
	group.Wait()
	expire(t, s, stored)
	age(t, s, stored)
	_, _, err := stored.Renew(t.Context(), s.kv, credentialPath)
	if !errors.Is(err, oauth.ErrUnknown) {
		t.Fatalf("after expiry: %v", err)
	}
	if sent := s.provider.Requests("refresh_token"); sent != 1 {
		t.Errorf("%d refresh requests", sent)
	}
}

func TestLostEarlyRenewalCannotUseWithdrawnCredential(t *testing.T) {
	s := newSignIn(t)
	stored := expiresIn(t, s, 30*time.Second)
	s.provider.Intercept = func(w http.ResponseWriter, form url.Values) bool {
		if err := s.kv.DeleteMetadata(t.Context(), credentialPath); err != nil {
			t.Error(err)
		}
		return oauthtest.Drop(w, form)
	}
	_, _, err := stored.Renew(t.Context(), s.kv, credentialPath)
	if !errors.Is(err, oauth.ErrWithdrawn) {
		t.Fatalf("after withdrawal: %v", err)
	}
}

func TestEarlyRenewalRejectionStopsCurrentAccess(t *testing.T) {
	s := newSignIn(t)
	stored := expiresIn(t, s, 30*time.Second)
	change(t, s, stored, func(r *oauth.Record) { r.Token.RefreshToken = "rejected" })
	for range 2 {
		_, _, err := stored.Renew(t.Context(), s.kv, credentialPath)
		if !errors.Is(err, oauth.ErrRejected) {
			t.Fatalf("after rejection: %v", err)
		}
	}
}

func TestDelayedEarlyRenewalKeepsCurrentAccessDuringBackoff(t *testing.T) {
	s := newSignIn(t)
	stored := expiresIn(t, s, 30*time.Second)
	s.provider.Intercept = func(w http.ResponseWriter, _ url.Values) bool {
		w.WriteHeader(http.StatusServiceUnavailable)
		return true
	}
	for range 2 {
		record, _, err := stored.Renew(t.Context(), s.kv, credentialPath)
		current := record.Token != nil && record.Token.AccessToken == s.stored[0].Token.AccessToken
		if err != nil || !current {
			t.Fatalf("expected the current access token during backoff, got %v", err)
		}
	}
	if sent := s.provider.Requests("refresh_token"); sent != 1 {
		t.Errorf("%d refresh requests", sent)
	}
}

func TestReusableRefreshTokenSurvivesALostAnswer(t *testing.T) {
	s := newSignIn(t)
	s.provider.KeepRefreshToken = true
	stored := expired(t, s)
	if _, _, err := stored.Renew(t.Context(), s.kv, credentialPath); err != nil {
		t.Fatal(err)
	}
	expire(t, s, stored)
	s.provider.Intercept = oauthtest.Drop
	_, _, err := stored.Renew(t.Context(), s.kv, credentialPath)
	if !errors.Is(err, oauth.ErrUnknown) {
		t.Fatalf("error = %v", err)
	}
	s.provider.Intercept = nil
	age(t, s, stored)
	record, _, err := stored.Renew(t.Context(), s.kv, credentialPath)
	if err != nil || !oauth.TokenUsable(record.Token, time.Now()) {
		t.Fatalf("error = %v", err)
	}
}

func TestRenewalCannotRestoreAWithdrawnCredential(t *testing.T) {
	s := newSignIn(t)
	stored := expired(t, s)
	s.provider.Intercept = func(http.ResponseWriter, url.Values) bool {
		// The connection is deleted while the provider answers.
		if err := s.kv.DeleteMetadata(context.Background(), credentialPath); err != nil {
			t.Error(err)
		}
		return false
	}
	_, _, err := stored.Renew(t.Context(), s.kv, credentialPath)
	if !errors.Is(err, oauth.ErrWithdrawn) {
		t.Fatalf("error = %v", err)
	}
	if found := oauthtest.Leaks(s.bao.Dump()); len(found) > 0 {
		t.Errorf("the credential came back with %v", found)
	}
	if len(s.provider.Revoked()) != 1 {
		t.Error("the new grant was not revoked")
	}
}

func TestLostStorageRepliesKeepTheNewToken(t *testing.T) {
	s := newSignIn(t)
	stored := expired(t, s)
	var writes int
	s.bao.After = func(r *http.Request) error {
		if r.Method == http.MethodGet {
			return nil
		}
		writes++
		if writes <= 2 {
			return custodytest.ErrLost
		}
		return nil
	}
	if _, _, err := stored.Renew(t.Context(), s.kv, credentialPath); err != nil {
		t.Fatal(err)
	}
	if sent := s.provider.Requests("refresh_token"); sent != 1 {
		t.Errorf("%d refresh requests", sent)
	}
}

func TestProviderFailureIsRetriedButRejectionIsNot(t *testing.T) {
	s := newSignIn(t)
	stored := expired(t, s)
	s.provider.Intercept = func(w http.ResponseWriter, _ url.Values) bool {
		w.WriteHeader(http.StatusServiceUnavailable)
		return true
	}
	_, _, err := stored.Renew(t.Context(), s.kv, credentialPath)
	if !errors.Is(err, oauth.ErrDelayed) || oauth.NeedsSignIn(err) {
		t.Fatalf("error = %v", err)
	}
	s.provider.Intercept = nil
	age(t, s, stored)
	// The provider above did replace the token, so it now rejects the old one.
	_, _, err = stored.Renew(t.Context(), s.kv, credentialPath)
	if !errors.Is(err, oauth.ErrRejected) {
		t.Fatalf("error = %v", err)
	}
	found := oauthtest.Leaks(err.Error())
	if len(found) > 0 || strings.Contains(err.Error(), "echo") {
		t.Errorf("the error repeats the provider's text: %v", err)
	}
	sent := s.provider.Requests("refresh_token")
	_, _, err = stored.Renew(t.Context(), s.kv, credentialPath)
	if !errors.Is(err, oauth.ErrRejected) || s.provider.Requests("refresh_token") != sent {
		t.Errorf("a rejected token was sent again: %v", err)
	}
}

func change(t *testing.T, s *signIn, stored oauth.Stored[oauth.Record], edit func(*oauth.Record)) {
	t.Helper()
	secret, err := s.kv.Get(t.Context(), credentialPath)
	if err != nil {
		t.Fatal(err)
	}
	record, err := stored.Decode(secret.Data)
	if err != nil {
		t.Fatal(err)
	}
	edit(&record)
	data, err := stored.Encode(record)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.kv.Put(t.Context(), credentialPath, data); err != nil {
		t.Fatal(err)
	}
}

func expire(t *testing.T, s *signIn, stored oauth.Stored[oauth.Record]) {
	change(t, s, stored, func(r *oauth.Record) { r.Token.Expiry = time.Now().Add(-time.Minute) })
}

// age moves the last renewal attempt far enough into the past to be over.
func age(t *testing.T, s *signIn, stored oauth.Stored[oauth.Record]) {
	change(t, s, stored, func(r *oauth.Record) {
		r.Renewal.StartedAt = r.Renewal.StartedAt.Add(-time.Hour)
		r.Renewal.RetryAt = time.Time{}
	})
}

// TestErrorsNeverRepeatCredentials covers an OpenBao that echoes the request.
func TestErrorsNeverRepeatCredentials(t *testing.T) {
	s := newSignIn(t)
	stored := expired(t, s)
	echo := roundTripper(func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodGet {
			return s.bao.RoundTrip(r)
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			return nil, err
		}
		raw, err := json.Marshal(map[string][]string{"errors": {string(body)}})
		return &http.Response{
			StatusCode: http.StatusBadRequest,
			Header:     http.Header{},
			Body:       io.NopCloser(bytes.NewReader(raw)),
			Request:    r,
		}, err
	})
	cfg := baoapi.DefaultConfig()
	cfg.Address, cfg.MaxRetries, cfg.HttpClient = "http://bao.invalid", 0, &http.Client{Transport: echo}
	client, err := baoapi.NewClient(cfg)
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = stored.Renew(t.Context(), client.KVv2(custodytest.Mount), credentialPath)
	if err == nil {
		t.Fatal("the write was refused, but renewal succeeded")
	}
	if found := oauthtest.Leaks(err.Error()); len(found) > 0 {
		t.Errorf("the error repeats %v", found)
	}
	if s.provider.Requests("refresh_token") != 0 {
		t.Error("the refresh token was sent without a claim")
	}
}

type roundTripper func(*http.Request) (*http.Response, error)

func (f roundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
