package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"mini-control-plane/internal/types"
)

var ErrNotFound = errors.New("tenant not found")
var ErrConflict = errors.New("tenant already exists")

// Store is a mutex-guarded JSON file of tenants. Good enough for a single-node
// control plane; a production system would swap this for etcd / Postgres.
type Store struct {
	mu    sync.RWMutex
	path  string
	items map[string]*types.Tenant
}

func Open(dataDir string) (*Store, error) {
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		return nil, fmt.Errorf("mkdir data dir: %w", err)
	}
	s := &Store{
		path:  filepath.Join(dataDir, "tenants.json"),
		items: map[string]*types.Tenant{},
	}
	if err := s.load(); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *Store) load() error {
	b, err := os.ReadFile(s.path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	var list []*types.Tenant
	if err := json.Unmarshal(b, &list); err != nil {
		return fmt.Errorf("decode tenants.json: %w", err)
	}
	for _, t := range list {
		s.items[t.ID] = t
	}
	return nil
}

func (s *Store) persistLocked() error {
	list := make([]*types.Tenant, 0, len(s.items))
	for _, t := range s.items {
		cp := *t
		list = append(list, &cp)
	}
	b, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}

func (s *Store) Create(t *types.Tenant) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.items[t.ID]; ok {
		return ErrConflict
	}
	now := time.Now().UTC()
	t.CreatedAt = now
	t.UpdatedAt = now
	cp := *t
	s.items[t.ID] = &cp
	return s.persistLocked()
}

func (s *Store) Get(id string) (*types.Tenant, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	t, ok := s.items[id]
	if !ok {
		return nil, ErrNotFound
	}
	cp := *t
	return &cp, nil
}

func (s *Store) List() []*types.Tenant {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]*types.Tenant, 0, len(s.items))
	for _, t := range s.items {
		cp := *t
		out = append(out, &cp)
	}
	return out
}

func (s *Store) Count() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.items)
}

func (s *Store) Update(t *types.Tenant) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.items[t.ID]; !ok {
		return ErrNotFound
	}
	t.UpdatedAt = time.Now().UTC()
	cp := *t
	s.items[t.ID] = &cp
	return s.persistLocked()
}

func (s *Store) Delete(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.items[id]; !ok {
		return ErrNotFound
	}
	delete(s.items, id)
	return s.persistLocked()
}

// Mutate loads a tenant, applies fn, and writes it back under the store lock
// for the write half. Callers must treat the tenant as a value, not a live pointer.
func (s *Store) Mutate(id string, fn func(*types.Tenant) error) (*types.Tenant, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.items[id]
	if !ok {
		return nil, ErrNotFound
	}
	cp := *t
	if err := fn(&cp); err != nil {
		return nil, err
	}
	cp.UpdatedAt = time.Now().UTC()
	s.items[id] = &cp
	if err := s.persistLocked(); err != nil {
		return nil, err
	}
	out := cp
	return &out, nil
}
