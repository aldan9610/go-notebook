// Package filesrv implements the file explorer of the server the app runs
// on: listing, reading, creating, editing, renaming, copying, uploading and
// downloading files and directories. By default the whole filesystem is
// browsable; a root directory can be configured to jail the explorer.
package filesrv

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

// Limits for loading file contents into memory for preview/editing.
const (
	// MaxReadBytes: larger files can only be downloaded.
	MaxReadBytes = 2 << 20
	// MaxEditBytes: text files up to this size can be edited in the UI.
	MaxEditBytes = 1 << 20
	// MaxPreviewBytes: the preview text of a file is cut at this size.
	MaxPreviewBytes = 256 << 10
	// binarySniffBytes is how many leading bytes decide text vs binary.
	binarySniffBytes = 8192
)

var (
	// ErrEscape is returned when a path leaves the configured root.
	ErrEscape = errors.New("la ruta sale de la raíz del explorador de archivos")
	// ErrIsRoot protects the root from being deleted or renamed.
	ErrIsRoot = errors.New("no se puede borrar ni renombrar la raíz del explorador")
)

// ErrNotFound reports a missing path.
type ErrNotFound struct{ Path string }

func (e *ErrNotFound) Error() string { return fmt.Sprintf("no existe %s", e.Path) }

// Entry describes one file or directory in a listing.
type Entry struct {
	Name    string    `json:"name"`
	Path    string    `json:"path"`
	IsDir   bool      `json:"isDir"`
	Size    int64     `json:"size"`
	Mode    string    `json:"mode"`
	ModTime time.Time `json:"modTime"`
	Hidden  bool      `json:"hidden"`
	Symlink bool      `json:"symlink"`
}

// ListOptions tunes a directory listing.
type ListOptions struct {
	// Hidden includes dot files.
	Hidden bool
	// Sort is "name" (default), "size" or "time".
	Sort string
}

// Listing is the result of listing a directory.
type Listing struct {
	// Path is the absolute directory that was listed.
	Path string `json:"path"`
	// Parent is the containing directory ("" at the filesystem root).
	Parent string `json:"parent"`
	// Entries are sorted: directories first, then by the sort key.
	Entries []Entry `json:"entries"`
	// Writable reports whether the server process can create files here.
	Writable bool `json:"writable"`
}

// FileContent is a file loaded for preview or editing.
type FileContent struct {
	Path      string    `json:"path"`
	Name      string    `json:"name"`
	Size      int64     `json:"size"`
	ModTime   time.Time `json:"modTime"`
	IsText    bool      `json:"isText"`
	Text      string    `json:"text,omitempty"`
	Truncated bool      `json:"truncated"`
	Editable  bool      `json:"editable"`
	IsImage   bool      `json:"isImage"`
	MIME      string    `json:"mime,omitempty"`
}

// Service provides file operations on the server filesystem.
type Service struct {
	// root is the base directory of the explorer. All user paths are
	// resolved against it.
	root string
	// jailed is true when root is not the filesystem root; then every
	// resolved path must stay inside root (symlinks included).
	jailed bool
}

// DefaultRoot returns the filesystem root of the server ("/" or the
// volume of the current directory on Windows).
func DefaultRoot() string {
	vol := filepath.VolumeName(mustCwd())
	if vol != "" {
		return vol + string(filepath.Separator)
	}
	return string(filepath.Separator)
}

