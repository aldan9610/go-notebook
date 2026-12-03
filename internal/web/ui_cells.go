package web

import (
	"strconv"
	"strings"

	"github.com/aldan9610/go-notebook/internal/notebook"
	"github.com/gofiber/fiber/v3"
)

// registerCellUI wires the HTMX fragment endpoints of the notebook.
// Every endpoint answers with small HTML fragments: the parts of the cells
// that changed carry hx-swap-oob so the page is updated in place without
// replacing the editors.
func (s *Server) registerCellUI(app *fiber.App) {
	g := "/ui/notebooks/:id"
	app.Post("/ui/notebooks", s.uiCreateNotebook)
	app.Put(g, s.uiRenameNotebook)
	app.Delete(g, s.uiDeleteNotebook)
	app.Get(g+"/activity", s.uiActivity)
	app.Post(g+"/cells", s.uiAddCell)
	app.Post(g+"/run", s.uiRunAll)
	app.Post(g+"/stop", s.uiStopAll)

	cc := g + "/cells/:cellId"
	app.Post(cc+"/run", s.uiRunCell)
	app.Post(cc+"/stop", s.uiStopCell)
	app.Post(cc+"/clear", s.uiClearCell)
	app.Post(cc+"/move", s.uiMoveCell)
	app.Put(cc, s.uiUpdateCell)
	app.Delete(cc, s.uiDeleteCell)
}

// cellParam resolves the notebook and cell of a /ui/notebooks/:id/cells/:cellId route.
func (s *Server) cellParam(c fiber.Ctx) (*notebook.Notebook, *notebook.Cell, error) {
	nb, err := s.registry.Get(c.Params("id"))
	if err != nil {
		return nil, nil, fiber.ErrNotFound
	}
	cell := nb.CellByID(c.Params("cellId"))
	if cell == nil {
		return nil, nil, fiber.NewError(fiber.StatusNotFound, "la celda ya no existe")
	}
	return nb, cell, nil
}

// hasField reports whether the request carries a form field (so an empty
// value can be told apart from an absent one).
func hasField(c fiber.Ctx, key string) bool {
	if c.Request().PostArgs().Has(key) || c.Request().URI().QueryArgs().Has(key) {
		return true
	}
	if mf, _ := c.Request().MultipartForm(); mf != nil {
		_, ok := mf.Value[key]
		return ok
	}
	return false
}

func formBool(v string) bool {
	switch v {
	case "true", "on", "1", "yes":
		return true
	}
	return false
}

// applyCellForm updates the editable fields present in the request.
func applyCellForm(c fiber.Ctx, cell *notebook.Cell) {
	if hasField(c, "source") {
		cell.SetSource(c.FormValue("source"))
	}
	if hasField(c, "language") {
		cell.SetLanguage(notebook.Language(c.FormValue("language")))
	}
	if hasField(c, "useTmux") {
		cell.SetUseTmux(formBool(c.FormValue("useTmux")))
	}
}

// runResponse renders the parts of a cell that changed because an
// execution started, plus the status line.
func (s *Server) runResponse(c fiber.Ctx, nb *notebook.Notebook, cell *notebook.Cell) error {
	v := s.cellView(nb, cell)
	v.Part = "true"
	v.Fresh = true
	stats := s.statsView(nb, true)
	stats.Views = []cellView{v}
	return s.tmpl.execute(c, "runStarted", stats)
}

// uiRunCell executes one cell: the code typed in the editor is saved
// first, then the execution starts in the background.
func (s *Server) uiRunCell(c fiber.Ctx) error {
	nb, cell, err := s.cellParam(c)
	if err != nil {
		return err
	}
	applyCellForm(c, cell)
	s.persist(nb)
	if cell.Kind() != notebook.KindCode {
		return fiber.NewError(fiber.StatusBadRequest, "una celda de texto no se ejecuta")
	}
	_, err = s.engine.Execute(nb, cell, s.cfg.WorkDir, nil)
	if err != nil {
		if notebook.IsRuntimeMissing(err) {
			v := s.cellView(nb, cell)
			v.Part = "true"
			return s.tmpl.execute(c, "runtimeMissing", v)
		}
		return fiber.NewError(fiber.StatusConflict, err.Error())
	}
	return s.runResponse(c, nb, cell)
}

