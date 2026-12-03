// Package web hosts the Fiber v3 HTTP server: notebook routes, terminal
// websocket, file explorer, zrok panel and static assets.
package web

import (
	"io/fs"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log"
	"path/filepath"
	"strings"
	"time"

	fasthttpws "github.com/fasthttp/websocket"
	"github.com/gofiber/fiber/v3"
	"github.com/gofiber/fiber/v3/middleware/favicon"
	"github.com/valyala/fasthttp"

	"github.com/aldan9610/go-notebook/internal/config"
	"github.com/aldan9610/go-notebook/internal/filesrv"
	"github.com/aldan9610/go-notebook/internal/notebook"
	"github.com/aldan9610/go-notebook/internal/runtimes"
	"github.com/aldan9610/go-notebook/internal/terminal"
	"github.com/aldan9610/go-notebook/internal/tmuxsrv"
	"github.com/aldan9610/go-notebook/internal/zroksvc"
)

// Server wires every service into the HTTP API.
type Server struct {
	cfg       *config.Config
	notebooks *notebook.Store
	registry  *notebook.Registry
	engine    *notebook.Engine
	terms     *terminal.Manager
	files     *filesrv.Service
	zrok      *zroksvc.Service
	runtimes  *runtimes.Manager
	tmux      *tmuxsrv.Runner
	app       *fiber.App
}

// NewServer builds the server (routes registered by Setup).
func NewServer(cfg *config.Config) (*Server, error) {
	store, err := notebook.NewStore(cfg.NotebookDir())
	if err != nil {
		return nil, err
	}
	files, err := filesrv.NewService(cfg.WorkDir)
	if err != nil {
		return nil, err
	}
	rt := runtimes.NewManager(*cfg)
	tmuxRunner := tmuxsrv.NewRunner(cfg.TmuxSocketDir(), rt)

	srv := &Server{
		cfg:       cfg,
		notebooks: store,
		registry:  notebook.NewRegistry(),
		engine:    nil,
		terms:     terminal.NewManager(),
		files:     files,
		zrok:      zroksvc.New(),
		runtimes:  rt,
		tmux:      tmuxRunner,
	}

	// engine completion persists final cell status/output to disk
	engine := notebook.NewEngineWithDone(notebook.NewProcessRunner(rt), tmuxRunner, rt,
		func(n *notebook.Notebook) {
			_ = store.SaveNotebook(n)
			srv.registry.Save(n)
		})
	srv.engine = engine
	return srv, nil
}

// App exposes the fiber app (nil until Setup runs).
func (s *Server) App() *fiber.App { return s.app }

// Setup builds the Fiber app with all routes.
func (s *Server) Setup() *fiber.App {
	app := fiber.New(fiber.Config{
		AppName:               "go-notebook",

		BodyLimit:             64 * 1024 * 1024, // 64 MiB for uploads
	})
	s.app = app

	app.Use(favicon.New(favicon.ConfigDefault))

	s.registerStatic(app)
	s.registerNotebookRoutes(app)
	s.registerTerminalRoutes(app)
	s.registerFileRoutes(app)
	s.registerZrokRoutes(app)
	app.Get("/healthz", func(c fiber.Ctx) error {
		return c.JSON(fiber.Map{"status": "ok"})
	})
	return app
}

// Shutdown closes the terminal sessions and zrok shares.
func (s *Server) Shutdown() {
	s.terms.CloseAll()
	s.zrok.StopAll()
}

// ---- static assets ----

func (s *Server) registerStatic(app *fiber.App) {
	sub, err := FS()
	if err != nil {
		log.Fatalf("embedded assets: %v", err)
	}
	const staticPrefix = "/static"
	app.Use(staticPrefix, func(c fiber.Ctx) error {
		path := strings.TrimPrefix(c.Path(), staticPrefix)
		data, err := fs.ReadFile(sub, strings.TrimPrefix(path, "/"))
		if err != nil {
			return c.Status(fiber.StatusNotFound).SendString("not found")
		}
		switch {
		case strings.HasSuffix(path, ".js"):
			c.Set(fiber.HeaderContentType, "application/javascript; charset=utf-8")
		case strings.HasSuffix(path, ".css"):
			c.Set(fiber.HeaderContentType, "text/css; charset=utf-8")
		case strings.HasSuffix(path, ".svg"):
			c.Set(fiber.HeaderContentType, "image/svg+xml")
		}
		return c.Send(data)
	})
	app.Get("/", s.handleIndex)
}

