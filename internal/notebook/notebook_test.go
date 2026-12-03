package notebook

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNewCellDefaults(t *testing.T) {
	c := NewCell("c1", LangBash)
	assert.Equal(t, LangBash, c.Language)
	assert.Equal(t, CellIdle, c.Status)
	assert.Equal(t, -1, c.ExitCode)

	bad := NewCell("c2", Language("cobol"))
	assert.Equal(t, LangBash, bad.Language, "invalid language must fall back to bash")
}

func TestIsValidLanguage(t *testing.T) {
	assert.True(t, IsValidLanguage(LangBash))
	assert.True(t, IsValidLanguage(LangPython))
	assert.True(t, IsValidLanguage(LangBun))
	assert.False(t, IsValidLanguage(Language("")))
}

func TestNotebookCellByID(t *testing.T) {
	n := &Notebook{ID: "n1"}
	c1 := NewCell("c1", LangBash)
	n.Cells = []*Cell{c1, NewCell("c2", LangPython)}

	assert.Equal(t, c1, n.CellByID("c1"))
	assert.Nil(t, n.CellByID("missing"))
}

func TestRemoveCell(t *testing.T) {
	n := &Notebook{ID: "n1"}
	n.Cells = []*Cell{NewCell("a", LangBash), NewCell("b", LangPython)}

	assert.True(t, n.RemoveCell("a"))
	assert.Len(t, n.Cells, 1)
	assert.Equal(t, "b", n.Cells[0].ID)
	assert.False(t, n.RemoveCell("zzz"))
}

func TestInsertCellAfter(t *testing.T) {
	n := &Notebook{ID: "n1"}
	n.Cells = []*Cell{NewCell("a", LangBash), NewCell("b", LangBash)}
	n.InsertCellAfter("a", NewCell("mid", LangPython))

	require.Len(t, n.Cells, 3)
	assert.Equal(t, "a", n.Cells[0].ID)
	assert.Equal(t, "mid", n.Cells[1].ID)
	assert.Equal(t, "b", n.Cells[2].ID)

	// unknown anchor appends at the end
	n.InsertCellAfter("nope", NewCell("last", LangBun))
	require.Len(t, n.Cells, 4)
	assert.Equal(t, "last", n.Cells[3].ID)
}

func TestRegistryCRUD(t *testing.T) {
	r := NewRegistry()
	n := &Notebook{ID: "n1", Name: "demo"}
	n.Cells = []*Cell{NewCell("a", LangBash)}

	r.Save(n)
	got, err := r.Get("n1")
	require.NoError(t, err)
	assert.Equal(t, n, got)

	_, err = r.Get("ghost")
	var nf *ErrNotFound
	if assert.ErrorAs(t, err, &nf) {
		assert.Equal(t, "notebook", nf.Entity)
	}

	assert.Len(t, r.List(), 1)
	assert.True(t, r.Delete("n1"))
	assert.False(t, r.Delete("n1"))
}
