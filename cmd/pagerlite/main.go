// Command pagerlite is a small self-hosted on-call pager.
//
//	pagerlite serve  -config pager.yaml   run the pager
//	pagerlite check  -config pager.yaml   validate config, print webhook URLs and warnings
//	pagerlite test   -config pager.yaml -user alice -channel sms   send a test page
//	pagerlite oncall -config pager.yaml   show who is on call now
//	pagerlite token                       print a new random token for the config
//	pagerlite version                     print the version
//
// -config defaults to $PAGERLITE_CONFIG, then pager.yaml.
package main

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"syscall"
	"time"
	_ "time/tzdata" // schedules work even on hosts without zoneinfo

	"pagerlite/internal/config"
	"pagerlite/internal/engine"
	"pagerlite/internal/ingest"
	"pagerlite/internal/notify"
	"pagerlite/internal/oncall"
	"pagerlite/internal/server"
	"pagerlite/internal/store"
)

var version = "dev"

const usage = `pagerlite %s: a small self-hosted on-call pager

usage:
  pagerlite serve  [-config pager.yaml]
  pagerlite check  [-config pager.yaml]
  pagerlite test   [-config pager.yaml] -user <id> -channel <name>
  pagerlite oncall [-config pager.yaml]
  pagerlite token
  pagerlite version
`

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func run(args []string, out io.Writer) error {
	if len(args) == 0 {
		fmt.Fprintf(out, usage, version)
		return errors.New("missing command")
	}
	switch args[0] {
	case "help", "-h", "-help", "--help":
		fmt.Fprintf(out, usage, version)
		return nil
	}
	fs := flag.NewFlagSet(args[0], flag.ContinueOnError)
	cfgPath := fs.String("config", envOr("PAGERLITE_CONFIG", "pager.yaml"), "path to pager.yaml")
	user := fs.String("user", "", "user id (test)")
	channel := fs.String("channel", "", "channel name (test)")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q (use -config <file> to choose the config)", fs.Arg(0))
	}
	switch args[0] {
	case "serve":
		return serve(*cfgPath)
	case "check":
		return check(*cfgPath, out)
	case "test":
		return testPage(*cfgPath, *user, *channel, out)
	case "oncall":
		return showOnCall(*cfgPath, out)
	case "token":
		fmt.Fprintln(out, newToken())
		return nil
	case "version":
		fmt.Fprintf(out, "%s (database schema %d)\n", version, store.SchemaVersion())
		return nil
	default:
		fmt.Fprintf(out, usage, version)
		return fmt.Errorf("unknown command %q", args[0])
	}
}

