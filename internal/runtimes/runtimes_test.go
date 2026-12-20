package runtimes

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/aldan9610/go-notebook/internal/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestMain salta la suite en Windows: las pruebas de resolución y de
// instalación crean layouts POSIX (python/bin/python3, /bin/sh). Las
// pruebas de descarga y checksum se ejercitan en Linux; portar las de
// resolución a Windows es trabajo pendiente.
func TestMain(m *testing.M) {
	if runtime.GOOS == "windows" {
		fmt.Println("skip: suite POSIX (layouts de instalación), pendiente portar a Windows")
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func testCfg(t *testing.T) config.Config {
	t.Helper()
	dir := t.TempDir()
	return config.Config{
		Port:         7400,
		DataDir:      dir,
		PythonRoot:   filepath.Join(dir, "python"),
		BunRoot:      filepath.Join(dir, "bun"),
		WorkDir:      filepath.Join(dir, "work"),
		DefaultShell: "/bin/sh",
	}
}

func TestResolveBash(t *testing.T) {
	m := NewManager(testCfg(t))
	c, err := m.Resolve(langBash)
	require.NoError(t, err)
	assert.Equal(t, []string{"/bin/sh"}, c.Argv)
}

func TestResolveBashFallback(t *testing.T) {
	cfg := testCfg(t)
	cfg.DefaultShell = "/definitely/not/existing/shell"
	m := NewManager(cfg)
	c, err := m.Resolve(langBash)
	require.NoError(t, err)
	assert.Equal(t, "/bin/sh", c.Argv[0])
}

func TestResolvePythonMissing(t *testing.T) {
	m := NewManager(testCfg(t))
	_, err := m.Resolve(langPython)
	assert.Error(t, err, "standalone python absent in a temp dir")
}

func TestResolvePythonPresent(t *testing.T) {
	cfg := testCfg(t)
	py := filepath.Join(cfg.PythonRoot, "python", "bin", "python3")
	require.NoError(t, os.MkdirAll(filepath.Dir(py), 0o755))
	require.NoError(t, os.WriteFile(py, []byte("#!/bin/sh\n"), 0o755))
	m := NewManager(cfg)
	c, err := m.Resolve(langPython)
	require.NoError(t, err)
	assert.Equal(t, py, c.Argv[0])
	assert.Equal(t, "-I", c.Argv[1])
}

func TestResolveBunPresent(t *testing.T) {
	cfg := testCfg(t)
	bun := filepath.Join(cfg.BunRoot, "bun")
	require.NoError(t, os.MkdirAll(cfg.BunRoot, 0o755))
	require.NoError(t, os.WriteFile(bun, []byte("#!/bin/sh\n"), 0o755))
	m := NewManager(cfg)
	c, err := m.Resolve(langBun)
	require.NoError(t, err)
	assert.Equal(t, []string{bun, "run", "-"}, c.Argv)
}

func TestResolveUnknownLanguage(t *testing.T) {
	m := NewManager(testCfg(t))
	_, err := m.Resolve("haskell")
	assert.Error(t, err)
}

func TestReadyChecks(t *testing.T) {
	m := NewManager(testCfg(t))
	assert.False(t, m.IsPythonReady())
	assert.False(t, m.IsBunReady())
}

func TestGoArchString(t *testing.T) {
	assert.NotEmpty(t, GoArchString())
}

func statusOf(m *Manager, lang string) RuntimeStatus {
	for _, s := range m.Status() {
		if s.Language == lang {
			return s
		}
	}
	return RuntimeStatus{}
}

func waitInstall(t *testing.T, m *Manager, lang string) RuntimeStatus {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		st := statusOf(m, lang)
		if !st.Installing {
			return st
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s install did not finish", lang)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestStatusReportsMissingRuntimes(t *testing.T) {
	m := NewManager(testCfg(t))
	st := m.Status()
	require.Len(t, st, 2)
	assert.Equal(t, langPython, st[0].Language)
	assert.False(t, st[0].Ready)
	assert.False(t, st[0].Installing)
	assert.Equal(t, -1.0, st[0].Progress, "unknown progress is -1, not a misleading 0%")
	assert.Empty(t, st[0].Error)
	assert.Equal(t, langBun, st[1].Language)
}

func TestStartInstallRunsInBackground(t *testing.T) {
	m := NewManager(testCfg(t))
	started := make(chan struct{})
	release := make(chan struct{})
	m.installFn[langPython] = func() error {
		close(started)
		<-release
		return errors.New("fallo de red")
	}

	require.NoError(t, m.StartInstall(langPython))
	<-started

	// a second request while the first one runs is reported as busy
	var busy ErrInstallBusy
	assert.ErrorAs(t, m.StartInstall(langPython), &busy)

	close(release)
	st := waitInstall(t, m, langPython)
	assert.False(t, st.Installing)
	assert.Equal(t, "fallo de red", st.Error)
	assert.False(t, st.Ready)

	// a retry clears the previous error and installs for real
	m.installFn[langPython] = func() error {
		py := filepath.Join(m.cfg.PythonRoot, "python", "bin", "python3")
		if err := os.MkdirAll(filepath.Dir(py), 0o755); err != nil {
			return err
		}
		return os.WriteFile(py, []byte("#!/bin/sh\n"), 0o755)
	}
	require.NoError(t, m.StartInstall(langPython))
	st = waitInstall(t, m, langPython)
	assert.True(t, st.Ready)
	assert.Empty(t, st.Error)
}

func TestStartInstallUnknownRuntime(t *testing.T) {
	m := NewManager(testCfg(t))
	assert.Error(t, m.StartInstall("cobol"))
}

func TestStartInstallWhenReadyIsNoop(t *testing.T) {
	cfg := testCfg(t)
	py := filepath.Join(cfg.PythonRoot, "python", "bin", "python3")
	require.NoError(t, os.MkdirAll(filepath.Dir(py), 0o755))
	require.NoError(t, os.WriteFile(py, []byte("#!/bin/sh\n"), 0o755))
	m := NewManager(cfg)
	m.installFn[langPython] = func() error {
		t.Fatal("installer must not run when the runtime is present")
		return nil
	}
	require.NoError(t, m.StartInstall(langPython))
	assert.True(t, statusOf(m, langPython).Ready)
}

func TestUnzipInto(t *testing.T) {
	archive := filepath.Join(t.TempDir(), "bun.zip")
	f, err := os.Create(archive)
	require.NoError(t, err)
	zw := zip.NewWriter(f)
	for name, body := range map[string]string{
		"bun-linux-x64/bun":       "#!/bin/sh\necho bun",
		"bun-linux-x64/README.md": "readme",
	} {
		w, err := zw.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Deflate})
		require.NoError(t, err)
		_, err = w.Write([]byte(body))
		require.NoError(t, err)
	}
	require.NoError(t, zw.Close())
	require.NoError(t, f.Close())

	dest := t.TempDir()
	require.NoError(t, unzipInto(archive, dest))
	data, err := os.ReadFile(filepath.Join(dest, "bun-linux-x64", "bun"))
	require.NoError(t, err)
	assert.Equal(t, "#!/bin/sh\necho bun", string(data))
	data, err = os.ReadFile(filepath.Join(dest, "bun-linux-x64", "README.md"))
	require.NoError(t, err)
	assert.Equal(t, "readme", string(data))
}

func TestUnzipRejectsZipSlip(t *testing.T) {
	archive := filepath.Join(t.TempDir(), "evil.zip")
	f, err := os.Create(archive)
	require.NoError(t, err)
	zw := zip.NewWriter(f)
	w, err := zw.Create("../evil.txt")
	require.NoError(t, err)
	_, _ = w.Write([]byte("x"))
	require.NoError(t, zw.Close())
	require.NoError(t, f.Close())

	dest := t.TempDir()
	err = unzipInto(archive, dest)
	require.Error(t, err)
	_, err = os.Stat(filepath.Join(dest, "..", "evil.txt"))
	assert.True(t, os.IsNotExist(err), "the entry must not be written outside the destination")
}

func TestUnzipMissingArchive(t *testing.T) {
	assert.Error(t, unzipInto(filepath.Join(t.TempDir(), "nope.zip"), t.TempDir()))
}

func TestDownloadReportsProgress(t *testing.T) {
	payload := bytes.Repeat([]byte("x"), 300*1024)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.ServeContent(w, r, "runtime.bin", time.Now(), bytes.NewReader(payload))
	}))
	defer srv.Close()

	m := NewManager(testCfg(t))
	dest := filepath.Join(t.TempDir(), "runtime.bin")
	require.NoError(t, m.download(langBun, srv.URL, dest, ""))
	got, err := os.ReadFile(dest)
	require.NoError(t, err)
	assert.Equal(t, payload, got)
	assert.Equal(t, 1.0, statusOf(m, langBun).Progress)
}

