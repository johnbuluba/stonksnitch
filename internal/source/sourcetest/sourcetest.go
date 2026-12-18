// Package sourcetest holds helpers for testing source modules.
package sourcetest

import (
	"context"
	"sync"
	"time"

	"github.com/johnbuluba/stonksnitch/internal/source"
)

// Store is a source.RawStore that records what it is given.
type Store struct {
	mu   sync.Mutex
	Docs []source.RawDocument
	// HasPeriods answers Has: endpoints listed here are reported as stored.
	HasEndpoints map[string]bool
	// Earliest answers Earliest: the first day stored per endpoint.
	Earliest map[string]time.Time
}

// Add records the document; every document is new.
func (s *Store) Add(_ context.Context, doc source.RawDocument) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Docs = append(s.Docs, doc)
	return true, nil
}

// Has answers from HasEndpoints.
func (s *Store) Has(_ context.Context, endpoint string, _, _ time.Time) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.HasEndpoints[endpoint], nil
}

// EarliestStart answers from Earliest.
func (s *Store) EarliestStart(_ context.Context, endpoint string) (time.Time, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.Earliest[endpoint]
	return d, ok, nil
}

// Endpoints returns the endpoint of every recorded document, in order.
func (s *Store) Endpoints() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]string, len(s.Docs))
	for i, d := range s.Docs {
		out[i] = d.Endpoint
	}
	return out
}

// Sleeps records waits instead of sleeping.
type Sleeps struct {
	mu sync.Mutex
	D  []time.Duration
}

// Sleep is a sleep function that returns at once.
func (s *Sleeps) Sleep(_ context.Context, d time.Duration) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.D = append(s.D, d)
	return nil
}

// Count returns how many waits of exactly d were recorded.
func (s *Sleeps) Count(d time.Duration) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, x := range s.D {
		if x == d {
			n++
		}
	}
	return n
}
