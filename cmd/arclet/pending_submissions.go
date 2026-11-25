package main

import (
	"context"
	"sync"
)

// pendingSubmissions orders Cancel after validated submit handlers for the same
// pair. It records handler lifetimes, not durable admission or editor custody.
type pendingSubmissions struct {
	mu    sync.Mutex
	pairs map[editorAdmissionKey]*submissionGroup
}

type submissionGroup struct {
	count int
	done  chan struct{}
}

func (s *pendingSubmissions) begin(key editorAdmissionKey) func() {
	s.mu.Lock()
	if s.pairs == nil {
		s.pairs = make(map[editorAdmissionKey]*submissionGroup)
	}
	g := s.pairs[key]
	if g == nil {
		g = &submissionGroup{done: make(chan struct{})}
		s.pairs[key] = g
	}
	g.count++
	s.mu.Unlock()
	return func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		g.count--
		if g.count == 0 {
			delete(s.pairs, key)
			close(g.done)
		}
	}
}

func (s *pendingSubmissions) wait(ctx context.Context, key editorAdmissionKey) error {
	s.mu.Lock()
	g := s.pairs[key]
	s.mu.Unlock()
	if g != nil {
		select {
		case <-g.done:
		case <-ctx.Done():
		}
	}
	return ctx.Err()
}