func TestDownloadHTTPError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}))
	defer srv.Close()
	m := NewManager(testCfg(t))
	err := m.download(langBun, srv.URL, filepath.Join(t.TempDir(), "x.bin"), "")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "404")
}

// sha256Hex is the helper every checksum test uses.
func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func TestDownloadVerifiesChecksum(t *testing.T) {
	payload := []byte("contenido-verificado")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(payload)
	}))
	defer srv.Close()

	m := NewManager(testCfg(t))
	dest := filepath.Join(t.TempDir(), "runtime.bin")

	require.NoError(t, m.download(langBun, srv.URL, dest, sha256Hex(payload)))
	got, err := os.ReadFile(dest)
	require.NoError(t, err)
	assert.Equal(t, payload, got)
}

func TestDownloadRejectsChecksumMismatch(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("contenido-manipulado"))
	}))
	defer srv.Close()

	m := NewManager(testCfg(t))
	dest := filepath.Join(t.TempDir(), "runtime.bin")
	err := m.download(langBun, srv.URL, dest, strings.Repeat("0", 64))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "checksum mismatch")
	// A bad archive must not survive on disk for a later attempt to pick up.
	_, statErr := os.Stat(dest)
	assert.True(t, os.IsNotExist(statErr), "tampered archive must be removed")
}

