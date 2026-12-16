// Command ui serves the web interface on 127.0.0.1 and talks to the core only
// through its API. The core does not supervise it: run it as a user service.
//
//	KOMBINAT_ROOT=/abs/root interfaces-web
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"kombinat/interfaces-web/src/auth"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx); err != nil {
		fmt.Fprintln(os.Stderr, "interfaces-web:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context) error {
	root := os.Getenv("KOMBINAT_ROOT")
	if !filepath.IsAbs(root) {
		return errors.New("KOMBINAT_ROOT must be the absolute Kombinat root")
	}
	c := newCore(root)
	cfg, modules, err := waitConfig(ctx, c)
	if err != nil {
		return err
	}
	ln, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(cfg.Server.Port)))
	if err != nil {
		return err
	}
	port := ln.Addr().(*net.TCPAddr).Port
	addr := "http://127.0.0.1:" + strconv.Itoa(port)

	data := filepath.Join(root, "var", "modules", moduleName)
	if err := os.MkdirAll(data, 0o700); err != nil {
		return err
	}
	static, err := fs.Sub(staticFS, "static")
	if err != nil {
		return err
	}
	s := &server{
		core:     c,
		cfg:      cfg,
		modules:  modules,
		logins:   auth.Store{Dir: filepath.Join(data, "logins"), TTL: time.Duration(cfg.Server.LoginSeconds) * time.Second},
		sessions: auth.Store{Dir: filepath.Join(data, "sessions"), TTL: time.Duration(cfg.Server.SessionHours) * time.Hour},
		static:   static,
	}
	b, _ := json.Marshal(map[string]any{"url": addr, "pid": os.Getpid()})
	rt := filepath.Join(data, "ui.json")
	if err := os.WriteFile(rt+".tmp", append(b, '\n'), 0o600); err != nil {
		return err
	}
	if err := os.Rename(rt+".tmp", rt); err != nil {
		return err
	}
	defer os.Remove(rt)

	srv := &http.Server{Handler: s.handler(port), ReadHeaderTimeout: 10 * time.Second}
	c.event(ctx, "start", "web interface on "+addr)
	fmt.Fprintf(os.Stderr, ":: web interface on %s\n", addr)
	errc := make(chan error, 1)
	go func() { errc <- srv.Serve(ln) }()
	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	shut, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return srv.Shutdown(shut)
}

// waitConfig asks the core for this module's merged config, until it answers.
func waitConfig(ctx context.Context, c *core) (uiConfig, string, error) {
	said := false
	for {
		cfg, modules, err := loadConfig(ctx, c)
		if !errors.Is(err, errOffline) {
			return cfg, modules, err
		}
		if !said {
			fmt.Fprintln(os.Stderr, "interfaces-web: waiting for the core")
			said = true
		}
		select {
		case <-ctx.Done():
			return cfg, "", ctx.Err()
		case <-time.After(time.Second):
		}
	}
}

func loadConfig(ctx context.Context, c *core) (cfg uiConfig, modules string, err error) {
	var all struct {
		Core struct {
			Modules struct {
				Dir string `json:"dir"`
			} `json:"modules"`
		} `json:"core"`
		Modules map[string]json.RawMessage `json:"modules"`
	}
	if err := c.get(ctx, "/api/config", &all); err != nil {
		return cfg, "", err
	}
	raw, ok := all.Modules[moduleName]
	if !ok {
		return cfg, "", errors.New("the core has no valid interfaces-web module; run kombinat module check")
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return cfg, "", fmt.Errorf("config: %w", err)
	}
	for _, r := range []struct {
		key           string
		got, min, max int
	}{
		{"server.port", cfg.Server.Port, 0, 65535},
		{"server.login_seconds", cfg.Server.LoginSeconds, 10, 3600},
		{"server.session_hours", cfg.Server.SessionHours, 1, 8760},
		{"ui.pulse_seconds", cfg.UI.PulseSeconds, 1, 3600},
		{"ui.log_limit", cfg.UI.LogLimit, 10, 1000},
	} {
		if r.got < r.min || r.got > r.max {
			return cfg, "", fmt.Errorf("config %s: must be %d to %d", r.key, r.min, r.max)
		}
	}
	if !moduleNameRe.MatchString(cfg.UI.Control) {
		return cfg, "", errors.New("config ui.control_module: must be a module name")
	}
	modules = all.Core.Modules.Dir
	if !filepath.IsAbs(modules) {
		modules = filepath.Join(c.root, modules)
	}
	return cfg, modules, nil
}
