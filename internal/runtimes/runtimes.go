// Package runtimes resolves the interpreter binaries used by cells:
// the system shell, and standalone (not system-installed) python and bun
// distributions downloaded under the data dir.
package runtimes

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/aldan9610/go-notebook/internal/config"
)

// Manager resolves interpreter commands and can download standalone
// python and bun distributions when they are missing.
type Manager struct {
	cfg config.Config
	// HTTPClient fetches standalone runtimes.
	HTTPClient *http.Client

	mu        sync.Mutex
	busy      map[string]bool
	progress  map[string]float64
	errs      map[string]string
	installFn map[string]func() error
}

// NewManager builds a runtime manager from configuration.
func NewManager(cfg config.Config) *Manager {
	m := &Manager{
		cfg:        cfg,
		HTTPClient: &http.Client{Timeout: 10 * time.Minute},
		busy:       map[string]bool{},
		progress:   map[string]float64{},
		errs:       map[string]string{},
	}
	m.installFn = map[string]func() error{
		langPython: m.InstallPython,
		langBun:    m.InstallBun,
	}
	return m
}

// RuntimeStatus describes a standalone runtime for the UI and the API.
type RuntimeStatus struct {
	Language   string  `json:"language"`
	Ready      bool    `json:"ready"`
	Installing bool    `json:"installing"`
	Progress   float64 `json:"progress"` // 0..1 while downloading, -1 when unknown
	Error      string  `json:"error,omitempty"`
}

// Status returns the state of the standalone runtimes (python first).
func (m *Manager) Status() []RuntimeStatus {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]RuntimeStatus, 0, 2)
	for _, lang := range []string{langPython, langBun} {
		s := RuntimeStatus{Language: lang, Progress: -1}
		switch lang {
		case langPython:
			s.Ready = m.IsPythonReady()
		case langBun:
			s.Ready = m.IsBunReady()
		}
		s.Installing = m.busy[lang]
		if p, ok := m.progress[lang]; ok {
			s.Progress = p
		}
		s.Error = m.errs[lang]
		out = append(out, s)
	}
	return out
}

// ErrInstallBusy is returned when the runtime is already being installed.
type ErrInstallBusy struct{ Language string }

func (e ErrInstallBusy) Error() string {
	return fmt.Sprintf("%s already installing", e.Language)
}

// StartInstall begins downloading and installing a standalone runtime in
// the background and returns at once; Status reports the progress. It
// returns ErrInstallBusy when that runtime is already installing and nil
// when the runtime is already present.
func (m *Manager) StartInstall(lang string) error {
	install, ok := m.installFn[lang]
	if !ok {
		return fmt.Errorf("unknown runtime %q", lang)
	}
	if m.ready(lang) {
		return nil
	}
	m.mu.Lock()
	if m.busy[lang] {
		m.mu.Unlock()
		return ErrInstallBusy{Language: lang}
	}
	m.busy[lang] = true
	delete(m.errs, lang)
	m.progress[lang] = -1
	m.mu.Unlock()

	go func() {
		err := install()
		m.mu.Lock()
		m.busy[lang] = false
		if err != nil {
			m.errs[lang] = err.Error()
		} else {
			delete(m.errs, lang)
		}
		m.mu.Unlock()
	}()
	return nil
}

func (m *Manager) ready(lang string) bool {
	if lang == langPython {
		return m.IsPythonReady()
	}
	return m.IsBunReady()
}

// setProgress records the download progress of a runtime.
func (m *Manager) setProgress(lang string, p float64) {
	m.mu.Lock()
	m.progress[lang] = p
	m.mu.Unlock()
}

// Command describes how to start a program for a language.
type Command struct {
	// Argv is the full command line (index 0 is the executable).
	Argv []string
	// Display is a human friendly description for logs.
	Display string
}

