package web

// MCP (Model Context Protocol) endpoint: exposes the notebook as tools so
// AI agents can interact with the app over HTTP.
//
// Transport: MCP "Streamable HTTP" — JSON-RPC 2.0 messages POSTed to /mcp,
// answered with a single application/json response (the streaming SSE
// variant is optional and not needed for this request/response workload).
// The endpoint is stateless: no session header, no SSE stream (GET/DELETE
// answer 405 as the spec requires).
//
// Security: /mcp sits behind the same middleware as every other route —
// originGuard (non-browser clients pass) and authGuard (when NB_AUTH_TOKEN
// is set, agents must send Authorization: Bearer <token> or NB-Token).

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/aldan9610/go-notebook/internal/filesrv"
	"github.com/aldan9610/go-notebook/internal/notebook"
	"github.com/gofiber/fiber/v3"
)

// mcpVersion is the latest protocol revision this server speaks; a client
// asking for an older supported one gets that one back.
const mcpVersion = "2025-06-18"

var mcpSupported = []string{"2025-06-18", "2025-03-26", "2024-11-05"}

// registerMCP wires the MCP endpoint (behind the global guards).
func (s *Server) registerMCP(app *fiber.App) {
	app.Post("/mcp", s.mcpHTTP)
	app.Get("/mcp", func(c fiber.Ctx) error {
		return fiber.NewError(fiber.StatusMethodNotAllowed,
			"este servidor MCP no ofrece stream SSE: usa POST con JSON-RPC")
	})
	app.Delete("/mcp", func(c fiber.Ctx) error {
		return fiber.NewError(fiber.StatusMethodNotAllowed,
			"sesión sin estado: no hay nada que cerrar")
	})
}

// mcpRequest is one JSON-RPC message; a notification has no ID member.
type mcpRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
	ID      json.RawMessage `json:"id"`
}

// mcpError is a JSON-RPC protocol error (not a tool failure).
type mcpError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// JSON-RPC reserved codes used here.
const (
	mcpParseError     = -32700
	mcpInvalidRequest = -32600
	mcpMethodNotFound = -32601
	mcpInvalidParams  = -32602
)

// mcpHTTP answers one JSON-RPC message per POST.
func (s *Server) mcpHTTP(c fiber.Ctx) error {
	c.Set(fiber.HeaderContentType, "application/json")
	body := c.Body()
	// MCP 2025-06-18 removed batching: an array is invalid regardless of
	// its contents, so reject it before trying to decode a single message.
	if len(body) > 0 && body[0] == '[' {
		return s.mcpRespond(c, fiber.StatusBadRequest, map[string]any{
			"jsonrpc": "2.0", "id": nil,
			"error": mcpError{mcpInvalidRequest, "batching no soportado: envía un mensaje por petición"},
		})
	}
	var req mcpRequest
	if err := json.Unmarshal(body, &req); err != nil {
		return s.mcpRespond(c, fiber.StatusBadRequest, map[string]any{
			"jsonrpc": "2.0", "id": nil,
			"error": mcpError{mcpParseError, "JSON no válido: " + err.Error()},
		})
	}
	if req.ID == nil || req.Method == "" {
		// A notification (or junk without a method): nothing to answer.
		return c.Status(fiber.StatusAccepted).Send(nil)
	}
	var id any
	_ = json.Unmarshal(req.ID, &id)

	switch {
	case req.Method == "initialize":
		return s.mcpRespond(c, fiber.StatusOK, s.mcpInitialize(id, req.Params))
	case req.Method == "ping":
		return s.mcpRespond(c, fiber.StatusOK, map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{}})
	case req.Method == "tools/list":
		return s.mcpRespond(c, fiber.StatusOK, map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"tools": s.mcpTools()}})
	case req.Method == "tools/call":
		return s.mcpRespond(c, fiber.StatusOK, s.mcpCallTool(id, req.Params))
	case strings.HasPrefix(req.Method, "notifications/"):
		return c.Status(fiber.StatusAccepted).Send(nil)
	default:
		return s.mcpRespond(c, fiber.StatusOK, map[string]any{
			"jsonrpc": "2.0", "id": id,
			"error": mcpError{mcpMethodNotFound, "método desconocido: " + req.Method},
		})
	}
}

