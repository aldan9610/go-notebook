package notebook

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aldan9610/go-notebook/internal/runtimes"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestMain salta la suite en Windows: el runner de celdas y estas pruebas
// dependen de POSIX (bash, /bin/sh, rutas). Portarlas es trabajo
// pendiente; en Windows el binario compila y pasa vet y build en el CI.
func TestMain(m *testing.M) {
	if runtime.GOOS == "windows" {
		fmt.Println("skip: suite POSIX (bash y rutas de celdas), pendiente portar a Windows")
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// recordingRunner records requests and returns a canned result.
type recordingRunner struct {
	calls atomic.Int32
	mu    sync.Mutex
	reqs  []RunRequest
	// Code is the exit code returned for each run.
	Code int
	// Err is returned for each run.
	Err error
	// Delay simulates long-running cells.
	Delay time.Duration
	// OutputFn writes custom output.
	OutputFn func(w io.Writer)
}

func (r *recordingRunner) Run(ctx context.Context, req RunRequest, out io.Writer) (int, error) {
	r.calls.Add(1)
	r.mu.Lock()
	r.reqs = append(r.reqs, req)
	r.mu.Unlock()
	if r.OutputFn != nil {
		r.OutputFn(out)
	} else {
		fmt.Fprintf(out, "ran %s cell %s\n", req.Language, req.CellID)
	}
	select {
	case <-time.After(r.Delay):
	case <-ctx.Done():
		return 130, ctx.Err()
	}
	return r.Code, r.Err
}

func newEngineForTest(runner Runner) *Engine {
	return NewEngine(runner, nil, nil)
}

func oneCellNotebook(lang Language) (*Notebook, *Cell) {
	nb := NewNotebook("nb", "demo")
	cell := NewCell("c1", lang)
	nb.SetCells([]*Cell{cell})
	return nb, cell
}

func waitDone(t *testing.T, h *RunHandle) {
	t.Helper()
	select {
	case <-h.Done:
	case <-time.After(5 * time.Second):
		t.Fatal("cell did not finish")
	}
}

func TestExecuteRunsCell(t *testing.T) {
	r := &recordingRunner{}
	e := newEngineForTest(r)
	nb, cell := oneCellNotebook(LangBash)

	h, err := e.Execute(nb, cell, t.TempDir(), nil)
	require.NoError(t, err)
	waitDone(t, h)

	s := cell.Snapshot()
	assert.Equal(t, int32(1), r.calls.Load())
	assert.Equal(t, CellDone, s.Status)
	assert.Equal(t, 0, s.ExitCode)
	assert.Equal(t, 1, s.ExecCount)
	assert.Contains(t, s.Output, "ran bash cell c1")
	assert.NotNil(t, s.StartedAt)
	assert.NotNil(t, s.FinishedAt)
	assert.False(t, e.IsRunning("nb", "c1"))
	assert.Empty(t, e.Running("nb"))
}

func TestExecuteUsesCurrentSourceAndRuntime(t *testing.T) {
	r := &recordingRunner{}
	e := newEngineForTest(r)
	nb, cell := oneCellNotebook(LangBash)
	cell.SetSource("echo hola")
	cell.SetUseTmux(true)

	_, err := e.Execute(nb, cell, "/tmp/nb-work", []string{"NB_X=1"})
	require.NoError(t, err)
	waitDone(t, e.runningHandle(t, "nb", "c1"))

	req := r.reqs[0]
	assert.Equal(t, "echo hola", req.Source)
	assert.True(t, req.UseTmux)
	assert.Equal(t, "/tmp/nb-work", req.WorkDir)
	assert.Equal(t, []string{"NB_X=1"}, req.Env)
	assert.Equal(t, "nb", req.NotebookID)
	assert.Equal(t, "c1", req.CellID)
}

func (e *Engine) runningHandle(t *testing.T, notebookID, cellID string) *RunHandle {
	t.Helper()
	e.mu.Lock()
	defer e.mu.Unlock()
	h, ok := e.runs[cellKey{notebookID, cellID}]
	if !ok {
		t.Fatalf("cell %s is not running", cellID)
	}
	return h
}

func TestEditDuringRunDoesNotLeakIntoRequest(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	r := &recordingRunner{OutputFn: func(w io.Writer) {
		close(started)
		<-release
	}}
	e := newEngineForTest(r)
	nb, cell := oneCellNotebook(LangBash)
	cell.SetSource("original")

	h, err := e.Execute(nb, cell, "", nil)
	require.NoError(t, err)
	<-started
	cell.SetSource("editado")
	close(release)
	waitDone(t, h)

	assert.Equal(t, "original", r.reqs[0].Source)
}

func TestOutputStreamsWhileRunning(t *testing.T) {
	wrote := make(chan struct{})
	release := make(chan struct{})
	r := &recordingRunner{OutputFn: func(w io.Writer) {
		fmt.Fprint(w, "línea 1\n")
		close(wrote)
		<-release
		fmt.Fprint(w, "línea 2\n")
	}}
	e := newEngineForTest(r)
	nb, cell := oneCellNotebook(LangBash)

	h, err := e.Execute(nb, cell, "", nil)
	require.NoError(t, err)
	<-wrote
	// partial output is visible before the process finishes
	assert.Contains(t, cell.Snapshot().Output, "línea 1")
	assert.Equal(t, CellRunning, cell.Snapshot().Status)
	assert.True(t, cell.IsActive())

	close(release)
	waitDone(t, h)
	assert.Equal(t, "línea 1\nlínea 2\n", cell.Snapshot().Output)
}

func TestExecCountIncrements(t *testing.T) {
	r := &recordingRunner{}
	e := newEngineForTest(r)
	nb, cell := oneCellNotebook(LangBash)
	for i := 1; i <= 3; i++ {
		h, err := e.Execute(nb, cell, "", nil)
		require.NoError(t, err)
		waitDone(t, h)
		assert.Equal(t, i, cell.Snapshot().ExecCount)
	}
}

func TestExecuteTextCellRejected(t *testing.T) {
	e := newEngineForTest(&recordingRunner{})
	nb := NewNotebook("nb", "")
	txt := NewTextCell("t1")
	nb.SetCells([]*Cell{txt})
	_, err := e.Execute(nb, txt, "", nil)
	var ne ErrNotExecutable
	assert.ErrorAs(t, err, &ne)
	assert.Equal(t, CellIdle, txt.Status())
}

func TestExecuteBashOnlyNeedsNoRuntimes(t *testing.T) {
	r := &recordingRunner{}
	e := NewEngine(r, nil, nil)
	nb, cell := oneCellNotebook(LangBash)
	_, err := e.Execute(nb, cell, "", nil)
	require.NoError(t, err)
}

func TestExecutePythonWithoutRuntimeFails(t *testing.T) {
	// a manager with an empty temp root -> python not installed
	m := runtimes.NewManagerForTest("/bin/sh", t.TempDir(), t.TempDir())

	r := &recordingRunner{}
	e := NewEngine(r, nil, m)
	nb, cell := oneCellNotebook(LangPython)

	_, err := e.Execute(nb, cell, "", nil)
	require.Error(t, err)
	assert.True(t, IsRuntimeMissing(err), "want ErrRuntimeMissing, got %v", err)
	assert.Equal(t, CellIdle, cell.Status(), "a failed start must not mark the cell as running")
}

func TestExecuteBunWithoutRuntimeFails(t *testing.T) {
	m := runtimes.NewManagerForTest("/bin/sh", t.TempDir(), t.TempDir())
	r := &recordingRunner{}
	e := NewEngine(r, nil, m)
	nb, cell := oneCellNotebook(LangBun)
	_, err := e.Execute(nb, cell, "", nil)
	require.Error(t, err)
	assert.True(t, IsRuntimeMissing(err))
}

func TestExecuteUnknownLanguageFails(t *testing.T) {
	e := newEngineForTest(&recordingRunner{})
	// bypass the setter validation to simulate a corrupt file
	nb, cell := oneCellNotebook(LangBash)
	cell.mu.Lock()
	cell.language = Language("cobol")
	cell.mu.Unlock()
	_, err := e.Execute(nb, cell, "", nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unsupported language")
}

func TestExecuteConcurrentCells(t *testing.T) {
	// four slow cells must overlap in time (the headline feature)
	var active, maxActive atomic.Int32
	r := &recordingRunner{
		OutputFn: func(w io.Writer) {
			cur := active.Add(1)
			for {
				old := maxActive.Load()
				if cur <= old || maxActive.CompareAndSwap(old, cur) {
					break
				}
			}
			fmt.Fprintln(w, "working")
			time.Sleep(300 * time.Millisecond)
			active.Add(-1)
		},
	}
	e := newEngineForTest(r)

	nb := NewNotebook("nb", "")
	var cells []*Cell
	for i := 0; i < 4; i++ {
		cells = append(cells, NewCell(fmt.Sprintf("c%d", i), LangBash))
	}
	nb.SetCells(cells)

	for _, c := range cells {
		_, err := e.Execute(nb, c, "", nil)
		require.NoError(t, err)
	}
	assert.Equal(t, 4, e.RunningCount("nb"))
	assert.Len(t, e.Running("nb"), 4)

	for _, c := range cells {
		deadline := time.Now().Add(5 * time.Second)
		for e.IsRunning("nb", c.ID()) {
			if time.Now().After(deadline) {
				t.Fatalf("cell %s still running", c.ID())
			}
			time.Sleep(10 * time.Millisecond)
		}
		assert.Equal(t, CellDone, c.Snapshot().Status)
	}
	assert.GreaterOrEqual(t, maxActive.Load(), int32(2), "cells should overlap")
	assert.Equal(t, int32(0), active.Load(), "all cells finished")
	assert.Equal(t, 0, e.RunningCount("nb"))
}

func TestExecuteDuplicateReturnsSameHandle(t *testing.T) {
	r := &recordingRunner{Delay: 200 * time.Millisecond}
	e := newEngineForTest(r)
	nb, cell := oneCellNotebook(LangBash)

	h1, err := e.Execute(nb, cell, "", nil)
	require.NoError(t, err)
	h2, err := e.Execute(nb, cell, "", nil)
	require.NoError(t, err)
	assert.Equal(t, h1, h2)
	assert.Equal(t, 1, cell.Snapshot().ExecCount, "duplicate execute must not count as a run")
	waitDone(t, h1)
}

func TestStopRunningCell(t *testing.T) {
	r := &recordingRunner{Delay: 5 * time.Second}
	e := newEngineForTest(r)
	nb, cell := oneCellNotebook(LangBash)

	h, err := e.Execute(nb, cell, "", nil)
	require.NoError(t, err)
	require.True(t, e.IsRunning("nb", "c1"))

	assert.True(t, e.Stop("nb", "c1"))
	waitDone(t, h)
	s := cell.Snapshot()
	assert.Equal(t, CellStopped, s.Status)
	assert.Contains(t, s.Output, "detenida")
	assert.False(t, e.Stop("nb", "c1"), "second stop should be a no-op")
}

func TestStopAll(t *testing.T) {
	r := &recordingRunner{Delay: 5 * time.Second}
	e := newEngineForTest(r)
	nb := NewNotebook("nb", "")
	other := NewNotebook("other", "")
	var mine, handles []*Cell
	var handlesList []*RunHandle
	for i := 0; i < 3; i++ {
		c := NewCell(fmt.Sprintf("c%d", i), LangBash)
		mine = append(mine, c)
		h, err := e.Execute(nb, c, "", nil)
		require.NoError(t, err)
		handles = append(handles, c)
		handlesList = append(handlesList, h)
	}
	foreign := NewCell("x", LangBash)
	_, err := e.Execute(other, foreign, "", nil)
	require.NoError(t, err)

	assert.Equal(t, 3, e.StopAll("nb"))
	for i, h := range handlesList {
		waitDone(t, h)
		assert.Equal(t, CellStopped, mine[i].Snapshot().Status)
	}
	assert.True(t, e.IsRunning("other", "x"), "other notebooks are untouched")
	assert.True(t, e.Stop("other", "x"))
}

func (e *Engine) handleFor(cellID string) *RunHandle {
	e.mu.Lock()
	defer e.mu.Unlock()
	for k, h := range e.runs {
		if k.cell == cellID {
			return h
		}
	}
	return nil
}

func TestStopAllNothingRunning(t *testing.T) {
	e := newEngineForTest(&recordingRunner{})
	assert.Equal(t, 0, e.StopAll("nb"))
}

func TestCellErrorOnNonZeroExit(t *testing.T) {
	r := &recordingRunner{Code: 3}
	e := newEngineForTest(r)
	nb, cell := oneCellNotebook(LangBash)

	h, err := e.Execute(nb, cell, "", nil)
	require.NoError(t, err)
	waitDone(t, h)
	s := cell.Snapshot()
	assert.Equal(t, CellError, s.Status)
	assert.Equal(t, 3, s.ExitCode)
	assert.NotContains(t, s.Output, "error de ejecución", "non-zero exit is not a runner error")
}

func TestCellErrorOnRunnerError(t *testing.T) {
	r := &recordingRunner{Err: fmt.Errorf("boom")}
	e := newEngineForTest(r)
	nb, cell := oneCellNotebook(LangBash)

	h, err := e.Execute(nb, cell, "", nil)
	require.NoError(t, err)
	waitDone(t, h)
	s := cell.Snapshot()
	assert.Equal(t, CellError, s.Status)
	assert.Contains(t, s.Output, "boom")
}

func TestOnDoneReceivesLiveNotebook(t *testing.T) {
	var got *Notebook
	e := NewEngineWithDone(&recordingRunner{}, nil, nil, func(n *Notebook) { got = n })
	nb, cell := oneCellNotebook(LangBash)
	h, err := e.Execute(nb, cell, "", nil)
	require.NoError(t, err)
	waitDone(t, h)
	require.NotNil(t, got)
	assert.Equal(t, CellDone, got.CellByID("c1").Snapshot().Status)
}

func TestProcessRunnerBash(t *testing.T) {
	if !commandExists("sh") {
		t.Skip("no shell available")
	}
	p := NewProcessRunner(nil)
	var sb strings.Builder
	code, err := p.Run(context.Background(), RunRequest{Language: LangBash, Source: "echo hello-from-cell"}, &sb)
	require.NoError(t, err)
	assert.Equal(t, 0, code)
	assert.Contains(t, sb.String(), "hello-from-cell")
}

func TestProcessRunnerBashExitCode(t *testing.T) {
	p := NewProcessRunner(nil)
	code, err := p.Run(context.Background(), RunRequest{
		Language: LangBash,
		Source:   "echo out; echo err >&2; exit 7",
	}, io.Discard)
	require.NoError(t, err)
	assert.Equal(t, 7, code)
}

func TestProcessRunnerEmptySourceSucceeds(t *testing.T) {
	p := NewProcessRunner(nil)
	code, err := p.Run(context.Background(), RunRequest{Language: LangBash}, io.Discard)
	require.NoError(t, err)
	assert.Equal(t, 0, code)
}

func TestProcessRunnerCapturesStderrMerged(t *testing.T) {
	p := NewProcessRunner(nil)
	var sb strings.Builder
	_, err := p.Run(context.Background(), RunRequest{
		Language: LangBash,
		Source:   "echo to-err 1>&2",
	}, &sb)
	require.NoError(t, err)
	assert.Contains(t, sb.String(), "to-err")
}

func TestProcessRunnerWorkDirAndEnv(t *testing.T) {
	dir := t.TempDir()
	p := NewProcessRunner(nil)
	var sb strings.Builder
	_, err := p.Run(context.Background(), RunRequest{
		Language: LangBash,
		Source:   "pwd; echo $NB_PROBE",
		WorkDir:  dir,
		Env:      []string{"NB_PROBE=ok"},
	}, &sb)
	require.NoError(t, err)
	assert.Contains(t, sb.String(), dir)
	assert.Contains(t, sb.String(), "ok")
}

func TestProcessRunnerStreamsBeforeExit(t *testing.T) {
	p := NewProcessRunner(nil)
	buf := NewOutputBuffer(MaxOutputBytes)
	done := make(chan error, 1)
	go func() {
		_, err := p.Run(context.Background(), RunRequest{
			Language: LangBash,
			Source:   "echo primero; sleep 1; echo segundo",
		}, buf)
		done <- err
	}()
	deadline := time.Now().Add(3 * time.Second)
	for !strings.Contains(buf.String(), "primero") && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	assert.Contains(t, buf.String(), "primero", "output must be visible while the process runs")
	<-done
	assert.Contains(t, buf.String(), "segundo")
}

func TestProcessRunnerStopKillsLongProcess(t *testing.T) {
	p := NewProcessRunner(nil)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := p.Run(ctx, RunRequest{Language: LangBash, Source: "sleep 30; echo done"}, io.Discard)
		done <- err
	}()
	time.Sleep(150 * time.Millisecond)
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("process not killed by cancel")
	}
}

func TestProcessRunnerStopKillsProcessTree(t *testing.T) {
	if !commandExists("pgrep") {
		t.Skip("pgrep not available")
	}
	// the background sleep keeps the output pipe open: without a process
	// group kill and WaitDelay the cell would hang until the sleep ends
	p := NewProcessRunner(nil)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := p.Run(ctx, RunRequest{Language: LangBash, Source: "sleep 9876.5 & echo started; wait"}, io.Discard)
		done <- err
	}()
	time.Sleep(300 * time.Millisecond)
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Wait blocked on the orphaned child")
	}
	deadline := time.Now().Add(3 * time.Second)
	for processExists(t, "sleep 9876.5") {
		if time.Now().After(deadline) {
			t.Fatal("background child survived the stop")
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func TestProcessRunnerReturnsAfterOrphanKeepsPipeOpen(t *testing.T) {
	// no cancel here: the shell exits at once, the background child keeps
	// the pipe; Wait must return after WaitDelay instead of blocking
	p := NewProcessRunner(nil)
	done := make(chan int, 1)
	go func() {
		code, _ := p.Run(context.Background(), RunRequest{Language: LangBash, Source: "sleep 9876.6 & echo started"}, io.Discard)
		done <- code
	}()
	select {
	case code := <-done:
		assert.Equal(t, 0, code)
	case <-time.After(8 * time.Second):
		t.Fatal("Wait blocked on the orphaned child")
	}
	// cleanup: the orphan of this test is not in a cancelled group
	_ = exec.Command("pkill", "-f", "sleep 9876.6").Run()
}

func processExists(t *testing.T, pattern string) bool {
	t.Helper()
	return exec.Command("pgrep", "-f", pattern).Run() == nil
}

func TestOutputBufferCapsRunnerOutput(t *testing.T) {
	p := NewProcessRunner(nil)
	buf := NewOutputBuffer(1024)
	_, err := p.Run(context.Background(), RunRequest{Language: LangBash, Source: "head -c 200000 /dev/zero | tr '\\0' 'x'"}, buf)
	require.NoError(t, err)
	assert.True(t, buf.Truncated())
	assert.LessOrEqual(t, buf.Len(), 1024+len(truncationMarker))
	assert.Contains(t, buf.String(), "salida truncada")
}

func commandExists(name string) bool {
	_, err := exec.LookPath(name)
	return err == nil
}
