// Package notebook implements the notebook document model and the
// concurrent execution engine.
package notebook

import (
	"encoding/json"
	"fmt"
	"sync"
	"time"
)

// Language identifies the runtime a cell executes in.
type Language string

const (
	LangBash   Language = "bash"
	LangPython Language = "python"
	LangBun    Language = "bun"
)

// ValidLanguages is the set of accepted cell languages.
var ValidLanguages = []Language{LangBash, LangPython, LangBun}

// IsValidLanguage reports whether l is a supported cell language.
func IsValidLanguage(l Language) bool {
	switch l {
	case LangBash, LangPython, LangBun:
		return true
	}
	return false
}

// CellKind distinguishes executable cells from Markdown text cells.
type CellKind string

const (
	KindCode CellKind = "code"
	KindText CellKind = "text"
)

// IsValidKind reports whether k is a supported cell kind.
func IsValidKind(k CellKind) bool {
	return k == KindCode || k == KindText
}

// CellStatus is the lifecycle state of a cell.
type CellStatus string

const (
	CellIdle    CellStatus = "idle"
	CellRunning CellStatus = "running"
	CellDone    CellStatus = "done"
	CellError   CellStatus = "error"
	CellStopped CellStatus = "stopped"
)

// Active reports whether the cell is queued or executing.
func (s CellStatus) Active() bool { return s == CellRunning }

// Cell is one unit of a notebook: a code cell executed by one of the
// supported runtimes, or a Markdown text cell. Cells are shared between
// the HTTP handlers and the execution goroutines, so every mutable field
// is guarded by a mutex and read through Snapshot.
type Cell struct {
	mu sync.Mutex

	id         string
	kind       CellKind
	language   Language
	source     string
	useTmux    bool
	status     CellStatus
	output     *OutputBuffer
	exitCode   int
	execCount  int
	startedAt  *time.Time
	finishedAt *time.Time
}

// CellSnapshot is a consistent, read-only copy of a cell. It is also the
// JSON representation persisted to disk and served by the API.
type CellSnapshot struct {
	ID              string     `json:"id"`
	Kind            CellKind   `json:"kind"`
	Language        Language   `json:"language"`
	Source          string     `json:"source"`
	UseTmux         bool       `json:"useTmux"`
	Status          CellStatus `json:"status"`
	Output          string     `json:"output"`
	OutputTruncated bool       `json:"outputTruncated"`
	ExitCode        int        `json:"exitCode"`
	ExecCount       int        `json:"execCount"`
	StartedAt       *time.Time `json:"startedAt,omitempty"`
	FinishedAt      *time.Time `json:"finishedAt,omitempty"`
}

// Duration returns the wall-clock time of the last execution.
func (s CellSnapshot) Duration() time.Duration {
	if s.StartedAt == nil || s.FinishedAt == nil {
		return 0
	}
	return s.FinishedAt.Sub(*s.StartedAt)
}

// NewCell constructs a cell with defaults (code, bash, idle).
func NewCell(id string, lang Language) *Cell {
	return newCell(id, KindCode, lang)
}

// NewTextCell constructs a Markdown text cell.
func NewTextCell(id string) *Cell {
	return newCell(id, KindText, LangBash)
}

func newCell(id string, kind CellKind, lang Language) *Cell {
	if !IsValidLanguage(lang) {
		lang = LangBash
	}
	return &Cell{
		id:       id,
		kind:     kind,
		language: lang,
		status:   CellIdle,
		output:   NewOutputBuffer(MaxOutputBytes),
		exitCode: -1,
	}
}

// ID returns the unique cell identifier.
func (c *Cell) ID() string { return c.id }

// Snapshot returns a consistent copy of the cell state.
func (c *Cell) Snapshot() CellSnapshot {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.snapshotLocked()
}

func (c *Cell) snapshotLocked() CellSnapshot {
	return CellSnapshot{
		ID:              c.id,
		Kind:            c.kind,
		Language:        c.language,
		Source:          c.source,
		UseTmux:         c.useTmux,
		Status:          c.status,
		Output:          c.output.String(),
		OutputTruncated: c.output.Truncated(),
		ExitCode:        c.exitCode,
		ExecCount:       c.execCount,
		StartedAt:       c.startedAt,
		FinishedAt:      c.finishedAt,
	}
}

// MarshalJSON encodes the cell as its snapshot.
func (c *Cell) MarshalJSON() ([]byte, error) {
	return json.Marshal(c.Snapshot())
}

// UnmarshalJSON restores a cell from its JSON form (old files without a
// kind or language load as bash code cells).
func (c *Cell) UnmarshalJSON(data []byte) error {
	var s CellSnapshot
	if err := json.Unmarshal(data, &s); err != nil {
		return err
	}
	*c = Cell{
		id:         s.ID,
		kind:       s.Kind,
		language:   s.Language,
		source:     s.Source,
		useTmux:    s.UseTmux,
		status:     s.Status,
		output:     NewOutputBuffer(MaxOutputBytes),
		exitCode:   s.ExitCode,
		execCount:  s.ExecCount,
		startedAt:  s.StartedAt,
		finishedAt: s.FinishedAt,
	}
	c.normalize()
	c.output.AppendString(s.Output)
	return nil
}

