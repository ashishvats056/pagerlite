// Package server exposes the pager over HTTP.
//
//	GET  /healthz                          liveness + database check (no auth)
//	POST /hooks/{name}/{token}             alerts from monitoring tools; heartbeat pings
//	GET  /hooks/{name}/{token}             heartbeat pings only (curl-friendly)
//	GET  /a/{token}                        ack page (shows buttons, changes nothing)
//	POST /a/{token}                        ack or resolve from the page
//	GET|POST /cb/{channel}[/{token}]       provider callbacks: keypress, WhatsApp reply
//	/api/...                               JSON API, Authorization: Bearer <api token>
package server

import (
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"time"

	"pagerlite/internal/engine"
	"pagerlite/internal/ingest"
)

const maxBody = 1 << 20 // 1 MiB

// Server holds HTTP state. Parsers are rebuilt on Reload.
type Server struct {
	eng    *engine.Engine
	log    *slog.Logger
	client *http.Client

	mu      sync.RWMutex
	parsers map[string]ingest.Parser

	perIP     *limiter // ack page and callbacks
	perSource *limiter // valid webhook traffic, per integration
	authFails *limiter // failed tokens, per client IP
	ipHeader  string
}

// New builds a server for the engine's current config.
func New(eng *engine.Engine, log *slog.Logger, client *http.Client) (*Server, error) {
	s := &Server{
		eng:       eng,
		log:       log,
		client:    client,
		perIP:     newLimiter(5, 30),
		perSource: newLimiter(50, 500),
		authFails: newLimiter(10.0/60, 10),
	}
	return s, s.Reload()
}

// Reload rebuilds webhook parsers from the engine's config.
func (s *Server) Reload() error {
	cfg := s.eng.Config()
	parsers := map[string]ingest.Parser{}
	var problems []string
	for _, in := range cfg.Integrations {
		p, err := ingest.Build(in)
		if err != nil {
			problems = append(problems, fmt.Sprintf("integration %q: %v", in.Name, err))
			continue
		}
		parsers[in.Name] = p
	}
	if len(problems) > 0 {
		return fmt.Errorf("invalid integrations:\n  - %s", strings.Join(problems, "\n  - "))
	}
	s.mu.Lock()
	s.parsers, s.ipHeader = parsers, cfg.Server.ClientIPHeader
	s.mu.Unlock()
	return nil
}

// Handler returns the routed, logged handler.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.health)
	mux.HandleFunc("POST /hooks/{name}/{token}", s.hook)
	mux.HandleFunc("GET /hooks/{name}/{token}", s.heartbeatGet)
	mux.HandleFunc("GET /a/{token}", s.ackPage)
	mux.HandleFunc("POST /a/{token}", s.ackSubmit)
	mux.HandleFunc("/cb/{channel}", s.callback)
	mux.HandleFunc("/cb/{channel}/{$}", s.callback) // fixed URLs (Meta, Exotel passthru)
	mux.HandleFunc("/cb/{channel}/{token}", s.callback)
	s.apiRoutes(mux)
	return s.logged(securityHeaders(mux))
}

func (s *Server) health(w http.ResponseWriter, r *http.Request) {
	if err := s.eng.Store().Ping(r.Context()); err != nil {
		s.log.Error("health check: database", "err", err)
		http.Error(w, "database unavailable", http.StatusServiceUnavailable)
		return
	}
	w.Write([]byte("ok\n")) //nolint:errcheck
}

// clientIP is the rate-limit key for a request: the peer address, or, when
// client_ip_header is set, the LAST value of that header (the one your own
// proxy appended; values to its left come from the client and can be forged).
// Only valid IPs are used, and IPv6 clients are keyed by their /64 so one
// host cannot rotate addresses to escape limits.
func (s *Server) clientIP(r *http.Request) string {
	s.mu.RLock()
	h := s.ipHeader
	s.mu.RUnlock()
	if h != "" {
		parts := strings.Split(r.Header.Get(h), ",")
		if ip, err := netip.ParseAddr(strings.TrimSpace(parts[len(parts)-1])); err == nil {
			return limitKey(ip)
		}
	}
	if ap, err := netip.ParseAddrPort(r.RemoteAddr); err == nil {
		return limitKey(ap.Addr())
	}
	return "unknown"
}

func limitKey(ip netip.Addr) string {
	ip = ip.Unmap()
	if ip.Is6() {
		p, _ := ip.Prefix(64)
		return p.String()
	}
	return ip.String()
}

// tokenOK compares a presented token against the allowed list in constant time.
func tokenOK(presented string, allowed []string) bool {
	ok := 0
	for _, a := range allowed {
		ok |= subtle.ConstantTimeCompare([]byte(presented), []byte(a))
	}
	return ok == 1 && presented != ""
}

// envelope is the JSON shape of every API response.
type envelope struct {
	OK    bool   `json:"ok"`
	Data  any    `json:"data,omitempty"`
	Error string `json:"error,omitempty"`
}

func writeJSON(w http.ResponseWriter, status int, data any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(envelope{OK: status < 400, Data: data}) //nolint:errcheck
}

func writeErr(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(envelope{OK: false, Error: msg}) //nolint:errcheck
}

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cache-Control", "no-store")
		next.ServeHTTP(w, r)
	})
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(code int) {
	r.status = code
	r.ResponseWriter.WriteHeader(code)
}

// logged writes one structured line per request. It logs the route pattern,
// never the raw path, because paths carry tokens.
func (s *Server) logged(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)
		s.log.Info("http", "method", r.Method, "route", r.Pattern, "status", rec.status,
			"ms", time.Since(start).Milliseconds())
	})
}