// Resolve returns the command for a language, verifying the executable
// exists (for standalone runtimes it returns an error when missing so
// callers can offer a download).
func (m *Manager) Resolve(lang notebookLang) (*Command, error) {
	switch lang {
	case langBash:
		shell := m.cfg.DefaultShell
		if _, err := os.Stat(shell); err != nil {
			// fall back to sh
			shell = "/bin/sh"
		}
		return &Command{Argv: []string{shell}, Display: shell}, nil
	case langPython:
		py := filepath.Join(m.cfg.PythonRoot, "python", "bin", "python3")
		if runtime.GOOS == "windows" {
			py = filepath.Join(m.cfg.PythonRoot, "python", "python.exe")
		}
		if _, err := os.Stat(py); err != nil {
			return nil, fmt.Errorf("standalone python not found at %s: %w", py, err)
		}
		return &Command{Argv: []string{py, "-I"}, Display: py}, nil
	case langBun:
		bun := filepath.Join(m.cfg.BunRoot, "bun")
		if runtime.GOOS == "windows" {
			bun = filepath.Join(m.cfg.BunRoot, "bun.exe")
		}
		if _, err := os.Stat(bun); err != nil {
			return nil, fmt.Errorf("standalone bun not found at %s: %w", bun, err)
		}
		return &Command{Argv: []string{bun, "run", "-"}, Display: bun}, nil
	default:
		return nil, fmt.Errorf("unsupported language %q", lang)
	}
}

// IsPythonReady reports whether the standalone python exists.
func (m *Manager) IsPythonReady() bool {
	c, err := m.Resolve(langPython)
	return err == nil && c != nil
}

// IsBunReady reports whether the standalone bun exists.
func (m *Manager) IsBunReady() bool {
	c, err := m.Resolve(langBun)
	return err == nil && c != nil
}

// pythonReleaseTag is the python-build-standalone release the app pins
// downloads to. Bumping it requires updating pythonChecksums with the new
// SHA256SUMS values from that release.
const pythonReleaseTag = "20261201"

// pythonChecksums maps each python-build-standalone asset file name to its
// published SHA-256 (from the SHA256SUMS file of pythonReleaseTag). The
// download is verified against it before extraction, so a tampered or
// silently replaced archive fails the install instead of executing.
var pythonChecksums = map[string]string{
	"cpython-3.13.18+" + pythonReleaseTag + "-x86_64-unknown-linux-gnu-install_only.tar.gz":  "74476ed07c13f985dec8d55715c71154c1b2e88c9bcd0ef3c3ed39e8e14fef0c",
	"cpython-3.13.18+" + pythonReleaseTag + "-aarch64-unknown-linux-gnu-install_only.tar.gz": "2607b2f0e8ba0147d54cd84ae1f046d5acaadf3f0450322fac9e03b35e87d283",
	"cpython-3.13.18+" + pythonReleaseTag + "-windows-x86_64-install_only.tar.gz":            "f8d22ea1ca7274e0f48910911c0082b5b0562b1dd254d1aafa56887a2b4eee10",
}

// pythonDownloadURL returns the URL for a standalone CPython build for
// the current platform.
func pythonDownloadURL() string {
	if runtime.GOOS == "windows" {
		return pythonAssetURL("cpython-3.13.18+" + pythonReleaseTag + "-windows-x86_64-install_only.tar.gz")
	}
	if runtime.GOOS == "linux" {
		if runtime.GOARCH == "arm64" {
			return pythonAssetURL("cpython-3.13.18+" + pythonReleaseTag + "-aarch64-unknown-linux-gnu-install_only.tar.gz")
		}
		return pythonAssetURL("cpython-3.13.18+" + pythonReleaseTag + "-x86_64-unknown-linux-gnu-install_only.tar.gz")
	}
	return ""
}

func pythonAssetURL(file string) string {
	return "https://github.com/astral-sh/python-build-standalone/releases/download/" + pythonReleaseTag + "/" + file
}

// assetNameOf returns the file name part of a download URL (the key the
// checksum maps use).
func assetNameOf(url string) string {
	if i := strings.LastIndexByte(url, '/'); i >= 0 {
		return url[i+1:]
	}
	return url
}