func (s *Server) handleIndex(c fiber.Ctx) error {
	sub, err := FS()
	if err != nil {
		return err
	}
	data, err := fs.ReadFile(sub, "index.html")
	if err != nil {
		return fiber.NewError(fiber.StatusNotFound, "index.html missing (run task build-web)")
	}
	c.Set(fiber.HeaderContentType, fiber.MIMETextHTMLCharsetUTF8)
	return c.Send(data)
}

// ---- notebooks ----

type cellPayload struct {
	Language string `json:"language"`
	Source   string `json:"source"`
	UseTmux  bool   `json:"useTmux"`
}

func (s *Server) registerNotebookRoutes(app *fiber.App) {
	app.Get("/api/notebooks", s.listNotebooks)
	app.Post("/api/notebooks", s.createNotebook)
	app.Get("/api/notebooks/:id", s.getNotebook)
	app.Put("/api/notebooks/:id", s.saveNotebook)
	app.Delete("/api/notebooks/:id", s.deleteNotebook)

	app.Post("/api/notebooks/:id/cells", s.addCell)
	app.Delete("/api/notebooks/:id/cells/:cellId", s.removeCell)
	app.Put("/api/notebooks/:id/cells/:cellId", s.updateCell)
	app.Post("/api/notebooks/:id/cells/:cellId/execute", s.executeCell)
	app.Post("/api/notebooks/:id/cells/:cellId/stop", s.stopCell)
	app.Get("/api/notebooks/:id/cells/:cellId/output", s.cellOutput)

	app.Post("/api/runtimes/install", s.installRuntime)
	app.Get("/api/runtimes/status", s.runtimesStatus)
}

func (s *Server) listNotebooks(c fiber.Ctx) error {
	ids, err := s.notebooks.ListIDs()
	if err != nil {
		return err
	}
	out := make([]*notebook.Notebook, 0, len(ids))
	for _, id := range ids {
		n, err := s.notebooks.LoadNotebook(id)
		if err == nil {
			out = append(out, n)
		}
	}
	return c.JSON(out)
}

func (s *Server) createNotebook(c fiber.Ctx) error {
	var body struct {
		Name string `json:"name"`
	}
	if err := c.Bind().Body(&body); err != nil {
		return fiber.NewError(fiber.StatusBadRequest, err.Error())
	}
	n := &notebook.Notebook{
		ID:   newID(),
		Name: body.Name,
	}
	if n.Name == "" {
		n.Name = "Untitled"
	}
	n.Cells = []*notebook.Cell{notebook.NewCell(newID(), notebook.LangBash)}
	if err := s.notebooks.SaveNotebook(n); err != nil {
		return err
	}
	s.registry.Save(n)
	return c.Status(fiber.StatusCreated).JSON(n)
}

func (s *Server) getNotebook(c fiber.Ctx) error {
	n, err := s.loadNotebook(c.Params("id"))
	if err != nil {
		return err
	}
	return c.JSON(n)
}

type notebookSaveBody struct {
	Name  string          `json:"name"`
	Cells []notebook.Cell `json:"cells"`
}

func (s *Server) saveNotebook(c fiber.Ctx) error {
	n, err := s.loadNotebook(c.Params("id"))
	if err != nil {
		return err
	}
	var body notebookSaveBody
	if err := c.Bind().Body(&body); err != nil {
		return fiber.NewError(fiber.StatusBadRequest, err.Error())
	}
	if body.Name != "" {
		n.Name = body.Name
	}
	if body.Cells != nil {
		cells := make([]*notebook.Cell, len(body.Cells))
		for i := range body.Cells {
			cells[i] = &body.Cells[i]
		}
		n.Cells = cells
	}
	if err := s.notebooks.SaveNotebook(n); err != nil {
		return err
	}
	return c.JSON(n)
}

