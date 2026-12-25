// Package web serves the notebook application: a server-rendered HTML
// shell (html/template) that HTMX refreshes with small fragments, a JSON
// API underneath, the websocket terminal and the embedded front-end
// assets.
package web

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/aldan9610/go-notebook/internal/config"
	"github.com/aldan9610/go-notebook/internal/filesrv"
	"github.com/aldan9610/go-notebook/internal/notebook"
	"github.com/aldan9610/go-notebook/internal/runtimes"
	"github.com/aldan9610/go-notebook/internal/terminal"
	"github.com/aldan9610/go-notebook/internal/tmuxsrv"
	"github.com/aldan9610/go-notebook/internal/zroksvc"
	"github.com/gofiber/fiber/v3"
)

//go:embed templates static
var assets embed.FS

// Server wires every service of the app behind HTTP.
type Server struct {
	cfg      *config.Config
	store    *notebook.Store
	registry *notebook.Registry
	engine   *notebook.Engine
	rt       *runtimes.Manager
	tmux     *tmuxsrv.Runner
	terms    *terminal.Manager
	files    *filesrv.Service
	zrok     *zroksvc.Service
	tmpl     *templates
	version  string
	log      *log.Logger

	// tmuxOK caches whether the tmux binary exists (the UI offers tmux
	// execution only when it does).
	tmuxOK bool

	app *fiber.App

	// seqMu guards seqCancel: the cancel functions of sequential
	// "run all" jobs, keyed by notebook id.
	seqMu     sync.Mutex
	seqCancel map[string]context.CancelFunc

	idSeq   atomic.Int64
	etags   map[string]string // static asset path -> ETag
	started time.Time
}

// NewServer creates the server: it loads the stored notebooks, seeds a welcome
// notebook on first start and prepares the templates.
func NewServer(cfg *config.Config, version string) (*Server, error) {
	if version == "" {
		version = "dev"
	}
	store, err := notebook.NewStore(cfg.NotebookDir())
	if err != nil {
		return nil, err
	}
	files, err := filesrv.NewService(cfg.FilesRoot)
	if err != nil {
		return nil, err
	}
	rt := runtimes.NewManager(*cfg)
	tmuxRunner := tmuxsrv.NewRunner(cfg.TmuxSocketDir(), rt)
	s := &Server{
		cfg:       cfg,
		store:     store,
		registry:  notebook.NewRegistry(),
		rt:        rt,
		tmux:      tmuxRunner,
		terms:     terminal.NewManager(),
		files:     files,
		zrok:      zroksvc.New(),
		version:   version,
		log:       log.New(os.Stderr, "", log.LstdFlags),
		tmuxOK:    tmuxAvailable(cfg.TmuxBinary),
		seqCancel: map[string]context.CancelFunc{},
		etags:     map[string]string{},
		started:   time.Now(),
	}
	s.engine = notebook.NewEngineWithDone(notebook.NewProcessRunner(rt), tmuxRunner, rt, s.persist)
	if cfg.ZrokRoot != "" {
		s.zrok.Init(cfg.ZrokRoot)
	}
	tmpl, err := parseTemplates()
	if err != nil {
		return nil, fmt.Errorf("templates: %w", err)
	}
	s.tmpl = tmpl
	s.cacheETags()
	if err := s.loadStored(); err != nil {
		return nil, err
	}
	s.ensureWelcome()
	return s, nil
}

// loadStored brings every persisted notebook into the registry.
func (s *Server) loadStored() error {
	ids, err := s.store.ListIDs()
	if err != nil {
		return err
	}
	for _, id := range ids {
		nb, err := s.store.LoadNotebook(id)
		if err != nil {
			s.log.Printf("skip notebook %s: %v", id, err)
			continue
		}
		s.registry.Save(nb)
	}
	return nil
}

// persist saves a notebook after a change or a finished execution.
func (s *Server) persist(nb *notebook.Notebook) {
	if err := s.store.SaveNotebook(nb); err != nil {
		s.log.Printf("save notebook %s: %v", nb.ID(), err)
	}
}

