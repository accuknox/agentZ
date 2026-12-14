package sinjector

import (
	"encoding/base64"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func TestRewriteRequestRewritesBasicAuth(t *testing.T) {
	raw := "user:agentz:resolve:env:TOKEN"
	req := &http.Request{
		Method: http.MethodGet,
		URL:    &url.URL{Scheme: "https", Host: "example.com", Path: "/v1"},
		Header: http.Header{},
	}
	req.Header.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(raw)))

	res := &testResolver{values: map[string]string{"TOKEN": "secret"}}
	got := rewriteRequest(req.WithContext(t.Context()), res, "example.com:443")
	value := strings.TrimPrefix(got.Header.Get("Authorization"), "Basic ")
	decoded, err := base64.StdEncoding.DecodeString(value)
	if err != nil {
		t.Fatalf("decode basic auth: %v", err)
	}
	if string(decoded) != "user:secret" {
		t.Fatalf("decoded auth = %q, want user:secret", decoded)
	}
}

func TestRewriteRequestResolvesOncePerRequest(t *testing.T) {
	res := &testResolver{values: map[string]string{}}
	values := []string{"one", "two"}
	for i, value := range values {
		res.values["TOKEN"] = value
		req := &http.Request{
			URL: &url.URL{
				Path:     "/agentz:resolve:env:TOKEN",
				RawQuery: "token=agentz:resolve:env:TOKEN",
			},
			Header: http.Header{"Authorization": {"Bearer agentz:resolve:env:TOKEN"}},
		}
		got := rewriteRequest(req, res, "example.com:443")
		if got.URL.Path != "/"+value {
			t.Errorf("path = %q, want /%s", got.URL.Path, value)
		}
		if token := got.URL.Query().Get("token"); token != value {
			t.Errorf("query token = %q, want %s", token, value)
		}
		if auth := got.Header.Get("Authorization"); auth != "Bearer "+value {
			t.Errorf("authorization = %q, want Bearer %s", auth, value)
		}
		if res.calls["TOKEN"] != i+1 {
			t.Fatalf("resolutions after request %d = %d, want one per request", i+1, res.calls["TOKEN"])
		}
	}
}
