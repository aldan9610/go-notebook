package notebook

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/aldan9610/go-notebook/internal/runtimes"
)

// MaxOutputBytes caps cell output kept in memory (per cell). Longer output
// is truncated with a marker.
const MaxOutputBytes = 1 << 20 // 1 MiB

// Runner is the interface the engine uses to actually execute a cell
// program. It allows tmux-backed execution and plain process execution to
// be swapped in tests.
type Runner interface {
	// Run starts the program, streaming merged output into out, and
	// returns the exit code. ctx cancellation stops the run.
	Run(ctx context.Context, req RunRequest, out io.Writer) (int, error)
}

// RunRequest describes one cell execution.
type RunRequest struct {
	// NotebookID and CellID identify the originating cell (used for
	// session naming and logs).
	NotebookID string
	CellID     string
	// Language: bash | python | bun.
	Language Language
	// Source is the code to execute.
	Source string
	// WorkDir is the working directory (created by the engine).
	WorkDir string
	// Env holds extra environment variables.
	Env []string
	// Argv is the resolved interpreter command for python/bun cells
	// (used by tmux runner; empty for bash).
	Argv []string
}

// DefaultInterpreter returns a fallback interpreter argv for a language.
func DefaultInterpreter(lang Language) []string {
	switch lang {
	case LangPython:
		return []string{"python3"}
	case LangBun:
		return []string{"bun", "run"}
	}
	return nil
}

// ProcessRunner executes cells as plain OS processes. Bash cells run via
// the configured shell; python and bun cells run the standalone binaries
// fed the source on stdin.
type ProcessRunner struct {
	// Runtimes resolves interpreter commands.
	Runtimes *runtimes.Manager
}

// NewProcessRunner builds a runner with the given runtime manager.
func NewProcessRunner(rt *runtimes.Manager) *ProcessRunner {
	return &ProcessRunner{Runtimes: rt}
}

// Run executes the request. Output (stdout+stderr merged) is written to
// out as it is produced.
func (p *ProcessRunner) Run(ctx context.Context, req RunRequest, out io.Writer) (int, error) {
	var cmd *exec.Cmd
	switch req.Language {
	case LangBash:
		shell := "/bin/sh"
		if p.Runtimes != nil {
			c, err := p.Runtimes.Resolve("bash")
			if err == nil && c != nil {
				shell = c.Argv[0]
			}
		}
		cmd = exec.CommandContext(ctx, shell, "-lc", wrapScript(req.Source))
	default:
		rc, err := p.Runtimes.Resolve(string(req.Language))
		if err != nil {
			return -1, err
		}
		cmd = exec.CommandContext(ctx, rc.Argv[0], rc.Argv[1:]...)
		cmd.Stdin = strings.NewReader(req.Source)
	}

	if req.WorkDir != "" {
		_ = os.MkdirAll(req.WorkDir, 0o755)
		cmd.Dir = req.WorkDir
	}
	if len(req.Env) > 0 {
		cmd.Env = append(os.Environ(), req.Env...)
	}

	// single pipe for both stdout and stderr keeps ordering stable
	pr, pw, err := os.Pipe()
	if err != nil {
		return -1, err
	}
	cmd.Stdout = pw
	cmd.Stderr = pw

	if err := cmd.Start(); err != nil {
		pw.Close()
		pr.Close()
		return -1, fmt.Errorf("start %s cell: %w", req.Language, err)
	}
	pw.Close()

	var written int64
	var writeErr error
	go func() {
		buf := make([]byte, 32*1024)
		for {
			n, rerr := pr.Read(buf)
			if n > 0 {
				written += int64(n)
				if written <= MaxOutputBytes {
					if _, werr := out.Write(buf[:n]); werr != nil {
						writeErr = werr
					}
				} else if written-int64(n) < MaxOutputBytes {
					keep := MaxOutputBytes - (written - int64(n))
					_, _ = out.Write(buf[:keep])
					_, _ = io.WriteString(out, "\n...[output truncated]")
				}
			}
			if rerr != nil {
				break
			}
		}
		pr.Close()
	}()

	waitErr := cmd.Wait()
	pr.Close()

	if writeErr != nil {
		return exitCode(waitErr), writeErr
	}
	return exitCode(waitErr), nil
}

// exitCode extracts the process exit code from a Wait error, returning -1
// when no code is available.
func exitCode(waitErr error) int {
	if waitErr == nil {
		return 0
	}
	var ee *exec.ExitError
	if errorsAs(waitErr, &ee) {
		return ee.ExitCode()
	}
	return -1
}

func errorsAs(err error, target **exec.ExitError) bool {
	for err != nil {
		if e, ok := err.(*exec.ExitError); ok {
			*target = e
			return true
		}
		u, ok := err.(interface{ Unwrap() error })
		if !ok {
			return false
		}
		err = u.Unwrap()
	}
	return false
}

// wrapScript makes empty cells a no-op success.
func wrapScript(src string) string {
	if strings.TrimSpace(src) == "" {
		return "true"
	}
	return src
}

// Engine coordinates concurrent cell execution for notebooks.
type Engine struct {
	mu sync.Mutex
	// runs maps cellKey -> in-flight run.
	runs map[cellKey]*RunHandle
	// runner executes cells (process execution).
	runner Runner
	// tmuxRunner executes cells marked UseTmux.
	tmuxRunner Runner
	// runtimes provides runtime state (used for error messages).
	runtimes *runtimes.Manager
	// onDone (optional) is invoked with the live notebook after each run
	// completes (cells already carry final status/output).
	onDone func(*Notebook)
}

