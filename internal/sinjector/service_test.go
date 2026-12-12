package sinjector

import (
	"context"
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

	res := &testResolver{
		values: map[string]string{"TOKEN": "secret"},
		calls:  map[string]int{},
	}
	got := rewriteRequest(req.WithContext(context.Background()), res, "example.com:443")
	value := strings.TrimPrefix(got.Header.Get("Authorization"), "Basic ")
	decoded, err := base64.StdEncoding.DecodeString(value)
	if err != nil {
		t.Fatalf("decode basic auth: %v", err)
	}
	if string(decoded) != "user:secret" {
		t.Fatalf("decoded auth = %q, want user:secret", decoded)
	}
}

func TestRewriteRequestSharesOnlyOneRequest(t *testing.T) {
	res := &testResolver{values: map[string]string{"TOKEN": "one"}, calls: map[string]int{}}
	for i, value := range []string{"one", "two"} {
		res.values["TOKEN"] = value
		req := &http.Request{URL: &url.URL{Path: "/agentz:resolve:env:TOKEN", RawQuery: "token=agentz:resolve:env:TOKEN"}, Header: http.Header{"Authorization": {"Bearer agentz:resolve:env:TOKEN"}}}
		got := rewriteRequest(req, res, "example.com:443")
		if got.URL.Path != "/"+value || got.URL.Query().Get("token") != value || got.Header.Get("Authorization") != "Bearer "+value || res.calls["TOKEN"] != i+1 {
			t.Fatal("secret must be resolved once per request")
		}
	}
}
