package filesrv

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newSvc(t *testing.T) *Service {
	t.Helper()
	root := filepath.Join(t.TempDir(), "root")
	s, err := NewService(root)
	require.NoError(t, err)
	return s
}

func TestListEmpty(t *testing.T) {
	s := newSvc(t)
	entries, err := s.List("")
	require.NoError(t, err)
	assert.Empty(t, entries)
}

func TestWriteReadRoundTrip(t *testing.T) {
	s := newSvc(t)
	require.NoError(t, s.Write("hello.txt", []byte("hola mundo"), true))

	data, err := s.Read("hello.txt")
	require.NoError(t, err)
	assert.Equal(t, "hola mundo", string(data))
}

func TestListSortedDirsFirst(t *testing.T) {
	s := newSvc(t)
	require.NoError(t, s.Write("b.txt", []byte("x"), true))
	require.NoError(t, s.Mkdir("zdir"))
	require.NoError(t, s.Write("a.txt", []byte("x"), true))

	entries, err := s.List("")
	require.NoError(t, err)
	var names []string
	for _, e := range entries {
		names = append(names, e.Name)
	}
	assert.Equal(t, []string{"zdir", "a.txt", "b.txt"}, names)
	assert.True(t, entries[0].IsDir)
}

func TestPathTraversalBlocked(t *testing.T) {
	s := newSvc(t)
	_, err := s.Read("../../etc/passwd")
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "escapes")

	_, err = s.List("../outside")
	assert.Error(t, err)

	err = s.Write("../evil.txt", []byte("x"), false)
	assert.Error(t, err)
}

func TestAbsoluteRootAccess(t *testing.T) {
	s := newSvc(t)
	// "/" maps to the root itself: listing must succeed
	entries, err := s.List("/")
	require.NoError(t, err)
	assert.Empty(t, entries)
}

func TestMkdir(t *testing.T) {
	s := newSvc(t)
	require.NoError(t, s.Mkdir("a/b/c"))
	info, err := os.Stat(filepath.Join(s.Root, "a", "b", "c"))
	require.NoError(t, err)
	assert.True(t, info.IsDir())
}

func TestDelete(t *testing.T) {
	s := newSvc(t)
	require.NoError(t, s.Write("f.txt", []byte("x"), true))
	require.NoError(t, s.Mkdir("d"))
	require.NoError(t, s.Write("d/g.txt", []byte("x"), true))

	require.NoError(t, s.Delete("d"))
	_, err := s.Read("d/g.txt")
	assert.Error(t, err)

	require.NoError(t, s.Delete("f.txt"))
	_, err = s.Read("f.txt")
	assert.Error(t, err)
}

func TestDeleteRootRefused(t *testing.T) {
	s := newSvc(t)
	assert.Error(t, s.Delete(""))
}

func TestRename(t *testing.T) {
	s := newSvc(t)
	require.NoError(t, s.Write("old.txt", []byte("v"), true))
	require.NoError(t, s.Rename("old.txt", "new.txt"))

	_, err := s.Read("old.txt")
	assert.Error(t, err)
	data, err := s.Read("new.txt")
	require.NoError(t, err)
	assert.Equal(t, "v", string(data))
}

func TestRenameOntoExistingRefused(t *testing.T) {
	s := newSvc(t)
	require.NoError(t, s.Write("a.txt", []byte("1"), true))
	require.NoError(t, s.Write("b.txt", []byte("2"), true))
	assert.Error(t, s.Rename("a.txt", "b.txt"))
}

func TestCopy(t *testing.T) {
	s := newSvc(t)
	require.NoError(t, s.Write("src.txt", []byte("data"), true))
	require.NoError(t, s.Copy("src.txt", "copy.txt"))

	data, err := s.Read("copy.txt")
	require.NoError(t, err)
	assert.Equal(t, "data", string(data))
}

func TestCopyDirRecursive(t *testing.T) {
	s := newSvc(t)
	require.NoError(t, s.Mkdir("base"))
	require.NoError(t, s.Write("base/one.txt", []byte("1"), true))
	require.NoError(t, s.Write("base/sub/two.txt", []byte("2"), true))

	require.NoError(t, s.Copy("base", "base-copy"))
	data, err := s.Read("base-copy/sub/two.txt")
	require.NoError(t, err)
	assert.Equal(t, "2", string(data))
}

func TestUploadDownload(t *testing.T) {
	s := newSvc(t)
	n, err := s.SaveUpload("up/x.txt", strings.NewReader("uploaded"))
	require.NoError(t, err)
	assert.Equal(t, int64(8), n)

	f, size, err := s.OpenDownload("up/x.txt")
	require.NoError(t, err)
	defer f.Close()
	assert.Equal(t, int64(8), size)
}

func TestStat(t *testing.T) {
	s := newSvc(t)
	require.NoError(t, s.Mkdir("d"))
	e, err := s.Stat("d")
	require.NoError(t, err)
	assert.True(t, e.IsDir)
}

func TestReadDirRefused(t *testing.T) {
	s := newSvc(t)
	require.NoError(t, s.Mkdir("d"))
	_, err := s.Read("d")
	assert.Error(t, err)
}
