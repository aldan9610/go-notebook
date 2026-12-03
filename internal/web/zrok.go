package web

import (
	"fmt"
	"strings"

	"github.com/aldan9610/go-notebook/internal/zroksvc"
	"github.com/gofiber/fiber/v3"
)

// registerZrokRoutes wires the JSON API and the HTMX fragments of the
// zrok panel (public/private shares of the UI and of local services).
func (s *Server) registerZrokRoutes(app *fiber.App) {
	app.Get("/api/zrok", s.apiZrokStatus)
	app.Post("/api/zrok/enable", s.apiZrokEnable)
	app.Post("/api/zrok/share", s.apiZrokShare)
	app.Delete("/api/zrok/shares/:token", s.apiZrokStopShare)

	app.Get("/ui/zrok", s.uiZrokPanel)
	app.Post("/ui/zrok/enable", s.uiZrokEnable)
	app.Post("/ui/zrok/share", s.uiZrokShare)
	app.Delete("/ui/zrok/shares/:token", s.uiZrokStopShare)
}

// localTarget is the address the local HTTP server is reachable at.
func (s *Server) localTarget() string {
	host := s.cfg.Host
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	return fmt.Sprintf("%s:%d", host, s.cfg.Port)
}

// ShareUI exposes the notebook UI through zrok (called at startup when a
// share mode is configured).
func (s *Server) ShareUI(mode string) (*zroksvc.ShareInfo, error) {
	mode, err := zroksvc.NormalizeMode(mode)
	if err != nil {
		return nil, err
	}
	target := s.localTarget()
	return s.zrok.ShareService(mode, target, target, true)
}

// EnableZrok enables the zrok environment with the account token.
func (s *Server) EnableZrok(token string) error {
	return s.zrok.Enable(token, "")
}

func (s *Server) apiZrokStatus(c fiber.Ctx) error {
	st := s.zrokStatus(false)
	return c.JSON(fiber.Map{
		"enabled": st.Enabled,
		"mode":    st.Mode,
		"shares":  st.Shares,
		"error":   st.Error,
	})
}

type zrokBody struct {
	Token  string `json:"token" form:"token"`
	Mode   string `json:"mode" form:"mode"`
	Target string `json:"target" form:"target"`
}

func (s *Server) apiZrokEnable(c fiber.Ctx) error {
	var b zrokBody
	if err := decodeBody(c, &b); err != nil {
		return err
	}
	if err := s.zrok.Enable(b.Token, ""); err != nil {
		return fiber.NewError(fiber.StatusBadGateway, err.Error())
	}
	return c.JSON(fiber.Map{"enabled": true})
}

// shareRequest validates the body of a share request: mode is public or
// private, target an optional local host:port (default: the UI itself).
func (s *Server) shareRequest(b zrokBody) (mode, target string, isUI bool, err error) {
	if mode, err = zroksvc.NormalizeMode(b.Mode); err != nil {
		return "", "", false, fiber.NewError(fiber.StatusBadRequest, err.Error())
	}
	target = strings.TrimSpace(b.Target)
	if target == "" {
		return mode, s.localTarget(), true, nil
	}
	if !strings.Contains(target, ":") {
		target = "127.0.0.1:" + target
	}
	return mode, target, false, nil
}

func (s *Server) apiZrokShare(c fiber.Ctx) error {
	var b zrokBody
	if err := decodeBody(c, &b); err != nil {
		return err
	}
	mode, target, isUI, err := s.shareRequest(b)
	if err != nil {
		return err
	}
	info, err := s.zrok.ShareService(mode, target, s.localTarget(), isUI)
	if err != nil {
		return fiber.NewError(fiber.StatusBadGateway, err.Error())
	}
	return c.Status(fiber.StatusCreated).JSON(info)
}

func (s *Server) apiZrokStopShare(c fiber.Ctx) error {
	if err := s.zrok.StopShare(c.Params("token")); err != nil {
		return fiber.NewError(fiber.StatusNotFound, err.Error())
	}
	return c.SendStatus(fiber.StatusNoContent)
}

// ---- HTMX fragments ----

func (s *Server) uiZrokPanel(c fiber.Ctx) error {
	return s.tmpl.execute(c, "zrokPanel", s.zrokStatus(false))
}

// zrokError answers a failed zrok action with the panel plus the error
// message, so the user sees it in place.
func (s *Server) zrokError(c fiber.Ctx, err error) error {
	st := s.zrokStatus(true)
	st.Error = err.Error()
	return s.tmpl.execute(c, "zrokPanel", st)
}

func (s *Server) uiZrokEnable(c fiber.Ctx) error {
	token := strings.TrimSpace(c.FormValue("token"))
	if token == "" {
		return fiber.NewError(fiber.StatusBadRequest, "pega el token de tu cuenta zrok")
	}
	if err := s.zrok.Enable(token, ""); err != nil {
		return s.zrokError(c, err)
	}
	toast(c, "Entorno zrok habilitado")
	return s.tmpl.execute(c, "zrokPanel", s.zrokStatus(true))
}

func (s *Server) uiZrokShare(c fiber.Ctx) error {
	mode, target, isUI, err := s.shareRequest(zrokBody{Mode: c.FormValue("mode"), Target: c.FormValue("target")})
	if err != nil {
		return err
	}
	info, err := s.zrok.ShareService(mode, target, s.localTarget(), isUI)
	if err != nil {
		return s.zrokError(c, err)
	}
	toast(c, "Compartido: "+strings.Join(info.Endpoints, ", "))
	return s.tmpl.execute(c, "zrokPanel", s.zrokStatus(true))
}

func (s *Server) uiZrokStopShare(c fiber.Ctx) error {
	if err := s.zrok.StopShare(c.Params("token")); err != nil {
		return s.zrokError(c, err)
	}
	toast(c, "Recurso dejado de compartir")
	return s.tmpl.execute(c, "zrokPanel", s.zrokStatus(true))
}

// ZrokEnabled reports whether the zrok environment is enabled.
func (s *Server) ZrokEnabled() bool { return s.zrok.Enabled() }