// mcpRespond marshals payload as the JSON-RPC response with the HTTP code.
func (s *Server) mcpRespond(c fiber.Ctx, status int, payload map[string]any) error {
	data, err := json.Marshal(payload)
	if err != nil {
		data, _ = json.Marshal(map[string]any{
			"jsonrpc": "2.0", "id": nil,
			"error": mcpError{mcpInvalidRequest, "respuesta no serializable"},
		})
	}
	return c.Status(status).Send(data)
}

// mcpInitialize performs the MCP handshake.
func (s *Server) mcpInitialize(id any, params json.RawMessage) map[string]any {
	var p struct {
		ProtocolVersion string `json:"protocolVersion"`
	}
	_ = json.Unmarshal(params, &p)
	version := mcpVersion
	for _, v := range mcpSupported {
		if p.ProtocolVersion == v {
			version = v
			break
		}
	}
	return map[string]any{
		"jsonrpc": "2.0", "id": id,
		"result": map[string]any{
			"protocolVersion": version,
			"capabilities":    map[string]any{"tools": map[string]any{"listChanged": false}},
			"serverInfo":      map[string]any{"name": "go-notebook", "version": s.version},
			"instructions": "Servidor MCP de go-notebook: crea y edita cuadernos, ejecuta celdas " +
				"bash/python/bun y espera su salida, y opera el explorador de archivos del " +
				"servidor. Todas las tools devuelven JSON como texto.",
		},
	}
}

// mcpTool is one entry of tools/list.
type mcpTool struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
}

func mcpProp(desc string) map[string]any { return map[string]any{"type": "string", "description": desc} }

func mcpEnum(desc string, values ...string) map[string]any {
	return map[string]any{"type": "string", "description": desc, "enum": values}
}

// mcpSchema assembles an object JSON schema.
func mcpSchema(required []string, props map[string]any) map[string]any {
	return map[string]any{
		"type":       "object",
		"properties": props,
		"required":   required,
	}
}

// mcpTools lists every tool the agents can call.
func (s *Server) mcpTools() []mcpTool {
	return []mcpTool{
		{Name: "list_notebooks", Description: "Lista los cuadernos del servidor: id, nombre y número de celdas.",
			InputSchema: mcpSchema(nil, map[string]any{})},
		{Name: "get_notebook", Description: "Devuelve un cuaderno completo: nombre y todas sus celdas (fuente, estado, salida y código de salida).",
			InputSchema: mcpSchema([]string{"id"}, map[string]any{"id": mcpProp("identificador del cuaderno")})},
		{Name: "create_notebook", Description: "Crea un cuaderno nuevo con una celda bash vacía y devuelve su id.",
			InputSchema: mcpSchema(nil, map[string]any{"name": mcpProp("nombre del cuaderno")})},
		{Name: "delete_notebook", Description: "Borra un cuaderno y su archivo en disco. Detiene sus celdas en ejecución.",
			InputSchema: mcpSchema([]string{"id"}, map[string]any{"id": mcpProp("identificador del cuaderno")})},
		{Name: "add_cell", Description: "Añade una celda al cuaderno (por defecto al final) y devuelve su snapshot.",
			InputSchema: mcpSchema([]string{"notebook_id", "kind"}, map[string]any{
				"notebook_id": mcpProp("identificador del cuaderno"),
				"kind":        mcpEnum("code (ejecutable) o text (markdown)", "code", "text"),
				"language":    mcpEnum("solo para kind=code", "bash", "python", "bun"),
				"source":      mcpProp("contenido inicial de la celda"),
				"after":       mcpProp("id de la celda tras la que insertar; vacío = al final"),
			})},
		{Name: "update_cell", Description: "Edita fuente, lenguaje o tipo de una celda existente.",
			InputSchema: mcpSchema([]string{"notebook_id", "cell_id"}, map[string]any{
				"notebook_id": mcpProp("identificador del cuaderno"),
				"cell_id":     mcpProp("identificador de la celda"),
				"source":      mcpProp("nueva fuente"),
				"language":    mcpEnum("nuevo lenguaje", "bash", "python", "bun"),
				"kind":        mcpEnum("nuevo tipo", "code", "text"),
			})},
		{Name: "delete_cell", Description: "Borra una celda del cuaderno.",
			InputSchema: mcpSchema([]string{"notebook_id", "cell_id"}, map[string]any{
				"notebook_id": mcpProp("identificador del cuaderno"),
				"cell_id":     mcpProp("identificador de la celda"),
			})},
		{Name: "run_cell", Description: "Ejecuta una celda de código y espera a que termine (o hasta el timeout). Devuelve la salida y el código de salida.",
			InputSchema: mcpSchema([]string{"notebook_id", "cell_id"}, map[string]any{
				"notebook_id": mcpProp("identificador del cuaderno"),
				"cell_id":     mcpProp("identificador de la celda"),
				"timeout_s":   map[string]any{"type": "integer", "description": "segundos de espera (30 por defecto, máximo 300)", "minimum": 1, "maximum": 300},
			})},
		{Name: "list_files", Description: "Lista un directorio del servidor (raíz por defecto): entradas, orden y si es escribible.",
			InputSchema: mcpSchema(nil, map[string]any{"path": mcpProp("ruta absoluta o relativa a la raíz; vacía = raíz")})},
		{Name: "read_file", Description: "Lee un archivo del servidor; los de texto devuelven su contenido y los binarios solo metadatos.",
			InputSchema: mcpSchema([]string{"path"}, map[string]any{
				"path":      mcpProp("ruta del archivo"),
				"max_chars": map[string]any{"type": "integer", "description": "recorta el texto a este tamaño", "minimum": 1},
			})},
		{Name: "write_file", Description: "Crea o sobrescribe un archivo de texto en el servidor.",
			InputSchema: mcpSchema([]string{"path", "content"}, map[string]any{
				"path":        mcpProp("ruta del archivo"),
				"content":     mcpProp("contenido completo a escribir"),
				"create_dirs": map[string]any{"type": "boolean", "description": "crea los directorios padres si faltan (true por defecto)"},
			})},
		{Name: "server_status", Description: "Estado del servidor: versión, tiempo encendido, runtimes instalados y modo de autenticación.",
			InputSchema: mcpSchema(nil, map[string]any{})},
	}
}