// normalize repairs defaults that may be missing in persisted files.
func (c *Cell) normalize() {
	if c.kind == "" {
		c.kind = KindCode
	}
	if !IsValidLanguage(c.language) {
		c.language = LangBash
	}
	if c.output == nil {
		c.output = NewOutputBuffer(MaxOutputBytes)
	}
	if c.exitCode == 0 && c.status == CellIdle {
		c.exitCode = -1
	}
}

// Kind returns the cell kind (code or text).
func (c *Cell) Kind() CellKind {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.kind
}

// SetKind converts the cell to another kind.
func (c *Cell) SetKind(k CellKind) {
	if !IsValidKind(k) {
		return
	}
	c.mu.Lock()
	c.kind = k
	c.mu.Unlock()
}

// Language returns the execution runtime of a code cell.
func (c *Cell) Language() Language {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.language
}

// SetLanguage changes the runtime; invalid values are ignored.
func (c *Cell) SetLanguage(l Language) {
	if !IsValidLanguage(l) {
		return
	}
	c.mu.Lock()
	c.language = l
	c.mu.Unlock()
}

// Source returns the code or Markdown text of the cell.
func (c *Cell) Source() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.source
}

// SetSource replaces the cell source.
func (c *Cell) SetSource(src string) {
	c.mu.Lock()
	c.source = src
	c.mu.Unlock()
}

// UseTmux reports whether the cell runs inside a tmux session.
func (c *Cell) UseTmux() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.useTmux
}

// SetUseTmux toggles tmux execution for this cell.
func (c *Cell) SetUseTmux(v bool) {
	c.mu.Lock()
	c.useTmux = v
	c.mu.Unlock()
}

// Status returns the lifecycle state of the cell.
func (c *Cell) Status() CellStatus {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.status
}

// IsActive reports whether the cell is executing.
func (c *Cell) IsActive() bool {
	return c.Status().Active()
}

// OutputWriter returns the buffer the runner streams output into.
func (c *Cell) OutputWriter() *OutputBuffer {
	return c.output
}

// ClearOutput empties the output of the cell.
func (c *Cell) ClearOutput() {
	c.output.Reset()
}

// beginRun resets the cell for a new execution and returns the run
// request seeded with the cell's current code and runtime.
func (c *Cell) beginRun(base RunRequest) RunRequest {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	c.status = CellRunning
	c.exitCode = -1
	c.execCount++
	c.startedAt = &now
	c.finishedAt = nil
	c.output.Reset()
	base.Language = c.language
	base.Source = c.source
	base.UseTmux = c.useTmux
	return base
}

// runOutcome is the result of one execution as seen by the engine.
type runOutcome struct {
	code  int
	err   error
	stops bool // true when the run was cancelled by the user
}

// finishRun records the outcome of an execution. Messages are appended
// to the output before the status changes, so a reader that observes the
// final status also observes the final output.
func (c *Cell) finishRun(o runOutcome) {
	c.mu.Lock()
	defer c.mu.Unlock()
	fin := time.Now()
	switch {
	case o.stops:
		c.output.AppendString("\n[celda detenida por el usuario]\n")
		c.status = CellStopped
	case o.err != nil:
		c.output.AppendString("\n[error de ejecución] " + o.err.Error() + "\n")
		c.status = CellError
	case o.code != 0:
		c.status = CellError
	default:
		c.status = CellDone
	}
	c.finishedAt = &fin
	c.exitCode = o.code
}

// Notebook is an ordered collection of cells.
type Notebook struct {
	mu    sync.Mutex
	id    string
	name  string
	cells []*Cell
}

// NewNotebook creates an empty notebook.
func NewNotebook(id, name string) *Notebook {
	return &Notebook{id: id, name: name}
}

// ID returns the notebook identifier.
func (n *Notebook) ID() string {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.id
}

// Name returns the notebook title.
func (n *Notebook) Name() string {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.name
}

// SetName renames the notebook (blank names are ignored).
func (n *Notebook) SetName(name string) {
	if name == "" {
		return
	}
	n.mu.Lock()
	n.name = name
	n.mu.Unlock()
}

// Cells returns a copy of the ordered cell slice.
func (n *Notebook) Cells() []*Cell {
	n.mu.Lock()
	defer n.mu.Unlock()
	return append([]*Cell(nil), n.cells...)
}

// SetCells replaces the cell list (used when loading a notebook).
func (n *Notebook) SetCells(cells []*Cell) {
	n.mu.Lock()
	n.cells = cells
	n.mu.Unlock()
}

// MarshalJSON encodes the notebook with a consistent cell list.
func (n *Notebook) MarshalJSON() ([]byte, error) {
	n.mu.Lock()
	type notebookJSON struct {
		ID    string  `json:"id"`
		Name  string  `json:"name"`
		Cells []*Cell `json:"cells"`
	}
	v := notebookJSON{
		ID:    n.id,
		Name:  n.name,
		Cells: append([]*Cell(nil), n.cells...),
	}
	n.mu.Unlock()
	return json.Marshal(v)
}

