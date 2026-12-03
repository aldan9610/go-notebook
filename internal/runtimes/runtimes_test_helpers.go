package runtimes

import (
	"path/filepath"

	"github.com/aldan9610/go-notebook/internal/config"
)

// ManagerConfig is the subset of config the Manager needs; tests use it
// directly to avoid env dependence.
type ManagerConfig struct {
	DefaultShell string
	PythonRoot   string
	BunRoot      string
}

// NewManagerForTest builds a Manager with explicit paths (test helper).
func NewManagerForTest(shell, pythonRoot, bunRoot string) *Manager {
	return NewManager(config.Config{
		Port:         7400,
		DefaultShell: shell,
		PythonRoot:   filepath.Clean(pythonRoot),
		BunRoot:      filepath.Clean(bunRoot),
	})
}
