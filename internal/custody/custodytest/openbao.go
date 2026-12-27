// Package custodytest provides an in-memory OpenBao KV v2 mount for tests.
package custodytest

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	baoapi "github.com/openbao/openbao/api/v2"
)

// Mount is the path of the mount.
const Mount = "secrets"

// OpenBao stores versioned secrets. Before and After run around each request
// and can fail it, which loses the request or its reply.
type OpenBao struct {
	Before, After func(*http.Request) error

	mu      sync.Mutex
	secrets map[string][]version
	limits  map[string]limit
}

// limit is what a path's metadata sets.
type limit struct {
	Versions int    `json:"max_versions"`
	Expiry   string `json:"delete_version_after"`
}

type version struct {
	data      json.RawMessage
	destroyed bool
}

// ErrLost is a convenient failure for Before and After.
var ErrLost = errors.New("connection lost")

// New returns an empty mount and its key-value client.
func New(t *testing.T) (*OpenBao, *baoapi.KVv2) {
	t.Helper()
	bao := &OpenBao{secrets: map[string][]version{}, limits: map[string]limit{}}
	return bao, bao.Client(t).KVv2(Mount)
}

// Client returns an OpenBao client that reaches only this mount.
func (b *OpenBao) Client(t *testing.T) *baoapi.Client {
	t.Helper()
	cfg := baoapi.DefaultConfig()
	cfg.Address = "http://bao.invalid"
	cfg.MaxRetries = 0
	cfg.HttpClient = &http.Client{Transport: b}
	client, err := baoapi.NewClient(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return client
}

// Dump returns every readable version, to search for values that should be gone.
func (b *OpenBao) Dump() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out strings.Builder
	for path, versions := range b.secrets {
		for _, version := range versions {
			if !version.destroyed {
				out.WriteString(path + " " + string(version.data) + "\n")
			}
		}
	}
	return out.String()
}

// Expire hides every version whose path limits how long it can be read.
func (b *OpenBao) Expire() {
	b.mu.Lock()
	defer b.mu.Unlock()
	for path, limit := range b.limits {
		if limit.Expiry == "" || limit.Expiry == "0s" {
			continue
		}
		for i := range b.secrets[path] {
			b.secrets[path][i] = version{destroyed: true}
		}
	}
}

// RoundTrip implements http.RoundTripper.
func (b *OpenBao) RoundTrip(r *http.Request) (*http.Response, error) {
	if b.Before != nil {
		if err := b.Before(r); err != nil {
			return nil, err
		}
	}
	status, body, err := b.serve(r)
	if err != nil {
		return nil, err
	}
	if b.After != nil {
		if err := b.After(r); err != nil {
			return nil, err
		}
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": {"application/json"}},
		Body:       io.NopCloser(bytes.NewReader(raw)),
		Request:    r,
	}, nil
}

type writeOptions struct{ CAS *int }

type vaultWrite struct {
	Data     json.RawMessage `json:"data"`
	Options  writeOptions
	Versions []int `json:"versions"`
	limit
}

func (b *OpenBao) serve(r *http.Request) (int, any, error) {
	var request vaultWrite
	if r.Body != nil {
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil && !errors.Is(err, io.EOF) {
			return 0, nil, err
		}
	}
	operation, path, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/v1/"+Mount+"/"), "/")

	b.mu.Lock()
	defer b.mu.Unlock()
	versions := b.secrets[path]
	metadata := func() map[string]any {
		return map[string]any{
			"version":       len(b.secrets[path]),
			"created_time":  "2026-01-01T00:00:00Z",
			"deletion_time": "",
		}
	}
	switch {
	case operation == "metadata" && r.Method == "LIST":
		keys := []string{}
		for name := range b.secrets {
			if key, ok := strings.CutPrefix(name, path+"/"); ok && !strings.Contains(key, "/") {
				keys = append(keys, key)
			}
		}
		if len(keys) == 0 {
			return http.StatusNotFound, map[string]any{"errors": []string{}}, nil
		}
		return http.StatusOK, map[string]any{"data": map[string]any{"keys": keys}}, nil
	case operation == "metadata" && r.Method == http.MethodDelete:
		delete(b.secrets, path)
		return http.StatusNoContent, nil, nil
	case operation == "metadata" && r.Method == http.MethodGet:
		if len(versions) == 0 {
			return http.StatusNotFound, map[string]any{"errors": []string{}}, nil
		}
		return http.StatusOK, map[string]any{
			"data": map[string]any{
				"current_version":      len(versions),
				"created_time":         "2026-01-01T00:00:00Z",
				"updated_time":         "2026-01-01T00:00:00Z",
				"delete_version_after": "0s",
				"versions":             map[string]any{},
			},
		}, nil
	case operation == "metadata" && r.Method != http.MethodGet:
		b.limits[path] = request.limit
		return http.StatusNoContent, nil, nil
	case operation == "destroy":
		for _, number := range request.Versions {
			if number <= len(versions) {
				versions[number-1] = version{destroyed: true}
			}
		}
		return http.StatusNoContent, nil, nil
	case operation == "data" && r.Method == http.MethodGet:
		if len(versions) == 0 {
			return http.StatusNotFound, map[string]any{"errors": []string{}}, nil
		}
		latest := versions[len(versions)-1]
		if latest.destroyed {
			return http.StatusNotFound, map[string]any{"data": map[string]any{"data": nil, "metadata": metadata()}}, nil
		}
		return http.StatusOK, map[string]any{
			"data": map[string]any{"data": latest.data, "metadata": metadata()},
		}, nil
	case operation == "data":
		if request.Options.CAS != nil && *request.Options.CAS != len(versions) {
			message := "check-and-set parameter did not match the current version"
			return http.StatusBadRequest, map[string]any{"errors": []string{message}}, nil
		}
		versions = append(versions, version{data: request.Data})
		if limit := b.limits[path].Versions; limit > 0 {
			for i := range len(versions) - limit {
				versions[i] = version{destroyed: true}
			}
		}
		b.secrets[path] = versions
		return http.StatusOK, map[string]any{"data": metadata()}, nil
	}
	return http.StatusNotFound, map[string]any{"errors": []string{}}, nil
}
