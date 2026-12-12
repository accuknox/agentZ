package sinjector

import (
	"container/list"
	"crypto/tls"
	"sync"

	"golang.org/x/sync/singleflight"
)

type certStore struct {
	mu      sync.Mutex
	pending singleflight.Group
	limit   int
	items   map[string]*list.Element
	order   *list.List
}

type certEntry struct {
	host string
	cert *tls.Certificate
}

func newCertStore(limit int) *certStore {
	return &certStore{
		limit: limit,
		items: make(map[string]*list.Element),
		order: list.New(),
	}
}

// Get returns the cached leaf certificate or generates and caches one.
func (s *certStore) Get(hostname string, gen func() (*tls.Certificate, error)) (*tls.Certificate, error) {
	lookup := func() *tls.Certificate {
		s.mu.Lock()
		defer s.mu.Unlock()
		if elem := s.items[hostname]; elem != nil {
			s.order.MoveToFront(elem)
			return elem.Value.(certEntry).cert
		}
		return nil
	}
	if cert := lookup(); cert != nil {
		return cert, nil
	}
	result, err, _ := s.pending.Do(hostname, func() (any, error) {
		if cert := lookup(); cert != nil {
			return cert, nil
		}
		cert, err := gen()
		if err != nil {
			return nil, err
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		elem := s.order.PushFront(certEntry{host: hostname, cert: cert})
		s.items[hostname] = elem
		for s.limit > 0 && s.order.Len() > s.limit {
			back := s.order.Back()
			if back == nil {
				break
			}
			entry := back.Value.(certEntry)
			delete(s.items, entry.host)
			s.order.Remove(back)
		}
		return cert, nil
	})
	if err != nil {
		return nil, err
	}
	return result.(*tls.Certificate), nil
}