func (s *Server) deleteNotebook(c fiber.Ctx) error {
	if err := s.notebooks.DeleteNotebook(c.Params("id")); err != nil {
		if _, ok := err.(*notebook.ErrNotFound); ok {
			return fiber.NewError(fiber.StatusNotFound, err.Error())
		}
		return err
	}
	return c.SendStatus(fiber.StatusNoContent)
}

func (s *Server) addCell(c fiber.Ctx) error {
	n, err := s.loadNotebook(c.Params("id"))
	if err != nil {
		return err
	}
	var body struct {
		AfterCellID string `json:"afterCellId"`
		cellPayload
	}
	if err := c.Bind().Body(&body); err != nil {
		return fiber.NewError(fiber.StatusBadRequest, err.Error())
	}
	cell := notebook.NewCell(newID(), notebook.Language(body.Language))
	cell.Source = body.Source
	cell.UseTmux = body.UseTmux
	n.InsertCellAfter(body.AfterCellID, cell)
	if err := s.notebooks.SaveNotebook(n); err != nil {
		return err
	}
	return c.Status(fiber.StatusCreated).JSON(cell)
}

func (s *Server) updateCell(c fiber.Ctx) error {
	n, err := s.loadNotebook(c.Params("id"))
	if err != nil {
		return err
	}
	cell := n.CellByID(c.Params("cellId"))
	if cell == nil {
		return fiber.NewError(fiber.StatusNotFound, "cell not found")
	}
	var body cellPayload
	if err := c.Bind().Body(&body); err != nil {
		return fiber.NewError(fiber.StatusBadRequest, err.Error())
	}
	if body.Source != "" || cell.Source == "" {
		cell.Source = body.Source
	}
	if body.Language != "" {
		if !notebook.IsValidLanguage(notebook.Language(body.Language)) {
			return fiber.NewError(fiber.StatusBadRequest, "unknown language "+body.Language)
		}
		cell.Language = notebook.Language(body.Language)
	}
	cell.UseTmux = body.UseTmux
	if err := s.notebooks.SaveNotebook(n); err != nil {
		return err
	}
	return c.JSON(cell)
}

func (s *Server) removeCell(c fiber.Ctx) error {
	n, err := s.loadNotebook(c.Params("id"))
	if err != nil {
		return err
	}
	if !n.RemoveCell(c.Params("cellId")) {
		return fiber.NewError(fiber.StatusNotFound, "cell not found")
	}
	if err := s.notebooks.SaveNotebook(n); err != nil {
		return err
	}
	return c.SendStatus(fiber.StatusNoContent)
}

func (s *Server) executeCell(c fiber.Ctx) error {
	n, err := s.loadNotebook(c.Params("id"))
	if err != nil {
		return err
	}
	cell := n.CellByID(c.Params("cellId"))
	if cell == nil {
		return fiber.NewError(fiber.StatusNotFound, "cell not found")
	}
	var body cellPayload
	_ = c.Bind().Body(&body) // optional: may update source before running
	if body.Source != "" {
		cell.Source = body.Source
	}
	if body.Language != "" {
		if notebook.IsValidLanguage(notebook.Language(body.Language)) {
			cell.Language = notebook.Language(body.Language)
		}
	}
	if body.UseTmux != cell.UseTmux {
		cell.UseTmux = body.UseTmux
	}
	if err := s.notebooks.SaveNotebook(n); err != nil {
		return err
	}

	workDir := filepath.Join(s.cfg.WorkDir, n.ID)
	env := []string{"NB_NOTEBOOK_ID=" + n.ID, "NB_CELL_ID=" + cell.ID}

	if _, err := s.engine.Execute(n, cell, workDir, env); err != nil {
		if notebook.IsRuntimeMissing(err) {
			return c.Status(fiber.StatusConflict).JSON(fiber.Map{
				"error":       err.Error(),
				"missingRuntime": string(err.(notebook.ErrRuntimeMissing).Language),
			})
		}
		return c.Status(fiber.StatusInternalServerError).JSON(fiber.Map{"error": err.Error()})
	}
	// 202: execution started; poll output endpoint
	return c.Status(fiber.StatusAccepted).JSON(cellView(cell, s.engine.IsRunning(n.ID, cell.ID)))
}