type cellKey struct{ notebook, cell string }

// RunHandle exposes an in-flight execution.
type RunHandle struct {
	// Cancel stops the run.
	Cancel context.CancelFunc
	// Done is closed when the run finishes.
	Done chan struct{}
}

// NewEngine builds an engine: runner is the default process runner,
// tmuxRunner (optional) is used for cells with UseTmux.
func NewEngine(runner, tmuxRunner Runner, rt *runtimes.Manager) *Engine {
	return &Engine{
		runs:       map[cellKey]*RunHandle{},
		runner:     runner,
		tmuxRunner: tmuxRunner,
		runtimes:   rt,
	}
}

// NewEngineWithDone is NewEngine plus a completion callback invoked with
// the live notebook once each run finishes (used to persist results).
func NewEngineWithDone(runner, tmuxRunner Runner, rt *runtimes.Manager, onDone func(*Notebook)) *Engine {
	e := NewEngine(runner, tmuxRunner, rt)
	e.onDone = onDone
	return e
}

// Execute starts a cell asynchronously. It returns an error when the
// standalone interpreter is missing (caller may offer to install it) and
// the existing handle when the cell is already running. Cells run
// concurrently: each execution gets its own goroutine and process.
func (e *Engine) Execute(nb *Notebook, cell *Cell, workDir string, env []string) (*RunHandle, error) {
	if cell.Language != LangBash {
		if e.runtimes == nil {
			return nil, fmt.Errorf("runtime manager unavailable")
		}
		switch cell.Language {
		case LangPython:
			if !e.runtimes.IsPythonReady() {
				return nil, ErrRuntimeMissing{Language: LangPython}
			}
		case LangBun:
			if !e.runtimes.IsBunReady() {
				return nil, ErrRuntimeMissing{Language: LangBun}
			}
		default:
			return nil, fmt.Errorf("unsupported language %q", cell.Language)
		}
	}

	e.mu.Lock()
	key := cellKey{nb.ID, cell.ID}
	if h, dup := e.runs[key]; dup {
		e.mu.Unlock()
		return h, nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	h := &RunHandle{Cancel: cancel, Done: make(chan struct{})}
	e.runs[key] = h
	e.mu.Unlock()

	runner := e.runner
	if cell.UseTmux && e.tmuxRunner != nil {
		runner = e.tmuxRunner
	}

	req := RunRequest{
		NotebookID: nb.ID,
		CellID:     cell.ID,
		Language:   cell.Language,
		Source:     cell.Source,
		WorkDir:    workDir,
		Env:        env,
	}
	if cell.Language != LangBash && e.runtimes != nil {
		if rc, err := e.runtimes.Resolve(string(cell.Language)); err == nil {
			req.Argv = rc.Argv
		} else {
			req.Argv = DefaultInterpreter(cell.Language)
		}
	}

	now := time.Now()
	cell.Status = CellRunning
	cell.StartedAt = &now
	cell.FinishedAt = nil
	cell.Output = ""
	cell.ExitCode = -1

	go func() {
		defer close(h.Done)
		var buf safeBuffer
		code, runErr := runner.Run(ctx, req, &buf)
		cell.Output = buf.String()
		fin := time.Now()
		cell.FinishedAt = &fin
		cell.ExitCode = code
		switch {
		case ctx.Err() != nil:
			cell.Status = CellStopped
			cell.Output += "\n[cell stopped by user]"
		case runErr != nil:
			cell.Status = CellError
			if cell.Output != "" {
				cell.Output += "\n"
			}
			cell.Output += runErr.Error()
		case code != 0:
			cell.Status = CellError
		default:
			cell.Status = CellDone
		}
		e.mu.Lock()
		delete(e.runs, key)
		e.mu.Unlock()
		if e.onDone != nil {
			e.onDone(nb) // live notebook: cells already updated above
		}
	}()

	return h, nil
}

// ErrRuntimeMissing signals a standalone runtime is not installed.
type ErrRuntimeMissing struct{ Language Language }

func (e ErrRuntimeMissing) Error() string {
	return fmt.Sprintf("standalone %s runtime is not installed", e.Language)
}

// IsRuntimeMissing reports whether err is (or wraps) ErrRuntimeMissing.
func IsRuntimeMissing(err error) bool {
	_, ok := err.(ErrRuntimeMissing)
	return ok
}

// IsRunning reports whether a cell is currently executing.
func (e *Engine) IsRunning(notebookID, cellID string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	_, ok := e.runs[cellKey{notebookID, cellID}]
	return ok
}

// Stop cancels a running cell (returns false when not running).
func (e *Engine) Stop(notebookID, cellID string) bool {
	e.mu.Lock()
	h, ok := e.runs[cellKey{notebookID, cellID}]
	e.mu.Unlock()
	if !ok {
		return false
	}
	h.Cancel()
	return true
}

// safeBuffer is a bytes.Buffer safe for concurrent Write/String.
type safeBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *safeBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *safeBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// LineScanner splits a reader into trimmed lines (test helper).
func LineScanner(r io.Reader) []string {
	sc := bufio.NewScanner(r)
	var out []string
	for sc.Scan() {
		out = append(out, strings.TrimRight(sc.Text(), "\r"))
	}
	return out
}