// mcpCallTool parses params and dispatches to the tool handler.
func (s *Server) mcpCallTool(id any, params json.RawMessage) map[string]any {
	var p struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}
	if err := json.Unmarshal(params, &p); err != nil || p.Name == "" {
		return map[string]any{
			"jsonrpc": "2.0", "id": id,
			"error": mcpError{mcpInvalidParams, "params debe ser {name, arguments}"},
		}
	}
	args := map[string]any{}
	if len(p.Arguments) > 0 {
		if err := json.Unmarshal(p.Arguments, &args); err != nil {
			return map[string]any{
				"jsonrpc": "2.0", "id": id,
				"error": mcpError{mcpInvalidParams, "arguments debe ser un objeto: " + err.Error()},
			}
		}
	}
	// Immutable: the tool handlers keep strings in cells and notebooks that
	// outlive this request.
	result, toolErr := s.mcpRunTool(p.Name, args)
	if toolErr != nil {
		return map[string]any{
			"jsonrpc": "2.0", "id": id,
			"result": map[string]any{
				"content": []map[string]any{{"type": "text", "text": toolErr.Error()}},
				"isError": true,
			},
		}
	}
	text, _ := json.MarshalIndent(result, "", "  ")
	return map[string]any{
		"jsonrpc": "2.0", "id": id,
		"result": map[string]any{
			"content": []map[string]any{{"type": "text", "text": string(text)}},
		},
	}
}

// toolError marks a tool failure (isError: true in the result).
type toolError struct{ err error }

func (e toolError) Error() string { return e.err.Error() }

func fail(format string, a ...any) error { return toolError{fmt.Errorf(format, a...)} }