// bunVersion pins the bun release downloads use. "latest" would silently
// change content under the pinned checksums below; every bump must refresh
// bunChecksums with the new release's hashes.
const bunVersion = "bun-v1.5.0"

// bunChecksums maps each bun asset file name to its SHA-256, verified
// after download and before extraction.
var bunChecksums = map[string]string{
	"bun-linux-x64.zip":      "a88270d43012c3dd0bf41f1977af753851c383b179c889ae1dba822c43533b8e",
	"bun-linux-aarch64.zip":  "24f0230bcb70747cf48920197a22ba4e057d67636381a3a764b6a77f7062f159",
	"bun-darwin-x64.zip":     "02fc11bf84ae4fc0ff8b63e744f4e25599a277109e144f65b0e2f491bc9e29d5",
	"bun-darwin-aarch64.zip": "f194c2c97c18cf3b1e55b5be86bcc6f31d8fb614e196da266986df44027e6e67",
	"bun-windows-x64.zip":    "a0d14cdac6a3b97cb232fa0786fd371f2634241067e3e6b7f0ed73dcb3054511",
}

// bunDownloadURL returns the URL of a bun standalone zipball for the
// current platform.
func bunDownloadURL() string {
	os := runtime.GOOS
	arch := runtime.GOARCH
	if arch == "amd64" {
		arch = "x64"
	}
	if os == "darwin" && runtime.GOARCH == "arm64" {
		// Keep the aarch64 spelling bun uses for its darwin arm64 asset.
		arch = "aarch64"
	}
	return fmt.Sprintf("https://github.com/oven-sh/bun/releases/download/%s/bun-%s-%s.zip", bunVersion, os, arch)
}

// bunAssetName returns the file name of the bun archive for the current
// platform, matching the keys of bunChecksums.
func bunAssetName() string {
	os := runtime.GOOS
	arch := runtime.GOARCH
	if arch == "amd64" {
		arch = "x64"
	}
	if os == "darwin" && runtime.GOARCH == "arm64" {
		arch = "aarch64"
	}
	return fmt.Sprintf("bun-%s-%s.zip", os, arch)
}

// InstallPython downloads and extracts the standalone python into the
// configured PythonRoot. It is idempotent: if already installed it returns
// immediately.
func (m *Manager) InstallPython() error {
	if m.IsPythonReady() {
		return nil
	}
	url := pythonDownloadURL()
	if url == "" {
		return fmt.Errorf("no standalone python build for %s/%s", runtime.GOOS, runtime.GOARCH)
	}
	dest := m.cfg.PythonRoot
	if err := os.MkdirAll(dest, 0o755); err != nil {
		return err
	}
	tmpArchive := filepath.Join(dest, "python-dl.tar.gz")
	if err := m.download(langPython, url, tmpArchive, pythonChecksums[assetNameOf(url)]); err != nil {
		return fmt.Errorf("download python: %w", err)
	}
	defer os.Remove(tmpArchive)
	if err := extractTarGzMoveSingleRoot(tmpArchive, dest, "python"); err != nil {
		return fmt.Errorf("extract python: %w", err)
	}
	return nil
}

// InstallBun downloads and extracts standalone bun into BunRoot.
func (m *Manager) InstallBun() error {
	if m.IsBunReady() {
		return nil
	}
	url := bunDownloadURL()
	dest := m.cfg.BunRoot
	if err := os.MkdirAll(dest, 0o755); err != nil {
		return err
	}
	tmpArchive := filepath.Join(dest, "bun-dl.zip")
	if err := m.download(langBun, url, tmpArchive, bunChecksums[bunAssetName()]); err != nil {
		return fmt.Errorf("download bun: %w", err)
	}
	defer os.Remove(tmpArchive)
	if err := unzipInto(tmpArchive, dest); err != nil {
		return fmt.Errorf("extract bun: %w", err)
	}
	// bun zip extracts as bun-<os>-<arch>/bun; hoist the binary to BunRoot
	hoisted := filepath.Join(dest, "bun")
	if _, err := os.Stat(hoisted); err != nil {
		_ = filepath.Walk(dest, func(p string, info os.FileInfo, err error) error {
			if err != nil || info.IsDir() || info.Name() != "bun" {
				return nil
			}
			_ = os.Rename(p, hoisted)
			_ = os.Chmod(hoisted, 0o755)
			return nil
		})
	}
	return nil
}

