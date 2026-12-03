// Package tmuxsrv runs cell executions inside tmux sessions using the
// gomux wrapper library, and bridges tmux pane output back to the engine.
package tmuxsrv

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/aldan9610/go-notebook/internal/notebook"
	"github.com/aldan9610/go-notebook/internal/runtimes"
	"github.com/wricardo/gomux"
)

// Markers delimit cell output inside the tmux pane. They are written by
// the run script only (never typed on the command line) so pane capture
// parsing is unambiguous.
const (
	startMarker = "__NB_START__"
	endMarker   = "__NB_END__"
	// socketFile is the tmux socket shared by every notebook session.
	socketFile = "nb.sock"
	// pollInterval is how often pane output is captured.
	pollInterval = 150 * time.Millisecond
)

// Runner implements notebook.Runner on top of tmux sessions.
//
// Each cell runs in a dedicated tmux session named nb-<notebook>-<cell>.
// The cell source is written to a script file; the session's pane runs
// it and prints start/end markers so output and the exit code can be
// recovered from the pane capture.
type Runner struct {
	// SocketDir is where the tmux socket lives.
	SocketDir string
	// Binary overrides the tmux executable (default: PATH lookup).
	Binary string
	// Runtimes resolves standalone interpreters for python/bun cells.
	Runtimes *runtimes.Manager
}

// NewRunner builds a tmux-backed runner.
func NewRunner(socketDir string, rt *runtimes.Manager) *Runner {
	return &Runner{SocketDir: socketDir, Runtimes: rt}
}

// SessionName returns the deterministic session name for a cell.
func SessionName(notebookID, cellID string) string {
	clean := func(s string) string {
		s = strings.ToLower(s)
		for _, ch := range []string{"_", ".", ":", " "} {
			s = strings.ReplaceAll(s, ch, "-")
		}
		return s
	}
	name := fmt.Sprintf("nb-%s-%s", clean(notebookID), clean(cellID))
	if len(name) > 45 { // tmux caps session names
		name = name[:45]
	}
	return name
}

// Run implements notebook.Runner using tmux.
func (r *Runner) Run(ctx context.Context, req notebook.RunRequest, out io.Writer) (int, error) {
	if err := r.checkAvailable(); err != nil {
		return -1, err
	}
	session := SessionName(req.NotebookID, req.CellID)
	socket := r.socketPath()

	// payload files live in the work dir
	workDir := req.WorkDir
	if workDir == "" {
		workDir, _ = os.Getwd()
	}
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		return -1, err
	}
	scriptFile, srcFile, err := writePayloads(req, workDir)
	if err != nil {
		return -1, err
	}
	defer func() {
		_ = os.Remove(scriptFile)
		if srcFile != "" {
			_ = os.Remove(srcFile)
		}
	}()

	// kill leftovers from a previous run of the same cell
	_ = r.direct(socket, "kill-session", "-t", session)

	w := &execWriter{socket: socket, binary: r.Binary}
	sess := gomux.NewSessionAttr(gomux.SessionAttr{Name: session, Directory: workDir}, w)
	window := sess.AddWindow("cell")
	if err := w.Err(); err != nil {
		return -1, fmt.Errorf("create tmux session %s: %w", session, err)
	}
	// run the script file in the pane (short command: no quoting hazards)
	window.Pane(0).Exec(fmt.Sprintf("sh '%s'", scriptFile))
	if err := w.Err(); err != nil {
		return -1, fmt.Errorf("send to pane: %w", err)
	}

	code, err := r.capture(ctx, socket, session, out)
	// always tear the session down
	_ = r.direct(socket, "kill-session", "-t", session)
	return code, err
}

// capture polls the pane until the end marker shows up, streaming body
// text to out. It returns the exit code embedded in the marker.
func (r *Runner) capture(ctx context.Context, socket, session string, out io.Writer) (int, error) {
	target := session + ":0.0"
	var emitted int
	deadline := time.Now().Add(24 * time.Hour)
	for {
		if ctx.Err() != nil {
			return 130, ctx.Err()
		}
		if time.Now().After(deadline) {
			return -1, fmt.Errorf("tmux cell timed out")
		}
		text, err := r.capturePane(socket, target)
		if err == nil {
			body, code, done := ParseCapture(text)
			if len(body) > emitted {
				_, _ = out.Write([]byte(body[emitted:]))
				emitted = len(body)
			}
			if done {
				return code, nil
			}
		}
		select {
		case <-ctx.Done():
			return 130, ctx.Err()
		case <-time.After(pollInterval):
		}
	}
}

// ParseCapture extracts the body between markers plus the exit code.
// Exposed for unit tests.
func ParseCapture(text string) (body string, code int, done bool) {
	i := strings.LastIndex(text, startMarker)
	if i < 0 {
		return "", 0, false
	}
	rest := text[i+len(startMarker):]
	j := strings.Index(rest, endMarker)
	if j < 0 {
		return strings.TrimPrefix(rest, "\n"), 0, false
	}
	body = rest[:j]
	body = strings.TrimPrefix(body, "\n")
	_, _ = fmt.Sscanf(rest[j:], endMarker+"%d", &code)
	return body, code, true
}