func (s *Server) stopCell(c fiber.Ctx) error {
	s.engine.Stop(c.Params("id"), c.Params("cellId"))
	return c.SendStatus(fiber.StatusNoContent)
}

func (s *Server) cellOutput(c fiber.Ctx) error {
	n, err := s.loadNotebook(c.Params("id"))
	if err != nil {
		return err
	}
	cell := n.CellByID(c.Params("cellId"))
	if cell == nil {
		return fiber.NewError(fiber.StatusNotFound, "cell not found")
	}
	return c.JSON(cellView(cell, s.engine.IsRunning(n.ID, cell.ID)))
}

type cellViewOut struct {
	ID       string `json:"id"`
	Language string `json:"language"`
	Status   string `json:"status"`
	Output   string `json:"output"`
	ExitCode int    `json:"exitCode"`
	UseTmux  bool   `json:"useTmux"`
	Running  bool   `json:"running"`
}

func cellView(c *notebook.Cell, running bool) cellViewOut {
	return cellViewOut{
		ID:       c.ID,
		Language: string(c.Language),
		Status:   string(c.Status),
		Output:   c.Output,
		ExitCode: c.ExitCode,
		UseTmux:  c.UseTmux,
		Running:  running,
	}
}

func (s *Server) loadNotebook(id string) (*notebook.Notebook, error) {
	// the registry holds the live notebook (running cells mutate it in
	// memory); fall back to disk
	if n, err := s.registry.Get(id); err == nil {
		return n, nil
	}
	n, err := s.notebooks.LoadNotebook(id)
	if err != nil {
		if _, ok := err.(*notebook.ErrNotFound); ok {
			return nil, fiber.NewError(fiber.StatusNotFound, err.Error())
		}
		return nil, err
	}
	s.registry.Save(n)
	return n, nil
}

// ---- runtimes ----

func (s *Server) runtimesStatus(c fiber.Ctx) error {
	return c.JSON(fiber.Map{
		"python": s.runtimes.IsPythonReady(),
		"bun":    s.runtimes.IsBunReady(),
	})
}

func (s *Server) installRuntime(c fiber.Ctx) error {
	var body struct{ Language string }
	if err := c.Bind().Body(&body); err != nil {
		return fiber.NewError(fiber.StatusBadRequest, err.Error())
	}
	switch body.Language {
	case "python":
		if err := s.runtimes.InstallPython(); err != nil {
			return fiber.NewError(fiber.StatusBadGateway, err.Error())
		}
	case "bun":
		if err := s.runtimes.InstallBun(); err != nil {
			return fiber.NewError(fiber.StatusBadGateway, err.Error())
		}
	default:
		return fiber.NewError(fiber.StatusBadRequest, "unknown runtime "+body.Language)
	}
	return c.SendStatus(fiber.StatusNoContent)
}

// ---- terminal ----

var wsUpgrader = fasthttpws.FastHTTPUpgrader{
	ReadBufferSize:  1024,
	WriteBufferSize: 4096,
	CheckOrigin:     func(ctx *fasthttp.RequestCtx) bool { return true },
}

func (s *Server) registerTerminalRoutes(app *fiber.App) {
	app.Get("/api/terminal/ws", s.terminalWS)
}

// terminalWS upgrades the connection and bridges a PTY session.
// Protocol (JSON text frames):
//
//	client -> server: {"type":"input","data":"<base64>"} |
//	                 {"type":"resize","cols":n,"rows":n}
//	server -> client: {"type":"output","data":"<base64>"} |
//	                 {"type":"error","message":"..."} | {"type":"exit"}
func (s *Server) terminalWS(c fiber.Ctx) error {
	return wsUpgrader.Upgrade(c.RequestCtx(), func(conn *fasthttpws.Conn) {
		s.serveTerminalWS(conn)
	})
}

