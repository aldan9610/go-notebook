// Package notebook implements the notebook document model and the
// concurrent execution engine.
package notebook

import (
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

// CellStatus is the lifecycle state of a cell.
type CellStatus string

const (
	CellIdle     CellStatus = "idle"
	CellRunning  CellStatus = "running"
	CellQueued   CellStatus = "queued"
	CellDone     CellStatus = "done"
	CellError    CellStatus = "error"
	CellStopped  CellStatus = "stopped"
)

// Cell is one executable unit of a notebook.
type Cell struct {
	ID string `json:"id"`
	// Language selects the execution runtime: bash (default), python or bun.
	Language Language `json:"language"`
	// Source is the raw code typed by the user.
	Source string `json:"source"`
	// UseTmux runs the cell inside a tmux session.
	UseTmux bool `json:"useTmux"`
	// Status of the cell.
	Status CellStatus `json:"status"`
	// Output is the accumulated stdout/stderr text.
	Output string `json:"output"`
	// ExitCode is the process exit status (-1 while running or killed).
	ExitCode int `json:"exitCode"`
	// StartedAt / FinishedAt bracket the execution.
	StartedAt  *time.Time `json:"startedAt,omitempty"`
	FinishedAt *time.Time `json:"finishedAt,omitempty"`
}

// Notebook is an ordered collection of cells.
type Notebook struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Cells []*Cell `json:"cells"`
}

// CellByID returns the cell with the given id.
func (n *Notebook) CellByID(id string) *Cell {
	for _, c := range n.Cells {
		if c.ID == id {
			return c
		}
	}
	return nil
}

// RemoveCell deletes a cell by id, reporting whether it existed.
func (n *Notebook) RemoveCell(id string) bool {
	for i, c := range n.Cells {
		if c.ID == id {
			n.Cells = append(n.Cells[:i], n.Cells[i+1:]...)
			return true
		}
	}
	return false
}

// InsertCellAfter inserts a new cell after the one with the given id
// (or at the end when afterID is empty or not found).
func (n *Notebook) InsertCellAfter(afterID string, c *Cell) {
	idx := len(n.Cells)
	for i, existing := range n.Cells {
		if existing.ID == afterID {
			idx = i + 1
			break
		}
	}
	n.Cells = append(n.Cells, nil)
	copy(n.Cells[idx+1:], n.Cells[idx:])
	n.Cells[idx] = c
}

// NewCell constructs a cell with defaults (bash, idle).
func NewCell(id string, lang Language) *Cell {
	if !IsValidLanguage(lang) {
		lang = LangBash
	}
	return &Cell{
		ID:       id,
		Language: lang,
		Status:   CellIdle,
		ExitCode: -1,
	}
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
	r.notebooks[n.ID] = n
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
		for j := i; j > 0 && (ns[j-1].Name > ns[j].Name || (ns[j-1].Name == ns[j].Name && ns[j-1].ID > ns[j].ID)); j-- {
			ns[j], ns[j-1] = ns[j-1], ns[j]
		}
	}
}
