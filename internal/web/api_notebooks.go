package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/aldan9610/go-notebook/internal/notebook"
	"github.com/gofiber/fiber/v3"
)

// registerNotebookAPI wires the JSON API of notebooks and cells.
func (s *Server) registerNotebookAPI(app *fiber.App) {
	g := "/api/notebooks"
	app.Get(g, s.apiListNotebooks)
	app.Post(g, s.apiCreateNotebook)
	app.Get(g+"/:id", s.apiGetNotebook)
	app.Put(g+"/:id", s.apiUpdateNotebook)
	app.Delete(g+"/:id", s.apiDeleteNotebook)
	app.Get(g+"/:id/cells", s.apiListCells)
	app.Post(g+"/:id/cells", s.apiAddCell)
	app.Post(g+"/:id/run", s.apiRunAll)
	app.Post(g+"/:id/stop", s.apiStopAll)

	cc := g + "/:id/cells/:cellId"
	app.Get(cc, s.apiGetCell)
	app.Put(cc, s.apiUpdateCell)
	app.Delete(cc, s.apiDeleteCell)
	app.Post(cc+"/run", s.apiRunCell)
	app.Post(cc+"/stop", s.apiStopCell)
	app.Post(cc+"/clear", s.apiClearCell)
	app.Post(cc+"/move", s.apiMoveCell)
}

// apiCell is the JSON form of a cell: its snapshot plus the running flag.
type apiCell struct {
	notebook.CellSnapshot
	Running bool `json:"running"`
}

func (s *Server) apiCellOf(nb *notebook.Notebook, c *notebook.Cell) apiCell {
	return apiCell{CellSnapshot: c.Snapshot(), Running: s.engine.IsRunning(nb.ID(), c.ID())}
}

func (s *Server) apiNotebook(c fiber.Ctx) (*notebook.Notebook, error) {
	nb, err := s.registry.Get(c.Params("id"))
	if err != nil {
		return nil, fiber.ErrNotFound
	}
	return nb, nil
}

// decodeBody unmarshals the JSON body of a request into v; an empty body
// leaves v untouched.
func decodeBody(c fiber.Ctx, v any) error {
	body := c.Body()
	if len(body) == 0 {
		return nil
	}
	if err := json.Unmarshal(body, v); err != nil {
		return fiber.NewError(fiber.StatusBadRequest, "JSON no válido: "+err.Error())
	}
	return nil
}

func (s *Server) apiListNotebooks(c fiber.Ctx) error {
	out := []map[string]any{}
	for _, nb := range s.registry.List() {
		out = append(out, fiber.Map{"id": nb.ID(), "name": nb.Name(), "cells": len(nb.Cells())})
	}
	return c.JSON(out)
}

type notebookBody struct {
	Name *string `json:"name"`
}

func (s *Server) apiCreateNotebook(c fiber.Ctx) error {
	var b notebookBody
	if err := decodeBody(c, &b); err != nil {
		return err
	}
	name := "Cuaderno sin título"
	if b.Name != nil && strings.TrimSpace(*b.Name) != "" {
		name = strings.TrimSpace(*b.Name)
	}
	nb := notebook.NewNotebook(fmt.Sprintf("nb-%d", time.Now().UnixNano()), name)
	nb.InsertCellAfter("", notebook.NewCell(s.newID(), notebook.LangBash))
	s.registry.Save(nb)
	s.persist(nb)
	return c.Status(fiber.StatusCreated).JSON(nb)
}

func (s *Server) apiGetNotebook(c fiber.Ctx) error {
	nb, err := s.apiNotebook(c)
	if err != nil {
		return err
	}
	return c.JSON(nb)
}

func (s *Server) apiUpdateNotebook(c fiber.Ctx) error {
	nb, err := s.apiNotebook(c)
	if err != nil {
		return err
	}
	var b notebookBody
	if err := decodeBody(c, &b); err != nil {
		return err
	}
	if b.Name != nil {
		name := strings.TrimSpace(*b.Name)
		if name == "" {
			return fiber.NewError(fiber.StatusBadRequest, "el nombre no puede estar vacío")
		}
		nb.SetName(name)
		s.persist(nb)
	}
	return c.JSON(nb)
}

