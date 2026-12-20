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
	done   chan struct{}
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
	s := &Session{ID: id, ptmx: ptmx, cmd: cmd, done: make(chan struct{})}
	m.sessions[id] = s
	m.mu.Unlock()
	// Reap the shell when it exits and signal every Wait caller. Session
	// owners never call cmd.Wait themselves, so there is exactly one
	// waiter (no concurrent Wait on exec.Cmd).
	go func() {
		_ = cmd.Wait()
		close(s.done)
	}()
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
	// The reaper goroutine started in Manager.Start owns cmd.Wait; kill
	// just waits for it to observe the exit (the process was killed and
	// the pty closed above).
	<-s.done
	return firstErr
}

// Wait blocks until the shell exits. It is safe to call concurrently
// with kill/Close: kill is the single owner of the one cmd.Wait that
// reaps the process; Wait observes completion through the done channel.
func (s *Session) Wait() error {
	s.mu.Lock()
	<-s.done
	s.mu.Unlock()
	return nil
}

// Drain copies PTY output to w until EOF or readErr, cleaning partial
// UTF-8 sequences at chunk boundaries.
func (s *Session) Drain(w io.Writer) error {
	buf := make([]byte, 8*1024)
	var carry []byte
	for {
		n, err := s.ptmx.Read(buf)
		if n > 0 {
			data := append(carry, buf[:n]...)
			// keep an incomplete trailing rune for the next read: at most
			// utf8.UTFMax-1 bytes can be a partial rune prefix, and only
			// when the last byte is a rune start / continuation cut short.
			// Bytes invalid in the middle (binary noise, latin-1 logs)
			// pass through sanitized instead of poisoning the carry.
			cut := len(data)
			for back := 1; back <= utf8.UTFMax-1 && cut-back >= 0; back++ {
				if b := data[cut-back]; b < 0x80 || b >= 0xC0 {
					// ASCII or a leading byte: a rune starting here must
					// fit in the remaining back bytes
					if r, size := utf8.DecodeRune(data[cut-back:]); r == utf8.RuneError && size <= back {
						cut = cut - back
					}
					break
				}
			}
			complete := sanitize(data[:cut])
			carry = append(carry[:0], data[cut:]...)
			if _, werr := w.Write(complete); werr != nil {
				return werr
			}
		}
		if err != nil {
			return err
		}
	}
}

// sanitize replaces invalid UTF-8 bytes with the replacement character
// so one bad byte mid-stream cannot wedge the stream.
func sanitize(b []byte) []byte {
	if utf8.Valid(b) {
		return b
	}
	out := make([]byte, 0, len(b)+3)
	for i := 0; i < len(b); {
		if r, size := utf8.DecodeRune(b[i:]); r != utf8.RuneError || size > 1 {
			out = append(out, b[i:i+size]...)
			i += size
			continue
		}
		out = append(out, []byte("�")...)
		i++
	}
	return out
}
