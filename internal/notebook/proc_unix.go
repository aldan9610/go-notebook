//go:build !windows

package notebook

import (
	"os/exec"
	"syscall"
)

// configureProcess starts the child in its own process group so that
// cancelling a cell stops the whole process tree, not only the shell.
func configureProcess(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

// killProcessTree kills every process in the command's process group.
func killProcessTree(cmd *exec.Cmd) error {
	if cmd.Process == nil {
		return exec.ErrNotFound
	}
	err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	if err == nil {
		return nil
	}
	// the group may already be gone; fall back to the leader itself
	return cmd.Process.Kill()
}