// download fetches url into dest, reporting the progress of the runtime
// lang while the transfer runs, and verifies the SHA-256 of the result
// against wantHash (when non-empty) before returning. The hash is computed
// while the bytes stream to disk, so no second pass over the archive is
// needed.
func (m *Manager) download(lang, url, dest, wantHash string) error {
	m.setProgress(lang, 0)
	resp, err := m.HTTPClient.Get(url)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("GET %s: status %d", url, resp.StatusCode)
	}
	f, err := os.Create(dest)
	if err != nil {
		return err
	}
	defer f.Close()
	h := sha256.New()
	var src io.Reader = io.TeeReader(resp.Body, h)
	if resp.ContentLength > 0 {
		src = &progressReader{r: io.TeeReader(resp.Body, h), total: resp.ContentLength, lang: lang, m: m}
	}
	if _, err := io.Copy(f, src); err != nil {
		return err
	}
	if wantHash == "" {
		m.setProgress(lang, 1)
		return nil
	}
	got := hex.EncodeToString(h.Sum(nil))
	if !strings.EqualFold(got, wantHash) {
		// A checksum mismatch means the archive must not be extracted:
		// remove it so a later retry does not consume a known-bad file.
		os.Remove(dest)
		return fmt.Errorf("checksum mismatch for %s: got %s, want %s", url, got, wantHash)
	}
	m.setProgress(lang, 1)
	return nil
}

// progressReader reports download progress a few times per second.
type progressReader struct {
	r     io.Reader
	total int64
	n     int64
	lang  string
	m     *Manager
	last  time.Time
}

func (p *progressReader) Read(b []byte) (int, error) {
	n, err := p.r.Read(b)
	p.n += int64(n)
	if p.total > 0 && time.Since(p.last) > 250*time.Millisecond {
		p.last = time.Now()
		p.m.setProgress(p.lang, float64(p.n)/float64(p.total))
	}
	return n, err
}

// extractTarGzMoveSingleRoot extracts a .tar.gz into dest and, when the
// archive contains a single top-level directory, moves its contents so
// that dest/subdir holds the distribution. subdir names the desired final
// directory inside dest.
func extractTarGzMoveSingleRoot(archive, dest, subdir string) error {
	top, err := tarGzTopLevel(archive)
	if err != nil {
		return err
	}
	// extract into a per-attempt staging dir: a previous failed install
	// used to leave .stage behind and the next attempt extracted on top
	// of the partial remains.
	stage, err := os.MkdirTemp(dest, ".stage-*")
	if err != nil {
		return err
	}
	// whatever happens, staging never survives the call
	defer os.RemoveAll(stage)
	if err := extractTarGzTo(archive, stage); err != nil {
		return err
	}
	final := filepath.Join(dest, subdir)
	old := final + ".old"
	// Move the previous final aside first: the old code did RemoveAll
	// before the rename, so a failed rename destroyed the working
	// runtime for good. With the aside-and-swap below, the previous
	// install survives every failure path.
	if err := os.RemoveAll(old); err != nil {
		return err
	}
	if _, err := os.Lstat(final); err == nil {
		if err := os.Rename(final, old); err != nil {
			return err
		}
	}
	if err := os.Rename(filepath.Join(stage, top), final); err != nil {
		if _, lerr := os.Lstat(old); lerr == nil {
			_ = os.Rename(old, final) // restore the previous install
		}
		return err
	}
	return os.RemoveAll(old)
}