type wsInbound struct {
	Type string `json:"type"` // input | resize | close
	Data string `json:"data"`
	Cols uint16 `json:"cols"`
	Rows uint16 `json:"rows"`
}

type wsOutbound struct {
	Type string `json:"type"`
	Data string `json:"data,omitempty"`
	Message string `json:"message,omitempty"`
}

func (s *Server) serveTerminalWS(conn *fasthttpws.Conn) {
	defer conn.Close()

	var sess *terminal.Session
	cols, rows := uint16(80), uint16(24)
	started := false

	output := make(chan []byte, 64)
	exit := make(chan struct{})

	// writer: drains the PTY into the websocket
	startSession := func() error {
		var err error
		sess, err = s.terms.Start(s.cfg.DefaultShell, s.cfg.WorkDir, cols, rows)
		if err != nil {
			return err
		}
		started = true
		go func() {
			defer close(exit)
			buf := make([]byte, 4096)
			for {
				n, rerr := sess.Read(buf)
				if n > 0 {
					chunk := make([]byte, n)
					copy(chunk, buf[:n])
					output <- chunk
				}
				if rerr != nil {
					return
				}
			}
		}()
		return nil
	}

	// reader: processes inbound control/input frames
	for {
		_, msg, err := conn.ReadMessage()
		if err != nil {
			break
		}
		var in wsInbound
		if err := json.Unmarshal(msg, &in); err != nil {
			continue
		}
		switch in.Type {
		case "input":
			if !started {
				if err := startSession(); err != nil {
					_ = conn.WriteJSON(wsOutbound{Type: "error", Message: err.Error()})
					return
				}
				go pumpOutput(conn, output)
			}
			data, derr := base64.StdEncoding.DecodeString(in.Data)
			if derr != nil {
				continue
			}
			if _, werr := sess.Write(data); werr != nil {
				return
			}
		case "resize":
			cols, rows = in.Cols, in.Rows
			if started {
				_ = sess.Resize(in.Cols, in.Rows)
			}
		case "close":
			return
		}
	}

	if started {
		sess.Close()
		<-exit
	}
}

// pumpOutput forwards PTY chunks to the websocket as JSON frames.
func pumpOutput(conn *fasthttpws.Conn, output <-chan []byte) {
	for chunk := range output {
		if err := conn.WriteJSON(wsOutbound{
			Type: "output",
			Data: base64.StdEncoding.EncodeToString(chunk),
		}); err != nil {
			return
		}
	}
	_ = conn.WriteJSON(wsOutbound{Type: "exit"})
}

// ---- files ----

func (s *Server) registerFileRoutes(app *fiber.App) {
	app.Get("/api/files", s.listFiles)
	app.Get("/api/files/read", s.readFile)
	app.Get("/api/files/download", s.downloadFile)
	app.Post("/api/files/upload", s.uploadFile)
	app.Post("/api/files", s.fileAction)
}

func (s *Server) listFiles(c fiber.Ctx) error {
	entries, err := s.files.List(c.Query("dir", ""))
	if err != nil {
		return fiber.NewError(fiber.StatusBadRequest, err.Error())
	}
	return c.JSON(entries)
}

func (s *Server) readFile(c fiber.Ctx) error {
	data, err := s.files.Read(c.Query("path", ""))
	if err != nil {
		return fiber.NewError(fiber.StatusBadRequest, err.Error())
	}
	return c.JSON(fiber.Map{
		"path":    c.Query("path", ""),
		"content": string(data),
	})
}

func (s *Server) downloadFile(c fiber.Ctx) error {
	data, err := s.files.Read(c.Query("path", ""))
	if err != nil {
		return fiber.NewError(fiber.StatusBadRequest, err.Error())
	}
	name := pathOf(c.Query("path", ""))
	c.Set(fiber.HeaderContentDisposition, `attachment; filename="`+name+`"`)
	return c.Send(data)
}

func pathOf(p string) string {
	i := nLastIndex(p, '/')
	if i >= 0 {
		return p[i+1:]
	}
	return p
}

func nLastIndex(s string, c byte) int {
	for i := len(s) - 1; i >= 0; i-- {
		if s[i] == c {
			return i
		}
	}
	return -1
}