// mcpRunTool executes one tool by name. Unknown tools are a tool error, not
// a protocol error (the spec routes them through isError).
func (s *Server) mcpRunTool(name string, args map[string]any) (any, error) {
	switch name {
	case "list_notebooks":
		out := []map[string]any{}
		for _, nb := range s.registry.List() {
			out = append(out, map[string]any{"id": nb.ID(), "name": nb.Name(), "cells": len(nb.Cells())})
		}
		return out, nil

	case "get_notebook":
		nb, err := s.mcpNotebook(args)
		if err != nil {
			return nil, err
		}
		cells := []apiCell{}
		for _, cell := range nb.Cells() {
			cells = append(cells, s.apiCellOf(nb, cell))
		}
		return map[string]any{"id": nb.ID(), "name": nb.Name(), "cells": cells}, nil

	case "create_notebook":
		name := argString(args, "name")
		if name == "" {
			name = "Cuaderno sin título"
		}
		nb := notebook.NewNotebook(fmt.Sprintf("nb-%d", time.Now().UnixNano()), name)
		nb.InsertCellAfter("", notebook.NewCell(s.newID(), notebook.LangBash))
		s.registry.Save(nb)
		s.persist(nb)
		return map[string]any{"id": nb.ID(), "name": nb.Name()}, nil

	case "delete_notebook":
		nb, err := s.mcpNotebook(args)
		if err != nil {
			return nil, err
		}
		s.cancelSequential(nb.ID())
		s.engine.StopAll(nb.ID())
		s.registry.Delete(nb.ID())
		if err := s.store.DeleteNotebook(nb.ID()); err != nil && !notFoundErr(err) {
			s.log.Printf("mcp delete notebook %s: %v", nb.ID(), err)
		}
		return map[string]any{"deleted": nb.ID()}, nil

	case "add_cell":
		nb, err := s.mcpNotebook(args)
		if err != nil {
			return nil, err
		}
		kind := argString(args, "kind")
		if kind == "" {
			kind = string(notebook.KindCode)
		}
		var cell *notebook.Cell
		if kind == string(notebook.KindText) {
			cell = notebook.NewTextCell(s.newID())
		} else if kind == string(notebook.KindCode) {
			lang := notebook.LangBash
			if v := argString(args, "language"); v != "" {
				lang = notebook.Language(v)
			}
			if !notebook.IsValidLanguage(lang) {
				return nil, fail("lenguaje no válido %q (bash, python o bun)", lang)
			}
			cell = notebook.NewCell(s.newID(), lang)
		} else {
			return nil, fail("kind no válido %q (code o text)", kind)
		}
		if src, ok := args["source"]; ok {
			if v, ok := src.(string); ok {
				cell.SetSource(v)
			}
		}
		switch after := argString(args, "after"); after {
		case "":
			nb.InsertCellAfter("", cell)
		default:
			if nb.CellByID(after) == nil {
				return nil, fail("la celda %q no existe en %q", after, nb.ID())
			}
			nb.InsertCellAfter(after, cell)
		}
		s.persist(nb)
		return s.apiCellOf(nb, cell), nil

	case "update_cell":
		nb, cell, err := s.mcpCell(args)
		if err != nil {
			return nil, err
		}
		if v, ok := args["source"]; ok {
			if str, ok := v.(string); ok {
				cell.SetSource(str)
			} else {
				return nil, fail("source debe ser una cadena")
			}
		}
		if v := argString(args, "language"); v != "" {
			lang := notebook.Language(v)
			if !notebook.IsValidLanguage(lang) {
				return nil, fail("lenguaje no válido %q (bash, python o bun)", lang)
			}
			cell.SetLanguage(lang)
		}
		if v := argString(args, "kind"); v != "" {
			kind := notebook.CellKind(v)
			if !notebook.IsValidKind(kind) {
				return nil, fail("kind no válido %q (code o text)", v)
			}
			cell.SetKind(kind)
		}
		s.persist(nb)
		return s.apiCellOf(nb, cell), nil

	case "delete_cell":
		nb, cell, err := s.mcpCell(args)
		if err != nil {
			return nil, err
		}
		s.engine.Stop(nb.ID(), cell.ID())
		nb.RemoveCell(cell.ID())
		s.persist(nb)
		return map[string]any{"deleted": cell.ID()}, nil

	case "run_cell":
		nb, cell, err := s.mcpCell(args)
		if err != nil {
			return nil, err
		}
		if cell.Kind() != notebook.KindCode {
			return nil, fail("la celda %s es de texto: no se ejecuta", cell.ID())
		}
		s.persist(nb)
		handle, err := s.engine.Execute(nb, cell, s.cfg.WorkDir, nil)
		if err != nil {
			var missing notebook.ErrRuntimeMissing
			if errors.As(err, &missing) {
				return nil, fail("el runtime %s no está instalado: instálalo desde la UI (botón Instalar en la salida de la celda)", missing.Language)
			}
			return nil, fail("no se pudo ejecutar: %v", err)
		}
		timeout := 30 * time.Second
		if v, ok := args["timeout_s"]; ok {
			switch n := v.(type) {
			case float64:
				if n >= 1 && n <= 300 {
					timeout = time.Duration(n * float64(time.Second))
				}
			case string:
				if secs, err := strconv.Atoi(n); err == nil && secs >= 1 && secs <= 300 {
					timeout = time.Duration(secs) * time.Second
				}
			}
		}
		select {
		case <-handle.Done:
			snap := cell.Snapshot()
			elapsed := int64(0)
			if snap.StartedAt != nil {
				elapsed = time.Since(*snap.StartedAt).Milliseconds()
			}
			return map[string]any{
				"cell":       snap,
				"finished":   true,
				"exitCode":   snap.ExitCode,
				"output":     snap.Output,
				"truncated":  snap.OutputTruncated,
				"elapsed_ms": elapsed,
			}, nil
		case <-time.After(timeout):
			snap := cell.Snapshot()
			return map[string]any{
				"cell":     snap,
				"finished": false,
				"note": fmt.Sprintf("la celda sigue en ejecución tras %s: sondea de nuevo con get_notebook o párala con stop (la UI)",
					timeout),
			}, nil
		}

	case "list_files":
		path := argString(args, "path")
		listing, err := s.files.List(path, filesrv.ListOptions{})
		if err != nil {
			return nil, fail("list_files: %v", err)
		}
		return listing, nil

	case "read_file":
		path := argString(args, "path")
		if path == "" {
			return nil, fail("path es obligatorio")
		}
		fc, err := s.files.Read(path)
		if err != nil {
			return nil, fail("read_file: %v", err)
		}
		if max := argInt(args, "max_chars"); max > 0 && len(fc.Text) > max {
			fc.Text = fc.Text[:max] + "\n… [recortado por max_chars]"
			fc.Truncated = true
		}
		return fc, nil

	case "write_file":
		path := argString(args, "path")
		content, _ := args["content"].(string)
		if path == "" {
			return nil, fail("path es obligatorio")
		}
		createDirs := true
		if v, ok := args["create_dirs"].(bool); ok {
			createDirs = v
		}
		if err := s.files.Write(path, []byte(content), createDirs); err != nil {
			return nil, fail("write_file: %v", err)
		}
		return map[string]any{"written": path, "bytes": len(content)}, nil

	case "server_status":
		return map[string]any{
			"version":         s.version,
			"uptime_s":        int(time.Since(s.started).Seconds()),
			"notebooks":       len(s.registry.List()),
			"python_ready":    s.rt.IsPythonReady(),
			"bun_ready":       s.rt.IsBunReady(),
			"tmux_available":  s.tmuxOK,
			"data_dir":        s.cfg.DataDir,
			"work_dir":        s.cfg.WorkDir,
			"auth_required":   s.cfg.AuthToken != "",
			"mcp_protocol":    mcpVersion,
		}, nil

	default:
		return nil, fail("tool desconocida %q: consulta tools/list", name)
	}
}

