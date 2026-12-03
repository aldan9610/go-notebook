// Package runtimes resolves the interpreter binaries used by cells:
// the system shell, and standalone (not system-installed) python and bun
// distributions downloaded under the data dir.
package runtimes

import (
	"archive/tar"
	"compress/gzip"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/aldan9610/go-notebook/internal/config"
)

// Manager resolves interpreter commands and can download standalone
// python and bun distributions when they are missing.
type Manager struct {
	cfg config.Config
	// HTTPClient fetches standalone runtimes.
	HTTPClient *http.Client
}

// NewManager builds a runtime manager from configuration.
func NewManager(cfg config.Config) *Manager {
	return &Manager{
		cfg:        cfg,
		HTTPClient: &http.Client{Timeout: 10 * time.Minute},
	}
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

// pythonDownloadURL returns the URL for a standalone CPython build for
// the current platform.
func pythonDownloadURL() string {
	const tag = "20261201"
	if runtime.GOOS == "windows" {
		return "https://github.com/astral-sh/python-build-standalone/releases/download/" + tag + "/cpython-3.13.18+" + tag + "-windows-x86_64-install_only.tar.gz"
	}
	if runtime.GOOS == "linux" {
		if runtime.GOARCH == "arm64" {
			return "https://github.com/astral-sh/python-build-standalone/releases/download/" + tag + "/cpython-3.13.18+" + tag + "-aarch64-unknown-linux-gnu-install_only.tar.gz"
		}
		return "https://github.com/astral-sh/python-build-standalone/releases/download/" + tag + "/cpython-3.13.18+" + tag + "-x86_64-unknown-linux-gnu-install_only.tar.gz"
	}
	return ""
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
		return "https://github.com/oven-sh/bun/releases/latest/download/bun-darwin-aarch64.zip"
	}
	return fmt.Sprintf("https://github.com/oven-sh/bun/releases/latest/download/bun-%s-%s.zip", os, arch)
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
	if err := m.download(url, tmpArchive); err != nil {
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
	if err := m.download(url, tmpArchive); err != nil {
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

func (m *Manager) download(url, dest string) error {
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
	_, err = io.Copy(f, resp.Body)
	return err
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
	// extract into staging dir
	stage := filepath.Join(dest, ".stage")
	if err := os.MkdirAll(stage, 0o755); err != nil {
		return err
	}
	if err := extractTarGzTo(archive, stage); err != nil {
		return err
	}
	final := filepath.Join(dest, subdir)
	// remove any previous final
	if err := os.RemoveAll(final); err != nil {
		return err
	}
	if err := os.Rename(filepath.Join(stage, top), final); err != nil {
		return err
	}
	os.RemoveAll(stage)
	return nil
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
		return os.Symlink(hdr.Linkname, target)
	}
	f, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, os.FileMode(hdr.Mode&0o777))
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = io.Copy(f, tr)
	return err
}

// unzipInto extracts a zip file into dir (replacing nothing).
func unzipInto(archive, dir string) error {
	cmd := exec.Command("unzip", "-o", archive, "-d", dir)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("unzip: %v: %s", err, string(out))
	}
	return nil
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
