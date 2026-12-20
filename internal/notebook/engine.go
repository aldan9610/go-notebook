package notebook

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/aldan9610/go-notebook/internal/runtimes"
)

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
	// UseTmux requests execution inside a tmux session.
	UseTmux bool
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

// pipeWaitDelay bounds how long Wait blocks for orphaned children that
// still hold the output pipes after the main process exited (for example
// a cell starting a background service with `&`).
const pipeWaitDelay = 2 * time.Second

// drainGrace bounds how long Run waits, after the process exited, for the
// reader goroutine to drain the pipe into out. Normally the drain finishes
// in microseconds (EOF arrives as soon as the last writer dies). An
// orphaned child holding the write end would block the reader forever, so
// the wait is bounded and the pipe is closed to release the goroutine.
const drainGrace = 500 * time.Millisecond

// Run executes the request. Output (stdout+stderr merged) is written to
// out as it is produced.
func (p *ProcessRunner) Run(ctx context.Context, req RunRequest, out io.Writer) (int, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	var cmd *exec.Cmd
	switch req.Language {
	case LangBash:
		cmd = exec.CommandContext(ctx, p.shell(), "-lc", wrapScript(req.Source))
	default:
		if p.Runtimes == nil {
			return -1, fmt.Errorf("runtime manager unavailable")
		}
		rc, err := p.Runtimes.Resolve(string(req.Language))
		if err != nil {
			return -1, err
		}
		cmd = exec.CommandContext(ctx, rc.Argv[0], rc.Argv[1:]...)
		cmd.Stdin = strings.NewReader(req.Source)
	}
	if req.WorkDir != "" {
		if err := os.MkdirAll(req.WorkDir, 0o755); err != nil {
			return -1, err
		}
		cmd.Dir = req.WorkDir
	}
	cmd.Env = append(os.Environ(), req.Env...)

	// own process group: cancelling the context kills the whole tree
	configureProcess(cmd)
	cmd.Cancel = func() error { return killProcessTree(cmd) }
	cmd.WaitDelay = pipeWaitDelay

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

	var writeErr error
	// The reader goroutine is the sole owner of pr (it closes the pipe
	// when done), so Run never closes it out from under a pending read.
	// copyDone makes Run wait until every byte has reached out: without
	// it the final reads could be lost under load, and a quick re-run
	// could even see stale bytes from the previous run.
	copyDone := make(chan struct{})
	go func() {
		defer close(copyDone)
		defer pr.Close()
		buf := make([]byte, 32*1024)
		for {
			n, rerr := pr.Read(buf)
			if n > 0 {
				if _, werr := out.Write(buf[:n]); werr != nil && writeErr == nil {
					writeErr = werr
				}
			}
			if rerr != nil {
				break
			}
		}
	}()

	waitErr := cmd.Wait()
	// Normal case: every writer is dead, the reader hit EOF and finishes
	// in microseconds — wait so the caller sees the complete output (this
	// was a real race: bytes read but not yet written to out were lost,
	// and a quick re-run could even see stale bytes from the previous
	// run). Orphan case: a background child still holds the write end, so
	// the reader stays blocked in Read; after the grace period, close the
	// pipe to release it (whatever the orphan writes later is dropped).
	select {
	case <-copyDone:
	case <-time.After(drainGrace):
		pr.Close()
		<-copyDone
	}
	if errors.Is(waitErr, exec.ErrWaitDelay) {
		// process exited fine; only orphaned children kept the pipe open
		waitErr = nil
	}
	if writeErr != nil {
		return exitCode(waitErr), writeErr
	}
	return exitCode(waitErr), nil
}

// shell returns the login shell used for bash cells.
func (p *ProcessRunner) shell() string {
	if p.Runtimes != nil {
		if c, err := p.Runtimes.Resolve("bash"); err == nil && c != nil && len(c.Argv) > 0 {
			return c.Argv[0]
		}
	}
	return "/bin/sh"
}

