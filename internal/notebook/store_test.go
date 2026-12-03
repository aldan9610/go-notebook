package notebook

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestStoreRoundTrip(t *testing.T) {
	dir := t.TempDir()
	s, err := NewStore(dir)
	require.NoError(t, err)

	n := NewNotebook("nb1", "demo")
	c := NewCell("c1", LangPython)
	c.SetSource("print('hi')")
	n.SetCells([]*Cell{c})
	require.NoError(t, s.SaveNotebook(n))

	got, err := s.LoadNotebook("nb1")
	require.NoError(t, err)
	assert.Equal(t, "demo", got.Name())
	cells := got.Cells()
	require.Len(t, cells, 1)
	assert.Equal(t, LangPython, cells[0].Language())
	assert.Equal(t, "print('hi')", cells[0].Source())

	// no leftover tmp files
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	assert.Len(t, entries, 1)
}

func TestStoreMissingNotebook(t *testing.T) {
	s, err := NewStore(t.TempDir())
	require.NoError(t, err)

	_, err = s.LoadNotebook("ghost")
	var nf *ErrNotFound
	assert.ErrorAs(t, err, &nf)

	err = s.DeleteNotebook("ghost")
	assert.ErrorAs(t, err, &nf)
}

func TestStoreRejectsUnsafeIDs(t *testing.T) {
	dir := t.TempDir()
	s, err := NewStore(dir)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "..", "outside.json"), []byte("{}"), 0o644))

	for _, id := range []string{"../outside", "a/b", "a\\b", "..", ""} {
		_, err := s.LoadNotebook(id)
		var nf *ErrNotFound
		assert.ErrorAs(t, err, &nf, "id %q must be rejected", id)
		err = s.SaveNotebook(NewNotebook(id, "x"))
		assert.Error(t, err, "saving id %q must fail", id)
	}
}

func TestStoreListIDs(t *testing.T) {
	dir := t.TempDir()
	s, err := NewStore(dir)
	require.NoError(t, err)

	for _, id := range []string{"b", "a", "c"} {
		require.NoError(t, s.SaveNotebook(NewNotebook(id, id)))
	}
	// noise files are ignored
	require.NoError(t, os.WriteFile(filepath.Join(dir, "noise.txt"), []byte("x"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "b.json.tmp"), []byte("x"), 0o644))

	ids, err := s.ListIDs()
	require.NoError(t, err)
	assert.Equal(t, []string{"a", "b", "c"}, ids)
}

func TestStoreLatestID(t *testing.T) {
	dir := t.TempDir()
	s, err := NewStore(dir)
	require.NoError(t, err)

	latest, err := s.LatestID()
	require.NoError(t, err)
	assert.Empty(t, latest, "empty store has no latest notebook")

	require.NoError(t, s.SaveNotebook(NewNotebook("old", "old")))
	fresh := filepath.Join(dir, "new.json")
	require.NoError(t, os.WriteFile(fresh, []byte(`{"id":"new","name":"new","cells":[]}`), 0o644))
	// bump mtime of the newest file
	future := time.Now().Add(48 * time.Hour)
	require.NoError(t, os.Chtimes(fresh, future, future))

	latest, err = s.LatestID()
	require.NoError(t, err)
	assert.Equal(t, "new", latest)
}

func TestStoreDelete(t *testing.T) {
	dir := t.TempDir()
	s, err := NewStore(dir)
	require.NoError(t, err)
	require.NoError(t, s.SaveNotebook(NewNotebook("x", "")))

	require.NoError(t, s.DeleteNotebook("x"))
	_, err = s.LoadNotebook("x")
	assert.Error(t, err)
}

func TestStoreCorruptFile(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "bad.json"), []byte("{not json"), 0o644))
	s, err := NewStore(dir)
	require.NoError(t, err)

	_, err = s.LoadNotebook("bad")
	assert.Error(t, err)
	assert.True(t, strings.Contains(err.Error(), "unmarshal"))
}
