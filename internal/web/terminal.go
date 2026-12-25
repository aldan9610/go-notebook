package web

import (
	"encoding/json"
	"net/url"
	"strconv"
	"strings"
	"sync"

	fasthttpws "github.com/fasthttp/websocket"
	"github.com/gofiber/fiber/v3"
	"github.com/valyala/fasthttp"

	"github.com/aldan9610/go-notebook/internal/terminal"
)

// registerTerminalRoutes wires the interactive terminal: sessions are
// created through the JSON API and attached through a websocket.
//
//	POST /api/terminal        {"cols":100,"rows":24} -> {"id":"term-1"}
//	GET  /api/terminal        -> ["term-1", ...]
//	DELETE /api/terminal/:id  closes the session
//	GET  /api/terminal/ws?cols=100&rows=24   opens a new session
//	GET  /api/terminal/ws?id=term-1          attaches to an existing one
//
// Websocket protocol: binary frames carry raw terminal bytes in both
// directions; text frames are JSON control messages:
//
//	server -> {"type":"ready","id":"term-1"} | {"type":"exit"} | {"type":"error","message":"…"}
//	client -> {"type":"resize","cols":100,"rows":24} | {"type":"close"}
//
// A session outlives the websocket that opened it (a page reload can
// reattach to it); it ends when its shell exits or when it is closed.
func (s *Server) registerTerminalRoutes(app *fiber.App) {
	app.Get("/api/terminal", s.apiTermList)
	app.Post("/api/terminal", s.apiTermCreate)
	app.Delete("/api/terminal/:id", s.apiTermClose)
	app.Get("/api/terminal/ws", s.terminalWS)
}

// maxTerminals caps the number of concurrent shells.
const maxTerminals = 12

type termBody struct {
	Cols uint16 `json:"cols"`
	Rows uint16 `json:"rows"`
}

func clampSize(cols, rows uint16) (uint16, uint16) {
	if cols == 0 {
		cols = 80
	}
	if rows == 0 {
		rows = 24
	}
	if cols > 500 {
		cols = 500
	}
	if rows > 300 {
		rows = 300
	}
	return cols, rows
}

func (s *Server) apiTermList(c fiber.Ctx) error {
	return c.JSON(s.terms.List())
}

func (s *Server) apiTermCreate(c fiber.Ctx) error {
	var b termBody
	if err := decodeBody(c, &b); err != nil {
		return err
	}
	if len(s.terms.List()) >= maxTerminals {
		return fiber.NewError(fiber.StatusTooManyRequests, "demasiadas terminales abiertas: cierra alguna")
	}
	cols, rows := clampSize(b.Cols, b.Rows)
	sess, err := s.terms.Start(s.cfg.DefaultShell, s.cfg.WorkDir, cols, rows)
	if err != nil {
		return fiber.NewError(fiber.StatusInternalServerError, err.Error())
	}
	return c.Status(fiber.StatusCreated).JSON(fiber.Map{"id": sess.ID, "cols": cols, "rows": rows})
}

func (s *Server) apiTermClose(c fiber.Ctx) error {
	if err := s.terms.Close(c.Params("id")); err != nil {
		return fiber.NewError(fiber.StatusNotFound, err.Error())
	}
	return c.SendStatus(fiber.StatusNoContent)
}

// sameHost reports whether the Origin header matches the host of the
// request (cross-site pages must not open websockets on the server).
func sameHost(origin, host string) bool {
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" {
		return false
	}
	return strings.EqualFold(u.Host, host)
}

// wsUpgrader upgrades requests coming from the same origin only.
var wsUpgrader = fasthttpws.FastHTTPUpgrader{
	ReadBufferSize:  4096,
	WriteBufferSize: 8192,
	CheckOrigin: func(ctx *fasthttp.RequestCtx) bool {
		origin := string(ctx.Request.Header.Peek(fasthttp.HeaderOrigin))
		return origin == "" || sameHost(origin, string(ctx.Host()))
	},
}

// wsControl is a JSON control frame.
type wsControl struct {
	Type    string `json:"type"`
	ID      string `json:"id,omitempty"`
	Message string `json:"message,omitempty"`
	Cols    uint16 `json:"cols"`
	Rows    uint16 `json:"rows"`
}