// tarGzTopLevel returns the single top-level directory of an archive
// (derived from entry names; install-only archives often carry no
// explicit directory headers).
func tarGzTopLevel(archive string) (string, error) {
	f, err := os.Open(archive)
	if err != nil {
		return "", err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return "", err
	}
	tr := tar.NewReader(gz)
	tops := map[string]bool{}
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", err
		}
		name := strings.TrimSuffix(filepath.ToSlash(hdr.Name), "/")
		if name == "" || name == "." {
			continue
		}
		top := strings.SplitN(name, "/", 2)[0]
		if top == "" {
			continue
		}
		tops[top] = true
	}
	if len(tops) != 1 {
		return "", fmt.Errorf("expected exactly one top-level directory, found %d (%v)", len(tops), keys(tops))
	}
	for k := range tops {
		return k, nil
	}
	return "", fmt.Errorf("unreachable")
}

func keys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

func extractTarGzTo(archive, dir string) error {
	f, err := os.Open(archive)
	if err != nil {
		return err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		target := filepath.Join(dir, filepath.Clean("/"+hdr.Name))
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
		case tar.TypeReg, tar.TypeSymlink:
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			if err := writeFileFromTar(target, tr, hdr); err != nil {
				return err
			}
		}
	}
}

func writeFileFromTar(target string, tr *tar.Reader, hdr *tar.Header) error {
	if hdr.Typeflag == tar.TypeSymlink {
		// A tar can carry a symlink whose linkname is absolute or escapes
		// the extraction dir; later entries written through that link land
		// anywhere on the filesystem. Only allow links that stay inside
		// the staging tree.
		if link, ok := safeLink(target, hdr.Linkname); ok {
			return os.Symlink(link, target)
		}
		return fmt.Errorf("symlink %q escapa del directorio de extracción", hdr.Linkname)
	}
	f, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, os.FileMode(hdr.Mode&0o777))
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = io.Copy(f, tr)
	return err
}

// safeLink reports whether linkname resolves inside dir (the directory
// that will contain target), returning the link value to create.
func safeLink(target, linkname string) (string, bool) {
	if linkname == "" {
		return "", false
	}
	// The link resolves relative to target's directory.
	base := filepath.Dir(target)
	resolved := linkname
	if !filepath.IsAbs(linkname) {
		resolved = filepath.Join(base, linkname)
	} else {
		// absolute linknames can never point inside the staging tree
		return "", false
	}
	// Compare cleaned absolute paths: the resolved link must stay within
	// the staging dir (which itself is a fresh, private temp dir).
	absBase, err := filepath.Abs(base)
	if err != nil {
		return "", false
	}
	absLink := filepath.Clean(resolved)
	if !strings.HasPrefix(absLink, absBase+string(filepath.Separator)) {
		return "", false
	}
	return filepath.Clean(linkname), true
}

// unzipInto extracts a zip file into dir (replacing existing files). It
// uses the standard library so no external unzip binary is needed.
func unzipInto(archive, dir string) error {
	r, err := zip.OpenReader(archive)
	if err != nil {
		return err
	}
	defer r.Close()
	for _, f := range r.File {
		name := filepath.FromSlash(f.Name)
		if !filepath.IsLocal(name) {
			return fmt.Errorf("zip entry %q leaves the destination directory", f.Name)
		}
		target := filepath.Join(dir, name)
		if f.FileInfo().IsDir() {
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		rc, err := f.Open()
		if err != nil {
			return err
		}
		werr := writeFileMode(target, rc, f.Mode().Perm())
		rc.Close()
		if werr != nil {
			return werr
		}
	}
	return nil
}

func writeFileMode(path string, r io.Reader, mode os.FileMode) error {
	if mode == 0 {
		mode = 0o644
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	if _, err := io.Copy(f, r); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// GoArchString exposes the current GOOS/GOARCH (used by tests).
func GoArchString() string {
	return runtime.GOOS + "/" + runtime.GOARCH
}

type notebookLang = string

const (
	langBash   notebookLang = "bash"
	langPython notebookLang = "python"
	langBun    notebookLang = "bun"
)