// Shutdown stops cell executions, terminals and zrok shares.
func (s *Server) Shutdown() {
	// Sequential run-all jobs first: without cancelling them, the loop
	// below stopped the currently running cell and the job happily
	// started the next one during shutdown.
	for _, nb := range s.registry.List() {
		s.cancelSequential(nb.ID())
	}
	for _, nb := range s.registry.List() {
		s.engine.StopAll(nb.ID())
	}
	s.terms.CloseAll()
	s.zrok.StopAll()
}

// App returns the Fiber application (tests boot it with app.Test).
func (s *Server) App() *fiber.App {
	if s.app == nil {
		s.Setup()
	}
	return s.app
}

// Setup registers every route and returns the Fiber app to listen on.
func (s *Server) Setup() *fiber.App {
	app := fiber.New(fiber.Config{
		AppName:           "go-notebook",
		BodyLimit:         64 << 20,
		StreamRequestBody: true, // uploads are streamed to disk
		// Cell sources, ids, names and paths outlive the request that
		// submitted them (cells, engine goroutines, the notebook store).
		// Without Immutable those strings alias fasthttp's recycled
		// request buffer and get overwritten by the next request.
		Immutable:    true,
		ErrorHandler: s.errorHandler,
	})
	s.app = app

	app.Use(s.originGuard)
	// Auth guard: when a token is configured every request must carry it
	// (Authorization: Bearer, NB-Token header or ?token= query parameter,
	// for pages the browser opens directly). Without it the app hands
	// cells, terminals and the whole filesystem to whoever can connect.
	app.Use(s.authGuard)
	app.Hooks().OnPreShutdown(func() error {
		s.Shutdown()
		return nil
	})

	app.Get("/healthz", func(c fiber.Ctx) error { return c.SendString("ok") })
	app.Get("/static/*", s.serveStatic)

	// Every asset and the websocket are same-origin; the CSP is
	// defense-in-depth behind DOMPurify for any injected markup.
	app.Use(func(c fiber.Ctx) error {
		c.Set(fiber.HeaderContentSecurityPolicy,
			"default-src 'self'; img-src 'self' data:; style-src 'self' 'unsafe-inline'; "+
				"script-src 'self'; connect-src 'self' ws: wss:; frame-ancestors 'none'")
		return c.Next()
	})

	app.Get("/", s.index)
	app.Get("/n/:id", s.index)

	s.registerNotebookAPI(app)
	s.registerCellUI(app)
	s.registerFileRoutes(app)
	s.registerZrokRoutes(app)
	s.registerTerminalRoutes(app)
	s.registerRuntimeRoutes(app)
	// MCP para agentes IA: POST /mcp con JSON-RPC (mcp.go). Detrás de los
	// mismos guards que el resto: authGuard cubre el token y originGuard
	// deja pasar a los clientes sin cabecera Origin.
	s.registerMCP(app)
	return app
}

// tmuxAvailable reports whether tmux can be executed.
func tmuxAvailable(bin string) bool {
	if bin != "" {
		if _, err := os.Stat(bin); err == nil {
			return true
		}
	}
	_, err := exec.LookPath("tmux")
	return err == nil
}

// cacheETags computes the ETag (content hash) of every static asset.
func (s *Server) cacheETags() {
	_ = fs.WalkDir(assets, "static", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		data, err := assets.ReadFile(p)
		if err != nil {
			return nil
		}
		sum := sha256.Sum256(data)
		s.etags[strings.TrimPrefix(p, "static/")] = `"` + hex.EncodeToString(sum[:8]) + `"`
		return nil
	})
}

var staticTypes = map[string]string{
	".css":   "text/css; charset=utf-8",
	".js":    "text/javascript; charset=utf-8",
	".map":   "application/json",
	".html":  "text/html; charset=utf-8",
	".svg":   "image/svg+xml",
	".png":   "image/png",
	".ico":   "image/x-icon",
	".woff":  "font/woff",
	".woff2": "font/woff2",
}

