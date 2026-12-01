package server

import (
	"context"
	"errors"
	"io"
	"net/http"
	"time"

	"pagerlite/internal/config"
	"pagerlite/internal/engine"
	"pagerlite/internal/ingest"
)

// hook receives alerts (integrations) and pings (heartbeats).
// It answers 2xx only after every event is committed to the database, so
// a crash before that makes the source retry.
func (s *Server) hook(w http.ResponseWriter, r *http.Request) {
	name, token := r.PathValue("name"), r.PathValue("token")
	cfg := s.eng.Config()
	if hb, ok := findHeartbeat(cfg, name); ok {
		s.ping(w, r, hb, token)
		return
	}
	in, ok := findIntegration(cfg, name)
	if !ok || !tokenOK(token, in.Tokens) {
		s.denied(w, r)
		return
	}
	if !s.perSource.allow(name) {
		writeErr(w, http.StatusTooManyRequests, "rate limit exceeded for this integration")
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
	if err != nil {
		writeErr(w, http.StatusRequestEntityTooLarge, "body too large or unreadable")
		return
	}
	s.mu.RLock()
	parser := s.parsers[name]
	s.mu.RUnlock()
	if parser == nil {
		writeErr(w, http.StatusServiceUnavailable, "integration is not ready, check the config")
		return
	}
	res, err := parser.Parse(body, r.Header)
	if err != nil {
		s.log.Warn("webhook parse failed", "integration", name, "err", err)
		writeErr(w, http.StatusBadRequest, "could not parse payload: "+err.Error())
		return
	}
	if res.ConfirmURL != "" {
		s.confirm(w, r, name, res.ConfirmURL)
		return
	}
	outcomes := make([]engine.Outcome, 0, len(res.Events))
	for _, ev := range res.Events {
		out, err := s.eng.Handle(r.Context(), ev)
		if err != nil {
			s.log.Error("handle event", "integration", name, "err", err)
			writeErr(w, http.StatusInternalServerError, "could not record event")
			return
		}
		outcomes = append(outcomes, out)
	}
	writeJSON(w, http.StatusAccepted, outcomes)
}

func (s *Server) confirm(w http.ResponseWriter, r *http.Request, name, url string) {
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	if err := ingest.ConfirmSubscription(ctx, s.client, url); err != nil {
		s.log.Warn("SNS subscription confirm failed", "integration", name, "err", err)
		writeErr(w, http.StatusBadRequest, "subscription confirmation failed")
		return
	}
	s.log.Info("SNS subscription confirmed", "integration", name)
	writeJSON(w, http.StatusOK, map[string]string{"result": "subscription confirmed"})
}

// heartbeatGet lets cron jobs ping with a plain `curl URL`.
func (s *Server) heartbeatGet(w http.ResponseWriter, r *http.Request) {
	cfg := s.eng.Config()
	hb, ok := findHeartbeat(cfg, r.PathValue("name"))
	if !ok {
		if in, isIn := findIntegration(cfg, r.PathValue("name")); isIn && tokenOK(r.PathValue("token"), in.Tokens) {
			writeErr(w, http.StatusMethodNotAllowed, "this webhook URL works: monitoring tools send alerts to it with POST")
			return
		}
		s.denied(w, r)
		return
	}
	s.ping(w, r, hb, r.PathValue("token"))
}

func (s *Server) ping(w http.ResponseWriter, r *http.Request, hb config.Heartbeat, token string) {
	if !tokenOK(token, hb.Tokens) {
		s.denied(w, r)
		return
	}
	if !s.perSource.allow(hb.Name) {
		writeErr(w, http.StatusTooManyRequests, "rate limit exceeded for this heartbeat")
		return
	}
	if err := s.eng.Heartbeat(r.Context(), hb.Name); err != nil {
		s.log.Error("heartbeat", "name", hb.Name, "err", err)
		writeErr(w, http.StatusInternalServerError, "could not record ping")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"result": "pong"})
}

// denied answers 404 for unknown names and bad tokens alike, and slows down
// clients that keep guessing.
func (s *Server) denied(w http.ResponseWriter, r *http.Request) {
	if !s.authFails.allow(s.clientIP(r)) {
		writeErr(w, http.StatusTooManyRequests, "too many failed attempts")
		return
	}
	writeErr(w, http.StatusNotFound, "not found")
}

func findIntegration(cfg *config.Config, name string) (config.Integration, bool) {
	for _, in := range cfg.Integrations {
		if in.Name == name {
			return in, true
		}
	}
	return config.Integration{}, false
}

func findHeartbeat(cfg *config.Config, name string) (config.Heartbeat, bool) {
	for _, hb := range cfg.Heartbeats {
		if hb.Name == name {
			return hb, true
		}
	}
	return config.Heartbeat{}, false
}

var errBadAction = errors.New("action must be ack or resolve")
