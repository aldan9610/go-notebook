package filesrv

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestMain salta la suite en Windows: las pruebas y partes del resolutor
// de rutas están escritas contra semántica POSIX (raíz "/", separadores,
// comparación de rutas sensible a mayúsculas). Portarlas es trabajo
// pendiente; en Windows el binario compila y pasa vet y build en el CI.
func TestMain(m *testing.M) {
	if runtime.GOOS == "windows" {
		fmt.Println("skip: suite POSIX (rutas y raíz del explorador), pendiente portar a Windows")
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// newJailed builds an explorer restricted to a temp directory.
func newJailed(t *testing.T) *Service {
	t.Helper()
	root := filepath.Join(t.TempDir(), "root")
	require.NoError(t, os.MkdirAll(root, 0o755))
	s, err := NewService(root)
	require.NoError(t, err)
	require.True(t, s.Jailed())
	return s
}

// newWhole builds an unrestricted explorer (the default of the app).
func newWhole(t *testing.T) *Service {
	t.Helper()
	s, err := NewService("")
	require.NoError(t, err)
	require.False(t, s.Jailed())
	require.Equal(t, DefaultRoot(), s.Root())
	return s
}

func names(l *Listing) []string {
	out := make([]string, 0, len(l.Entries))
	for _, e := range l.Entries {
		out = append(out, e.Name)
	}
	return out
}

func TestNewServiceEmptyRootIsWholeFilesystem(t *testing.T) {
	s := newWhole(t)
	l, err := s.List(DefaultRoot(), ListOptions{})
	require.NoError(t, err)
	assert.Equal(t, DefaultRoot(), l.Path)
	assert.Empty(t, l.Parent, "the filesystem root has no parent")
	assert.NotEmpty(t, l.Entries, "the server filesystem must be listed by default")
	assert.Equal(t, DefaultRoot(), s.Root())
}

func TestWholeFilesystemUsesAbsoluteServerPaths(t *testing.T) {
	s := newWhole(t)
	dir := t.TempDir()
	target := filepath.Join(dir, "nota.txt")

	require.NoError(t, s.Write(target, []byte("hola servidor"), false))
	fc, err := s.Read(target)
	require.NoError(t, err)
	assert.Equal(t, "hola servidor", fc.Text)
	assert.True(t, fc.Editable)

	l, err := s.List(dir, ListOptions{})
	require.NoError(t, err)
	assert.Equal(t, target, l.Entries[0].Path, "entries carry absolute server paths")
	assert.Equal(t, filepath.Dir(dir), l.Parent)
	assert.True(t, l.Writable)
}

func TestListEmptyJailedRoot(t *testing.T) {
	s := newJailed(t)
	l, err := s.List("", ListOptions{})
	require.NoError(t, err)
	assert.Empty(t, l.Entries)
	assert.Equal(t, s.Root(), l.Path)
}

func TestWriteReadRoundTrip(t *testing.T) {
	s := newJailed(t)
	require.NoError(t, s.Write("hello.txt", []byte("hola mundo"), true))
	// paths are also accepted as absolute server paths
	fc, err := s.Read(filepath.Join(s.Root(), "hello.txt"))
	require.NoError(t, err)
	assert.Equal(t, "hola mundo", fc.Text)
}

func TestWritePreservesPermissions(t *testing.T) {
	s := newJailed(t)
	p := filepath.Join(s.Root(), "script.sh")
	require.NoError(t, os.WriteFile(p, []byte("x"), 0o755))
	require.NoError(t, s.Write(p, []byte("#!/bin/sh\necho hi"), false))
	fi, err := os.Stat(p)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o755), fi.Mode().Perm())
}

func TestListSortedDirsFirstAndHidden(t *testing.T) {
	s := newJailed(t)
	require.NoError(t, s.Write("b.txt", []byte("x"), true))
	require.NoError(t, s.Mkdir("zdir"))
	require.NoError(t, s.Write("a.txt", []byte("x"), true))
	require.NoError(t, s.Write(".secreto", []byte("x"), true))

	l, err := s.List("", ListOptions{})
	require.NoError(t, err)
	assert.Equal(t, []string{"zdir", "a.txt", "b.txt"}, names(l))
	assert.True(t, l.Entries[0].IsDir)

	l, err = s.List("", ListOptions{Hidden: true})
	require.NoError(t, err)
	assert.Equal(t, []string{"zdir", ".secreto", "a.txt", "b.txt"}, names(l))
	assert.True(t, l.Entries[1].Hidden)
}

