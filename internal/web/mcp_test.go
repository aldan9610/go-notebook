package web

import (
	"encoding/json"
	"io"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// mcpPost sends one message to /mcp and returns the HTTP status and the
// decoded JSON-RPC envelope (empty map when the answer carries no body).
func mcpPost(t *testing.T, srv *Server, payload any) (int, map[string]any) {
	t.Helper()
	var body []byte
	switch p := payload.(type) {
	case string:
		body = []byte(p)
	default:
		var err error
		body, err = json.Marshal(payload)
		require.NoError(t, err)
	}
	req := httptest.NewRequest("POST", "/mcp", strings.NewReader(string(body)))
	req.Header.Set("Content-Type", "application/json")
	res, err := srv.App().Test(req)
	require.NoError(t, err)
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	out := map[string]any{}
	if len(raw) > 0 {
		require.NoError(t, json.Unmarshal(raw, &out), "cuerpo no JSON: %.200s", raw)
	}
	return res.StatusCode, out
}

// mcpCall invokes one tool and returns (isError, parsed payload).
func mcpCall(t *testing.T, srv *Server, name string, args map[string]any) (bool, map[string]any) {
	t.Helper()
	status, body := mcpPost(t, srv, map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "tools/call",
		"params": map[string]any{"name": name, "arguments": args},
	})
	require.Equal(t, 200, status, "envelope: %v", body)
	result, ok := body["result"].(map[string]any)
	require.True(t, ok, "respuesta sin result: %v", body)
	isErr, _ := result["isError"].(bool)
	content, ok := result["content"].([]any)
	require.True(t, ok, "resultado sin content: %v", result)
	require.NotEmpty(t, content)
	first, ok := content[0].(map[string]any)
	require.True(t, ok)
	text, _ := first["text"].(string)
	var payload map[string]any
	if strings.HasPrefix(text, "{") {
		require.NoError(t, json.Unmarshal([]byte(text), &payload), "tool text no JSON: %.200s", text)
	}
	return isErr, payload
}

func TestMCPInitializeHandshake(t *testing.T) {
	srv := newTestServer(t)
	status, body := mcpPost(t, srv, map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "initialize",
		"params": map[string]any{
			"protocolVersion": "2025-03-26",
			"capabilities":    map[string]any{},
			"clientInfo":      map[string]any{"name": "test-client", "version": "0"},
		},
	})
	require.Equal(t, 200, status)
	result := body["result"].(map[string]any)
	assert.Equal(t, "2025-03-26", result["protocolVersion"], "devuelve la versión que pide el cliente si se soporta")
	info := result["serverInfo"].(map[string]any)
	assert.Equal(t, "go-notebook", info["name"])
	_, hasTools := result["capabilities"].(map[string]any)["tools"]
	assert.True(t, hasTools)

	// Una versión desconocida cae a la última soportada del servidor.
	_, body = mcpPost(t, srv, map[string]any{
		"jsonrpc": "2.0", "id": 2, "method": "initialize",
		"params": map[string]any{"protocolVersion": "1999-01-01"},
	})
	assert.Equal(t, "2025-06-18", body["result"].(map[string]any)["protocolVersion"])
}

