//go:build windows

package notebook

import "os/exec"

// configureProcess is a no-op on Windows (no POSIX process groups).
func configureProcess(cmd *exec.Cmd) {}

// killProcessTree terminates the command process.
func killProcessTree(cmd *exec.Cmd) error {
	if cmd.Process == nil {
		return exec.ErrNotFound
	}
	return cmd.Process.Kill()
}