func TestListSortKeys(t *testing.T) {
	s := newJailed(t)
	require.NoError(t, s.Write("big.txt", bytes.Repeat([]byte("x"), 500), true))
	require.NoError(t, s.Write("small.txt", []byte("x"), true))
	require.NoError(t, s.Write("dir/note.txt", []byte("y"), true))
	// explicit timestamps: big is the oldest, small the newest
	base := time.Now().Add(-time.Hour)
	for i, name := range []string{"big.txt", "dir", "small.txt"} {
		at := base.Add(time.Duration(i) * time.Minute)
		require.NoError(t, os.Chtimes(filepath.Join(s.Root(), name), at, at))
	}

	l, err := s.List("", ListOptions{Sort: "size"})
	require.NoError(t, err)
	assert.Equal(t, []string{"dir", "big.txt", "small.txt"}, names(l))

	l, err = s.List("", ListOptions{Sort: "time"})
	require.NoError(t, err)
	assert.Equal(t, []string{"dir", "small.txt", "big.txt"}, names(l), "newest first inside each group")
}

func TestListNotADirectory(t *testing.T) {
	s := newJailed(t)
	require.NoError(t, s.Write("f.txt", []byte("x"), true))
	_, err := s.List("f.txt", ListOptions{})
	assert.Error(t, err)
}

func TestListMissingDirectory(t *testing.T) {
	s := newJailed(t)
	_, err := s.List("nope", ListOptions{})
	assert.Error(t, err)
}

func TestJailedExplorerCannotEscape(t *testing.T) {
	s := newJailed(t)
	outside := filepath.Join(filepath.Dir(s.Root()), "outside.txt")
	require.NoError(t, os.WriteFile(outside, []byte("secreto"), 0o644))

	_, err := s.Read(outside)
	assert.ErrorIs(t, err, ErrEscape)
	_, err = s.List(filepath.Dir(s.Root()), ListOptions{})
	assert.ErrorIs(t, err, ErrEscape)
	assert.ErrorIs(t, s.Write(outside, []byte("x"), true), ErrEscape)
	assert.ErrorIs(t, s.Delete(outside), ErrEscape)
	assert.ErrorIs(t, s.Rename(outside, "in.txt"), ErrEscape)

	// dot-dot segments in a relative path are clamped at the root
	p, err := s.Resolve("../../etc/passwd")
	require.NoError(t, err)
	assert.Equal(t, s.Root(), p)
	_, err = s.Read("../../etc/passwd")
	assert.Error(t, err, "the root is a directory, not a file")
	assert.NotErrorIs(t, err, ErrEscape, "clamping keeps the path inside the root")
}

func TestJailedExplorerBlocksSymlinkEscape(t *testing.T) {
	s := newJailed(t)
	outside := filepath.Join(filepath.Dir(s.Root()), "outside.txt")
	require.NoError(t, os.WriteFile(outside, []byte("secreto"), 0o644))
	require.NoError(t, os.Symlink(outside, filepath.Join(s.Root(), "link.txt")))

	_, err := s.Read("link.txt")
	assert.ErrorIs(t, err, ErrEscape)
	_, err = s.Read("/link.txt")
	assert.ErrorIs(t, err, ErrEscape)
}

func TestWholeExplorerFollowsSymlinks(t *testing.T) {
	s := newWhole(t)
	dir := t.TempDir()
	require.NoError(t, os.Symlink(filepath.Join(dir, "real.txt"), filepath.Join(dir, "link.txt")))
	require.NoError(t, s.Write(filepath.Join(dir, "real.txt"), []byte("via enlace"), false))
	fc, err := s.Read(filepath.Join(dir, "link.txt"))
	require.NoError(t, err)
	assert.Equal(t, "via enlace", fc.Text)
}

func TestMkdir(t *testing.T) {
	s := newJailed(t)
	require.NoError(t, s.Mkdir("a/b/c"))
	info, err := os.Stat(filepath.Join(s.Root(), "a", "b", "c"))
	require.NoError(t, err)
	assert.True(t, info.IsDir())

	assert.Error(t, s.Mkdir("a/b/c"), "already exists")
	require.NoError(t, s.Write("archivo.txt", []byte("x"), true))
	assert.Error(t, s.Mkdir("archivo.txt"), "a file is in the way")
}