func newLogger() *slog.Logger {
	return slog.New(slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
}

func httpClient() *http.Client {
	return &http.Client{Timeout: 15 * time.Second}
}

// load reads the config and builds channels: everything `check` verifies.
func load(path string, log *slog.Logger) (*config.Config, map[string]notify.Notifier, error) {
	cfg, err := config.Load(path)
	if err != nil {
		return nil, nil, err
	}
	notifiers, err := notify.Build(cfg, notify.Env{PublicURL: cfg.Server.PublicURL, Client: httpClient(), Log: log})
	if err != nil {
		return nil, nil, err
	}
	// Build every parser too, so a reload is all-or-nothing: nothing is
	// swapped in unless the whole config is usable.
	for _, in := range cfg.Integrations {
		if _, err := ingest.Build(in); err != nil {
			return nil, nil, err // already names the integration
		}
	}
	return cfg, notifiers, nil
}

func serve(path string) error {
	log := newLogger()
	cfg, notifiers, err := load(path, log)
	if err != nil {
		return err
	}
	st, err := store.Open(filepath.Join(cfg.Server.DataDir, "pagerlite.db"))
	if err != nil {
		return err
	}
	defer st.Close()
	eng, err := engine.New(cfg, notifiers, st, log, engine.Options{Client: httpClient()})
	if err != nil {
		return err
	}
	srv, err := server.New(eng, log, httpClient())
	if err != nil {
		return err
	}
	ln, err := net.Listen("tcp", cfg.Server.Listen) // fail before claiming to have started
	if err != nil {
		return fmt.Errorf("listen on %s: %w", cfg.Server.Listen, err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	engineDone := make(chan struct{})
	go func() { eng.Run(ctx); close(engineDone) }()
	go reloadOnHUP(ctx, path, eng, srv, log)

	hs := &http.Server{Handler: srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Second,
		WriteTimeout: 45 * time.Second, IdleTimeout: 120 * time.Second}
	errc := make(chan error, 1)
	go func() { errc <- hs.Serve(ln) }()
	log.Info("pagerlite started", "version", version, "listen", ln.Addr().String(), "public_url", cfg.Server.PublicURL)
	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	log.Info("shutting down; finishing pages already being sent")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	err = hs.Shutdown(shutdownCtx)
	<-engineDone
	return err
}

// reloadOnHUP re-reads the config on SIGHUP. An invalid file is rejected
// and the running config stays in place.
func reloadOnHUP(ctx context.Context, path string, eng *engine.Engine, srv *server.Server, log *slog.Logger) {
	hup := make(chan os.Signal, 1)
	signal.Notify(hup, syscall.SIGHUP)
	defer signal.Stop(hup)
	for {
		select {
		case <-ctx.Done():
			return
		case <-hup:
		}
		cfg, notifiers, err := load(path, log)
		old := eng.Config()
		if err == nil {
			err = eng.Reload(cfg, notifiers)
		}
		if err == nil {
			err = srv.Reload()
		}
		if err != nil {
			log.Error("config reload rejected, keeping the running config", "err", err)
			continue
		}
		log.Info("config reloaded")
		for _, key := range restartOnly(old, cfg) {
			log.Warn("this setting changed but only takes effect after a restart", "key", key)
		}
	}
}

// restartOnly lists changed settings that a reload cannot apply. Secrets
// from ${ENV} are read from the process environment, so a changed .env
// also needs a restart (documented in SETUP.md).
func restartOnly(old, cur *config.Config) []string {
	var keys []string
	if old.Server.Listen != cur.Server.Listen {
		keys = append(keys, "server.listen")
	}
	if old.Server.DataDir != cur.Server.DataDir {
		keys = append(keys, "server.data_dir")
	}
	if old.Server.TickInterval != cur.Server.TickInterval {
		keys = append(keys, "server.tick_interval")
	}
	return keys
}

func testPage(path, user, channel string, out io.Writer) error {
	if user == "" || channel == "" {
		return errors.New("test needs -user and -channel")
	}
	log := newLogger()
	cfg, notifiers, err := load(path, log)
	if err != nil {
		return err
	}
	st, err := store.Open(filepath.Join(os.TempDir(), fmt.Sprintf("pagerlite-test-%d.db", os.Getpid())))
	if err != nil {
		return err
	}
	defer func() { st.Close(); os.Remove(st.Path()) }()
	eng, err := engine.New(cfg, notifiers, st, log, engine.Options{})
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := server.SendTest(ctx, eng, user, channel); err != nil {
		return err
	}
	fmt.Fprintf(out, "test page sent to %s via %s\n", user, channel)
	return nil
}

func showOnCall(path string, out io.Writer) error {
	cfg, err := config.Load(path)
	if err != nil {
		return err
	}
	names := make([]string, 0, len(cfg.Schedules))
	for n := range cfg.Schedules {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		who, err := oncall.Who(cfg.Schedules[n], time.Now())
		if err != nil {
			who = "error: " + err.Error()
		}
		fmt.Fprintf(out, "%-20s %s\n", n, who)
	}
	return nil
}

func newToken() string {
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		panic(err) // crypto/rand never fails on supported platforms
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}