// exitCode extracts the process exit code from a Wait error, returning -1
// when no code is available.
func exitCode(waitErr error) int {
	if waitErr == nil {
		return 0
	}
	var ee *exec.ExitError
	if errors.As(waitErr, &ee) {
		return ee.ExitCode()
	}
	return -1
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
	// CellID is the cell being executed.
	CellID string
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

// ErrNotExecutable is returned when a text cell is executed.
type ErrNotExecutable struct{ CellID string }

func (e ErrNotExecutable) Error() string {
	return fmt.Sprintf("cell %s is a text cell and cannot be executed", e.CellID)
}

// Execute starts a cell asynchronously. It returns an error when the
// standalone interpreter is missing (caller may offer to install it) and
// the existing handle when the cell is already running. Cells run
// concurrently: each execution gets its own goroutine and process.
func (e *Engine) Execute(nb *Notebook, cell *Cell, workDir string, env []string) (*RunHandle, error) {
	if cell.Kind() != KindCode {
		return nil, ErrNotExecutable{CellID: cell.ID()}
	}
	lang := cell.Language()
	if !IsValidLanguage(lang) {
		return nil, fmt.Errorf("unsupported language %q", lang)
	}
	if lang != LangBash {
		if e.runtimes == nil {
			return nil, fmt.Errorf("runtime manager unavailable")
		}
		switch lang {
		case LangPython:
			if !e.runtimes.IsPythonReady() {
				return nil, ErrRuntimeMissing{Language: LangPython}
			}
		case LangBun:
			if !e.runtimes.IsBunReady() {
				return nil, ErrRuntimeMissing{Language: LangBun}
			}
		}
	}

	e.mu.Lock()
	key := cellKey{nb.ID(), cell.ID()}
	if h, dup := e.runs[key]; dup {
		e.mu.Unlock()
		return h, nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	h := &RunHandle{CellID: cell.ID(), Cancel: cancel, Done: make(chan struct{})}
	e.runs[key] = h
	e.mu.Unlock()

	// beginRun snapshots the code under the cell lock, so an edit that
	// arrives later never leaks into this execution.
	req := cell.beginRun(RunRequest{NotebookID: nb.ID(), CellID: cell.ID(), WorkDir: workDir, Env: env})
	runner := e.runner
	if req.UseTmux && e.tmuxRunner != nil {
		runner = e.tmuxRunner
	}
	if lang != LangBash && e.runtimes != nil {
		if rc, err := e.runtimes.Resolve(string(lang)); err == nil {
			req.Argv = rc.Argv
		} else {
			req.Argv = DefaultInterpreter(lang)
		}
	}
	out := cell.OutputWriter()

	go func() {
		defer close(h.Done)
		code, runErr := runner.Run(ctx, req, out)
		cell.finishRun(runOutcome{code: code, err: runErr, stops: ctx.Err() != nil})
		e.mu.Lock()
		// Only clear this exact handle: if the cell was re-executed
		// between finishRun and this lock, the map already holds the new
		// run's handle and deleting it would leave the new run invisible
		// to Stop/IsRunning for the rest of its execution.
		if cur, ok := e.runs[key]; ok && cur == h {
			delete(e.runs, key)
		}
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

// Running returns the ids of the cells of a notebook currently executing.
func (e *Engine) Running(notebookID string) []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	var ids []string
	for k := range e.runs {
		if k.notebook == notebookID {
			ids = append(ids, k.cell)
		}
	}
	sortStrings(ids)
	return ids
}

// RunningCount returns how many cells of a notebook are executing.
func (e *Engine) RunningCount(notebookID string) int {
	e.mu.Lock()
	defer e.mu.Unlock()
	n := 0
	for k := range e.runs {
		if k.notebook == notebookID {
			n++
		}
	}
	return n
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

// StopAll cancels every running cell of a notebook and returns how many
// were stopped.
func (e *Engine) StopAll(notebookID string) int {
	e.mu.Lock()
	var handles []*RunHandle
	for k, h := range e.runs {
		if k.notebook == notebookID {
			handles = append(handles, h)
		}
	}
	e.mu.Unlock()
	for _, h := range handles {
		h.Cancel()
	}
	// Wait (bounded) for the run goroutines: h.Done closes only after the
	// completion callback fired, so a caller that frees resources right
	// after StopAll (server shutdown removing the data dir, tests deleting
	// a temp dir) no longer races with the final notebook save.
	const drainTimeout = 5 * time.Second
	deadline := time.Now().Add(drainTimeout)
	for _, h := range handles {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			break
		}
		select {
		case <-h.Done:
		case <-time.After(remaining):
		}
	}
	return len(handles)
}

func sortStrings(s []string) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j] < s[j-1]; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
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