// mcpNotebook resolves the notebook_id argument (get_notebook and
// delete_notebook also accept the bare "id" spelling).
func (s *Server) mcpNotebook(args map[string]any) (*notebook.Notebook, error) {
	id := argString(args, "notebook_id")
	if id == "" {
		id = argString(args, "id")
	}
	if id == "" {
		return nil, fail("notebook_id es obligatorio")
	}
	nb, err := s.registry.Get(id)
	if err != nil {
		return nil, fail("el cuaderno %q no existe: usa list_notebooks", id)
	}
	return nb, nil
}

// mcpCell resolves notebook_id + cell_id arguments.
func (s *Server) mcpCell(args map[string]any) (*notebook.Notebook, *notebook.Cell, error) {
	nb, err := s.mcpNotebook(args)
	if err != nil {
		return nil, nil, err
	}
	cellID := argString(args, "cell_id")
	if cellID == "" {
		return nil, nil, fail("cell_id es obligatorio")
	}
	cell := nb.CellByID(cellID)
	if cell == nil {
		return nil, nil, fail("la celda %q no existe en %q", cellID, nb.ID())
	}
	return nb, cell, nil
}

// argString reads a string argument ("" when absent or not a string).
func argString(args map[string]any, key string) string {
	if v, ok := args[key].(string); ok {
		return v
	}
	return ""
}

// argInt reads an integer argument encoded as number or string.
func argInt(args map[string]any, key string) int {
	switch v := args[key].(type) {
	case float64:
		return int(v)
	case string:
		n, _ := strconv.Atoi(v)
		return n
	}
	return 0
}