func TestMCPToolsList(t *testing.T) {
	srv := newTestServer(t)
	status, body := mcpPost(t, srv, map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/list"})
	require.Equal(t, 200, status)
	tools, ok := body["result"].(map[string]any)["tools"].([]any)
	require.True(t, ok)
	require.NotEmpty(t, tools)
	seen := map[string]bool{}
	for _, raw := range tools {
		tool := raw.(map[string]any)
		name := tool["name"].(string)
		assert.False(t, seen[name], "tool duplicada: %s", name)
		seen[name] = true
		schema := tool["inputSchema"].(map[string]any)
		assert.Equal(t, "object", schema["type"], "%s sin schema de objeto", name)
		assert.NotEmpty(t, tool["description"], "%s sin descripción", name)
	}
	for _, want := range []string{"list_notebooks", "get_notebook", "create_notebook", "delete_notebook",
		"add_cell", "update_cell", "delete_cell", "run_cell", "list_files", "read_file", "write_file", "server_status"} {
		assert.True(t, seen[want], "falta la tool %s", want)
	}
}

func TestMCPPingUnknownMethodAndParseErrors(t *testing.T) {
	srv := newTestServer(t)
	status, body := mcpPost(t, srv, map[string]any{"jsonrpc": "2.0", "id": 7, "method": "ping"})
	require.Equal(t, 200, status)
	_, ok := body["result"].(map[string]any)
	assert.True(t, ok)

	status, body = mcpPost(t, srv, map[string]any{"jsonrpc": "2.0", "id": 8, "method": "resources/list"})
	require.Equal(t, 200, status)
	errObj := body["error"].(map[string]any)
	assert.EqualValues(t, -32601, errObj["code"])

	// JSON roto: error de parseo con HTTP 400.
	status, body = mcpPost(t, srv, "{no soy json")
	require.Equal(t, 400, status)
	assert.EqualValues(t, -32700, body["error"].(map[string]any)["code"])

	// Batching deshabilitado (MCP 2025-06-18).
	status, body = mcpPost(t, srv, `[{"jsonrpc":"2.0","id":1,"method":"ping"}]`)
	require.Equal(t, 400, status)
	assert.EqualValues(t, -32600, body["error"].(map[string]any)["code"])

	// Notificación: 202 sin cuerpo.
	req := httptest.NewRequest("POST", "/mcp", strings.NewReader(
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`))
	req.Header.Set("Content-Type", "application/json")
	res, err := srv.App().Test(req)
	require.NoError(t, err)
	defer res.Body.Close()
	assert.Equal(t, 202, res.StatusCode)

	// GET y DELETE no son parte del transporte sin SSE: 405.
	get := httptest.NewRequest("GET", "/mcp", nil)
	getRes, err := srv.App().Test(get)
	require.NoError(t, err)
	defer getRes.Body.Close()
	assert.Equal(t, 405, getRes.StatusCode)

	del := httptest.NewRequest("DELETE", "/mcp", nil)
	delRes, err := srv.App().Test(del)
	require.NoError(t, err)
	defer delRes.Body.Close()
	assert.Equal(t, 405, delRes.StatusCode)
}

func TestMCPNotebookWorkflow(t *testing.T) {
	srv := newTestServer(t)

	isErr, payload := mcpCall(t, srv, "list_notebooks", nil)
	require.False(t, isErr)
	require.Nil(t, payload, "list_notebooks responde un array; se comprueba abajo por texto")

	status, body := mcpPost(t, srv, map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "tools/call",
		"params": map[string]any{"name": "list_notebooks"},
	})
	require.Equal(t, 200, status)
	text := body["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string)
	assert.Contains(t, text, "welcome", "el cuaderno de bienvenida aparece en el listado")

	// Crear un cuaderno y añadir una celda bash.
	isErr, payload = mcpCall(t, srv, "create_notebook", map[string]any{"name": "MCP test"})
	require.False(t, isErr)
	nbID := payload["id"].(string)
	require.NotEmpty(t, nbID)

	isErr, payload = mcpCall(t, srv, "add_cell", map[string]any{
		"notebook_id": nbID, "kind": "code", "language": "bash", "source": "echo mcp-run-ok",
	})
	require.False(t, isErr)
	cellID := payload["id"].(string)

	// Ejecutarla y esperar la salida.
	isErr, payload = mcpCall(t, srv, "run_cell", map[string]any{"notebook_id": nbID, "cell_id": cellID})
	require.False(t, isErr, "run_cell falló")
	assert.Equal(t, true, payload["finished"])
	assert.Equal(t, float64(0), payload["exitCode"])
	assert.Contains(t, payload["output"], "mcp-run-ok")

	// Editar la celda y leer el cuaderno completo.
	isErr, payload = mcpCall(t, srv, "update_cell", map[string]any{
		"notebook_id": nbID, "cell_id": cellID, "source": "echo cambiado",
	})
	require.False(t, isErr)
	assert.Equal(t, "echo cambiado", payload["source"])

	isErr, payload = mcpCall(t, srv, "get_notebook", map[string]any{"id": nbID})
	require.False(t, isErr)
	assert.Equal(t, "MCP test", payload["name"])
	cells := payload["cells"].([]any)
	require.Len(t, cells, 2, "la celda inicial + la añadida")

	// Borrar la celda añadida y luego el cuaderno.
	isErr, _ = mcpCall(t, srv, "delete_cell", map[string]any{"notebook_id": nbID, "cell_id": cellID})
	require.False(t, isErr)
	isErr, payload = mcpCall(t, srv, "get_notebook", map[string]any{"id": nbID})
	require.False(t, isErr)
	assert.Len(t, payload["cells"].([]any), 1)

	isErr, _ = mcpCall(t, srv, "delete_notebook", map[string]any{"id": nbID})
	require.False(t, isErr)
	isErr, payload = mcpCall(t, srv, "get_notebook", map[string]any{"id": nbID})
	require.True(t, isErr, "get_notebook tras borrar debe ser error de tool")
	require.Nil(t, payload)

	// Argumentos inválidos son errores de tool, no de protocolo.
	isErr, _ = mcpCall(t, srv, "add_cell", map[string]any{"notebook_id": "nb-fantasma", "kind": "code"})
	assert.True(t, isErr)
}

func TestMCPFilesRoundtrip(t *testing.T) {
	srv := newTestServer(t)
	dir := t.TempDir()
	target := filepath.Join(dir, "hola.txt")

	isErr, payload := mcpCall(t, srv, "write_file", map[string]any{
		"path": filepath.Join(dir, "sub", "hola.txt"), "content": "hola mcp",
	})
	require.False(t, isErr)
	assert.Equal(t, float64(len("hola mcp")), payload["bytes"])

	// write_file creó los directorios padres (create_dirs por defecto true).
	isErr, payload = mcpCall(t, srv, "read_file", map[string]any{"path": filepath.Join(dir, "sub", "hola.txt")})
	require.False(t, isErr)
	assert.Equal(t, "hola mcp", payload["text"])
	assert.Equal(t, true, payload["isText"])

	isErr, _ = mcpCall(t, srv, "write_file", map[string]any{"path": target, "content": "x"})
	require.False(t, isErr)
	status, body := mcpPost(t, srv, map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "tools/call",
		"params": map[string]any{"name": "list_files", "arguments": map[string]any{"path": dir}},
	})
	require.Equal(t, 200, status)
	text := body["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string)
	assert.Contains(t, text, "hola.txt")

	// Rutas que escapan o no existen: error de tool legible.
	isErr, _ = mcpCall(t, srv, "read_file", map[string]any{"path": filepath.Join(dir, "no-existe.txt")})
	assert.True(t, isErr)
}

func TestMCPServerStatus(t *testing.T) {
	srv := newTestServer(t)
	isErr, payload := mcpCall(t, srv, "server_status", nil)
	require.False(t, isErr)
	assert.Equal(t, "test", payload["version"], "la versión de test llega desde NewServer")
	assert.Contains(t, payload, "python_ready")
	assert.Contains(t, payload, "bun_ready")
	assert.Equal(t, false, payload["auth_required"], "sin NB_AUTH_TOKEN no hay auth")
	assert.NotContains(t, payload, "token", "nunca se expone el token configurado")
}
