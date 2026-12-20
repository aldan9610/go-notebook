package web

import (
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/aldan9610/go-notebook/internal/config"
)

func newTestServer(t *testing.T) *Server {
	t.Helper()
	cfg := config.FromEnv()
	cfg.DataDir = filepath.Join(t.TempDir(), "data")
	cfg.PythonRoot = filepath.Join(cfg.DataDir, "python")
	cfg.BunRoot = filepath.Join(cfg.DataDir, "bun")
	cfg.WorkDir = filepath.Join(t.TempDir(), "work")
	cfg.FilesRoot = ""
	cfg.ShareMode = "off"
	srv, err := NewServer(cfg, "test")
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	t.Cleanup(srv.Shutdown)
	return srv
}

func do(t *testing.T, srv *Server, method, url, body string, hdr map[string]string) (int, string) {
	t.Helper()
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, url, rd)
	if body != "" {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	res, err := srv.App().Test(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(b)
}

func TestIndexRendersWelcomeNotebook(t *testing.T) {
	srv := newTestServer(t)
	code, body := do(t, srv, "GET", "/", "", nil)
	if code != 200 {
		t.Fatalf("status %d", code)
	}
	for _, want := range []string{"code-cell", `id="files-panel"`, `/static/js/app.js?v=test`} {
		if !strings.Contains(body, want) {
			t.Errorf("index lacks %q", want)
		}
	}
	if strings.Contains(body, "{{") {
		t.Error("index contains an unrendered template action")
	}
}

func TestFilesPanelListsServerRoot(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("el explorador y sus rutas son POSIX de momento; pendiente portar a Windows")
	}
	srv := newTestServer(t)
	code, body := do(t, srv, "GET", "/ui/files?dir=/", "", nil)
	if code != 200 || !strings.Contains(body, "files-table") {
		t.Fatalf("status %d, table present: %v", code, strings.Contains(body, "files-table"))
	}
	// directories carry a trailing slash in their label
	if !strings.Contains(body, `>etc/<`) {
		t.Error("root listing does not show /etc")
	}
	if !strings.Contains(body, `name="dir" value="/"`) {
		t.Error("path input does not show the listed directory")
	}
}

func TestOriginGuardRejectsForeignOrigin(t *testing.T) {
	srv := newTestServer(t)
	if code, _ := do(t, srv, "POST", "/ui/notebooks", "name=x", map[string]string{"Origin": "http://evil.example"}); code != http.StatusForbidden {
		t.Errorf("foreign origin: got %d, want 403", code)
	}
	if code, _ := do(t, srv, "POST", "/ui/notebooks", "name=x", nil); code != http.StatusNoContent {
		t.Errorf("no origin (curl): got %d, want 204", code)
	}
}

func TestRunCellAndActivityPoll(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("las celdas bash son POSIX de momento; pendiente portar a Windows")
	}
	srv := newTestServer(t)
	if code, body := do(t, srv, "POST", "/ui/notebooks/welcome/cells/w-code-1/run", "source=echo+saludo-actividad", nil); code != 200 || !strings.Contains(body, `id="out-w-code-1"`) {
		t.Fatalf("run: status %d body %.200s", code, body)
	}
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		_, body := do(t, srv, "GET", "/ui/notebooks/welcome/activity", "", nil)
		if strings.Contains(body, "saludo-actividad") {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("activity poll never showed the cell output")
}

func TestRunPythonWithoutRuntimeOffersInstall(t *testing.T) {
	srv := newTestServer(t)
	code, body := do(t, srv, "POST", "/ui/notebooks/welcome/cells/w-code-3/run", "source=print(1)&language=python", nil)
	if code != 200 {
		t.Fatalf("status %d", code)
	}
	for _, want := range []string{`id="out-w-code-3"`, `hx-swap-oob="true"`, "Instalar Python"} {
		if !strings.Contains(body, want) {
			t.Errorf("fragment lacks %q", want)
		}
	}
}

func TestAddCellWrapsSectionForOutOfBandInsert(t *testing.T) {
	srv := newTestServer(t)
	code, body := do(t, srv, "POST", "/ui/notebooks/welcome/cells", "kind=text&after=w-code-1", nil)
	if code != 200 {
		t.Fatalf("status %d", code)
	}
	for _, want := range []string{`<div hx-swap-oob="afterend:#cell-w-code-1">`, `<section class="cell text-cell" id="cell-`} {
		if !strings.Contains(body, want) {
			t.Errorf("new cell fragment lacks %q: %.160s", want, body)
		}
	}
}

func TestMoveCellReportsOrder(t *testing.T) {
	srv := newTestServer(t)
	code, body := do(t, srv, "POST", "/ui/notebooks/welcome/cells/w-code-1/move", "delta=1", nil)
	// welcome order is w-text-1, w-code-1, w-text-2, ...: one step down
	// puts w-code-1 right after w-text-2.
	if code != 200 || !strings.Contains(body, `id="cell-order"`) || !strings.Contains(body, `data-order="w-text-1,w-text-2,w-code-1,w-code-2,`) {
		t.Fatalf("move: status %d body %.200s", code, body)
	}
}

// Values taken from the request must stay intact once the handler returns:
// Fiber only copies them when Immutable is set.
func TestRequestValuesAreImmutable(t *testing.T) {
	srv := newTestServer(t)
	if code, _ := do(t, srv, "PUT", "/ui/notebooks/welcome", "name=Bienvenida+a+go-notebook", nil); code != 204 {
		t.Fatalf("rename status %d", code)
	}
	do(t, srv, "POST", "/ui/notebooks/welcome/run", "mode=parallel", nil)
	do(t, srv, "GET", "/api/notebooks", "", nil)
	_, body := do(t, srv, "GET", "/api/notebooks", "", nil)
	if !strings.Contains(body, `"name":"Bienvenida a go-notebook"`) {
		t.Errorf("notebook name changed after later requests: %.200s", body)
	}
}

func TestHumanSize(t *testing.T) {
	cases := map[uint64]string{0: "0 B", 1023: "1023 B", 1024: "1.0 KB", 1536: "1.5 KB", 1048576: "1.0 MB", 4202995712: "3.9 GB", 10531131392: "9.8 GB", 1 << 40: "1.0 TB"}
	for n, want := range cases {
		if got := humanSizeU(n); got != want {
			t.Errorf("humanSizeU(%d) = %q, want %q", n, got, want)
		}
	}
	if got := humanSize(-5); got != "0 B" {
		t.Errorf("humanSize(-5) = %q", got)
	}
}