// NewService creates a file service. An empty root means the whole
// filesystem of the server where the app is running.
func NewService(root string) (*Service, error) {
	if strings.TrimSpace(root) == "" {
		root = DefaultRoot()
	}
	abs, err := filepath.Abs(root)
	if err != nil {
		return nil, fmt.Errorf("resolver raíz del explorador: %w", err)
	}
	abs = filepath.Clean(abs)
	info, err := os.Stat(abs)
	if err != nil {
		return nil, fmt.Errorf("raíz del explorador: %w", err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("la raíz del explorador %s no es un directorio", abs)
	}
	jailed := abs != DefaultRoot()
	return &Service{root: abs, jailed: jailed}, nil
}

// Root returns the base directory of the explorer.
func (s *Service) Root() string { return s.root }

// Jailed reports whether the explorer is restricted to Root.
func (s *Service) Jailed() bool { return s.jailed }

func mustCwd() string {
	wd, err := os.Getwd()
	if err != nil {
		return string(filepath.Separator)
	}
	return wd
}

// Resolve maps a user supplied path to a real path, enforcing the
// configured root. Relative paths are relative to the root.
func (s *Service) Resolve(p string) (string, error) {
	if strings.TrimSpace(p) == "" {
		return s.root, nil
	}
	p = filepath.FromSlash(p)
	var abs string
	if filepath.IsAbs(p) {
		abs = filepath.Clean(p)
	} else {
		// relative paths start at the root and cannot climb above it
		abs = filepath.Join(s.root, p)
		if !s.withinRoot(abs) {
			abs = s.root
		}
	}
	return s.sandbox(abs)
}

// sandbox resolves symlinks and verifies the path stays inside the root
// of a jailed explorer.
func (s *Service) sandbox(abs string) (string, error) {
	if !s.jailed {
		return abs, nil
	}
	// find the deepest existing ancestor and resolve its symlinks
	dir, rest := filepath.Dir(abs), filepath.Base(abs)
	for {
		real, err := filepath.EvalSymlinks(dir)
		if err == nil {
			cand := filepath.Join(real, rest)
			if real2, err := filepath.EvalSymlinks(cand); err == nil {
				cand = real2
			}
			if !s.withinRoot(cand) {
				return "", ErrEscape
			}
			return cand, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", ErrEscape
		}
		rest = filepath.Join(filepath.Base(dir), rest)
		dir = parent
	}
}

func (s *Service) withinRoot(p string) bool {
	if p == s.root {
		return true
	}
	return strings.HasPrefix(p, s.root+string(filepath.Separator))
}

func (s *Service) resolve(p string) (string, error) {
	abs, err := s.Resolve(p)
	if err != nil {
		return "", err
	}
	return abs, nil
}

// IsRoot reports whether p is the root of the explorer.
func (s *Service) IsRoot(p string) bool {
	abs, err := s.resolve(p)
	return err == nil && abs == s.root
}

// Parent returns the containing directory of p ("" at the root).
func (s *Service) Parent(p string) string {
	abs, err := s.resolve(p)
	if err != nil {
		return ""
	}
	if abs == s.root || abs == DefaultRoot() {
		return ""
	}
	return filepath.Dir(abs)
}

func newEntry(path string, info os.FileInfo, symlink bool) Entry {
	name := info.Name()
	if path == DefaultRoot() {
		name = path
	}
	return Entry{
		Name:    name,
		Path:    path,
		IsDir:   info.IsDir(),
		Size:    info.Size(),
		Mode:    info.Mode().String(),
		ModTime: info.ModTime(),
		Hidden:  len(name) > 1 && strings.HasPrefix(name, "."),
		Symlink: symlink,
	}
}

// List returns the entries of a directory.
func (s *Service) List(p string, opt ListOptions) (*Listing, error) {
	abs, err := s.resolve(p)
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(abs)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("%s no es un directorio", abs)
	}
	dirents, err := os.ReadDir(abs)
	if err != nil {
		return nil, err
	}
	l := &Listing{Path: abs, Parent: s.Parent(abs), Entries: []Entry{}, Writable: s.writable(abs)}
	for _, de := range dirents {
		// os.Stat follows symlinks: dangling links and unreadable entries
		// are skipped, a link to a directory shows up as a directory
		fi, err := os.Stat(filepath.Join(abs, de.Name()))
		if err != nil {
			continue
		}
		l.Entries = append(l.Entries, newEntry(filepath.Join(abs, de.Name()), fi, de.Type()&os.ModeSymlink != 0))
	}
	SortEntries(l.Entries, opt.Sort)
	if !opt.Hidden {
		kept := l.Entries[:0]
		for _, e := range l.Entries {
			if !e.Hidden {
				kept = append(kept, e)
			}
		}
		l.Entries = kept
	}
	return l, nil
}

// SortEntries orders entries: directories first, then by the key
// ("name", "size" or "time").
func SortEntries(entries []Entry, key string) {
	sort.SliceStable(entries, func(i, j int) bool {
		if entries[i].IsDir != entries[j].IsDir {
			return entries[i].IsDir
		}
		switch key {
		case "size":
			if entries[i].Size != entries[j].Size {
				return entries[i].Size > entries[j].Size
			}
		case "time":
			if !entries[i].ModTime.Equal(entries[j].ModTime) {
				return entries[i].ModTime.After(entries[j].ModTime)
			}
		}
		return strings.ToLower(entries[i].Name) < strings.ToLower(entries[j].Name)
	})
}

func (s *Service) writable(dir string) bool {
	f, err := os.CreateTemp(dir, ".nb-write-probe-*")
	if err != nil {
		return false
	}
	name := f.Name()
	f.Close()
	os.Remove(name)
	return true
}

// Stat returns metadata for one path.
func (s *Service) Stat(p string) (*Entry, error) {
	abs, err := s.resolve(p)
	if err != nil {
		return nil, err
	}
	fi, err := os.Stat(abs)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, &ErrNotFound{Path: p}
		}
		return nil, err
	}
	isLink := false
	if li, err := os.Lstat(abs); err == nil && li.Mode()&os.ModeSymlink != 0 {
		isLink = true
	}
	e := newEntry(abs, fi, isLink)
	return &e, nil
}