// terminalWS upgrades the request and bridges the websocket and the PTY.
func (s *Server) terminalWS(c fiber.Ctx) error {
	id := c.Query("id")
	cols64, _ := strconv.Atoi(c.Query("cols", "80"))
	rows64, _ := strconv.Atoi(c.Query("rows", "24"))
	cols, rows := uint16(cols64), uint16(rows64)
	cols, rows = clampSize(uint16(cols), uint16(rows))
	return wsUpgrader.Upgrade(c.RequestCtx(), func(conn *fasthttpws.Conn) {
		s.serveTerminalWS(conn, id, cols, rows)
	})
}

// serveTerminalWS pumps bytes between the websocket and the session
// until the client disconnects or closes the session.
func (s *Server) serveTerminalWS(conn *fasthttpws.Conn, id string, cols, rows uint16) {
	defer conn.Close()

	var sess *terminal.Session
	var err error
	if id != "" {
		sess, err = s.terms.Get(id)
	} else {
		if len(s.terms.List()) >= maxTerminals {
			_ = conn.WriteJSON(wsControl{Type: "error", Message: "demasiadas terminales abiertas: cierra alguna"})
			return
		}
		sess, err = s.terms.Start(s.cfg.DefaultShell, s.cfg.WorkDir, cols, rows)
	}
	if err != nil {
		_ = conn.WriteJSON(wsControl{Type: "error", Message: err.Error()})
		return
	}
	_ = sess.Resize(cols, rows)
	if err := conn.WriteJSON(wsControl{Type: "ready", ID: sess.ID}); err != nil {
		return
	}

	// fasthttpws connections are not safe for concurrent writers, and
	// pumpTerminal streams binary frames while this loop emits control
	// messages: serialize every write through one mutex. A write can also
	// race the framework closing the connection (the client closes while
	// the PTY is exiting and both sides emit "exit"): fasthttp ws panics
	// on that closed conn instead of returning an error, so every write
	// shields itself.
	var wmu sync.Mutex
	writeJSON := func(ctl wsControl) {
		wmu.Lock()
		defer wmu.Unlock()
		defer func() { _ = recover() }()
		_ = conn.WriteJSON(ctl)
	}
	writeBinary := func(b []byte) error {
		wmu.Lock()
		defer wmu.Unlock()
		defer func() { _ = recover() }()
		return conn.WriteMessage(fasthttpws.BinaryMessage, b)
	}

	go pumpTerminal(s, writeBinary, writeJSON, sess)

	for {
		mt, msg, err := conn.ReadMessage()
		if err != nil {
			// client gone: the session survives so a reload can reattach
			return
		}
		switch mt {
		case fasthttpws.BinaryMessage:
			// raw keystrokes
			if _, err := sess.Write(msg); err != nil {
				_ = s.terms.Close(sess.ID)
				writeJSON(wsControl{Type: "exit"})
				return
			}
		case fasthttpws.TextMessage:
			var ctl wsControl
			if json.Unmarshal(msg, &ctl) != nil {
				continue
			}
			switch ctl.Type {
			case "resize":
				c, r := clampSize(ctl.Cols, ctl.Rows)
				_ = sess.Resize(c, r)
			case "close":
				_ = s.terms.Close(sess.ID)
				writeJSON(wsControl{Type: "exit"})
				return
			}
		}
	}
}

// pumpTerminal copies PTY output to the websocket until the shell exits
// or the connection breaks. When the shell exits the session is removed;
// when only the connection breaks the session survives for a reattach.
func pumpTerminal(s *Server, writeBinary func([]byte) error, writeJSON func(wsControl), sess *terminal.Session) {
	buf := make([]byte, 8192)
	for {
		n, err := sess.Read(buf)
		if n > 0 {
			if werr := writeBinary(buf[:n]); werr != nil {
				return
			}
		}
		if err != nil {
			_ = s.terms.Close(sess.ID)
			writeJSON(wsControl{Type: "exit"})
			return
		}
	}
}