func TestDelete(t *testing.T) {
	s := newJailed(t)
	require.NoError(t, s.Write("f.txt", []byte("x"), true))
	require.NoError(t, s.Write("d/g.txt", []byte("x"), true))

	require.NoError(t, s.Delete("d"))
	_, err := s.Read("d/g.txt")
	assert.Error(t, err)

	require.NoError(t, s.Delete("f.txt"))
	_, err = s.Read("f.txt")
	assert.Error(t, err)

	var nf *ErrNotFound
	assert.ErrorAs(t, s.Delete("f.txt"), &nf)
}

func TestDeleteRootRefused(t *testing.T) {
	s := newJailed(t)
	assert.ErrorIs(t, s.Delete(""), ErrIsRoot)
	assert.ErrorIs(t, s.Delete(s.Root()), ErrIsRoot)
	assert.ErrorIs(t, s.Write("", []byte("x"), false), ErrIsRoot)

	whole := newWhole(t)
	assert.ErrorIs(t, whole.Delete("/"), ErrIsRoot)
}

func TestRename(t *testing.T) {
	s := newJailed(t)
	require.NoError(t, s.Write("old.txt", []byte("v"), true))
	require.NoError(t, s.Rename("old.txt", "new.txt"))

	_, err := s.Read("old.txt")
	assert.Error(t, err)
	fc, err := s.Read("new.txt")
	require.NoError(t, err)
	assert.Equal(t, "v", fc.Text)
}

func TestRenameIntoDirectory(t *testing.T) {
	s := newJailed(t)
	require.NoError(t, s.Write("old.txt", []byte("v"), true))
	require.NoError(t, s.Mkdir("sub"))
	require.NoError(t, s.Rename("old.txt", "sub"))

	fc, err := s.Read("sub/old.txt")
	require.NoError(t, err)
	assert.Equal(t, "v", fc.Text)
}

func TestRenameOntoExistingRefused(t *testing.T) {
	s := newJailed(t)
	require.NoError(t, s.Write("a.txt", []byte("1"), true))
	require.NoError(t, s.Write("b.txt", []byte("2"), true))
	assert.Error(t, s.Rename("a.txt", "b.txt"))
	assert.ErrorIs(t, s.Rename(s.Root(), "otro"), ErrIsRoot)
}

func TestCopy(t *testing.T) {
	s := newJailed(t)
	require.NoError(t, s.Write("src.txt", []byte("data"), true))
	require.NoError(t, s.Copy("src.txt", "copy.txt"))

	fc, err := s.Read("copy.txt")
	require.NoError(t, err)
	assert.Equal(t, "data", fc.Text)
	assert.Error(t, s.Copy("src.txt", "copy.txt"), "destination exists")
}

func TestCopyDirRecursive(t *testing.T) {
	s := newJailed(t)
	require.NoError(t, s.Write("base/one.txt", []byte("1"), true))
	require.NoError(t, s.Write("base/sub/two.txt", []byte("2"), true))

	require.NoError(t, s.Copy("base", "base-copy"))
	fc, err := s.Read("base-copy/sub/two.txt")
	require.NoError(t, err)
	assert.Equal(t, "2", fc.Text)
}

func TestUploadDownload(t *testing.T) {
	s := newJailed(t)
	// the target directory is created when missing
	n, err := s.SaveUpload("sub/deep", "x.txt", strings.NewReader("uploaded"))
	require.NoError(t, err)
	assert.Equal(t, int64(8), n)

	f, size, err := s.OpenDownload("sub/deep/x.txt")
	require.NoError(t, err)
	defer f.Close()
	assert.Equal(t, int64(8), size)
}

func TestUploadStripsPathSeparators(t *testing.T) {
	s := newJailed(t)
	_, err := s.SaveUpload("", "../../evil.txt", strings.NewReader("x"))
	require.NoError(t, err)
	_, err = os.Stat(filepath.Join(s.Root(), "evil.txt"))
	assert.NoError(t, err, "the file must land inside the target directory")
	_, err = os.Stat(filepath.Join(filepath.Dir(s.Root()), "evil.txt"))
	assert.True(t, os.IsNotExist(err))

	_, err = s.SaveUpload("", "..", strings.NewReader("x"))
	assert.Error(t, err)
}

func TestStat(t *testing.T) {
	s := newJailed(t)
	require.NoError(t, s.Mkdir("d"))
	e, err := s.Stat("d")
	require.NoError(t, err)
	assert.True(t, e.IsDir)
	assert.Equal(t, filepath.Join(s.Root(), "d"), e.Path)

	var nf *ErrNotFound
	_, err = s.Stat("missing")
	assert.ErrorAs(t, err, &nf)
}

