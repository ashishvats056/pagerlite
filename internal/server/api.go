package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"pagerlite/internal/model"
	"pagerlite/internal/notify"
	"pagerlite/internal/oncall"
	"pagerlite/internal/store"
)

func (s *Server) apiRoutes(mux *http.ServeMux) {
	mux.Handle("GET /api/incidents", s.auth(s.listIncidents))
	mux.Handle("GET /api/incidents/{id}", s.auth(s.getIncident))
	mux.Handle("POST /api/incidents/{id}/{action}", s.auth(s.actIncident))
	mux.Handle("GET /api/oncall", s.auth(s.whoIsOnCall))
	mux.Handle("POST /api/test", s.auth(s.testNotify))
}

// auth requires Authorization: Bearer <one of server.api_tokens>.
func (s *Server) auth(next http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		scheme, token, ok := strings.Cut(r.Header.Get("Authorization"), " ")
		ok = ok && strings.EqualFold(scheme, "Bearer") // the scheme is case-insensitive (RFC 9110)
		token = strings.TrimSpace(token)
		if !ok || !tokenOK(token, s.eng.Config().Server.APITokens) {
			if !s.authFails.allow(s.clientIP(r)) {
				writeErr(w, http.StatusTooManyRequests, "too many failed attempts")
				return
			}
			writeErr(w, http.StatusUnauthorized, "missing or invalid API token")
			return
		}
		if !s.perIP.allow("api:" + s.clientIP(r)) {
			writeErr(w, http.StatusTooManyRequests, "rate limit exceeded")
			return
		}
		next(w, r)
	})
}

type incidentJSON struct {
	ID          int64             `json:"id"`
	Status      model.Status      `json:"status"`
	Title       string            `json:"title"`
	Summary     string            `json:"summary,omitempty"`
	Severity    model.Severity    `json:"severity"`
	Integration string            `json:"integration"`
	Labels      map[string]string `json:"labels,omitempty"`
	Links       []string          `json:"links,omitempty"`
	Policy      string            `json:"policy"`
	Level       int               `json:"level"`
	Exhausted   bool              `json:"escalation_exhausted"`
	EventCount  int               `json:"event_count"`
	CreatedAt   time.Time         `json:"created_at"`
	AckedBy     string            `json:"acked_by,omitempty"`
	AckedAt     *time.Time        `json:"acked_at,omitempty"`
	ResolvedBy  string            `json:"resolved_by,omitempty"`
	ResolvedAt  *time.Time        `json:"resolved_at,omitempty"`
	Pages       []pageJSON        `json:"pages,omitempty"`
}

type pageJSON struct {
	Kind      string     `json:"kind"`
	User      string     `json:"user"`
	Channel   string     `json:"channel"`
	Level     int        `json:"level"`
	Status    string     `json:"status"`
	Attempts  int        `json:"attempts"`
	LastError string     `json:"last_error,omitempty"`
	Finished  *time.Time `json:"finished_at,omitempty"`
}

func toJSON(i store.Incident) incidentJSON {
	return incidentJSON{ID: i.ID, Status: i.Status, Title: i.Title, Summary: i.Summary, Severity: i.Severity,
		Integration: i.Integration, Labels: i.Labels, Links: i.Links, Policy: i.Policy, Level: i.Level + 1,
		Exhausted: i.Exhausted, EventCount: i.EventCount, CreatedAt: i.CreatedAt, AckedBy: i.AckedBy,
		AckedAt: i.AckedAt, ResolvedBy: i.ResolvedBy, ResolvedAt: i.ResolvedAt}
}

func (s *Server) listIncidents(w http.ResponseWriter, r *http.Request) {
	status := model.Status(r.URL.Query().Get("status"))
	switch status {
	case "", model.StatusTriggered, model.StatusAcknowledged, model.StatusResolved:
	default:
		writeErr(w, http.StatusBadRequest, "status must be triggered, acknowledged or resolved")
		return
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	list, err := s.eng.Store().Incidents(r.Context(), status, limit)
	if err != nil {
		s.internal(w, "list incidents", err)
		return
	}
	out := make([]incidentJSON, 0, len(list))
	for _, i := range list {
		out = append(out, toJSON(i))
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) getIncident(w http.ResponseWriter, r *http.Request) {
	inc, ok := s.loadIncident(w, r)
	if !ok {
		return
	}
	notes, err := s.eng.Store().ForIncident(r.Context(), inc.ID)
	if err != nil {
		s.internal(w, "load pages", err)
		return
	}
	out := toJSON(inc)
	for _, n := range notes {
		out.Pages = append(out.Pages, pageJSON{Kind: n.Kind, User: n.UserID, Channel: n.Channel, Level: n.Level + 1,
			Status: n.Status, Attempts: n.Attempts, LastError: n.LastError, Finished: n.FinishedAt})
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) actIncident(w http.ResponseWriter, r *http.Request) {
	inc, ok := s.loadIncident(w, r)
	if !ok {
		return
	}
	var body struct {
		By string `json:"by"`
	}
	if r.ContentLength > 0 {
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&body); err != nil {
			writeErr(w, http.StatusBadRequest, "body must be JSON like {\"by\": \"alice\"}")
			return
		}
	}
	by := "api"
	if body.By != "" {
		by = "api:" + notify.OneLine(body.By, 64)
	}
	var (
		n   int
		err error
	)
	switch r.PathValue("action") {
	case "ack":
		n, err = s.eng.Acknowledge(r.Context(), []int64{inc.ID}, by)
	case "resolve":
		n, err = s.eng.Resolve(r.Context(), []int64{inc.ID}, by)
	default:
		writeErr(w, http.StatusNotFound, errBadAction.Error())
		return
	}
	if err != nil {
		s.internal(w, "update incident", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"changed": n == 1})
}

func (s *Server) loadIncident(w http.ResponseWriter, r *http.Request) (store.Incident, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeErr(w, http.StatusBadRequest, "incident id must be a positive number")
		return store.Incident{}, false
	}
	inc, err := s.eng.Store().Incident(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		writeErr(w, http.StatusNotFound, "incident not found")
		return inc, false
	}
	if err != nil {
		s.internal(w, "load incident", err)
		return inc, false
	}
	return inc, true
}

func (s *Server) whoIsOnCall(w http.ResponseWriter, r *http.Request) {
	cfg := s.eng.Config()
	names := make([]string, 0, len(cfg.Schedules))
	for name := range cfg.Schedules {
		names = append(names, name)
	}
	sort.Strings(names)
	out := map[string]string{}
	for _, name := range names {
		who, err := oncall.Who(cfg.Schedules[name], s.eng.Now())
		if err != nil {
			who = "error: " + err.Error()
		}
		out[name] = who
	}
	writeJSON(w, http.StatusOK, out)
}

// testNotify sends a test page so an org can verify a channel end to end.
func (s *Server) testNotify(w http.ResponseWriter, r *http.Request) {
	var body struct {
		User    string `json:"user"`
		Channel string `json:"channel"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, `body must be JSON like {"user": "alice", "channel": "sms"}`)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	if err := SendTest(ctx, s.eng, body.User, body.Channel); err != nil {
		status := http.StatusBadGateway // the provider refused it
		if errors.Is(err, ErrTestInput) {
			status = http.StatusBadRequest
		}
		writeErr(w, status, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"result": "sent"})
}

func (s *Server) internal(w http.ResponseWriter, what string, err error) {
	s.log.Error(what, "err", err)
	writeErr(w, http.StatusInternalServerError, "internal error")
}