// Read loads a file for preview: text files are decoded, binary files are
// described. Files larger than MaxReadBytes are never loaded. Non-regular
// files (FIFOs, devices, sockets) are refused outright: they stat with
// size 0, so the size gate below never stops them and reading one either
// blocks forever (a FIFO waits for a writer) or loops unboundedly
// (/dev/zero) until the server OOMs.
func (s *Service) Read(p string) (*FileContent, error) {
	abs, err := s.resolve(p)
	if err != nil {
		return nil, err
	}
	fi, err := os.Stat(abs)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, &ErrNotFound{Path: p}
		}
		return nil, err
	}
	if fi.IsDir() {
		return nil, fmt.Errorf("%s es un directorio", abs)
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s no es un archivo regular", abs)
	}
	fc := &FileContent{Path: abs, Name: filepath.Base(abs), Size: fi.Size(), ModTime: fi.ModTime()}
	if fi.Size() > MaxReadBytes {
		// too big for the preview: only describe it (download stays available)
		return fc, nil
	}
	data, err := os.ReadFile(abs)
	if err != nil {
		return nil, err
	}
	sniff := data
	if len(sniff) > binarySniffBytes {
		sniff = sniff[:binarySniffBytes]
	}
	mime := http.DetectContentType(sniff)
	fc.MIME = mime
	switch {
	case imageMIME(filepath.Ext(abs), sniff) != "":
		// images are safe to render inline (they cannot run scripts)
		fc.IsImage = true
		fc.MIME = imageMIME(filepath.Ext(abs), sniff)
	case bytes.IndexByte(sniff, 0) >= 0 || !utf8.Valid(data):
		fc.IsText = false
	default:
		fc.IsText = true
		if len(data) > MaxPreviewBytes {
			cut := MaxPreviewBytes
			for cut > 0 && !utf8.RuneStart(data[cut]) {
				cut--
			}
			fc.Text = string(data[:cut])
			fc.Truncated = true
		} else {
			fc.Text = string(data)
		}
		fc.Editable = fi.Size() <= MaxEditBytes
	}
	return fc, nil
}

// imageMIME returns the MIME type when the extension and the magic bytes
// of the file agree on an image format browsers render without running
// scripts (SVG is excluded on purpose). Any other content returns "".
func imageMIME(ext string, head []byte) string {
	has := func(sig []byte) bool { return bytes.HasPrefix(head, sig) }
	switch strings.ToLower(ext) {
	case ".png":
		if has([]byte("\x89PNG\r\n\x1a\n")) {
			return "image/png"
		}
	case ".jpg", ".jpeg":
		if has([]byte("\xff\xd8\xff")) {
			return "image/jpeg"
		}
	case ".gif":
		if has([]byte("GIF87a")) || has([]byte("GIF89a")) {
			return "image/gif"
		}
	case ".webp":
		if len(head) >= 12 && has([]byte("RIFF")) && bytes.Equal(head[8:12], []byte("WEBP")) {
			return "image/webp"
		}
	case ".bmp":
		if has([]byte("BM")) {
			return "image/bmp"
		}
	case ".ico":
		if len(head) >= 4 && bytes.Equal(head[:4], []byte{0, 0, 1, 0}) {
			return "image/x-icon"
		}
	case ".avif":
		if len(head) >= 12 && bytes.Equal(head[4:8], []byte("ftypavif")) {
			return "image/avif"
		}
	}
	return ""
}

// ReadRaw returns the bytes of an image for inline display together with
// its MIME type. Any other file type is refused: serving arbitrary files
// inline in the app origin could execute scripts stored on disk.
func (s *Service) ReadRaw(p string) ([]byte, string, error) {
	fc, err := s.Read(p)
	if err != nil {
		return nil, "", err
	}
	if !fc.IsImage {
		return nil, "", fmt.Errorf("%s no se puede mostrar en línea", fc.Name)
	}
	data, err := os.ReadFile(fc.Path)
	if err != nil {
		return nil, "", err
	}
	return data, fc.MIME, nil
}

// Write creates or updates a file with the given contents, preserving
// the permissions of existing files.
func (s *Service) Write(p string, data []byte, createDirs bool) error {
	abs, err := s.resolve(p)
	if err != nil {
		return err
	}
	if s.IsRoot(abs) {
		return ErrIsRoot
	}
	if createDirs {
		if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
			return err
		}
	}
	mode := os.FileMode(0o644)
	if fi, err := os.Stat(abs); err == nil {
		if fi.IsDir() {
			return fmt.Errorf("%s es un directorio", abs)
		}
		mode = fi.Mode().Perm()
	}
	return writeFile(abs, data, mode)
}

