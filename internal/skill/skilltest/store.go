// Package skilltest provides object storage for tests that store skills.
package skilltest

import (
	"encoding/xml"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/accuknox/agentz/internal/skill"
)

// Store is an in-memory bucket.
type Store struct {
	mu      sync.Mutex
	objects map[string][]byte
	refuse  string
}

// New returns a client for an empty in-memory bucket.
func New(t *testing.T) (*skill.Client, *Store) {
	t.Helper()
	cfg := skill.Config{
		Region:          "us-east-1",
		Bucket:          "skills",
		AccessKeyID:     "id",
		SecretAccessKey: "secret",
	}
	store := &Store{objects: map[string][]byte{}}
	server := httptest.NewServer(store)
	t.Cleanup(server.Close)
	cfg.Endpoint = server.URL
	client, err := skill.New(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	return client, store
}

// Refuse fails writes to keys that end in suffix. An empty suffix allows all.
func (s *Store) Refuse(suffix string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refuse = suffix
}

// Keys returns the stored keys that contain part.
func (s *Store) Keys(part string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var keys []string
	for key := range s.objects {
		if strings.Contains(key, part) {
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)
	return keys
}

type object struct {
	Key          string
	Size         int
	LastModified string
}

type prefix struct{ Prefix string }

type listing struct {
	XMLName        xml.Name `xml:"ListBucketResult"`
	Contents       []object
	CommonPrefixes []prefix
}

type objectKey struct{ Key string }

type removal struct {
	Object []objectKey
}

// ServeHTTP implements the S3 operations that skill.Client uses.
func (s *Store) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	_, key, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	query := r.URL.Query()
	switch {
	case r.Method == http.MethodPut:
		if s.refuse != "" && strings.HasSuffix(key, s.refuse) {
			http.Error(w, "<Error><Code>AccessDenied</Code></Error>", http.StatusForbidden)
			return
		}
		s.objects[key] = body
	case r.Method == http.MethodPost && query.Has("delete"):
		var request removal
		if err := xml.Unmarshal(body, &request); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		for _, item := range request.Object {
			delete(s.objects, item.Key)
		}
		_, _ = io.WriteString(w, "<DeleteResult></DeleteResult>")
	case r.Method == http.MethodGet && query.Has("list-type"):
		var result listing
		for key, content := range s.objects {
			rest, ok := strings.CutPrefix(key, query.Get("prefix"))
			if !ok {
				continue
			}
			if dir, _, nested := strings.Cut(rest, "/"); nested && query.Get("delimiter") == "/" {
				common := prefix{query.Get("prefix") + dir + "/"}
				if !slices.Contains(result.CommonPrefixes, common) {
					result.CommonPrefixes = append(result.CommonPrefixes, common)
				}
				continue
			}
			result.Contents = append(result.Contents, object{key, len(content), time.Now().UTC().Format(time.RFC3339)})
		}
		_ = xml.NewEncoder(w).Encode(result)
	default:
		content, ok := s.objects[key]
		if !ok {
			http.Error(w, "<Error><Code>NoSuchKey</Code></Error>", http.StatusNotFound)
			return
		}
		_, _ = w.Write(content)
	}
}
