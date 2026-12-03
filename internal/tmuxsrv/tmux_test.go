package tmuxsrv

import (
	"context"
	"io"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/aldan9610/go-notebook/internal/notebook"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSessionName(t *testing.T) {
	assert.Equal(t, "nb-demo-c1", SessionName("demo", "c1"))
	assert.Equal(t, "nb-my-book-my-cell", SessionName("my.book", "my_cell"))
	long := SessionName(strings.Repeat("a", 100), strings.Repeat("b", 100))
	assert.LessOrEqual(t, len(long), 45)
}

func TestParseCaptureDone(t *testing.T) {
	text := "noise\n" + startMarker + "\nhello\nworld\n" + endMarker + "7\n"
	body, code, done := ParseCapture(text)
	assert.True(t, done)
	assert.Equal(t, 7, code)
	assert.Equal(t, "hello\nworld\n", body)
}

func TestParseCaptureRunning(t *testing.T) {
	text := startMarker + "\npartial out\n"
	body, code, done := ParseCapture(text)
	assert.False(t, done)
	assert.Equal(t, 0, code)
	assert.Equal(t, "partial out\n", body)
}

func TestParseCaptureNoMarkerYet(t *testing.T) {
	_, _, done := ParseCapture("just prompt text")
	assert.False(t, done)
}

func TestParseCaptureZeroExit(t *testing.T) {
	text := startMarker + "\nok\n" + endMarker + "0\n"
	_, code, done := ParseCapture(text)
	assert.True(t, done)
	assert.Equal(t, 0, code)
}

func tmuxAvailable() bool {
	_, err := exec.LookPath("tmux")
	return err == nil
}

func TestTmuxRunnerBashCell(t *testing.T) {
	if !tmuxAvailable() {
		t.Skip("tmux not installed in this environment")
	}
	r := NewRunner(t.TempDir(), nil)

	var sb strings.Builder
	code, err := r.Run(context.Background(), notebook.RunRequest{
		NotebookID: "nb",
		CellID:     "c1",
		Language:   notebook.LangBash,
		Source:     "echo from-tmux; echo to-err 1>&2",
		WorkDir:    t.TempDir(),
	}, &sb)
	require.NoError(t, err)
	assert.Equal(t, 0, code)
	assert.Contains(t, sb.String(), "from-tmux")
	assert.Contains(t, sb.String(), "to-err")
}

func TestTmuxRunnerNonZeroExit(t *testing.T) {
	if !tmuxAvailable() {
		t.Skip("tmux not installed in this environment")
	}
	r := NewRunner(t.TempDir(), nil)

	code, err := r.Run(context.Background(), notebook.RunRequest{
		NotebookID: "nb",
		CellID:     "c2",
		Language:   notebook.LangBash,
		Source:     "exit 9",
		WorkDir:    t.TempDir(),
	}, io.Discard)
	require.NoError(t, err)
	assert.Equal(t, 9, code)
}

func TestTmuxRunnerCancels(t *testing.T) {
	if !tmuxAvailable() {
		t.Skip("tmux not installed in this environment")
	}
	r := NewRunner(t.TempDir(), nil)
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(400 * time.Millisecond)
		cancel()
	}()
	code, err := r.Run(ctx, notebook.RunRequest{
		NotebookID: "nb",
		CellID:     "c3",
		Language:   notebook.LangBash,
		Source:     "sleep 30",
		WorkDir:    t.TempDir(),
	}, io.Discard)
	require.Error(t, err)
	assert.Equal(t, 130, code)
	// session is cleaned up
	assert.NotContains(t, sessionList(t, r), SessionName("nb", "c3"))
}

func TestTmuxRunnerUnavailable(t *testing.T) {
	r := &Runner{SocketDir: t.TempDir(), Binary: "/nonexistent/tmux"}
	_, err := r.Run(context.Background(), notebook.RunRequest{
		Language: notebook.LangBash,
	}, io.Discard)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "tmux binary not found")
}

func sessionList(t *testing.T, r *Runner) []string {
	t.Helper()
	list, err := r.ListSessions()
	if err != nil {
		return nil
	}
	return list
}
