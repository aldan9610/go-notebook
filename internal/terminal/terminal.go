// Package terminal provides interactive PTY sessions for the in-browser
// terminal, plus a manager to open/close them.
package terminal

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"sync"
	"unicode/utf8"

	"github.com/creack/pty"
)

// Session wraps a PTY running an interactive shell.
type Session struct {
	ID     string
	ptmx   *os.File
	cmd    *exec.Cmd
	mu     sync.Mutex
	closed bool
}

// Manager tracks open terminal sessions.
type Manager struct {
	mu       sync.Mutex
	sessions map[string]*Session
	nextID   int
}

// NewManager creates an empty session manager.
func NewManager() *Manager {
	return &Manager{sessions: map[string]*Session{}}
}

// Start opens a new PTY session running shell in workDir. cols and rows
// size the pseudo-terminal.
func (m *Manager) Start(shell, workDir string, cols, rows uint16) (*Session, error) {
	if shell == "" {
		shell = os.Getenv("SHELL")
		if shell == "" {
			shell = "/bin/sh"
		}
	}
	cmd := exec.Command(shell)
	cmd.Env = append(os.Environ(), "TERM=xterm-256color")
	if workDir != "" {
		if _, err := os.Stat(workDir); err == nil {
			cmd.Dir = workDir
		}
	}

	ptmx, err := pty.StartWithSize(cmd, &pty.Winsize{Cols: cols, Rows: rows})
	if err != nil {
		return nil, fmt.Errorf("start pty: %w", err)
	}

	m.mu.Lock()
	m.nextID++
	id := fmt.Sprintf("term-%d", m.nextID)
	s := &Session{ID: id, ptmx: ptmx, cmd: cmd}
	m.sessions[id] = s
	m.mu.Unlock()
	return s, nil
}

// Get retrieves a session by id.
func (m *Manager) Get(id string) (*Session, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.sessions[id]
	if !ok {
		return nil, fmt.Errorf("terminal session %q not found", id)
	}
	return s, nil
}

// Close terminates a session by id.
func (m *Manager) Close(id string) error {
	m.mu.Lock()
	s, ok := m.sessions[id]
	if ok {
		delete(m.sessions, id)
	}
	m.mu.Unlock()
	if !ok {
		return fmt.Errorf("terminal session %q not found", id)
	}
	return s.kill()
}

// CloseAll terminates every session (used on shutdown).
func (m *Manager) CloseAll() {
	m.mu.Lock()
	sessions := make([]*Session, 0, len(m.sessions))
	for _, s := range m.sessions {
		sessions = append(sessions, s)
	}
	m.sessions = map[string]*Session{}
	m.mu.Unlock()
	for _, s := range sessions {
		_ = s.kill()
	}
}

// List returns open session ids.
func (m *Manager) List() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	ids := make([]string, 0, len(m.sessions))
	for id := range m.sessions {
		ids = append(ids, id)
	}
	return ids
}

// Read reads output bytes from the PTY.
func (s *Session) Read(p []byte) (int, error) { return s.ptmx.Read(p) }

// Write sends input bytes to the PTY.
func (s *Session) Write(p []byte) (int, error) { return s.ptmx.Write(p) }

// Close terminates the shell and closes the pty.
func (s *Session) Close() error { return s.kill() }

// Resize changes the PTY window size.
func (s *Session) Resize(cols, rows uint16) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return pty.Setsize(s.ptmx, &pty.Winsize{Cols: cols, Rows: rows})
}

// kill closes the pty and waits for the process.
func (s *Session) kill() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	s.mu.Unlock()

	var firstErr error
	if err := s.ptmx.Close(); err != nil {
		firstErr = err
	}
	if s.cmd.Process != nil {
		_ = s.cmd.Process.Kill()
	}
	_ = s.cmd.Wait()
	return firstErr
}

// Wait blocks until the shell exits (returns its exit code).
func (s *Session) Wait() error { return s.cmd.Wait() }

// Drain copies PTY output to w until EOF or readErr, cleaning partial
// UTF-8 sequences at chunk boundaries.
func (s *Session) Drain(w io.Writer) error {
	buf := make([]byte, 8*1024)
	var carry []byte
	for {
		n, err := s.ptmx.Read(buf)
		if n > 0 {
			data := append(carry, buf[:n]...)
			// keep an incomplete trailing rune for the next read
			complete := data
			for len(complete) > 0 && !utf8.Valid(complete) {
				complete = complete[:len(complete)-1]
			}
			carry = append([]byte(nil), data[len(complete):]...)
			if _, werr := w.Write(complete); werr != nil {
				return werr
			}
		}
		if err != nil {
			return err
		}
	}
}
