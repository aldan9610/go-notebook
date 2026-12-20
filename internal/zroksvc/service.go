// Package zroksvc integrates the zrok Go SDK: enabling the environment,
// creating public/private shares that expose the notebook UI and extra
// local services, and driving the ziti listener that serves traffic.
package zroksvc

import (
	"fmt"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/openziti/zrok/v2/environment"
	"github.com/openziti/zrok/v2/sdk/golang/sdk"
	env_core "github.com/openziti/zrok/v2/environment/env_core"
)

// ShareInfo describes a live zrok share.
type ShareInfo struct {
	Token      string    `json:"token"`
	Mode       string    `json:"mode"` // public | private
	Target     string    `json:"target"`
	Endpoints  []string  `json:"endpoints"`
	CreatedAt  time.Time `json:"createdAt"`
	IsUI       bool      `json:"isUI"` // marks the main UI share
	LocalAddr  string    `json:"localAddr"`
}

// Service manages the zrok environment and shares.
type Service struct {
	mu     sync.Mutex
	root   env_core.Root
	shares map[string]*managedShare
}

type managedShare struct {
	info    ShareInfo
	stop    func()
}

// New creates a zrok service. The environment is loaded lazily on
// Enable/Start so the app boots even without a zrok account.
func New() *Service {
	return &Service{shares: map[string]*managedShare{}}
}

// Enabled reports whether the local zrok environment is enabled.
func (s *Service) Enabled() bool {
	s.mu.Lock()
	root := s.root
	s.mu.Unlock()
	if root == nil {
		var err error
		root, err = environment.LoadRoot()
		if err != nil {
			return false
		}
		s.mu.Lock()
		s.root = root
		s.mu.Unlock()
	}
	return root.IsEnabled()
}

// Enable enables the zrok environment with the account token, storing
// it under the configured ZROK home (see Init).
func (s *Service) Enable(token, host string) error {
	if token == "" {
		return fmt.Errorf("zrok account token is empty")
	}
	s.mu.Lock()
	root := s.root
	s.mu.Unlock()
	if root == nil {
		r, err := environment.LoadRoot()
		if err != nil {
			return fmt.Errorf("load zrok root: %w", err)
		}
		root = r
		s.mu.Lock()
		s.root = root
		s.mu.Unlock()
	}
	if root.IsEnabled() {
		return nil // already enabled
	}
	// the SDK writes the ziti identity into the root; AccountToken rides
	// on the root environment via EnableRequest
	if err := root.SetConfig(&env_core.Config{ApiEndpoint: "https://api.zrok.io"}); err != nil {
		return fmt.Errorf("set zrok config: %w", err)
	}
	// EnableEnvironment expects root.Environment() pre-populated with the
	// account token (mirrors `zrok enable <token>`)
	// root is shared with Enabled/ShareService readers: mutate the
	// environment fields under the service lock so the writes cannot
	// race with them.
	s.mu.Lock()
	root.Environment().AccountToken = token
	s.mu.Unlock()
	if host == "" {
		host, _ = osHostname()
	}
	env, err := sdk.EnableEnvironment(root, &sdk.EnableRequest{
		Description: "go-notebook",
		Host:        host,
	})
	if err != nil {
		return fmt.Errorf("enable zrok environment: %w", err)
	}
	s.mu.Lock()
	root.Environment().ZitiIdentity = env.ZitiIdentity
	root.Environment().ApiEndpoint = root.Config().ApiEndpoint
	s.mu.Unlock()
	if err := root.SetEnvironment(root.Environment()); err != nil {
		return fmt.Errorf("persist zrok environment: %w", err)
	}
	if err := root.SaveZitiIdentityNamed(root.EnvironmentIdentityName(), env.ZitiConfig); err != nil {
		return fmt.Errorf("save ziti identity: %w", err)
	}
	return nil
}

// Init points the zrok environment at a custom root directory (inside
// our data dir) so the app is self-contained.
func (s *Service) Init(zrokHome string) {
	environment.SetRootDirName(zrokHome)
	s.mu.Lock()
	s.root = nil // force reload with new root dir
	s.mu.Unlock()
}

// ShareUIService creates a public or private zrok share proxying the
// local HTTP server and keeps it running until Stop is called.
func (s *Service) ShareUIService(mode string, localAddr string) (*ShareInfo, error) {
	info, err := s.ShareService(mode, localAddr, localAddr, true)
	return info, err
}