func (s *Server) apiDeleteNotebook(c fiber.Ctx) error {
	nb, err := s.apiNotebook(c)
	if err != nil {
		return err
	}
	s.cancelSequential(nb.ID())
	s.engine.StopAll(nb.ID())
	s.registry.Delete(nb.ID())
	if err := s.store.DeleteNotebook(nb.ID()); err != nil && !notFoundErr(err) {
		s.log.Printf("delete notebook %s: %v", nb.ID(), err)
	}
	return c.SendStatus(fiber.StatusNoContent)
}

func (s *Server) apiListCells(c fiber.Ctx) error {
	nb, err := s.apiNotebook(c)
	if err != nil {
		return err
	}
	out := []apiCell{}
	for _, cell := range nb.Cells() {
		out = append(out, s.apiCellOf(nb, cell))
	}
	return c.JSON(out)
}

type cellBody struct {
	Kind     *string `json:"kind"`
	Language *string `json:"language"`
	Source   *string `json:"source"`
	UseTmux  *bool   `json:"useTmux"`
	After    *string `json:"after"`
	Before   *string `json:"before"`
	Delta    *int    `json:"delta"`
}

// apply updates the cell with the fields present in the body.
func (b cellBody) apply(cell *notebook.Cell) error {
	if b.Kind != nil {
		kind := notebook.CellKind(*b.Kind)
		if !notebook.IsValidKind(kind) {
			return fiber.NewError(fiber.StatusBadRequest, "tipo de celda no válido (code o text)")
		}
		cell.SetKind(kind)
	}
	if b.Language != nil {
		lang := notebook.Language(*b.Language)
		if !notebook.IsValidLanguage(lang) {
			return fiber.NewError(fiber.StatusBadRequest, "lenguaje no válido (bash, python o bun)")
		}
		cell.SetLanguage(lang)
	}
	if b.Source != nil {
		cell.SetSource(*b.Source)
	}
	if b.UseTmux != nil {
		cell.SetUseTmux(*b.UseTmux)
	}
	return nil
}

func (s *Server) apiAddCell(c fiber.Ctx) error {
	nb, err := s.apiNotebook(c)
	if err != nil {
		return err
	}
	var b cellBody
	if err := decodeBody(c, &b); err != nil {
		return err
	}
	var cell *notebook.Cell
	if b.Kind != nil && *b.Kind == string(notebook.KindText) {
		cell = notebook.NewTextCell(s.newID())
	} else {
		lang := notebook.LangBash
		if b.Language != nil {
			lang = notebook.Language(*b.Language)
		}
		if !notebook.IsValidLanguage(lang) {
			return fiber.NewError(fiber.StatusBadRequest, "lenguaje no válido (bash, python o bun)")
		}
		cell = notebook.NewCell(s.newID(), lang)
	}
	if b.Source != nil {
		cell.SetSource(*b.Source)
	}
	if b.UseTmux != nil {
		cell.SetUseTmux(*b.UseTmux)
	}
	switch {
	case b.After != nil && *b.After != "":
		nb.InsertCellAfter(*b.After, cell)
	case b.Before != nil:
		nb.InsertCellBefore(*b.Before, cell)
	default:
		nb.InsertCellAfter("", cell)
	}
	s.persist(nb)
	return c.Status(fiber.StatusCreated).JSON(s.apiCellOf(nb, cell))
}

func (s *Server) apiCellParam(c fiber.Ctx) (*notebook.Notebook, *notebook.Cell, error) {
	nb, err := s.apiNotebook(c)
	if err != nil {
		return nil, nil, err
	}
	cell := nb.CellByID(c.Params("cellId"))
	if cell == nil {
		return nil, nil, fiber.NewError(fiber.StatusNotFound, "la celda no existe")
	}
	return nb, cell, nil
}

func (s *Server) apiGetCell(c fiber.Ctx) error {
	nb, cell, err := s.apiCellParam(c)
	if err != nil {
		return err
	}
	return c.JSON(s.apiCellOf(nb, cell))
}

