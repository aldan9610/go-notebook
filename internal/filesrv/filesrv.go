// Package filesrv implements the remote file explorer CRUD operations
// (list, read, create, update, delete, rename, mkdir, upload, download)
// scoped to a root directory.
package filesrv

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// Entry describes one file or directory in a listing.
type Entry struct {
	Name    string    `json:"name"`
	IsDir   bool      `json:"isDir"`
	Size    int64     `json:"size"`
	Mode    string    `json:"mode"`
	ModTime time.Time `json:"modTime"`
}

// Service provides sandboxed file operations rooted at Root.
type Service struct {
	// Root is the base directory; all paths are resolved inside it.
	Root string
}

// NewService creates a file service rooted at dir (created if missing).
func NewService(dir string) (*Service, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("create root: %w", err)
	}
	return &Service{Root: dir}, nil
}

// resolve maps a user-visible relative path to a real path inside Root,
// rejecting traversal outside the sandbox.
func (s *Service) resolve(rel string) (string, error) {
	rel = strings.TrimPrefix(rel, "/")
	abs := filepath.Join(s.Root, filepath.FromSlash(rel))
	rootAbs, err := filepath.Abs(s.Root)
	if err != nil {
		return "", err
	}
	absAbs, err := filepath.Abs(abs)
	if err != nil {
		return "", err
	}
	if absAbs != rootAbs && !strings.HasPrefix(absAbs, rootAbs+string(os.PathSeparator)) {
		return "", fmt.Errorf("path %q escapes the file explorer root", rel)
	}
	return absAbs, nil
}

// List returns entries of a directory (sorted: dirs first, then name).
func (s *Service) List(rel string) ([]Entry, error) {
	p, err := s.resolve(rel)
	if err != nil {
		return nil, err
	}
	infos, err := os.ReadDir(p)
	if err != nil {
		return nil, err
	}
	var entries []Entry
	for _, fi := range infos {
		info, err := fi.Info()
		if err != nil {
			continue // dangling symlink etc.
		}
		entries = append(entries, Entry{
			Name:    fi.Name(),
			IsDir:   fi.IsDir(),
			Size:    info.Size(),
			Mode:    info.Mode().String(),
			ModTime: info.ModTime(),
		})
	}
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].IsDir != entries[j].IsDir {
			return entries[i].IsDir
		}
		return strings.ToLower(entries[i].Name) < strings.ToLower(entries[j].Name)
	})
	return entries, nil
}

// Read returns the full contents of a file (text only, size-capped).
func (s *Service) Read(rel string) ([]byte, error) {
	p, err := s.resolve(rel)
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(p)
	if err != nil {
		return nil, err
	}
	if info.IsDir() {
		return nil, fmt.Errorf("%q is a directory", rel)
	}
	if info.Size() > 2<<20 {
		return nil, fmt.Errorf("file too large for inline read (%d bytes)", info.Size())
	}
	return os.ReadFile(p)
}

// Write creates or updates a file with the given contents.
func (s *Service) Write(rel string, data []byte, createDirs bool) error {
	p, err := s.resolve(rel)
	if err != nil {
		return err
	}
	if createDirs {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return err
		}
	}
	return os.WriteFile(p, data, 0o644)
}

// Mkdir creates a directory (with parents).
func (s *Service) Mkdir(rel string) error {
	p, err := s.resolve(rel)
	if err != nil {
		return err
	}
	return os.MkdirAll(p, 0o755)
}

// Delete removes a file or a directory tree.
func (s *Service) Delete(rel string) error {
	p, err := s.resolve(rel)
	if err != nil {
		return err
	}
	if p == s.Root {
		return fmt.Errorf("refusing to delete the explorer root")
	}
	if err := os.RemoveAll(p); err != nil {
		return err
	}
	return nil
}

// Rename moves a file or directory within the sandbox.
func (s *Service) Rename(from, to string) error {
	src, err := s.resolve(from)
	if err != nil {
		return err
	}
	dst, err := s.resolve(to)
	if err != nil {
		return err
	}
	if _, err := os.Stat(dst); err == nil {
		return fmt.Errorf("destination %q already exists", to)
	}
	return os.Rename(src, dst)
}

// Copy duplicates a file (or directory tree) inside the sandbox.
func (s *Service) Copy(from, to string) error {
	src, err := s.resolve(from)
	if err != nil {
		return err
	}
	info, err := os.Stat(src)
	if err != nil {
		return err
	}
	if info.IsDir() {
		return copyDir(src, s.mustResolve(to))
	}
	return copyFile(src, s.mustResolve(to))
}

func (s *Service) mustResolve(rel string) string {
	p, err := s.resolve(rel)
	if err != nil {
		return filepath.Join(s.Root, filepath.Base(rel))
	}
	return p
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	defer out.Close()
	_, err = io.Copy(out, in)
	return err
}

func copyDir(src, dst string) error {
	entries, err := os.ReadDir(src)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dst, 0o755); err != nil {
		return err
	}
	for _, e := range entries {
		s := filepath.Join(src, e.Name())
		d := filepath.Join(dst, e.Name())
		if e.IsDir() {
			if err := copyDir(s, d); err != nil {
				return err
			}
		} else if err := copyFile(s, d); err != nil {
			return err
		}
	}
	return nil
}

// OpenDownload opens a file for downloading (streaming).
func (s *Service) OpenDownload(rel string) (*os.File, int64, error) {
	p, err := s.resolve(rel)
	if err != nil {
		return nil, 0, err
	}
	info, err := os.Stat(p)
	if err != nil {
		return nil, 0, err
	}
	if info.IsDir() {
		return nil, 0, fmt.Errorf("%q is a directory", rel)
	}
	f, err := os.Open(p)
	if err != nil {
		return nil, 0, err
	}
	return f, info.Size(), nil
}

// SaveUpload streams an upload into rel.
func (s *Service) SaveUpload(rel string, r io.Reader) (int64, error) {
	p, err := s.resolve(rel)
	if err != nil {
		return 0, err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return 0, err
	}
	out, err := os.Create(p)
	if err != nil {
		return 0, err
	}
	defer out.Close()
	return io.Copy(out, r)
}

// Stat returns metadata for one path.
func (s *Service) Stat(rel string) (*Entry, error) {
	p, err := s.resolve(rel)
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(p)
	if err != nil {
		return nil, err
	}
	name := rel
	if name == "" {
		name = "/"
	}
	return &Entry{
		Name:    name,
		IsDir:   info.IsDir(),
		Size:    info.Size(),
		Mode:    info.Mode().String(),
		ModTime: info.ModTime(),
	}, nil
}
