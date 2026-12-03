// Package integration boots the real server and exercises the HTTP API.
package integration

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const binPath = "../bin/go-notebook"

func freePort(t *testing.T) int {
	t.Helper()
	l, err := listen()
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return portOf(l)
}

type serverProc struct {
	cmd  *exec.Cmd
	base string
	data string
}

func startServer(t *testing.T, extraArgs ...string) *serverProc {
	t.Helper()
	if _, err := os.Stat(binPath); err != nil {
		t.Fatalf("binary missing at %s: %v (run task build)", binPath, err)
	}
	port := freePort(t)
	data := t.TempDir()
	args := append([]string{binPath, "-port", fmt.Sprintf("%d", port), "-data", data}, extraArgs...)
	cmd := exec.Command(args[0], args[1:]...)
	logFile, err := os.Create(filepath.Join(t.TempDir(), "server.log"))
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	if err := cmd.Start(); err != nil {
		t.Fatalf("start server: %v", err)
	}
	base := fmt.Sprintf("http://127.0.0.1:%d", port)

	// wait for readiness
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		resp, err := http.Get(base + "/healthz")
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == 200 {
				t.Cleanup(func() {
					_ = cmd.Process.Kill()
					_, _ = cmd.Process.Wait()
				})
				return &serverProc{cmd: cmd, base: base, data: data}
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("server did not become ready; log:\n%s", readLog(logFile.Name()))
	return nil
}

func readLog(path string) string {
	b, _ := os.ReadFile(path)
	return string(b)
}

func TestHealthz(t *testing.T) {
	s := startServer(t)
	resp, err := http.Get(s.base + "/healthz")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("status %d", resp.StatusCode)
	}
	var body map[string]string
	_ = json.NewDecoder(resp.Body).Decode(&body)
	if body["status"] != "ok" {
		t.Fatalf("body = %v", body)
	}
}

func TestIndexServed(t *testing.T) {
	s := startServer(t)
	resp, err := http.Get(s.base + "/")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("status %d", resp.StatusCode)
	}
	body, _ := io.ReadAll(resp.Body)
	if !strings.Contains(string(body), "go-notebook") {
		t.Fatal("index.html does not reference go-notebook")
	}
}

func TestStaticAssetsEmbedded(t *testing.T) {
	s := startServer(t)
	for _, path := range []string{
		"/static/js/htmx.min.js",
		"/static/js/alpine.min.js",
		"/static/js/xterm.min.js",
		"/static/css/daisyui.css",
		"/static/css/xterm.min.css",
	} {
		resp, err := http.Get(s.base + path)
		if err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		if resp.StatusCode != 200 {
			t.Fatalf("%s: status %d (assets must be embedded, no CDN)", path, resp.StatusCode)
		}
		n, _ := io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		if n < 500 {
			t.Fatalf("%s: suspiciously small (%d bytes)", path, n)
		}
	}
}

