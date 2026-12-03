package notebook

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// Store persists notebooks as JSON files in a directory.
type Store struct {
	dir string
	mu  sync.Mutex
}

// NewStore creates a store rooted at dir (created if missing).
func NewStore(dir string) (*Store, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("create store dir: %w", err)
	}
	return &Store{dir: dir}, nil
}

// Dir returns the directory holding the notebook files.
func (s *Store) Dir() string { return s.dir }

// ValidID reports whether id is a safe notebook identifier (it becomes a
// file name and a URL parameter, so only a conservative set is allowed).
func ValidID(id string) bool {
	if id == "" || len(id) > 128 {
		return false
	}
	for _, ch := range id {
		switch {
		case ch >= '0' && ch <= '9', ch >= 'a' && ch <= 'z', ch >= 'A' && ch <= 'Z', ch == '-', ch == '_', ch == '.':
		default:
			return false
		}
	}
	return !strings.HasPrefix(id, ".")
}

func (s *Store) path(id string) (string, error) {
	if !ValidID(id) {
		return "", &ErrNotFound{Entity: "notebook", ID: id}
	}
	return filepath.Join(s.dir, id+".json"), nil
}

// SaveNotebook writes a notebook to disk atomically (tmp + rename).
func (s *Store) SaveNotebook(n *Notebook) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	path, err := s.path(n.ID())
	if err != nil {
		return fmt.Errorf("invalid notebook id: %w", err)
	}
	data, err := json.MarshalIndent(n, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal notebook: %w", err)
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return fmt.Errorf("write tmp: %w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("rename into place: %w", err)
	}
	return nil
}

// LoadNotebook reads one notebook by id.
func (s *Store) LoadNotebook(id string) (*Notebook, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.load(id)
}

func (s *Store) load(id string) (*Notebook, error) {
	path, err := s.path(id)
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, &ErrNotFound{Entity: "notebook", ID: id}
		}
		return nil, err
	}
	var n Notebook
	if err := json.Unmarshal(data, &n); err != nil {
		return nil, fmt.Errorf("unmarshal %s: %w", id, err)
	}
	if n.ID() == "" {
		return nil, fmt.Errorf("notebook file %s has no id", id)
	}
	return &n, nil
}

// ListIDs returns every persisted notebook id sorted by name.
func (s *Store) ListIDs() ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, e := range entries {
		name := e.Name()
		if filepath.Ext(name) != ".json" || !ValidID(strings.TrimSuffix(name, ".json")) {
			continue
		}
		ids = append(ids, strings.TrimSuffix(name, ".json"))
	}
	sort.Strings(ids)
	return ids, nil
}

// LatestID returns the id of the most recently saved notebook ("" when
// the store is empty).
func (s *Store) LatestID() (string, error) {
	s.mu.Lock()
	entries, err := os.ReadDir(s.dir)
	s.mu.Unlock()
	if err != nil {
		return "", err
	}
	var latest string
	var latestTime time.Time
	for _, e := range entries {
		name := e.Name()
		if filepath.Ext(name) != ".json" {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		if latest == "" || info.ModTime().After(latestTime) {
			latest, latestTime = strings.TrimSuffix(name, ".json"), info.ModTime()
		}
	}
	return latest, nil
}

// DeleteNotebook removes a notebook file from disk.
func (s *Store) DeleteNotebook(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	path, err := s.path(id)
	if err != nil {
		return err
	}
	if err := os.Remove(path); err != nil {
		if os.IsNotExist(err) {
			return &ErrNotFound{Entity: "notebook", ID: id}
		}
		return err
	}
	return nil
}
