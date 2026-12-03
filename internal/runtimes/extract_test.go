package runtimes

import (
	"archive/tar"
	"compress/gzip"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// buildTarGz writes a .tar.gz with the given relative paths (files only,
// no explicit dir entries — mirrors python-build-standalone layout).
func buildTarGz(t *testing.T, top string, files []string) string {
	t.Helper()
	archive := filepath.Join(t.TempDir(), "test.tar.gz")
	f, err := os.Create(archive)
	require.NoError(t, err)
	defer f.Close()
	gz := gzip.NewWriter(f)
	defer gz.Close()
	tw := tar.NewWriter(gz)
	defer tw.Close()
	for _, rel := range files {
		content := "content of " + rel + "\n"
		hdr := &tar.Header{
			Name: top + "/" + rel,
			Mode: 0o644,
			Size: int64(len(content)),
		}
		require.NoError(t, tw.WriteHeader(hdr))
		_, err := tw.Write([]byte(content))
		require.NoError(t, err)
	}
	return archive
}

func TestTarGzTopLevelNoDirEntries(t *testing.T) {
	archive := buildTarGz(t, "python", []string{"bin/python3", "lib/os.py", "README"})
	top, err := tarGzTopLevel(archive)
	require.NoError(t, err)
	assert.Equal(t, "python", top)
}

func TestTarGzTopLevelWithDirEntries(t *testing.T) {
	archive := filepath.Join(t.TempDir(), "d.tar.gz")
	f, _ := os.Create(archive)
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	hdr := &tar.Header{Typeflag: tar.TypeDir, Name: "root/", Mode: 0o755}
	require.NoError(t, tw.WriteHeader(hdr))
	hdr = &tar.Header{Name: "root/file.txt", Mode: 0o644, Size: 3}
	require.NoError(t, tw.WriteHeader(hdr))
	_, _ = tw.Write([]byte("abc"))
	tw.Close()
	gz.Close()
	f.Close()

	top, err := tarGzTopLevel(archive)
	require.NoError(t, err)
	assert.Equal(t, "root", top)
}

func TestTarGzTopLevelMultipleRootsRejected(t *testing.T) {
	// archive with two roots
	archive2 := filepath.Join(t.TempDir(), "multi.tar.gz")
	f, err := os.Create(archive2)
	require.NoError(t, err)
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	for _, name := range []string{"one/f", "two/f"} {
		require.NoError(t, tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: 1}))
		_, _ = tw.Write([]byte("x"))
	}
	tw.Close()
	gz.Close()
	f.Close()

	_, err = tarGzTopLevel(archive2)
	assert.Error(t, err)
	assert.True(t, strings.Contains(err.Error(), "one top-level"))
}

func TestExtractTarGzMoveSingleRoot(t *testing.T) {
	archive := buildTarGz(t, "python", []string{"bin/python3", "lib/os.py"})
	dest := t.TempDir()

	// layout matches InstallPython: dest is cfg.PythonRoot, subdir "python"
	err := extractTarGzMoveSingleRoot(archive, dest, "python")
	require.NoError(t, err)

	// final layout: dest/python/bin/python3 (archive top dir replaced)
	py := filepath.Join(dest, "python", "bin", "python3")
	data, err := os.ReadFile(py)
	require.NoError(t, err)
	assert.Contains(t, string(data), "bin/python3")

	// no staging leftovers
	_, err = os.Stat(filepath.Join(dest, ".stage"))
	assert.True(t, os.IsNotExist(err))
}
