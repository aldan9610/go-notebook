package web

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/aldan9610/go-notebook/internal/notebook"
	"github.com/gofiber/fiber/v3"
)

// toast queues a message for the UI (HTMX fires the nbToast event after
// the swap and the client shows a toast).
func toast(c fiber.Ctx, msg string) {
	c.Set("HX-Trigger", fmt.Sprintf(`{"nbToast": %q}`, msg))
}

// uiActivity is the periodic poll of the open notebook: it returns the
// status line (carrying the next poll period) and the parts of the cells
// that must be refreshed — the gutter of every cell, and the output and
// footer of the cells that are running or finished a moment ago.
func (s *Server) uiActivity(c fiber.Ctx) error {
	nb, err := s.registry.Get(c.Params("id"))
	if err != nil {
		return fiber.ErrNotFound
	}
	return s.tmpl.execute(c, "activity", s.statsView(nb, true))
}

// sequentialRunning reports whether a sequential "run all" job is active.
func (s *Server) sequentialRunning(notebookID string) bool {
	s.seqMu.Lock()
	defer s.seqMu.Unlock()
	_, ok := s.seqCancel[notebookID]
	return ok
}

// cancelSequential stops the sequential job of a notebook (the cell that
// runs at that moment is stopped too).
func (s *Server) cancelSequential(notebookID string) {
	s.seqMu.Lock()
	cancel, ok := s.seqCancel[notebookID]
	delete(s.seqCancel, notebookID)
	s.seqMu.Unlock()
	if ok {
		cancel()
	}
}

func (s *Server) finishSequential(notebookID string) {
	s.seqMu.Lock()
	delete(s.seqCancel, notebookID)
	s.seqMu.Unlock()
}

// uiRunAll starts every code cell: in parallel (the default) or one
// after another. Sequential jobs run in a goroutine; the activity poll
// shows which cell is running.
func (s *Server) uiRunAll(c fiber.Ctx) error {
	nb, err := s.registry.Get(c.Params("id"))
	if err != nil {
		return fiber.ErrNotFound
	}
	mode := c.FormValue("mode")
	if mode == "sequential" {
		ctx, cancel := context.WithCancel(context.Background())
		s.cancelSequential(nb.ID())
		s.seqMu.Lock()
		s.seqCancel[nb.ID()] = cancel
		s.seqMu.Unlock()
		go s.runSequential(ctx, nb)
		return s.tmpl.execute(c, "activity", s.statsView(nb, true))
	}
	_, missing := s.startAll(nb)
	stats := s.statsView(nb, true)
	stats.Views = append(stats.Views, missing...)
	return s.tmpl.execute(c, "activity", stats)
}

// startAll executes every idle code cell and returns how many started
// plus the views of the cells whose runtime is not installed.
func (s *Server) startAll(nb *notebook.Notebook) (int, []cellView) {
	started := 0
	var missing []cellView
	for _, cell := range nb.Cells() {
		if cell.Kind() != notebook.KindCode || cell.IsActive() {
			continue
		}
		if _, err := s.engine.Execute(nb, cell, s.cfg.WorkDir, nil); err != nil {
			if notebook.IsRuntimeMissing(err) {
				v := s.cellView(nb, cell)
				v.Part = "true"
				v.Missing = true
				missing = append(missing, v)
			}
			continue
		}
		started++
	}
	return started, missing
}

// runSequential executes the code cells of nb one at a time in order.
func (s *Server) runSequential(ctx context.Context, nb *notebook.Notebook) {
	defer s.finishSequential(nb.ID())
	for _, cell := range nb.Cells() {
		if ctx.Err() != nil {
			return
		}
		if cell.Kind() != notebook.KindCode {
			continue
		}
		handle, err := s.engine.Execute(nb, cell, s.cfg.WorkDir, nil)
		if err != nil {
			continue // text cells and missing runtimes are skipped
		}
		select {
		case <-handle.Done:
		case <-ctx.Done():
			s.engine.Stop(nb.ID(), cell.ID())
			<-handle.Done
			return
		}
	}
}

// uiStopAll stops every running cell and the sequential job.
func (s *Server) uiStopAll(c fiber.Ctx) error {
	nb, err := s.registry.Get(c.Params("id"))
	if err != nil {
		return fiber.ErrNotFound
	}
	s.cancelSequential(nb.ID())
	n := s.engine.StopAll(nb.ID())
	toast(c, fmt.Sprintf("%d celda(s) detenida(s)", n))
	return c.SendStatus(fiber.StatusNoContent)
}

// uiDeleteCell removes a cell (stopping it first when it runs).
func (s *Server) uiDeleteCell(c fiber.Ctx) error {
	nb, cell, err := s.cellParam(c)
	if err != nil {
		return err
	}
	s.engine.Stop(nb.ID(), cell.ID())
	nb.RemoveCell(cell.ID())
	s.persist(nb)
	stats := s.statsView(nb, true)
	stats.Views = nil
	return s.tmpl.execute(c, "activity", stats)
}

// uiCreateNotebook creates an empty notebook with a first code cell and
// navigates the browser to it.
func (s *Server) uiCreateNotebook(c fiber.Ctx) error {
	name := strings.TrimSpace(c.FormValue("name"))
	if name == "" {
		name = "Cuaderno sin título"
	}
	nb := notebook.NewNotebook(fmt.Sprintf("nb-%d", time.Now().UnixNano()), name)
	nb.InsertCellAfter("", notebook.NewCell(s.newID(), notebook.LangBash))
	s.registry.Save(nb)
	s.persist(nb)
	c.Set("HX-Redirect", "/n/"+nb.ID())
	return c.SendStatus(fiber.StatusNoContent)
}

// uiRenameNotebook saves the title typed in the header.
func (s *Server) uiRenameNotebook(c fiber.Ctx) error {
	nb, err := s.registry.Get(c.Params("id"))
	if err != nil {
		return fiber.ErrNotFound
	}
	name := strings.TrimSpace(c.FormValue("name"))
	if name == "" {
		return fiber.NewError(fiber.StatusBadRequest, "el nombre no puede estar vacío")
	}
	nb.SetName(name)
	s.persist(nb)
	return c.SendStatus(fiber.StatusNoContent)
}

// uiDeleteNotebook stops its cells, removes it and goes back to the
// latest remaining notebook.
func (s *Server) uiDeleteNotebook(c fiber.Ctx) error {
	nb, err := s.registry.Get(c.Params("id"))
	if err != nil {
		return fiber.ErrNotFound
	}
	s.cancelSequential(nb.ID())
	s.engine.StopAll(nb.ID())
	s.registry.Delete(nb.ID())
	if err := s.store.DeleteNotebook(nb.ID()); err != nil && !notFoundErr(err) {
		s.log.Printf("delete notebook %s: %v", nb.ID(), err)
	}
	c.Set("HX-Redirect", "/")
	return c.SendStatus(fiber.StatusNoContent)
}

func notFoundErr(err error) bool {
	var nf *notebook.ErrNotFound
	return errors.As(err, &nf)
}
