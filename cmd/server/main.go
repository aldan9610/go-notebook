// Command server runs the go-notebook HTTP server.
package main

import (
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/aldan9610/go-notebook/internal/config"
	"github.com/aldan9610/go-notebook/internal/web"
)

var (
	version = "dev"

	hostFlag = flag.String("host", "", "HTTP listen host (env NB_HOST, default 127.0.0.1)")
	portFlag = flag.Int("port", 0, "HTTP listen port (env NB_PORT, default 7400)")
	dataFlag = flag.String("data", "", "data directory (env NB_DATA_DIR)")
	tmuxFlag = flag.Bool("tmux", false, "run cells inside tmux sessions by default (env NB_TMUX)")
	tmuxBin  = flag.String("tmux-bin", "", "tmux binary path (env NB_TMUX_BIN)")

	// zrok options
	shareFlag  = flag.String("share", "off", "zrok share mode for the UI: public, private or off (env NB_SHARE_MODE)")
	tokenFlag  = flag.String("zrok-token", "", "zrok account token used to enable the environment (env NB_ZROK_TOKEN)")
)

func main() {
	flag.Usage = func() {
		fmt.Fprintf(os.Stderr, "go-notebook %s — concurrent multi-language notebook server\n\n", version)
		fmt.Fprintf(os.Stderr, "Usage: %s [flags]\n\nFlags:\n", os.Args[0])
		flag.PrintDefaults()
	}
	flag.Parse()

	cfg := config.FromEnv()
	applyFlags(cfg)

	if err := cfg.Validate(); err != nil {
		log.Fatalf("config: %v", err)
	}
	if err := cfg.EnsureDirs(); err != nil {
		log.Fatalf("dirs: %v", err)
	}

	// zrok environment lives inside the data dir: self-contained app
	if cfg.ShareMode != "off" {
		os.Setenv("NB_ZROK_ENABLED", "1")
	}

	srv, err := web.NewServer(cfg)
	if err != nil {
		log.Fatalf("server: %v", err)
	}
	app := srv.Setup()

	go func() {
		sig := make(chan os.Signal, 1)
		signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
		<-sig
		srv.Shutdown()
	}()

	log.Printf("go-notebook %s listening on http://%s (share=%s)", version, cfg.HTTPAddr(), cfg.ShareMode)
	if err := app.Listen(cfg.HTTPAddr()); err != nil {
		log.Fatalf("listen: %v", err)
	}
}

func applyFlags(cfg *config.Config) {
	if *hostFlag != "" {
		cfg.Host = *hostFlag
	}
	if *portFlag != 0 {
		cfg.Port = *portFlag
	}
	if *dataFlag != "" {
		cfg.DataDir = *dataFlag
		cfg.PythonRoot = filepath.Join(cfg.DataDir, "python")
		cfg.BunRoot = filepath.Join(cfg.DataDir, "bun")
		cfg.WorkDir = filepath.Join(cfg.DataDir, "work")
	}
	if *tmuxFlag {
		cfg.TmuxEnabled = true
	}
	if *tmuxBin != "" {
		cfg.TmuxBinary = *tmuxBin
	}
	if *shareFlag != "" {
		cfg.ShareMode = *shareFlag
	}
	if *tokenFlag != "" {
		cfg.ZrokToken = *tokenFlag
	}
}
