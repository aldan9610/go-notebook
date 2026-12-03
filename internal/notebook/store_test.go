package notebook

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestStoreRoundTrip(t *testing.T) {
	dir := t.TempDir()
	s, err := NewStore(dir)
	require.NoError(t, err)

	n := &Notebook{ID: "nb1", Name: "demo"}
	n.Cells = []*Cell{NewCell("c1", LangPython)}
	n.Cells[0].Source = "print('hi')"
	require.NoError(t, s.SaveNotebook(n))

	got, err := s.LoadNotebook("nb1")
	require.NoError(t, err)
	assert.Equal(t, "demo", got.Name)
	require.Len(t, got.Cells, 1)
	assert.Equal(t, LangPython, got.Cells[0].Language)
	assert.Equal(t, "print('hi')", got.Cells[0].Source)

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

func TestStoreListIDs(t *testing.T) {
	dir := t.TempDir()
	s, err := NewStore(dir)
	require.NoError(t, err)

	for _, id := range []string{"b", "a", "c"} {
		require.NoError(t, s.SaveNotebook(&Notebook{ID: id}))
	}
	// noise files are ignored
	require.NoError(t, os.WriteFile(filepath.Join(dir, "noise.txt"), []byte("x"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "b.json.tmp"), []byte("x"), 0o644))

	ids, err := s.ListIDs()
	require.NoError(t, err)
	assert.Equal(t, []string{"a", "b", "c"}, ids)
}

func TestStoreDelete(t *testing.T) {
	dir := t.TempDir()
	s, err := NewStore(dir)
	require.NoError(t, err)
	require.NoError(t, s.SaveNotebook(&Notebook{ID: "x"}))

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
}