// ShareService creates a zrok share for target (a local host:port), and
// starts the ziti listener proxying it through zrok.
func (s *Service) ShareService(mode, target string, localAddr string, isUI bool) (*ShareInfo, error) {
	s.mu.Lock()
	root := s.root
	s.mu.Unlock()
	if root == nil {
		r, err := environment.LoadRoot()
		if err != nil {
			return nil, fmt.Errorf("load zrok root: %w", err)
		}
		s.mu.Lock()
		s.root = r
		s.mu.Unlock()
		root = r
	}
	if !root.IsEnabled() {
		return nil, fmt.Errorf("zrok environment is not enabled (run with --zrok-token or enable first)")
	}

	shareMode := sdk.PublicShareMode
	if mode == "private" {
		shareMode = sdk.PrivateShareMode
	}

	shr, err := sdk.CreateShare(root, &sdk.ShareRequest{
		ShareMode:     shareMode,
		BackendMode:   sdk.ProxyBackendMode,
		Target:        target,
	})
	if err != nil {
		return nil, fmt.Errorf("create zrok share: %w", err)
	}

	listener, err := sdk.NewListener(shr.Token, root)
	if err != nil {
		_ = sdk.DeleteShare(root, shr)
		return nil, fmt.Errorf("create ziti listener: %w", err)
	}

	// proxy ziti traffic to the local target
	targetURL, err := url.Parse("http://" + target)
	if err != nil {
		_ = listener.Close()
		_ = sdk.DeleteShare(root, shr)
		return nil, fmt.Errorf("parse target url: %w", err)
	}
	proxy := httputil.NewSingleHostReverseProxy(targetURL)

	srv := &http.Server{
		ReadHeaderTimeout: 10 * time.Second,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			proxy.ServeHTTP(w, r)
		}),
	}

	errCh := make(chan error, 1)
	go func() {
		errCh <- srv.Serve(listener)
	}()

	info := &ShareInfo{
		Token:     shr.Token,
		Mode:      mode,
		Target:    target,
		Endpoints: shr.FrontendEndpoints,
		CreatedAt: time.Now(),
		IsUI:      isUI,
		LocalAddr: localAddr,
	}

	s.mu.Lock()
	s.shares[shr.Token] = &managedShare{
		info: *info,
		stop: func() {
			_ = srv.Close()
			_ = listener.Close()
		},
	}
	s.mu.Unlock()

	// reap the server if it dies (Serve returns ErrServerClosed on Close)
	go func() {
		if err := <-errCh; err != nil && err != http.ErrServerClosed {
			_ = s.StopShare(shr.Token)
		}
	}()

	return info, nil
}

// StopShare tears down a share (listener + zrok record).
func (s *Service) StopShare(token string) error {
	s.mu.Lock()
	root := s.root
	ms, ok := s.shares[token]
	delete(s.shares, token)
	s.mu.Unlock()
	if !ok {
		return fmt.Errorf("share %q not found", token)
	}
	if ms.stop != nil {
		ms.stop()
	}
	if root != nil {
		_ = sdk.DeleteShare(root, &sdk.Share{Token: token})
	}
	return nil
}

// ListShares returns current live shares.
func (s *Service) ListShares() []ShareInfo {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]ShareInfo, 0, len(s.shares))
	for _, ms := range s.shares {
		out = append(out, ms.info)
	}
	return out
}

// StopAll closes everything (used on shutdown).
func (s *Service) StopAll() {
	s.mu.Lock()
	tokens := make([]string, 0, len(s.shares))
	for tok := range s.shares {
		tokens = append(tokens, tok)
	}
	s.mu.Unlock()
	for _, tok := range tokens {
		_ = s.StopShare(tok)
	}
}

// NormalizeMode validates "public"/"private".
func NormalizeMode(mode string) (string, error) {
	switch strings.ToLower(mode) {
	case "public", "private":
		return strings.ToLower(mode), nil
	default:
		return "", fmt.Errorf("invalid share mode %q (want public or private)", mode)
	}
}

// freeLocalPort is used by tests to obtain an unused port.
func freeLocalPort() (string, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", err
	}
	defer l.Close()
	addr := l.Addr().String()
	return strings.TrimPrefix(addr, "127.0.0.1:"), nil
}

// osHostname returns the machine hostname (used as the zrok enable host).
func osHostname() (string, error) {
	return os.Hostname()
}