func TestNotebookLifecycleAndExecution(t *testing.T) {
	s := startServer(t)

	// create notebook
	var nb struct {
		ID    string `json:"id"`
		Cells []struct {
			ID string `json:"id"`
		} `json:"cells"`
	}
	if err := apiJSON(t, "POST", s.base+"/api/notebooks",
		map[string]string{"name": "integration"}, &nb); err != nil {
		t.Fatal(err)
	}
	if nb.ID == "" || len(nb.Cells) != 1 {
		t.Fatalf("bad notebook: %+v", nb)
	}
	cellID := nb.Cells[0].ID

	// execute a bash cell
	execBody := map[string]string{
		"language": "bash",
		"source":   "echo integration-ok; echo to-stderr 1>&2",
	}
	var started map[string]any
	if err := apiJSON(t, "POST",
		fmt.Sprintf("%s/api/notebooks/%s/cells/%s/execute", s.base, nb.ID, cellID),
		execBody, &started); err != nil {
		t.Fatal(err)
	}

	// poll for completion
	deadline := time.Now().Add(15 * time.Second)
	var out struct {
		Status   string `json:"status"`
		Output   string `json:"output"`
		ExitCode int    `json:"exitCode"`
		Running  bool   `json:"running"`
	}
	for time.Now().Before(deadline) {
		if err := apiJSON(t, "GET",
			fmt.Sprintf("%s/api/notebooks/%s/cells/%s/output", s.base, nb.ID, cellID),
			nil, &out); err != nil {
			t.Fatal(err)
		}
		if !out.Running && out.Status != "running" {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	if out.Status != "done" {
		t.Fatalf("status=%s output=%q", out.Status, out.Output)
	}
	if !strings.Contains(out.Output, "integration-ok") {
		t.Fatalf("missing stdout: %q", out.Output)
	}
	if !strings.Contains(out.Output, "to-stderr") {
		t.Fatalf("missing stderr: %q", out.Output)
	}
}

func TestConcurrentCells(t *testing.T) {
	s := startServer(t)
	var nb struct {
		ID    string         `json:"id"`
		Cells []struct{ ID string } `json:"cells"`
	}
	if err := apiJSON(t, "POST", s.base+"/api/notebooks",
		map[string]string{"name": "concurrent"}, &nb); err != nil {
		t.Fatal(err)
	}
	// add a second cell
	var cell2 struct {
		ID string `json:"id"`
	}
	if err := apiJSON(t, "POST",
		fmt.Sprintf("%s/api/notebooks/%s/cells", s.base, nb.ID),
		map[string]any{"afterCellId": "", "language": "bash", "source": ""}, &cell2); err != nil {
		t.Fatal(err)
	}

	// launch both; each writes a timestamp when it finishes
	c1 := nb.Cells[0].ID
	src := `sleep 0.8; date +%%s%%3N`
	start := time.Now()
	for _, id := range []string{c1, cell2.ID} {
		var r map[string]any
		if err := apiJSON(t, "POST",
			fmt.Sprintf("%s/api/notebooks/%s/cells/%s/execute", s.base, nb.ID, id),
			map[string]string{"language": "bash", "source": src}, &r); err != nil {
			t.Fatal(err)
		}
	}
	_ = start

	// both must complete
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		allDone := true
		for _, id := range []string{c1, cell2.ID} {
			var o struct {
				Status string `json:"status"`
			}
			if err := apiJSON(t, "GET",
				fmt.Sprintf("%s/api/notebooks/%s/cells/%s/output", s.base, nb.ID, id), nil, &o); err != nil {
				t.Fatal(err)
			}
			if o.Status == "running" || o.Status == "idle" {
				allDone = false
			}
		}
		if allDone {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}

	// both done: total wall time must be < 2x sleep (concurrency proof
	// would be ~0.8s; sequential would be ~1.6s+; allow margin)
	elapsed := time.Since(start)
	if elapsed > 2*time.Second {
		t.Fatalf("cells appear to run sequentially: %v", elapsed)
	}
}

func TestFileExplorerCRUD(t *testing.T) {
	s := startServer(t)

	// write
	if err := apiJSON(t, "POST", s.base+"/api/files",
		map[string]string{"action": "write", "path": "demo.txt", "content": "aGVsbG8="}, nil); err != nil {
		t.Fatal(err)
	}
	// read
	var rd struct {
		Content string `json:"content"`
	}
	if err := apiJSON(t, "GET", s.base+"/api/files/read?path=demo.txt", nil, &rd); err != nil {
		t.Fatal(err)
	}
	if rd.Content != "hello" {
		t.Fatalf("content = %q", rd.Content)
	}
	// list
	var entries []map[string]any
	if err := apiJSON(t, "GET", s.base+"/api/files?dir=", nil, &entries); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, e := range entries {
		if e["name"] == "demo.txt" {
			found = true
		}
	}
	if !found {
		t.Fatalf("demo.txt not listed: %v", entries)
	}
	// download
	resp, err := http.Get(s.base + "/api/files/download?path=demo.txt")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(body) != "hello" {
		t.Fatalf("download = %q", body)
	}
	// delete
	if err := apiJSON(t, "POST", s.base+"/api/files",
		map[string]string{"action": "delete", "path": "demo.txt"}, nil); err != nil {
		t.Fatal(err)
	}
	// gone
	resp2, err := http.Get(s.base + "/api/files/read?path=demo.txt")
	if err != nil {
		t.Fatal(err)
	}
	resp2.Body.Close()
	if resp2.StatusCode != 400 {
		t.Fatalf("expected 400 after delete, got %d", resp2.StatusCode)
	}
}

func TestTraversalBlocked(t *testing.T) {
	s := startServer(t)
	resp, err := http.Get(s.base + "/api/files/read?path=../../etc/passwd")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 400 {
		t.Fatalf("expected 400, got %d", resp2Status(t, s, "/api/files?dir=../out")) // traversal everywhere blocked
	}
}

func resp2Status(t *testing.T, s *serverProc, path string) int {
	resp, err := http.Get(s.base + path)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	return resp.StatusCode
}

func TestZrokStatusEndpoint(t *testing.T) {
	s := startServer(t)
	var st struct {
		Enabled bool             `json:"enabled"`
		Shares  []map[string]any `json:"shares"`
	}
	if err := apiJSON(t, "GET", s.base+"/api/zrok/status", nil, &st); err != nil {
		t.Fatal(err)
	}
	if st.Enabled {
		t.Fatal("zrok should not be enabled without a token")
	}
}

func TestRuntimesStatus(t *testing.T) {
	s := startServer(t)
	var rt map[string]bool
	if err := apiJSON(t, "GET", s.base+"/api/runtimes/status", nil, &rt); err != nil {
		t.Fatal(err)
	}
	if _, ok := rt["python"]; !ok {
		t.Fatalf("runtimes status missing python: %v", rt)
	}
}

func TestStopCell(t *testing.T) {
	s := startServer(t)
	var nb struct {
		ID    string `json:"id"`
		Cells []struct{ ID string } `json:"cells"`
	}
	if err := apiJSON(t, "POST", s.base+"/api/notebooks",
		map[string]string{"name": "stop"}, &nb); err != nil {
		t.Fatal(err)
	}
	cellID := nb.Cells[0].ID
	if err := apiJSON(t, "POST",
		fmt.Sprintf("%s/api/notebooks/%s/cells/%s/execute", s.base, nb.ID, cellID),
		map[string]string{"language": "bash", "source": "sleep 30"}, nil); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	resp, err := http.Post(
		fmt.Sprintf("%s/api/notebooks/%s/cells/%s/stop", s.base, nb.ID, cellID),
		"application/json", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 204 {
		t.Fatalf("stop status %d", resp.StatusCode)
	}
	// poll until stopped
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		var o struct {
			Status string `json:"status"`
			Running bool `json:"running"`
		}
		if err := apiJSON(t, "GET",
			fmt.Sprintf("%s/api/notebooks/%s/cells/%s/output", s.base, nb.ID, cellID), nil, &o); err != nil {
			t.Fatal(err)
		}
		if !o.Running && o.Status == "stopped" {
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatal("cell was not stopped")
}

// ---- helpers ----

func apiJSON(t *testing.T, method, urlStr string, body any, out any) error {
	t.Helper()
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, urlStr, rd)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		b, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("%s %s: %d %s", method, urlStr, resp.StatusCode, b)
	}
	if out != nil {
		return json.NewDecoder(resp.Body).Decode(out)
	}
	return nil
}

var _ = url.Values{}