func (s *Server) apiUpdateCell(c fiber.Ctx) error {
	nb, cell, err := s.apiCellParam(c)
	if err != nil {
		return err
	}
	var b cellBody
	if err := decodeBody(c, &b); err != nil {
		return err
	}
	if err := b.apply(cell); err != nil {
		return err
	}
	s.persist(nb)
	return c.JSON(s.apiCellOf(nb, cell))
}

func (s *Server) apiDeleteCell(c fiber.Ctx) error {
	nb, cell, err := s.apiCellParam(c)
	if err != nil {
		return err
	}
	s.engine.Stop(nb.ID(), cell.ID())
	nb.RemoveCell(cell.ID())
	s.persist(nb)
	return c.SendStatus(fiber.StatusNoContent)
}

func (s *Server) apiMoveCell(c fiber.Ctx) error {
	nb, cell, err := s.apiCellParam(c)
	if err != nil {
		return err
	}
	var b cellBody
	if err := decodeBody(c, &b); err != nil {
		return err
	}
	if b.Delta == nil {
		return fiber.NewError(fiber.StatusBadRequest, "delta es obligatorio")
	}
	if !nb.MoveCell(cell.ID(), *b.Delta) {
		return fiber.NewError(fiber.StatusConflict, "la celda no se puede mover más en esa dirección")
	}
	s.persist(nb)
	return c.JSON(s.apiCellOf(nb, cell))
}

func (s *Server) apiClearCell(c fiber.Ctx) error {
	nb, cell, err := s.apiCellParam(c)
	if err != nil {
		return err
	}
	cell.ClearOutput()
	s.persist(nb)
	return c.JSON(s.apiCellOf(nb, cell))
}

func (s *Server) apiRunCell(c fiber.Ctx) error {
	nb, cell, err := s.apiCellParam(c)
	if err != nil {
		return err
	}
	var b cellBody
	if err := decodeBody(c, &b); err != nil {
		return err
	}
	if err := b.apply(cell); err != nil {
		return err
	}
	s.persist(nb)
	if cell.Kind() != notebook.KindCode {
		return fiber.NewError(fiber.StatusBadRequest, "una celda de texto no se ejecuta")
	}
	_, err = s.engine.Execute(nb, cell, s.cfg.WorkDir, nil)
	if err != nil {
		var missing notebook.ErrRuntimeMissing
		if errors.As(err, &missing) {
			return c.Status(fiber.StatusConflict).JSON(fiber.Map{
				"error":    fmt.Sprintf("el runtime %s no está instalado", missing.Language),
				"install":  string(missing.Language),
				"language": missing.Language,
			})
		}
		return fiber.NewError(fiber.StatusConflict, err.Error())
	}
	return c.Status(fiber.StatusAccepted).JSON(s.apiCellOf(nb, cell))
}

type runAllBody struct {
	Mode string `json:"mode"` // parallel (default) | sequential
}

func (s *Server) apiRunAll(c fiber.Ctx) error {
	nb, err := s.apiNotebook(c)
	if err != nil {
		return err
	}
	var b runAllBody
	if err := decodeBody(c, &b); err != nil {
		return err
	}
	if b.Mode == "sequential" {
		ctx, cancel := context.WithCancel(context.Background())
		s.cancelSequential(nb.ID())
		s.seqMu.Lock()
		s.seqCancel[nb.ID()] = cancel
		s.seqMu.Unlock()
		go s.runSequential(ctx, nb)
		return c.Status(fiber.StatusAccepted).JSON(fiber.Map{"queued": true})
	}
	started, _ := s.startAll(nb)
	return c.Status(fiber.StatusAccepted).JSON(fiber.Map{"started": started})
}

func (s *Server) apiStopAll(c fiber.Ctx) error {
	nb, err := s.apiNotebook(c)
	if err != nil {
		return err
	}
	s.cancelSequential(nb.ID())
	return c.Status(fiber.StatusAccepted).JSON(fiber.Map{"stopped": s.engine.StopAll(nb.ID())})
}

func (s *Server) apiStopCell(c fiber.Ctx) error {
	nb, cell, err := s.apiCellParam(c)
	if err != nil {
		return err
	}
	return c.Status(fiber.StatusAccepted).JSON(fiber.Map{"stopped": s.engine.Stop(nb.ID(), cell.ID())})
}
