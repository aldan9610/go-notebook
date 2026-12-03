package integration

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The integration tests boot the real binary and drive it over HTTP the
// same way the browser does.
var (
	baseURL string
	client  = &http.Client{Timeout: 10 * time.Second}
)

func freePort() int {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		panic(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "go-notebook-it")
	if err != nil {
		panic(err)
	}
	defer os.RemoveAll(dir)
	bin := filepath.Join(dir, "go-notebook")
	// go runs with the package directory as cwd
	cmd := exec.Command("go", "build", "-o", bin, filepath.Join("..", "cmd", "server"))
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOFLAGS=-mod=vendor")
	if out, err := cmd.CombinedOutput(); err != nil {
		fmt.Fprintf(os.Stderr, "build: %v\n%s", err, out)
		os.Exit(1)
	}
	port := freePort()
	srv := exec.Command(bin, "-port", fmt.Sprint(port), "-data", filepath.Join(dir, "data"), "-work-dir", filepath.Join(dir, "work"))
	srv.Stdout, srv.Stderr = os.Stderr, os.Stderr
	if err := srv.Start(); err != nil {
		fmt.Fprintf(os.Stderr, "start: %v\n", err)
		os.Exit(1)
	}
	baseURL = fmt.Sprintf("http://127.0.0.1:%d", port)
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		res, err := client.Get(baseURL + "/healthz")
		if err == nil {
			res.Body.Close()
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	code := m.Run()
	_ = srv.Process.Kill()
	_ = srv.Wait()
	os.Exit(code)
}

func get(t *testing.T, path string) (int, string) {
	t.Helper()
	res, err := client.Get(baseURL + path)
	if err != nil {
		t.Fatalf("GET %s: %v", path, err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(b)
}

func post(t *testing.T, path, body string) (int, string) {
	t.Helper()
	res, err := client.Post(baseURL+path, "application/x-www-form-urlencoded", strings.NewReader(body))
	if err != nil {
		t.Fatalf("POST %s: %v", path, err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(b)
}

func TestPageAndStaticAssets(t *testing.T) {
	code, body := get(t, "/")
	if code != 200 || !strings.Contains(body, "code-cell") {
		t.Fatalf("index: status %d", code)
	}
	if code, _ := get(t, "/static/js/app.js"); code != 200 {
		t.Errorf("app.js: status %d", code)
	}
	if code, _ := get(t, "/static/css/app.css"); code != 200 {
		t.Errorf("app.css: status %d", code)
	}
}

func TestFileBrowserShowsWholeServer(t *testing.T) {
	code, body := get(t, "/api/files?dir=/")
	if code != 200 {
		t.Fatalf("status %d", code)
	}
	var listing struct {
		Path    string `json:"path"`
		Entries []struct {
			Name string `json:"name"`
		} `json:"entries"`
	}
	if err := json.Unmarshal([]byte(body), &listing); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if listing.Path != "/" || len(listing.Entries) < 10 {
		t.Fatalf("unexpected root listing: %+v", listing)
	}
	code, body = get(t, "/ui/files?dir=/")
	if code != 200 || !strings.Contains(body, "files-table") {
		t.Errorf("files panel: status %d", code)
	}
}

func TestRunCellThroughAPI(t *testing.T) {
	if code, _ := post(t, "/ui/notebooks/welcome/cells/w-code-1/run", "source=echo+integracion-ok"); code != 200 {
		t.Fatalf("run: status %d", code)
	}
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		_, body := get(t, "/api/notebooks/welcome/cells/w-code-1")
		var cell struct {
			Output string `json:"output"`
		}
		if json.Unmarshal([]byte(body), &cell) == nil && strings.Contains(cell.Output, "integracion-ok") {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("cell output never appeared")
}
