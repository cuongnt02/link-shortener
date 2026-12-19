package store

import (
	"context"
	"errors"
	"sync"
	"time"
)

var (
	// ErrNotFound states that the map does not have the url associated with the code provided
	ErrNotFound = errors.New("url not found")
	// ErrCodeExists states that the code have existed in the map
	ErrCodeExists = errors.New("code exists in the map")
)

type Link struct {
	Code      string
	URL       string
	CreatedAt time.Time
	ExpiresAt time.Time
	Clicks    int64
}

// MemoryStore is an in memory data structure to store all code to links data
// MemoryStore have many operations that can modify the map of code to links
// The store is safe from concurrent use by multiple goroutines
type MemoryStore struct {
	mu         sync.RWMutex // protects codeToLink from concurrent access
	codeToLink map[string]Link
}

// NewInMemoryStore is a function to generate a blank empty MemoryStore data structure
// NewInMemoryStore returns a pointer to the newly created store for multiple owners
func NewInMemoryStore() *MemoryStore {
	return &MemoryStore{
		codeToLink: make(map[string]Link),
	}
}

// Save add a new code and url mapping into the MemoryStore's map.
// ErrCodeExists is returned when the code used to save is duplicated with an entry
func (s *MemoryStore) Save(_ context.Context, l Link) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.codeToLink[l.Code]; ok {
		return ErrCodeExists
	}
	l.Clicks = 0
	s.codeToLink[l.Code] = l
	return nil
}

// Get returns the mapped url as the code provided.
// ErrNotFound is returned when the code is missing
func (s *MemoryStore) Get(_ context.Context, code string) (Link, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	link, ok := s.codeToLink[code]
	if !ok {
		return Link{}, ErrNotFound
	}
	return link, nil
}

func (s *MemoryStore) IncrementClicks(_ context.Context, code string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	link, ok := s.codeToLink[code]
	if !ok {
		return ErrNotFound
	}
	link.Clicks++
	s.codeToLink[code] = link
	return nil
}