// serveStatic serves the embedded front-end assets with long-lived caching
// keyed by a content hash: a new binary brings new hashes, so browsers
// never run stale scripts.
func (s *Server) serveStatic(c fiber.Ctx) error {
	name := path.Clean("/" + c.Params("*"))
	name = strings.TrimPrefix(name, "/")
	if name == "" || strings.Contains(name, "..") {
		return fiber.ErrNotFound
	}
	data, err := assets.ReadFile("static/" + name)
	if err != nil {
		return fiber.ErrNotFound
	}
	etag := s.etags[name]
	if c.Get(fiber.HeaderIfNoneMatch) == etag && etag != "" {
		return c.SendStatus(fiber.StatusNotModified)
	}
	ext := strings.ToLower(path.Ext(name))
	c.Set(fiber.HeaderContentType, staticTypes[ext])
	c.Set(fiber.HeaderETag, etag)
	c.Set(fiber.HeaderCacheControl, "public, max-age=31536000, immutable")
	return c.Send(data)
}

// errorHandler answers JSON errors under /api and plain text fragments
// elsewhere (HTMX shows them as toasts).
func (s *Server) errorHandler(c fiber.Ctx, err error) error {
	code := fiber.StatusInternalServerError
	var fe *fiber.Error
	if errors.As(err, &fe) {
		code = fe.Code
	}
	if code >= 500 {
		s.log.Printf("%s %s: %v", c.Method(), c.Path(), err)
	}
	msg := err.Error()
	if code >= 500 {
		msg = http.StatusText(code)
	}
	if strings.HasPrefix(c.Path(), "/api/") {
		return c.Status(code).JSON(fiber.Map{"error": msg})
	}
	return c.Status(code).SendString(msg)
}

// authGuard enforces the configured token (no-op when none is set).
func (s *Server) authGuard(c fiber.Ctx) error {
	if s.cfg.AuthToken == "" {
		return c.Next()
	}
	token := c.Get(fiber.HeaderAuthorization)
	token = strings.TrimPrefix(token, "Bearer ")
	if token == "" {
		token = c.Get("NB-Token")
	}
	if token == "" {
		token = c.Query("token")
	}
	if subtle.ConstantTimeCompare([]byte(token), []byte(s.cfg.AuthToken)) == 1 {
		return c.Next()
	}
	return fiber.NewError(fiber.StatusUnauthorized, "token de autenticación inválido o ausente (NB-Token)")
}

// originGuard rejects state-changing requests whose Origin is a different
// site: a malicious page must not make the browser POST to a notebook
// server listening on localhost. Requests without an Origin header (curl,
// server-side clients) and same-origin requests pass.
//
// In Fiber v3 a middleware must call c.Next() to hand over to the next
// handler: returning nil without it ends the chain with an empty response.
func (s *Server) originGuard(c fiber.Ctx) error {
	switch c.Method() {
	case fiber.MethodGet, fiber.MethodHead, fiber.MethodOptions:
		return c.Next()
	}
	origin := c.Get(fiber.HeaderOrigin)
	if origin == "" {
		return c.Next()
	}
	if !sameHost(origin, string(c.Request().URI().Host())) {
		return fiber.NewError(fiber.StatusForbidden, "solicitud entre sitios rechazada (Origin no coincide con el host)")
	}
	return c.Next()
}

// newID returns a unique cell identifier.
func (s *Server) newID() string {
	return fmt.Sprintf("c%s-%d", strconv.FormatInt(time.Now().UnixNano(), 36), s.idSeq.Add(1))
}

// ---- page ----

// index renders the single-page application for a notebook (the most
// recently used one when no id is given).
func (s *Server) index(c fiber.Ctx) error {
	var nb *notebook.Notebook
	if id := c.Params("id"); id != "" {
		var err error
		nb, err = s.registry.Get(id)
		if err != nil {
			return fiber.ErrNotFound
		}
	} else {
		nb = s.latestNotebook()
	}
	if nb == nil {
		nb = s.ensureWelcome()
	}
	return s.tmpl.execute(c, "index.html", s.indexData(nb))
}
