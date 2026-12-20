// Package config loads and validates application configuration from
// environment variables and CLI flags.
package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// Config is the fully resolved runtime configuration of the server.
type Config struct {
	// Host and port the HTTP server listens on.
	Host string
	Port int

	// DataDir stores notebooks, tmux socket and runtime downloads.
	DataDir string

	// TmuxEnabled toggles running cells inside tmux sessions.
	TmuxEnabled bool

	// TmuxBinary is the path to the tmux executable ("" = find in PATH).
	TmuxBinary string

	// DefaultShell is the shell used for bash cells.
	DefaultShell string

	// PythonRoot is the directory holding the standalone python runtime.
	PythonRoot string
	// BunRoot is the directory holding the standalone bun runtime.
	BunRoot string

	// AutoDownload enables downloading standalone runtimes when missing.
	AutoDownload bool

	// ShareMode is "public", "private" or "off" (no zrok share).
	ShareMode string

	// ZrokToken is the account token used to enable the zrok environment.
	ZrokToken string

	// ZrokRoot overrides the zrok environment directory (default: the
	// zrok CLI location, ~/.zrok2).
	ZrokRoot string

	// WorkDir is the working directory for cell execution and terminals:
	// the directory the server was started from unless configured.
	WorkDir string

	// FilesRoot jails the file explorer to one directory. Empty means the
	// whole filesystem of the server (the default).
	FilesRoot string

	// AuthToken, when set, requires every request to carry it (Bearer
	// token, ?token= query parameter or NB-Token header). Without it the
	// server only binds to loopback; binding elsewhere or sharing the UI
	// without a token is refused.
	AuthToken string
}

// FromEnv builds a Config from environment variables, applying defaults.
// It does not fail if values are missing; it fills sensible defaults.
func FromEnv() *Config {
	c := &Config{
		Host:         getEnv("NB_HOST", "127.0.0.1"),
		Port:         getEnvInt("NB_PORT", 7400),
		DataDir:      getEnv("NB_DATA_DIR", defaultDataDir()),
		TmuxEnabled:  getEnvBool("NB_TMUX", false),
		TmuxBinary:   getEnv("NB_TMUX_BIN", ""),
		DefaultShell: getEnv("NB_SHELL", defaultShell()),
		PythonRoot:   getEnv("NB_PYTHON_ROOT", ""),
		BunRoot:      getEnv("NB_BUN_ROOT", ""),
		AutoDownload: getEnvBool("NB_AUTO_DL", false),
		ShareMode:    strings.ToLower(getEnv("NB_SHARE_MODE", "off")),
		ZrokToken:    getEnv("NB_ZROK_TOKEN", ""),
		ZrokRoot:     getEnv("NB_ZROK_ROOT", ""),
		WorkDir:      getEnv("NB_WORK_DIR", ""),
		FilesRoot:    getEnv("NB_FILES_ROOT", ""),
		AuthToken:    firstNonEmpty(os.Getenv("NB_AUTH_TOKEN"), os.Getenv("NB_TOKEN")),
	}
	if c.PythonRoot == "" {
		c.PythonRoot = filepath.Join(c.DataDir, "python")
	}
	if c.BunRoot == "" {
		c.BunRoot = filepath.Join(c.DataDir, "bun")
	}
	if c.WorkDir == "" {
		// cells and terminals run where the server was started, like a
		// Jupyter kernel started from the project directory
		c.WorkDir = launchDir()
	}
	if !isShareMode(c.ShareMode) {
		c.ShareMode = "off"
	}
	return c
}

// launchDir is the directory the server was started from.
func launchDir() string {
	wd, err := os.Getwd()
	if err != nil || wd == "" {
		return defaultDataDir()
	}
	return wd
}

// Validate returns an error when required configuration is inconsistent.
func (c *Config) Validate() error {
	if c.Port <= 0 || c.Port > 65535 {
		return fmt.Errorf("invalid port %d", c.Port)
	}
	if !isShareMode(c.ShareMode) {
		return fmt.Errorf("invalid share mode %q (want public, private or off)", c.ShareMode)
	}
	if c.ShareMode != "off" && c.ZrokToken == "" {
		return fmt.Errorf("NB_ZROK_TOKEN is required when share mode is %q", c.ShareMode)
	}
	if c.ShareMode == "public" && c.AuthToken == "" {
		// Sharing the app with no credentials hands full control of the
		// server (cells, terminals, the whole filesystem) to the network.
		return fmt.Errorf("NB_AUTH_TOKEN is required when share mode is public (the UI is otherwise unprotected)")
	}
	if c.AuthToken == "" && !isLoopbackHost(c.Host) {
		// Same reasoning for a direct non-loopback bind.
		return fmt.Errorf("NB_AUTH_TOKEN is required when binding %s (refusing to expose an unprotected server)", c.Host)
	}
	return nil
}

// isLoopbackHost reports whether the bind address only serves the local
// machine.
func isLoopbackHost(host string) bool {
	switch strings.ToLower(host) {
	case "", "localhost", "127.0.0.1", "::1", "[::1]":
		return true
	}
	return false
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

// HTTPAddr returns the listen address.
func (c *Config) HTTPAddr() string {
	return fmt.Sprintf("%s:%d", c.Host, c.Port)
}

// NotebookDir is where notebook JSON files are persisted.
func (c *Config) NotebookDir() string {
	return filepath.Join(c.DataDir, "notebooks")
}

// TmuxSocketDir is where tmux sockets are created.
func (c *Config) TmuxSocketDir() string {
	return filepath.Join(c.DataDir, "tmux")
}

// EnsureDirs creates every directory the app relies upon.
func (c *Config) EnsureDirs() error {
	for _, d := range []string{c.DataDir, c.NotebookDir(), c.TmuxSocketDir(), c.PythonRoot, c.BunRoot, c.WorkDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return fmt.Errorf("create %s: %w", d, err)
		}
	}
	return nil
}

func isShareMode(m string) bool {
	switch m {
	case "public", "private", "off":
		return true
	}
	return false
}

func defaultDataDir() string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		if hd := os.Getenv("HOME"); hd != "" {
			return filepath.Join(hd, ".go-notebook")
		}
		return ".go-notebook-data"
	}
	return filepath.Join(home, ".go-notebook")
}

func defaultShell() string {
	if s := os.Getenv("SHELL"); s != "" {
		return s
	}
	return "/bin/bash"
}

func getEnv(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func getEnvInt(key string, def int) int {
	if v := os.Getenv(key); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return def
}

func getEnvBool(key string, def bool) bool {
	if v := os.Getenv(key); v != "" {
		if b, err := strconv.ParseBool(v); err == nil {
			return b
		}
	}
	return def
}
