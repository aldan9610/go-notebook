package notebook

import (
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func ids(cells []*Cell) []string {
	out := make([]string, 0, len(cells))
	for _, c := range cells {
		out = append(out, c.ID())
	}
	return out
}

func TestNewCellDefaults(t *testing.T) {
	c := NewCell("c1", LangBash)
	s := c.Snapshot()
	assert.Equal(t, LangBash, s.Language)
	assert.Equal(t, KindCode, s.Kind)
	assert.Equal(t, CellIdle, s.Status)
	assert.Equal(t, -1, s.ExitCode)
	assert.Equal(t, 0, s.ExecCount)

	bad := NewCell("c2", Language("cobol"))
	assert.Equal(t, LangBash, bad.Language(), "invalid language must fall back to bash")

	txt := NewTextCell("c3")
	assert.Equal(t, KindText, txt.Kind())
}

func TestIsValidLanguage(t *testing.T) {
	assert.True(t, IsValidLanguage(LangBash))
	assert.True(t, IsValidLanguage(LangPython))
	assert.True(t, IsValidLanguage(LangBun))
	assert.False(t, IsValidLanguage(Language("")))
}

func TestIsValidKind(t *testing.T) {
	assert.True(t, IsValidKind(KindCode))
	assert.True(t, IsValidKind(KindText))
	assert.False(t, IsValidKind(CellKind("")))
	assert.False(t, IsValidKind(CellKind("raw")))
}

func TestSettersRejectInvalidValues(t *testing.T) {
	c := NewCell("c1", LangBash)
	c.SetLanguage(Language("cobol"))
	c.SetKind(CellKind("weird"))
	assert.Equal(t, LangBash, c.Language())
	assert.Equal(t, KindCode, c.Kind())

	c.SetLanguage(LangBun)
	c.SetKind(KindText)
	c.SetSource("hola")
	c.SetUseTmux(true)
	s := c.Snapshot()
	assert.Equal(t, LangBun, s.Language)
	assert.Equal(t, KindText, s.Kind)
	assert.Equal(t, "hola", s.Source)
	assert.True(t, s.UseTmux)
}

func TestNotebookCellByID(t *testing.T) {
	n := NewNotebook("n1", "demo")
	c1 := NewCell("c1", LangBash)
	n.SetCells([]*Cell{c1, NewCell("c2", LangPython)})

	assert.Equal(t, c1, n.CellByID("c1"))
	assert.Nil(t, n.CellByID("missing"))
	assert.Equal(t, "demo", n.Name())
}

func TestRemoveCell(t *testing.T) {
	n := NewNotebook("n1", "")
	n.SetCells([]*Cell{NewCell("a", LangBash), NewCell("b", LangPython)})

	assert.True(t, n.RemoveCell("a"))
	assert.Equal(t, []string{"b"}, ids(n.Cells()))
	assert.False(t, n.RemoveCell("zzz"))
}

func TestInsertCellAfter(t *testing.T) {
	n := NewNotebook("n1", "")
	n.SetCells([]*Cell{NewCell("a", LangBash), NewCell("b", LangBash)})
	n.InsertCellAfter("a", NewCell("mid", LangPython))
	assert.Equal(t, []string{"a", "mid", "b"}, ids(n.Cells()))

	// unknown anchor appends at the end
	n.InsertCellAfter("nope", NewCell("last", LangBun))
	assert.Equal(t, []string{"a", "mid", "b", "last"}, ids(n.Cells()))

	// empty anchor appends at the end
	n.InsertCellAfter("", NewCell("tail", LangBun))
	assert.Equal(t, "tail", n.Cells()[4].ID())
}

func TestInsertCellBefore(t *testing.T) {
	n := NewNotebook("n1", "")
	n.SetCells([]*Cell{NewCell("a", LangBash), NewCell("b", LangBash)})
	n.InsertCellBefore("b", NewCell("mid", LangBash))
	assert.Equal(t, []string{"a", "mid", "b"}, ids(n.Cells()))

	n.InsertCellBefore("", NewCell("top", LangBash))
	assert.Equal(t, []string{"top", "a", "mid", "b"}, ids(n.Cells()))
}

func TestMoveCell(t *testing.T) {
	n := NewNotebook("n1", "")
	n.SetCells([]*Cell{NewCell("a", LangBash), NewCell("b", LangBash), NewCell("c", LangBash)})

	require.True(t, n.MoveCell("c", -1))
	assert.Equal(t, []string{"a", "c", "b"}, ids(n.Cells()))

	require.True(t, n.MoveCell("a", 1))
	assert.Equal(t, []string{"c", "a", "b"}, ids(n.Cells()))

	assert.False(t, n.MoveCell("c", -1), "already first")
	assert.False(t, n.MoveCell("b", 1), "already last")
	assert.False(t, n.MoveCell("ghost", 1))
	assert.False(t, n.MoveCell("a", 0))
}

func TestCellIDsSnapshotIsACopy(t *testing.T) {
	n := NewNotebook("n1", "")
	n.SetCells([]*Cell{NewCell("a", LangBash)})
	ids := n.CellIDs()
	n.RemoveCell("a")
	assert.Equal(t, []string{"a"}, ids)
}

func TestNotebookJSONRoundTrip(t *testing.T) {
	n := NewNotebook("nb1", "demo")
	code := NewCell("c1", LangPython)
	code.SetSource("print('hi')")
	code.SetUseTmux(true)
	text := NewTextCell("c2")
	text.SetSource("# Título")
	n.SetCells([]*Cell{code, text})

	data, err := json.Marshal(n)
	require.NoError(t, err)

	var got Notebook
	require.NoError(t, json.Unmarshal(data, &got))
	assert.Equal(t, "nb1", got.ID())
	assert.Equal(t, "demo", got.Name())
	cells := got.Cells()
	require.Len(t, cells, 2)
	assert.Equal(t, LangPython, cells[0].Language())
	assert.Equal(t, "print('hi')", cells[0].Source())
	assert.True(t, cells[0].UseTmux())
	assert.Equal(t, KindText, cells[1].Kind())
	assert.Equal(t, "# Título", cells[1].Source())
	assert.Equal(t, -1, cells[1].Snapshot().ExitCode)
}

func TestCellUnmarshalLegacyFormat(t *testing.T) {
	// notebooks saved by v1.0.0 have no "kind" and a plain output string
	legacy := `{"id":"c1","language":"python","source":"print(1)","status":"done","output":"1\n","exitCode":0,"startedAt":"2026-12-01T10:00:00Z","finishedAt":"2026-12-01T10:00:01Z"}`
	var c Cell
	require.NoError(t, json.Unmarshal([]byte(legacy), &c))
	s := c.Snapshot()
	assert.Equal(t, KindCode, s.Kind)
	assert.Equal(t, LangPython, s.Language)
	assert.Equal(t, CellDone, s.Status)
	assert.Equal(t, "1\n", s.Output)
	assert.Equal(t, 0, s.ExitCode)
	assert.Equal(t, time.Second, s.Duration())
}

func TestCellJSONFields(t *testing.T) {
	c := NewCell("c1", LangBash)
	c.SetSource("echo hi")
	data, err := json.Marshal(c)
	require.NoError(t, err)
	var raw map[string]any
	require.NoError(t, json.Unmarshal(data, &raw))
	for _, key := range []string{"id", "kind", "language", "source", "useTmux", "status", "output", "outputTruncated", "exitCode", "execCount"} {
		_, ok := raw[key]
		assert.True(t, ok, "missing json key %q", key)
	}
	assert.Equal(t, "code", raw["kind"])
}

func TestClearOutput(t *testing.T) {
	c := NewCell("c1", LangBash)
	c.OutputWriter().AppendString("algo")
	c.ClearOutput()
	assert.Empty(t, c.Snapshot().Output)
}

func TestConcurrentSnapshotsAndEdits(t *testing.T) {
	n := NewNotebook("n1", "")
	n.SetCells([]*Cell{NewCell("a", LangBash)})
	c := n.CellByID("a")
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for j := 0; j < 200; j++ {
				c.SetSource("x")
				_ = c.Snapshot()
				c.OutputWriter().AppendString("y")
				n.MoveCell("a", 0)
				_ = n.CellIDs()
			}
		}(i)
	}
	wg.Wait()
}

func TestRegistryCRUD(t *testing.T) {
	r := NewRegistry()
	n := NewNotebook("n1", "demo")
	n.SetCells([]*Cell{NewCell("a", LangBash)})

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

func TestRegistryListSortedByName(t *testing.T) {
	r := NewRegistry()
	r.Save(NewNotebook("2", "zeta"))
	r.Save(NewNotebook("1", "alfa"))
	r.Save(NewNotebook("3", "beta"))
	list := r.List()
	require.Len(t, list, 3)
	assert.Equal(t, "alfa", list[0].Name())
	assert.Equal(t, "beta", list[1].Name())
	assert.Equal(t, "zeta", list[2].Name())
}
