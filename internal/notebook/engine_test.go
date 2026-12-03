package notebook

import (
	"context"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aldan9610/go-notebook/internal/runtimes"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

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

func fakeRuntimes() *runtimes.Manager {
	return nil // bash path does not need runtimes
}

func newEngineForTest(runner Runner) *Engine {
	return NewEngine(runner, nil, fakeRuntimes())
}

func TestExecuteRunsCell(t *testing.T) {
	r := &recordingRunner{}
	e := newEngineForTest(r)

	nb := &Notebook{ID: "nb"}
	cell := NewCell("c1", LangBash)
	nb.Cells = []*Cell{cell}

	h, err := e.Execute(nb, cell, t.TempDir(), nil)
	require.NoError(t, err)
	select {
	case <-h.Done:
	case <-time.After(2 * time.Second):
		t.Fatal("cell did not finish")
	}

	assert.Equal(t, int32(1), r.calls.Load())
	assert.Equal(t, CellDone, cell.Status)
	assert.Equal(t, 0, cell.ExitCode)
	assert.Contains(t, cell.Output, "ran bash cell c1")
	assert.False(t, e.IsRunning("nb", "c1"))
}

func TestExecuteBashOnlyNeedsNoRuntimes(t *testing.T) {
	r := &recordingRunner{}
	e := NewEngine(r, nil, nil)
	nb := &Notebook{ID: "nb"}
	cell := NewCell("c1", LangBash)
	nb.Cells = []*Cell{cell}

	_, err := e.Execute(nb, cell, "", nil)
	require.NoError(t, err)
}

func TestExecutePythonWithoutRuntimeFails(t *testing.T) {
	// a manager with an empty temp root -> python not installed
	m := runtimes.NewManagerForTest("/bin/sh", t.TempDir(), t.TempDir())

	r := &recordingRunner{}
	e := NewEngine(r, nil, m)
	nb := &Notebook{ID: "nb"}
	cell := NewCell("c1", LangPython)
	nb.Cells = []*Cell{cell}

	_, err := e.Execute(nb, cell, "", nil)
	require.Error(t, err)
	assert.True(t, IsRuntimeMissing(err), "want ErrRuntimeMissing, got %v", err)
}

func TestExecuteBunWithoutRuntimeFails(t *testing.T) {
	m := runtimes.NewManagerForTest("/bin/sh", t.TempDir(), t.TempDir())
	r := &recordingRunner{}
	e := NewEngine(r, nil, m)
	nb := &Notebook{ID: "nb"}
	cell := NewCell("c1", LangBun)
	nb.Cells = []*Cell{cell}

	_, err := e.Execute(nb, cell, "", nil)
	require.Error(t, err)
	assert.True(t, IsRuntimeMissing(err))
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

	nb := &Notebook{ID: "nb"}
	for i := 0; i < 4; i++ {
		nb.Cells = append(nb.Cells, NewCell(fmt.Sprintf("c%d", i), LangBash))
	}

	for _, c := range nb.Cells {
		_, err := e.Execute(nb, c, "", nil)
		require.NoError(t, err)
	}
	for _, c := range nb.Cells {
		deadline := time.Now().Add(5 * time.Second)
		for e.IsRunning("nb", c.ID) {
			if time.Now().After(deadline) {
				t.Fatalf("cell %s still running", c.ID)
			}
			time.Sleep(10 * time.Millisecond)
		}
		assert.Equal(t, CellDone, c.Status)
	}
	assert.GreaterOrEqual(t, maxActive.Load(), int32(2), "cells should overlap")
	assert.Equal(t, int32(0), active.Load(), "all cells finished")
}

func TestExecuteDuplicateReturnsSameHandle(t *testing.T) {
	r := &recordingRunner{Delay: 200 * time.Millisecond}
	e := newEngineForTest(r)
	nb := &Notebook{ID: "nb"}
	cell := NewCell("c1", LangBash)
	nb.Cells = []*Cell{cell}

	h1, err := e.Execute(nb, cell, "", nil)
	require.NoError(t, err)
	h2, err := e.Execute(nb, cell, "", nil)
	require.NoError(t, err)
	assert.Equal(t, h1, h2)
	<-h1.Done
}

func TestStopRunningCell(t *testing.T) {
	r := &recordingRunner{Delay: 5 * time.Second}
	e := newEngineForTest(r)
	nb := &Notebook{ID: "nb"}
	cell := NewCell("c1", LangBash)
	nb.Cells = []*Cell{cell}

	h, err := e.Execute(nb, cell, "", nil)
	require.NoError(t, err)
	require.True(t, e.IsRunning("nb", "c1"))

	assert.True(t, e.Stop("nb", "c1"))
	select {
	case <-h.Done:
	case <-time.After(2 * time.Second):
		t.Fatal("cell not stopped")
	}
	assert.Equal(t, CellStopped, cell.Status)
	assert.Contains(t, cell.Output, "stopped")
	assert.False(t, e.Stop("nb", "c1"), "second stop should be a no-op")
}

func TestCellErrorOnNonZeroExit(t *testing.T) {
	r := &recordingRunner{Code: 3}
	e := newEngineForTest(r)
	nb := &Notebook{ID: "nb"}
	cell := NewCell("c1", LangBash)
	nb.Cells = []*Cell{cell}

	h, err := e.Execute(nb, cell, "", nil)
	require.NoError(t, err)
	<-h.Done
	assert.Equal(t, CellError, cell.Status)
	assert.Equal(t, 3, cell.ExitCode)
}

func TestCellErrorOnRunnerError(t *testing.T) {
	r := &recordingRunner{Err: fmt.Errorf("boom")}
	e := newEngineForTest(r)
	nb := &Notebook{ID: "nb"}
	cell := NewCell("c1", LangBash)
	nb.Cells = []*Cell{cell}

	h, err := e.Execute(nb, cell, "", nil)
	require.NoError(t, err)
	<-h.Done
	assert.Equal(t, CellError, cell.Status)
	assert.Contains(t, cell.Output, "boom")
}

func TestProcessRunnerBash(t *testing.T) {
	if !commandExists("sh") {
		t.Skip("no shell available")
	}
	m := runtimes.NewManagerForTest("/bin/sh", t.TempDir(), t.TempDir())
	p := NewProcessRunner(m)

	var sb strings.Builder
	code, err := p.Run(context.Background(), RunRequest{
		Language: LangBash,
		Source:   "echo hello-from-cell",
	}, &sb)
	require.NoError(t, err)
	assert.Equal(t, 0, code)
	assert.Contains(t, sb.String(), "hello-from-cell")
}

func TestProcessRunnerBashExitCode(t *testing.T) {
	m := runtimes.NewManagerForTest("/bin/sh", t.TempDir(), t.TempDir())
	p := NewProcessRunner(m)

	code, err := p.Run(context.Background(), RunRequest{
		Language: LangBash,
		Source:   "echo out; echo err >&2; exit 7",
	}, io.Discard)
	require.NoError(t, err)
	assert.Equal(t, 7, code)
}

func TestProcessRunnerEmptySourceSucceeds(t *testing.T) {
	m := runtimes.NewManagerForTest("/bin/sh", t.TempDir(), t.TempDir())
	p := NewProcessRunner(m)
	code, err := p.Run(context.Background(), RunRequest{Language: LangBash}, io.Discard)
	require.NoError(t, err)
	assert.Equal(t, 0, code)
}

func TestProcessRunnerCapturesStderrMerged(t *testing.T) {
	m := runtimes.NewManagerForTest("/bin/sh", t.TempDir(), t.TempDir())
	p := NewProcessRunner(m)

	var sb strings.Builder
	_, err := p.Run(context.Background(), RunRequest{
		Language: LangBash,
		Source:   "echo to-err 1>&2",
	}, &sb)
	require.NoError(t, err)
	assert.Contains(t, sb.String(), "to-err")
}

func TestProcessRunnerStopKillsLongProcess(t *testing.T) {
	m := runtimes.NewManagerForTest("/bin/sh", t.TempDir(), t.TempDir())
	p := NewProcessRunner(m)

	ctx, cancel := context.WithCancel(context.Background())
	var sb strings.Builder
	done := make(chan struct{})
	var code int
	var err error
	go func() {
		code, err = p.Run(ctx, RunRequest{
			Language: LangBash,
			Source:   "sleep 30; echo done",
		}, &sb)
		close(done)
	}()
	time.Sleep(150 * time.Millisecond)
	cancel()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("process not killed by cancel")
	}
	// a killed process yields non-zero code or error
	if err == nil && code == 0 {
		t.Fatalf("expected failure after cancel, got code=%d", code)
	}
}

func commandExists(name string) bool {
	_, err := exec.LookPath(name)
	return err == nil
}