// UnmarshalJSON restores a notebook from its JSON form.
func (n *Notebook) UnmarshalJSON(data []byte) error {
	var raw struct {
		ID    string  `json:"id"`
		Name  string  `json:"name"`
		Cells []*Cell `json:"cells"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	n.mu.Lock()
	n.id, n.name, n.cells = raw.ID, raw.Name, raw.Cells
	n.mu.Unlock()
	return nil
}

// CellByID returns the cell with the given id.
func (n *Notebook) CellByID(id string) *Cell {
	n.mu.Lock()
	defer n.mu.Unlock()
	for _, c := range n.cells {
		if c.id == id {
			return c
		}
	}
	return nil
}

// IndexOf returns the position of a cell (-1 when absent).
func (n *Notebook) IndexOf(id string) int {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.indexOfLocked(id)
}

func (n *Notebook) indexOfLocked(id string) int {
	for i, c := range n.cells {
		if c.id == id {
			return i
		}
	}
	return -1
}

// CellIDs returns the cell ids in document order.
func (n *Notebook) CellIDs() []string {
	n.mu.Lock()
	defer n.mu.Unlock()
	ids := make([]string, 0, len(n.cells))
	for _, c := range n.cells {
		ids = append(ids, c.id)
	}
	return ids
}

// RemoveCell deletes a cell by id, reporting whether it existed.
func (n *Notebook) RemoveCell(id string) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	for i, c := range n.cells {
		if c.id == id {
			n.cells = append(n.cells[:i], n.cells[i+1:]...)
			return true
		}
	}
	return false
}

// InsertCellAfter inserts a cell after the one with the given id (or at
// the end when afterID is empty or unknown) and returns its index.
func (n *Notebook) InsertCellAfter(afterID string, c *Cell) int {
	n.mu.Lock()
	defer n.mu.Unlock()
	idx := len(n.cells)
	if afterID != "" {
		if i := n.indexOfLocked(afterID); i >= 0 {
			idx = i + 1
		}
	}
	n.insertLocked(idx, c)
	return idx
}

// InsertCellBefore inserts a cell before the one with the given id (or at
// the start when beforeID is empty or unknown) and returns its index.
func (n *Notebook) InsertCellBefore(beforeID string, c *Cell) int {
	n.mu.Lock()
	defer n.mu.Unlock()
	idx := 0
	if beforeID != "" {
		if i := n.indexOfLocked(beforeID); i >= 0 {
			idx = i
		}
	}
	n.insertLocked(idx, c)
	return idx
}

func (n *Notebook) insertLocked(idx int, c *Cell) {
	n.cells = append(n.cells, nil)
	copy(n.cells[idx+1:], n.cells[idx:])
	n.cells[idx] = c
}

// MoveCell moves a cell up (-1) or down (+1) by delta positions and
// reports whether the order changed.
func (n *Notebook) MoveCell(id string, delta int) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	i := n.indexOfLocked(id)
	if i < 0 {
		return false
	}
	j := i + delta
	if delta == 0 || j < 0 || j >= len(n.cells) {
		return false
	}
	n.cells[i], n.cells[j] = n.cells[j], n.cells[i]
	return true
}

// ErrNotFound is returned when a cell does not exist.
type ErrNotFound struct{ Entity, ID string }

func (e *ErrNotFound) Error() string {
	return fmt.Sprintf("%s %q not found", e.Entity, e.ID)
}

// Registry holds notebooks in memory with synchronized access.
type Registry struct {
	mu        sync.RWMutex
	notebooks map[string]*Notebook
}

// NewRegistry creates an empty registry.
func NewRegistry() *Registry {
	return &Registry{notebooks: map[string]*Notebook{}}
}

// Save stores a notebook (replacing any previous with the same id).
func (r *Registry) Save(n *Notebook) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.notebooks[n.ID()] = n
}

// Get returns a notebook by id.
func (r *Registry) Get(id string) (*Notebook, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	n, ok := r.notebooks[id]
	if !ok {
		return nil, &ErrNotFound{Entity: "notebook", ID: id}
	}
	return n, nil
}

// Delete removes a notebook by id.
func (r *Registry) Delete(id string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.notebooks[id]; !ok {
		return false
	}
	delete(r.notebooks, id)
	return true
}

// List returns all notebooks sorted by name then id for stability.
func (r *Registry) List() []*Notebook {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]*Notebook, 0, len(r.notebooks))
	for _, n := range r.notebooks {
		out = append(out, n)
	}
	// insertion order is random from a map; sort for deterministic tests
	sortNotebooks(out)
	return out
}

func sortNotebooks(ns []*Notebook) {
	for i := 1; i < len(ns); i++ {
		for j := i; j > 0 && (ns[j-1].Name() > ns[j].Name() || (ns[j-1].Name() == ns[j].Name() && ns[j-1].ID() > ns[j].ID())); j-- {
			ns[j], ns[j-1] = ns[j-1], ns[j]
		}
	}
}