// uiStopCell cancels a running cell (the whole process tree is killed).
func (s *Server) uiStopCell(c fiber.Ctx) error {
	nb, cell, err := s.cellParam(c)
	if err != nil {
		return err
	}
	s.engine.Stop(nb.ID(), cell.ID())
	return c.SendStatus(fiber.StatusNoContent)
}

// uiClearCell empties the output of a cell.
func (s *Server) uiClearCell(c fiber.Ctx) error {
	nb, cell, err := s.cellParam(c)
	if err != nil {
		return err
	}
	cell.ClearOutput()
	s.persist(nb)
	v := s.cellView(nb, cell)
	v.Part = "true"
	v.Fresh = true
	return s.tmpl.execute(c, "runStarted", statsView{NotebookID: nb.ID(), Views: []cellView{v}})
}

// uiMoveCell moves a cell up or down by delta and re-renders the two
// cells that swapped places.
func (s *Server) uiMoveCell(c fiber.Ctx) error {
	nb, cell, err := s.cellParam(c)
	if err != nil {
		return err
	}
	applyCellForm(c, cell)
	delta, _ := strconv.Atoi(c.FormValue("delta"))
	if delta == 0 {
		return c.SendStatus(fiber.StatusNoContent)
	}
	if !nb.MoveCell(cell.ID(), delta) {
		return c.SendStatus(fiber.StatusNoContent)
	}
	s.persist(nb)
	// Out-of-band swaps replace elements in place, so they cannot reorder
	// the list: the browser moves the existing cell nodes into this order,
	// which keeps their editors alive.
	return s.tmpl.execute(c, "cellOrder", struct {
		NotebookID string
		Order      string
	}{NotebookID: nb.ID(), Order: strings.Join(nb.CellIDs(), ",")})
}

// uiUpdateCell saves edits of a cell (source, language, tmux) or changes
// its kind (code <-> text). A kind change returns the whole cell.
func (s *Server) uiUpdateCell(c fiber.Ctx) error {
	nb, cell, err := s.cellParam(c)
	if err != nil {
		return err
	}
	applyCellForm(c, cell)
	kindChanged := false
	if hasField(c, "kind") {
		kind := notebook.CellKind(c.FormValue("kind"))
		if !notebook.IsValidKind(kind) {
			return fiber.NewError(fiber.StatusBadRequest, "tipo de celda no válido")
		}
		if kind != cell.Kind() {
			cell.SetKind(kind)
			kindChanged = true
		}
	}
	s.persist(nb)
	if kindChanged {
		v := s.cellView(nb, cell)
		v.OOB = "true"
		return s.tmpl.execute(c, "cell", v)
	}
	return c.SendStatus(fiber.StatusNoContent)
}

// uiAddCell inserts a new code or text cell after/before another one
// (or at the end) and returns it to be inserted in place.
func (s *Server) uiAddCell(c fiber.Ctx) error {
	nb, err := s.registry.Get(c.Params("id"))
	if err != nil {
		return fiber.ErrNotFound
	}
	kind := notebook.KindCode
	if notebook.CellKind(c.FormValue("kind")) == notebook.KindText {
		kind = notebook.KindText
	}
	lang := notebook.Language(c.FormValue("language"))
	if !notebook.IsValidLanguage(lang) {
		// new cells inherit the language of the cell they are inserted next to
		lang = notebook.LangBash
		if ref := nb.CellByID(c.FormValue("after")); ref != nil {
			lang = ref.Language()
		}
	}
	var cell *notebook.Cell
	if kind == notebook.KindText {
		cell = notebook.NewTextCell(s.newID())
	} else {
		cell = notebook.NewCell(s.newID(), lang)
	}
	if hasField(c, "source") {
		cell.SetSource(c.FormValue("source"))
	}
	oob := "beforeend:#cells"
	if after := c.FormValue("after"); after != "" && nb.CellByID(after) != nil {
		nb.InsertCellAfter(after, cell)
		oob = "afterend:#cell-" + after
	} else if before := c.FormValue("before"); before != "" && nb.CellByID(before) != nil {
		nb.InsertCellBefore(before, cell)
		oob = "beforebegin:#cell-" + before
	} else {
		nb.InsertCellAfter("", cell)
	}
	s.persist(nb)
	v := s.cellView(nb, cell)
	v.New = true
	return s.tmpl.execute(c, "newCell", struct {
		Cell cellView
		OOB  string
	}{Cell: v, OOB: oob})
}
