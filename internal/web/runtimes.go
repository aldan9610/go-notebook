package web

import (
	"errors"

	"github.com/aldan9610/go-notebook/internal/runtimes"
	"github.com/aldan9610/go-notebook/internal/sysinfo"
	"github.com/gofiber/fiber/v3"
)

// registerRuntimeRoutes exposes the state of the interpreters and of the
// server, plus the background installation of standalone runtimes.
func (s *Server) registerRuntimeRoutes(app *fiber.App) {
	app.Get("/api/runtimes", s.apiRuntimes)
	app.Post("/api/runtimes/install", s.apiInstallRuntime)
	app.Get("/api/system", s.apiSystem)

	app.Get("/ui/runtimes", s.uiRuntimes)
	app.Post("/ui/runtimes/install", s.uiInstallRuntime)
}

// apiRuntimes reports the standalone runtimes (python and bun).
func (s *Server) apiRuntimes(c fiber.Ctx) error {
	return c.JSON(s.rt.Status())
}

type installBody struct {
	Language string `json:"language" form:"language"`
}

func (s *Server) apiInstallRuntime(c fiber.Ctx) error {
	var b installBody
	if err := decodeBody(c, &b); err != nil {
		return err
	}
	lang := b.Language
	if lang == "" {
		lang = c.FormValue("language")
	}
	err := s.rt.StartInstall(lang)
	switch {
	case err == nil:
		return c.Status(fiber.StatusAccepted).JSON(fiber.Map{"started": lang})
	case isInstallBusy(err):
		return c.Status(fiber.StatusConflict).JSON(fiber.Map{"error": err.Error(), "language": lang})
	}
	return fiber.NewError(fiber.StatusBadRequest, err.Error())
}

// isInstallBusy reports whether err says the runtime is already being
// installed.
func isInstallBusy(err error) bool {
	var busy runtimes.ErrInstallBusy
	return errors.As(err, &busy)
}

func (s *Server) apiSystem(c fiber.Ctx) error {
	info := sysinfo.Collect(s.cfg.WorkDir, s.files.Root(), s.files.Jailed())
	return c.JSON(info)
}

// ---- HTMX fragments ----

func (s *Server) chipsView(oob bool) runtimeChipsView {
	views := s.runtimeViews()
	v := runtimeChipsView{Runtimes: views, OOB: oob}
	for _, r := range views {
		if r.Installing {
			v.Installing = true
		}
	}
	return v
}

func (s *Server) uiRuntimes(c fiber.Ctx) error {
	return s.tmpl.execute(c, "runtimeChips", s.chipsView(true))
}

// uiInstallRuntime starts the background download of a runtime and
// returns the chips (they poll while the installation runs).
func (s *Server) uiInstallRuntime(c fiber.Ctx) error {
	if err := s.rt.StartInstall(c.FormValue("language")); err != nil && !isInstallBusy(err) {
		return fiber.NewError(fiber.StatusBadRequest, err.Error())
	}
	return s.tmpl.execute(c, "runtimeChips", s.chipsView(true))
}
