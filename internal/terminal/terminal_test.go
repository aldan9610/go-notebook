package terminal

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// openEchoSession starts a PTY running a shell that echoes a marker.
func openEchoSession(t *testing.T, script string) *Session {
	t.Helper()
	m := NewManager()
	s, err := m.Start("/bin/sh", "", 80, 24)
	require.NoError(t, err)
	t.Cleanup(func() { _ = m.Close(s.ID) })
	_, err = s.Write([]byte(script + "\n"))
	require.NoError(t, err)
	return s
}

func TestStartAndRead(t *testing.T) {
	m := NewManager()
	s, err := m.Start("/bin/sh", "", 80, 24)
	require.NoError(t, err)
	defer m.Close(s.ID)

	assert.NotEmpty(t, s.ID)

	_, err = s.Write([]byte("echo marker-1234\n"))
	require.NoError(t, err)

	// read until marker appears (with timeout)
	out := readUntil(t, s, "marker-1234", 5*time.Second)
	assert.Contains(t, out, "marker-1234")
}

func TestGetMissingSession(t *testing.T) {
	m := NewManager()
	_, err := m.Get("nope")
	assert.Error(t, err)
}

func TestCloseRemovesSession(t *testing.T) {
	m := NewManager()
	s, err := m.Start("/bin/sh", "", 80, 24)
	require.NoError(t, err)

	require.NoError(t, m.Close(s.ID))
	_, err = m.Get(s.ID)
	assert.Error(t, err)
	require.Error(t, m.Close(s.ID), "second close must fail")
}

func TestCloseAll(t *testing.T) {
	m := NewManager()
	_, err := m.Start("/bin/sh", "", 80, 24)
	require.NoError(t, err)
	_, err = m.Start("/bin/sh", "", 80, 24)
	require.NoError(t, err)
	assert.Len(t, m.List(), 2)

	m.CloseAll()
	assert.Empty(t, m.List())
}

func TestResize(t *testing.T) {
	m := NewManager()
	s, err := m.Start("/bin/sh", "", 80, 24)
	require.NoError(t, err)
	defer m.Close(s.ID)

	err = s.Resize(120, 40)
	assert.NoError(t, err)
}

func TestDrainEcho(t *testing.T) {
	m := NewManager()
	s, err := m.Start("/bin/sh", "", 80, 24)
	require.NoError(t, err)
	defer m.Close(s.ID)

	_, err = s.Write([]byte("echo drain-test; exit 0\n"))
	require.NoError(t, err)

	var sb strings.Builder
	// shell exited: Drain returns EOF
	err = s.Drain(&sb)
	require.Error(t, err) // EOF expected
	assert.Contains(t, sb.String(), "drain-test")
}

func TestStartMissingShell(t *testing.T) {
	m := NewManager()
	_, err := m.Start("/nonexistent/shell", "", 80, 24)
	assert.Error(t, err)
}

func TestStartWithWorkDir(t *testing.T) {
	dir := t.TempDir()
	m := NewManager()
	s, err := m.Start("/bin/sh", dir, 80, 24)
	require.NoError(t, err)
	defer m.Close(s.ID)

	_, err = s.Write([]byte("pwd\n"))
	require.NoError(t, err)
	out := readUntil(t, s, dir, 5*time.Second)
	assert.Contains(t, out, dir)
}

// readUntil reads session output until substr shows up or timeout.
func readUntil(t *testing.T, s *Session, substr string, timeout time.Duration) string {
	t.Helper()
	deadline := time.Now().Add(timeout)
	var acc strings.Builder
	buf := make([]byte, 4096)
	for time.Now().Before(deadline) {
		_ = s.ptmx.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
		n, err := s.Read(buf)
		if n > 0 {
			acc.Write(buf[:n])
			if strings.Contains(acc.String(), substr) {
				return acc.String()
			}
		}
		if err != nil && !strings.Contains(err.Error(), "timeout") {
			t.Fatalf("read failed: %v", err)
		}
	}
	return acc.String()
}