func (s *Server) uploadFile(c fiber.Ctx) error {
	path := c.Query("path", "")
	fh, err := c.FormFile("file")
	if err != nil {
		return fiber.NewError(fiber.StatusBadRequest, err.Error())
	}
	f, err := fh.Open()
	if err != nil {
		return err
	}
	defer f.Close()
	if _, err := s.files.SaveUpload(path, f); err != nil {
		return fiber.NewError(fiber.StatusBadRequest, err.Error())
	}
	return c.SendStatus(fiber.StatusCreated)
}

type fileActionBody struct {
	Action string `json:"action"` // write | mkdir | delete | rename | copy
	Path   string `json:"path"`
	To     string `json:"to"`
	// Content is base64 to stay binary-safe within JSON
	Content string `json:"content"`
}

func (s *Server) fileAction(c fiber.Ctx) error {
	var body fileActionBody
	if err := c.Bind().Body(&body); err != nil {
		return fiber.NewError(fiber.StatusBadRequest, err.Error())
	}
	var err error
	switch body.Action {
	case "write":
		var data []byte
		if body.Content != "" {
			data, err = base64.StdEncoding.DecodeString(body.Content)
			if err != nil {
				return fiber.NewError(fiber.StatusBadRequest, "invalid base64 content")
			}
		}
		err = s.files.Write(body.Path, data, true)
	case "mkdir":
		err = s.files.Mkdir(body.Path)
	case "delete":
		err = s.files.Delete(body.Path)
	case "rename":
		err = s.files.Rename(body.Path, body.To)
	case "copy":
		err = s.files.Copy(body.Path, body.To)
	default:
		return fiber.NewError(fiber.StatusBadRequest, "unknown action "+body.Action)
	}
	if err != nil {
		return fiber.NewError(fiber.StatusBadRequest, err.Error())
	}
	return c.SendStatus(fiber.StatusNoContent)
}

// ---- zrok panel ----

func (s *Server) registerZrokRoutes(app *fiber.App) {
	app.Get("/api/zrok/status", s.zrokStatus)
	app.Post("/api/zrok/enable", s.zrokEnable)
	app.Post("/api/zrok/share", s.zrokCreateShare)
	app.Delete("/api/zrok/share/:token", s.zrokDeleteShare)
}

func (s *Server) zrokStatus(c fiber.Ctx) error {
	return c.JSON(fiber.Map{
		"enabled": s.zrok.Enabled(),
		"shares":  s.zrok.ListShares(),
	})
}

func (s *Server) zrokEnable(c fiber.Ctx) error {
	var body struct{ Token string }
	if err := c.Bind().Body(&body); err != nil {
		return fiber.NewError(fiber.StatusBadRequest, err.Error())
	}
	if err := s.zrok.Enable(body.Token, ""); err != nil {
		return fiber.NewError(fiber.StatusBadGateway, err.Error())
	}
	return c.SendStatus(fiber.StatusNoContent)
}

func (s *Server) zrokCreateShare(c fiber.Ctx) error {
	var body struct {
		Mode   string `json:"mode"`   // public | private
		Target string `json:"target"` // host:port to expose
	}
	if err := c.Bind().Body(&body); err != nil {
		return fiber.NewError(fiber.StatusBadRequest, err.Error())
	}
	mode, err := zroksvc.NormalizeMode(body.Mode)
	if err != nil {
		return fiber.NewError(fiber.StatusBadRequest, err.Error())
	}
	info, err := s.zrok.ShareService(mode, body.Target, body.Target, false)
	if err != nil {
		return fiber.NewError(fiber.StatusBadGateway, err.Error())
	}
	return c.Status(fiber.StatusCreated).JSON(info)
}

func (s *Server) zrokDeleteShare(c fiber.Ctx) error {
	if err := s.zrok.StopShare(c.Params("token")); err != nil {
		return fiber.NewError(fiber.StatusNotFound, err.Error())
	}
	return c.SendStatus(fiber.StatusNoContent)
}

// ---- helpers ----

func newID() string {
	return fmt.Sprintf("%d", time.Now().UnixNano())
}
