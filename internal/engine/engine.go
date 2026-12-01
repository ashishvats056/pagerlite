// Package engine is the heart of the pager: it turns events into incidents,
// decides who to page and when, sends pages, and applies acks.
//
//	Handle(event) ── redact ── route ── store.Trigger/Resolve ── kick
//	                                                              │
//	Run loop: every tick (or kick) ────────────────────────────────┘
//	   escalate: for each triggered incident, plan due notify steps
//	             per on-call person; move to the next level after escalate_after
//	   dispatch: claim due notifications and send them in the background,
//	             bundled per person+channel, retry 10s/30s, then mark
//	             failed (next step falls through)
//	   heartbeats, watchdog ping, retention purge
package engine

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"sync"
	"time"

	"pagerlite/internal/config"
	"pagerlite/internal/notify"
	"pagerlite/internal/store"
)

// defaultRedact removes card-number-like digit runs from alert text.
var defaultRedact = []string{`\b\d(?:[ -]?\d){12,18}\b`}

// Engine owns the running state. Config and channels can be swapped by Reload.
type Engine struct {
	store *store.Store
	log   *slog.Logger
	http  *http.Client
	now   func() time.Time

	mu        sync.RWMutex
	cfg       *config.Config
	notifiers map[string]notify.Notifier
	redact    []*regexp.Regexp

	kick        chan struct{}
	retryDelays []time.Duration

	// Sends run in the background so a slow provider never holds up
	// escalation or other people's pages. busy holds the people with a send
	// in flight; their pages wait for the next tick.
	sendMu  sync.Mutex
	busy    map[string]bool
	sendSem chan struct{}
	sending sync.WaitGroup

	warnedMu  sync.Mutex
	warned    map[string]bool // warnOnce keys
	started   time.Time       // heartbeats get a grace period after a restart
	lastPurge time.Time
	lastWatch time.Time
}

// Options holds optional dependencies, mainly for tests.
type Options struct {
	Now    func() time.Time
	Client *http.Client
}

// New creates an engine.
func New(cfg *config.Config, notifiers map[string]notify.Notifier, st *store.Store, log *slog.Logger, opt Options) (*Engine, error) {
	e := &Engine{
		store:       st,
		log:         log,
		http:        opt.Client,
		now:         opt.Now,
		kick:        make(chan struct{}, 1),
		busy:        map[string]bool{},
		sendSem:     make(chan struct{}, sendConcurrency),
		retryDelays: []time.Duration{10 * time.Second, 30 * time.Second},
	}
	if e.now == nil {
		e.now = func() time.Time { return time.Now().UTC() }
	}
	if e.http == nil {
		e.http = &http.Client{Timeout: 10 * time.Second}
	}
	e.started = e.now()
	if err := e.Reload(cfg, notifiers); err != nil {
		return nil, err
	}
	return e, nil
}

// Reload swaps in a new config and channel set. Open incidents keep their
// policy name and level; targets are looked up again on the next tick.
func (e *Engine) Reload(cfg *config.Config, notifiers map[string]notify.Notifier) error {
	patterns := append(append([]string{}, defaultRedact...), cfg.Server.Redact...)
	res := make([]*regexp.Regexp, 0, len(patterns))
	for _, p := range patterns {
		re, err := regexp.Compile(p)
		if err != nil {
			return fmt.Errorf("redact pattern: %w", err)
		}
		res = append(res, re)
	}
	e.mu.Lock()
	e.cfg, e.notifiers, e.redact = cfg, notifiers, res
	e.mu.Unlock()
	e.Kick()
	return nil
}

// Config returns the current config. Treat it as read-only.
func (e *Engine) Config() *config.Config {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.cfg
}

// Notifier returns a configured channel.
func (e *Engine) Notifier(name string) (notify.Notifier, bool) {
	e.mu.RLock()
	defer e.mu.RUnlock()
	n, ok := e.notifiers[name]
	return n, ok
}

// Store exposes the store for read-only API handlers.
func (e *Engine) Store() *store.Store { return e.store }

// Now is the engine clock.
func (e *Engine) Now() time.Time { return e.now() }

// Kick asks the run loop to tick soon (e.g. right after a new incident).
func (e *Engine) Kick() {
	select {
	case e.kick <- struct{}{}:
	default:
	}
}

// warnOnce logs a warning the first time a key is seen, so a condition that
// holds on every tick does not flood the log.
func (e *Engine) warnOnce(key, msg string, args ...any) {
	e.warnedMu.Lock()
	defer e.warnedMu.Unlock()
	if e.warned == nil {
		e.warned = map[string]bool{}
	}
	if e.warned[key] {
		return
	}
	e.warned[key] = true
	e.log.Warn(msg, args...)
}

// Run ticks until ctx is cancelled, then waits for sends in flight.
func (e *Engine) Run(ctx context.Context) {
	t := time.NewTicker(e.Config().Server.TickInterval.Duration)
	defer t.Stop()
	defer e.WaitSends()
	for {
		if err := e.Tick(ctx); err != nil && ctx.Err() == nil {
			e.log.Error("tick failed", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-e.kick:
		}
	}
}

// Tick runs one round of escalation, dispatch and housekeeping.
func (e *Engine) Tick(ctx context.Context) error {
	now := e.now()
	if err := e.escalate(ctx, now); err != nil {
		return fmt.Errorf("escalate: %w", err)
	}
	if err := e.dispatch(ctx, now); err != nil {
		return fmt.Errorf("dispatch: %w", err)
	}
	e.checkHeartbeats(ctx, now)
	e.housekeeping(ctx, now)
	return nil
}

func (e *Engine) housekeeping(ctx context.Context, now time.Time) {
	cfg := e.Config()
	if now.Sub(e.lastPurge) >= time.Hour {
		e.lastPurge = now
		cut := now.Add(-time.Duration(cfg.Server.RetentionDays) * 24 * time.Hour)
		if n, err := e.store.Purge(ctx, cut); err != nil {
			e.log.Error("retention purge failed", "err", err)
		} else if n > 0 {
			e.log.Info("retention purge", "incidents_deleted", n)
		}
	}
	if cfg.Server.WatchdogURL != "" && now.Sub(e.lastWatch) >= time.Minute {
		e.lastWatch = now
		go e.pingWatchdog(cfg.Server.WatchdogURL)
	}
}

func (e *Engine) pingWatchdog(url string) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		e.log.Error("watchdog request", "err", err)
		return
	}
	resp, err := e.http.Do(req)
	if err != nil {
		e.log.Warn("watchdog ping failed", "err", err)
		return
	}
	resp.Body.Close()
	if resp.StatusCode >= 300 {
		e.log.Warn("watchdog ping rejected", "status", resp.StatusCode)
	}
}
