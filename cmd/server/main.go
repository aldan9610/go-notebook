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
	dataFlag = flag.String("data", "", "data directory: notebooks, runtimes, tmux sockets (env NB_DATA_DIR)")
	workFlag = flag.String("work-dir", "", "working directory of cells and terminals (env NB_WORK_DIR, default: the current directory)")
	tmuxFlag = flag.Bool("tmux", false, "run cells inside tmux sessions by default (env NB_TMUX)")
	tmuxBin  = flag.String("tmux-bin", "", "tmux binary path (env NB_TMUX_BIN)")

	// file explorer
	filesRootFlag = flag.String("files-root", "", "limit the file explorer to this directory (env NB_FILES_ROOT, default: the whole filesystem)")

	// zrok options
	shareFlag     = flag.String("share", "", "share the UI through zrok: public, private or off (env NB_SHARE_MODE, default off)")
	tokenFlag     = flag.String("zrok-token", "", "zrok account token used to enable the environment (env NB_ZROK_TOKEN)")
	zrokRootFlag  = flag.String("zrok-root", "", "zrok environment directory (env NB_ZROK_ROOT, default ~/.zrok2)")
	autoStoreFlag = flag.Bool("auto-download", false, "download missing python/bun runtimes automatically (env NB_AUTO_DL)")

	// security: require a token on every request (mandatory when the
	// server is reachable from beyond this machine, e.g. -host 0.0.0.0
	// or -share public)
	authFlag = flag.String("auth-token", "", "require this token on every request (env NB_AUTH_TOKEN)")
)

func main() {
	flag.Usage = func() {
		fmt.Fprintf(os.Stderr, "go-notebook %s — cuaderno concurrente bash/python/bun en el navegador\n\nUsage: %s [flags]\n\nFlags:\n", version, os.Args[0])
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

	srv, err := web.NewServer(cfg, version)
	if err != nil {
		log.Fatalf("server: %v", err)
	}
	app := srv.Setup()

	listenErr := make(chan error, 1)
	go func() {
		listenErr <- app.Listen(cfg.HTTPAddr())
	}()

	// zrok share of the UI, requested at startup with -share
	if cfg.ShareMode != "off" {
		if !srv.ZrokEnabled() {
			if err := srv.EnableZrok(cfg.ZrokToken); err != nil {
				log.Printf("zrok: %v (the UI is still available on http://%s)", err, cfg.HTTPAddr())
			}
		}
		if srv.ZrokEnabled() {
			info, err := srv.ShareUI(cfg.ShareMode)
			if err != nil {
				log.Printf("zrok share: %v", err)
			} else {
				for _, ep := range info.Endpoints {
					log.Printf("zrok: interfaz compartida (%s) en %s", info.Mode, ep)
				}
			}
		}
	}

	log.Printf("go-notebook %s listening on http://%s (workdir %s, share=%s)", version, cfg.HTTPAddr(), cfg.WorkDir, cfg.ShareMode)

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	select {
	case s := <-sig:
		log.Printf("received %s, shutting down", s)
	case err := <-listenErr:
		if err != nil {
			log.Fatalf("listen: %v", err)
		}
	}
	srv.Shutdown()
	if err := app.Shutdown(); err != nil {
		log.Printf("shutdown: %v", err)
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
	}
	if *workFlag != "" {
		cfg.WorkDir = *workFlag
	}
	if *filesRootFlag != "" {
		cfg.FilesRoot = *filesRootFlag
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
	if *zrokRootFlag != "" {
		cfg.ZrokRoot = *zrokRootFlag
	}
	if *autoStoreFlag {
		cfg.AutoDownload = true
	}
	if *authFlag != "" {
		cfg.AuthToken = *authFlag
	}
}