func TestReadDirRefused(t *testing.T) {
	s := newJailed(t)
	require.NoError(t, s.Mkdir("d"))
	_, err := s.Read("d")
	assert.Error(t, err)
}

func TestReadDetectsBinary(t *testing.T) {
	s := newJailed(t)
	p := filepath.Join(s.Root(), "bin.dat")
	require.NoError(t, os.WriteFile(p, []byte("PK\x03\x04\x00\x00datos"), 0o644))
	fc, err := s.Read(p)
	require.NoError(t, err)
	assert.False(t, fc.IsText)
	assert.False(t, fc.Editable)
	assert.Empty(t, fc.Text)
}

func TestReadDetectsImage(t *testing.T) {
	s := newJailed(t)
	png := []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR\x00\x00\x00\x01\x00\x00\x00\x01")
	p := filepath.Join(s.Root(), "foto.png")
	require.NoError(t, os.WriteFile(p, png, 0o644))
	fc, err := s.Read(p)
	require.NoError(t, err)
	assert.True(t, fc.IsImage)
	assert.Equal(t, "image/png", fc.MIME)

	raw, mime, err := s.ReadRaw(p)
	require.NoError(t, err)
	assert.Equal(t, png, raw)
	assert.Equal(t, "image/png", mime)
}

func TestReadRefusesInlineSVGAndHTML(t *testing.T) {
	s := newJailed(t)
	svg := filepath.Join(s.Root(), "logo.svg")
	require.NoError(t, os.WriteFile(svg, []byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`), 0o644))
	fc, err := s.Read(svg)
	require.NoError(t, err)
	assert.False(t, fc.IsImage, "svg can carry scripts and must not be shown inline")
	_, _, err = s.ReadRaw(svg)
	assert.Error(t, err)

	html := filepath.Join(s.Root(), "pagina.html")
	require.NoError(t, os.WriteFile(html, []byte("<!doctype html><script>alert(1)</script>"), 0o644))
	_, _, err = s.ReadRaw(html)
	assert.Error(t, err)
}

func TestReadTruncatesLargeText(t *testing.T) {
	s := newJailed(t)
	p := filepath.Join(s.Root(), "grande.txt")
	require.NoError(t, os.WriteFile(p, bytes.Repeat([]byte("á"), MaxPreviewBytes), 0o644))
	fc, err := s.Read(p)
	require.NoError(t, err)
	assert.True(t, fc.IsText)
	assert.True(t, fc.Truncated)
	assert.LessOrEqual(t, len(fc.Text), MaxPreviewBytes)
	assert.True(t, utf8Valid(fc.Text), "truncation must not cut a rune in half")
}

func utf8Valid(s string) bool {
	for _, r := range s {
		if r == '\uFFFD' {
			return false
		}
	}
	return true
}

func TestReadTooLargeIsDownloadOnly(t *testing.T) {
	s := newJailed(t)
	p := filepath.Join(s.Root(), "enorme.log")
	require.NoError(t, os.WriteFile(p, bytes.Repeat([]byte("a"), MaxReadBytes+1), 0o644))
	fc, err := s.Read(p)
	require.NoError(t, err)
	assert.False(t, fc.IsText)
	assert.False(t, fc.Editable)
	assert.Equal(t, int64(MaxReadBytes+1), fc.Size)

	f, size, err := s.OpenDownload(p)
	require.NoError(t, err)
	f.Close()
	assert.Equal(t, int64(MaxReadBytes+1), size)
}

func TestReadEditableLimit(t *testing.T) {
	s := newJailed(t)
	p := filepath.Join(s.Root(), "medio.txt")
	require.NoError(t, os.WriteFile(p, bytes.Repeat([]byte("a"), MaxEditBytes+1), 0o644))
	fc, err := s.Read(p)
	require.NoError(t, err)
	assert.True(t, fc.IsText)
	assert.True(t, fc.Truncated)
	assert.False(t, fc.Editable, "only files that fit the editor are editable")
}

func TestDiskUsageOf(t *testing.T) {
	du, err := DiskUsageOf(t.TempDir())
	require.NoError(t, err)
	assert.Greater(t, du.Total, uint64(0))
	assert.LessOrEqual(t, du.Used+du.Free, du.Total)
}

func TestHomeAndCwd(t *testing.T) {
	assert.NotEmpty(t, Home())
	wd, err := os.Getwd()
	require.NoError(t, err)
	assert.Equal(t, wd, Cwd())
}