func writeFile(path string, data []byte, mode os.FileMode) error {
	// Write through a temp file next to the target and rename it into
	// place: a failure midway (disk full, quota) must never destroy the
	// previous contents, which the old O_TRUNC + os.Remove-on-error path
	// did (remove left no file at all).
	tmp, err := os.CreateTemp(filepath.Dir(path), ".nbwrite-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer func() {
		_ = os.Remove(name) // no-op when the rename succeeded
	}()
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(name, path)
}

// Mkdir creates a directory with its parents.
func (s *Service) Mkdir(p string) error {
	abs, err := s.resolve(p)
	if err != nil {
		return err
	}
	if fi, err := os.Stat(abs); err == nil {
		if fi.IsDir() {
			return fmt.Errorf("ya existe un directorio llamado %s", filepath.Base(abs))
		}
		return fmt.Errorf("ya existe un archivo llamado %s", filepath.Base(abs))
	}
	return os.MkdirAll(abs, 0o755)
}

// Delete removes a file or a directory tree.
func (s *Service) Delete(p string) error {
	abs, err := s.resolve(p)
	if err != nil {
		return err
	}
	if abs == s.root || abs == DefaultRoot() {
		return ErrIsRoot
	}
	if _, err := os.Lstat(abs); err != nil {
		if os.IsNotExist(err) {
			return &ErrNotFound{Path: p}
		}
		return err
	}
	return os.RemoveAll(abs)
}

// Rename moves a file or directory. When the destination is an existing
// directory the entry is moved into it; an existing file is never
// overwritten.
func (s *Service) Rename(from, to string) error {
	src, err := s.resolve(from)
	if err != nil {
		return err
	}
	dst, err := s.resolve(to)
	if err != nil {
		return err
	}
	if src == s.root || src == DefaultRoot() {
		return ErrIsRoot
	}
	if _, err := os.Lstat(src); err != nil {
		if os.IsNotExist(err) {
			return &ErrNotFound{Path: from}
		}
		return err
	}
	if fi, err := os.Stat(dst); err == nil {
		if fi.IsDir() {
			dst = filepath.Join(dst, filepath.Base(src))
		} else {
			return fmt.Errorf("ya existe %s", to)
		}
	}
	if _, err := os.Lstat(dst); err == nil {
		return fmt.Errorf("ya existe %s", dst)
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	return os.Rename(src, dst)
}

// Copy duplicates a file or directory tree.
func (s *Service) Copy(from, to string) error {
	src, err := s.resolve(from)
	if err != nil {
		return err
	}
	dst, err := s.resolve(to)
	if err != nil {
		return err
	}
	info, err := os.Stat(src)
	if err != nil {
		if os.IsNotExist(err) {
			return &ErrNotFound{Path: from}
		}
		return err
	}
	if _, err := os.Lstat(dst); err == nil {
		return fmt.Errorf("ya existe %s", to)
	}
	if info.IsDir() {
		return copyDir(src, dst)
	}
	return copyFile(src, dst)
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

// OpenDownload opens a file for streaming and returns its size.
func (s *Service) OpenDownload(p string) (*os.File, int64, error) {
	abs, err := s.resolve(p)
	if err != nil {
		return nil, 0, err
	}
	info, err := os.Stat(abs)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, 0, &ErrNotFound{Path: p}
		}
		return nil, 0, err
	}
	if info.IsDir() {
		return nil, 0, fmt.Errorf("%s es un directorio", abs)
	}
	f, err := os.Open(abs)
	if err != nil {
		return nil, 0, err
	}
	return f, info.Size(), nil
}

// SaveUpload streams an upload into the directory dir (created when
// missing) using name as the file name (path separators are stripped from
// it, so an upload always lands inside dir).
func (s *Service) SaveUpload(dir, name string, r io.Reader) (int64, error) {
	abs, err := s.resolve(dir)
	if err != nil {
		return 0, err
	}
	name = filepath.Base(filepath.FromSlash(name))
	if name == "." || name == string(filepath.Separator) || name == "" {
		return 0, fmt.Errorf("nombre de archivo no válido")
	}
	if err := os.MkdirAll(abs, 0o755); err != nil {
		return 0, err
	}
	out, err := os.Create(filepath.Join(abs, name))
	if err != nil {
		return 0, err
	}
	defer out.Close()
	return io.Copy(out, r)
}

// Home returns the home directory of the user running the server.
func Home() string {
	if h, err := os.UserHomeDir(); err == nil && h != "" {
		return h
	}
	return DefaultRoot()
}

// Cwd returns the directory where the server was started.
func Cwd() string { return mustCwd() }
