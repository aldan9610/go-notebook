package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestFromEnvDefaults(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("NB_PORT", "")
	t.Setenv("NB_HOST", "")
	t.Setenv("NB_DATA_DIR", dir)
	t.Setenv("NB_SHARE_MODE", "")
	t.Setenv("NB_ZROK_TOKEN", "")

	c := FromEnv()
	if c.Port != 7400 {
		t.Errorf("default port = %d, want 7400", c.Port)
	}
	if c.Host != "127.0.0.1" {
		t.Errorf("default host = %q, want 127.0.0.1", c.Host)
	}
	if c.ShareMode != "off" {
		t.Errorf("default share mode = %q, want off", c.ShareMode)
	}
	if want := filepath.Join(dir, "python"); c.PythonRoot != want {
		t.Errorf("python root = %q, want %q", c.PythonRoot, want)
	}
	// cells run where the server was started unless NB_WORK_DIR is set
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if c.WorkDir != wd {
		t.Errorf("work dir = %q, want the launch directory %q", c.WorkDir, wd)
	}
	if c.FilesRoot != "" {
		t.Errorf("files root = %q, want the whole filesystem", c.FilesRoot)
	}

	t.Setenv("NB_WORK_DIR", "/srv/proyectos")
	t.Setenv("NB_FILES_ROOT", "/srv")
	c = FromEnv()
	if c.WorkDir != "/srv/proyectos" {
		t.Errorf("work dir = %q, want /srv/proyectos", c.WorkDir)
	}
	if c.FilesRoot != "/srv" {
		t.Errorf("files root = %q, want /srv", c.FilesRoot)
	}
}

func TestValidateShareModeRequiresToken(t *testing.T) {
	t.Setenv("NB_SHARE_MODE", "")
	c := FromEnv()
	c.ShareMode = "public"
	if err := c.Validate(); err == nil {
		t.Error("expected error when share mode public without token")
	}
	c.ZrokToken = "tok"
	// sharing publicly still needs an auth token: without it the UI
	// (cells, terminals, the whole filesystem) is handed to the network
	if err := c.Validate(); err == nil {
		t.Error("expected error when share mode public without auth token")
	}
	c.AuthToken = "sekret"
	if err := c.Validate(); err != nil {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestValidateNonLoopbackRequiresAuth(t *testing.T) {
	c := &Config{ShareMode: "off", Port: 1000, Host: "0.0.0.0"}
	if err := c.Validate(); err == nil {
		t.Error("expected error when binding non-loopback without auth token")
	}
	c.AuthToken = "sekret"
	if err := c.Validate(); err != nil {
		t.Errorf("unexpected error: %v", err)
	}
	// loopback binds stay open without a token (local-only use)
	c.Host = "127.0.0.1"
	c.AuthToken = ""
	if err := c.Validate(); err != nil {
		t.Errorf("unexpected error for loopback bind: %v", err)
	}
}

func TestValidateInvalidShareMode(t *testing.T) {
	c := &Config{ShareMode: "bogus", Port: 1000}
	if err := c.Validate(); err == nil {
		t.Error("expected error for invalid share mode")
	}
}

func TestValidatePort(t *testing.T) {
	c := &Config{ShareMode: "off", Port: 99999}
	if err := c.Validate(); err == nil {
		t.Error("expected error for invalid port")
	}
}

func TestHTTPAddr(t *testing.T) {
	c := &Config{Host: "0.0.0.0", Port: 8080}
	if got := c.HTTPAddr(); got != "0.0.0.0:8080" {
		t.Errorf("HTTPAddr = %q", got)
	}
}

func TestEnsureDirs(t *testing.T) {
	dir := t.TempDir()
	c := &Config{
		Port:       7400,
		DataDir:    dir,
		PythonRoot: filepath.Join(dir, "python"),
		BunRoot:    filepath.Join(dir, "bun"),
		WorkDir:    filepath.Join(dir, "work"),
	}
	if err := c.EnsureDirs(); err != nil {
		t.Fatalf("EnsureDirs: %v", err)
	}
	for _, d := range []string{dir, c.PythonRoot, c.BunRoot, c.NotebookDir(), c.TmuxSocketDir()} {
		if _, err := filepath.Abs(d); err != nil {
			t.Errorf("dir %q not usable: %v", d, err)
		}
	}
}