// writePayloads creates the run script (and interpreter source file for
// python/bun). It returns the script path and (when used) the source path.
func writePayloads(req notebook.RunRequest, workDir string) (string, string, error) {
	srcFile := ""
	var b strings.Builder
	b.WriteString("printf '" + startMarker + "\\n'\n")
	switch req.Language {
	case notebook.LangBash:
		// user code runs inside a subshell so `exit n` inside it cannot
		// skip the end marker
		b.WriteString("(\n")
		b.WriteString(req.Source)
		b.WriteString("\n)\n")
		b.WriteString("ec=$?\n")
	default:
		// interpreter argv comes from RunRequest.Argv
		argv := req.Argv
		if len(argv) == 0 {
			argv = notebook.DefaultInterpreter(req.Language)
		}
		ext := "txt"
		switch req.Language {
		case notebook.LangPython:
			ext = "py"
		case notebook.LangBun:
			ext = "js"
		}
		srcFile = filepath.Join(workDir, fmt.Sprintf(".nb-src-%s.%s", req.CellID, ext))
		if err := os.WriteFile(srcFile, []byte(req.Source), 0o644); err != nil {
			return "", "", err
		}
		quoted := make([]string, 0, len(argv)+1)
		for _, a := range argv {
			quoted = append(quoted, "'"+a+"'")
		}
		quoted = append(quoted, "'"+srcFile+"'")
		b.WriteString(strings.Join(quoted, " "))
		b.WriteString("\n")
		b.WriteString("ec=$?\n")
	}
	b.WriteString("printf '" + endMarker + "%d\\n' \"$ec\"\n")

	scriptFile := filepath.Join(workDir, fmt.Sprintf(".nb-run-%s.sh", req.CellID))
	if err := os.WriteFile(scriptFile, []byte(b.String()), 0o755); err != nil {
		return "", "", err
	}
	return scriptFile, srcFile, nil
}

// execWriter turns the tmux command lines gomux emits into real tmux
// invocations on the shared socket.
type execWriter struct {
	socket   string
	binary   string
	mu       sync.Mutex
	pending  []byte
	firstErr error
}

// Err returns the first tmux command failure, if any.
func (w *execWriter) Err() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.firstErr
}

// Write buffers data and executes every complete "tmux ..." line.
func (w *execWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.pending = append(w.pending, p...)
	for {
		i := bytes.IndexByte(w.pending, '\n')
		if i < 0 {
			break
		}
		line := strings.TrimSpace(string(w.pending[:i]))
		w.pending = w.pending[i+1:]
		if line == "" || !strings.HasPrefix(line, "tmux ") {
			continue
		}
		w.runLocked(line)
	}
	return len(p), nil
}

func (w *execWriter) runLocked(line string) {
	bin := w.binary
	if bin == "" {
		bin = "tmux"
	}
	full := bin + " -S " + w.socket + " " + strings.TrimPrefix(line, "tmux ")
	cmd := exec.Command("sh", "-c", full)
	out, err := cmd.CombinedOutput()
	if err != nil && w.firstErr == nil {
		w.firstErr = fmt.Errorf("%s: %w: %s", line, err, bytes.TrimSpace(out))
	}
}

// socketPath is the shared tmux socket.
func (r *Runner) socketPath() string {
	return filepath.Join(r.SocketDir, socketFile)
}

// checkAvailable verifies tmux is installed.
func (r *Runner) checkAvailable() error {
	bin := r.Binary
	if bin == "" {
		bin = "tmux"
	}
	if _, err := exec.LookPath(bin); err != nil {
		return fmt.Errorf("tmux binary not found (install tmux or set NB_TMUX_BIN): %w", err)
	}
	return nil
}

// direct runs a tmux command on the shared socket, returning combined output.
func (r *Runner) direct(socket string, args ...string) error {
	bin := r.Binary
	if bin == "" {
		bin = "tmux"
	}
	out, err := exec.Command(bin, append([]string{"-S", socket}, args...)...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("tmux %v: %w: %s", args, err, bytes.TrimSpace(out))
	}
	return nil
}

// capturePane returns the full history of a pane.
func (r *Runner) capturePane(socket, target string) (string, error) {
	bin := r.Binary
	if bin == "" {
		bin = "tmux"
	}
	out, err := exec.Command(bin, "-S", socket,
		"capture-pane", "-p", "-t", target, "-S", "-100000").Output()
	if err != nil {
		return "", err
	}
	return string(out), nil
}

// ListSessions returns active session names on the shared socket.
func (r *Runner) ListSessions() ([]string, error) {
	if err := r.checkAvailable(); err != nil {
		return nil, err
	}
	socket := r.socketPath()
	bin := r.Binary
	if bin == "" {
		bin = "tmux"
	}
	out, err := exec.Command(bin, "-S", socket, "list-sessions", "-F", "#S").Output()
	if err != nil {
		return nil, err // no server running -> no sessions
	}
	var names []string
	for _, l := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if l != "" {
			names = append(names, l)
		}
	}
	return names, nil
}

// KillSession terminates one session by name.
func (r *Runner) KillSession(name string) error {
	if err := r.checkAvailable(); err != nil {
		return err
	}
	return r.direct(r.socketPath(), "kill-session", "-t", name)
}
