package runtimes

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/aldan9610/go-notebook/internal/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func testCfg(t *testing.T) config.Config {
	t.Helper()
	dir := t.TempDir()
	return config.Config{
		Port:        7400,
		DataDir:     dir,
		PythonRoot:  filepath.Join(dir, "python"),
		BunRoot:     filepath.Join(dir, "bun"),
		WorkDir:     filepath.Join(dir, "work"),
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