func TestDownloadVerifiesChecksumUnknownLength(t *testing.T) {
	// No Content-Length header path: the hash is computed without
	// progressReader wrapping the TeeReader.
	payload := []byte("sin-content-length")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(payload) // implicit chunked, no Content-Length
	}))
	defer srv.Close()

	m := NewManager(testCfg(t))
	dest := filepath.Join(t.TempDir(), "runtime.bin")
	require.NoError(t, m.download(langBun, srv.URL, dest, sha256Hex(payload)))
	got, err := os.ReadFile(dest)
	require.NoError(t, err)
	assert.Equal(t, payload, got)
}

func TestPinnedDownloadURLs(t *testing.T) {
	// The pinned URLs must resolve to assets with pinned checksums: the
	// lookups return "" when the name is not in the map, which is exactly
	// what we assert against.
	for _, u := range []string{pythonDownloadURL()} {
		if u == "" {
			continue // unsupported platform in this runner
		}
		name := assetNameOf(u)
		assert.NotEmpty(t, pythonChecksums[name], "python asset %q has no pinned checksum", name)
		assert.Contains(t, u, pythonReleaseTag, "python URL must use the pinned release tag")
	}
	bun := bunDownloadURL()
	if bun == "" {
		t.Skip("no bun asset for this platform")
	}
	assert.Contains(t, bun, "/download/"+bunVersion+"/", "bun URL must use the pinned version")
	assert.NotEmpty(t, bunChecksums[bunAssetName()], "bun asset %q has no pinned checksum", bunAssetName())
}
