// Package secretstest is an in-memory stand-in for AWS Secrets Manager. Nothing here, or in any
// test that uses it, calls AWS.
package secretstest

import (
	"context"
	"fmt"
	"sync"
)

// Store holds secrets by id and counts reads.
type Store struct {
	mu    sync.Mutex
	vals  map[string]string
	Err   error // returned by every call when set (simulates an outage or access denied)
	Calls map[string]int
}

func New() *Store { return &Store{vals: map[string]string{}, Calls: map[string]int{}} }

// Set creates or rotates a secret.
func (s *Store) Set(id, value string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.vals[id] = value
}

// SetErr makes every following call fail (nil restores).
func (s *Store) SetErr(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Err = err
}

// Count is the number of reads of id.
func (s *Store) Count(id string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.Calls[id]
}

func (s *Store) GetSecretString(_ context.Context, id string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Calls[id]++
	if s.Err != nil {
		return "", s.Err
	}
	v, ok := s.vals[id]
	if !ok {
		return "", fmt.Errorf("ResourceNotFoundException: no secret %q", id)
	}
	return v, nil
}
