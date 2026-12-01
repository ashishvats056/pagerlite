package server

import (
	"errors"
	"html/template"
	"net/http"

	"pagerlite/internal/engine"
	"pagerlite/internal/store"
)

// The ack page. GET only renders (chat apps fetch links for previews, so a
// GET must never change anything); the buttons POST back with the token.
var ackTmpl = template.Must(template.New("ack").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<meta name="robots" content="noindex">
<title>pagerlite</title>
<style>
 body{font:16px/1.5 system-ui,sans-serif;max-width:36rem;margin:2rem auto;padding:0 1rem;color:#1a1a1a;background:#fafafa}
 .inc{background:#fff;border:1px solid #ddd;border-radius:8px;padding:.75rem 1rem;margin:.5rem 0}
 .sev{font-size:.75rem;font-weight:700;text-transform:uppercase;letter-spacing:.05em}
 .critical{color:#b00020}.error{color:#c2410c}.warning{color:#a16207}.info{color:#1d4ed8}
 .muted{color:#666;font-size:.875rem}
 button{font:inherit;padding:.75rem 1.25rem;border-radius:8px;border:0;margin:.5rem .5rem 0 0;cursor:pointer}
 .ack{background:#1a1a1a;color:#fff}.resolve{background:#e5e5e5}
 .msg{padding:.75rem 1rem;border-radius:8px;background:#ecfdf5;border:1px solid #a7f3d0}
 .err{background:#fef2f2;border-color:#fecaca}
</style></head><body>
{{if .Message}}<p class="msg {{if .Error}}err{{end}}">{{.Message}}</p>{{end}}
{{range .Incidents}}<div class="inc">
 <div class="sev {{.Severity}}">{{.Severity}} · {{.Status}}</div>
 <strong>{{.Title}}</strong>
 {{if .Summary}}<div class="muted">{{.Summary}}</div>{{end}}
 {{range .Links}}<div class="muted"><a href="{{.}}" rel="noopener noreferrer">{{.}}</a></div>{{end}}
 <div class="muted">#{{.ID}} · opened {{.CreatedAt.Format "02 Jan 15:04 MST"}}{{if .AckedBy}} · acked by {{.AckedBy}}{{end}}</div>
</div>{{end}}
{{if .Token}}<form method="post" action="/a/{{.Token}}">
 {{if .CanAck}}<button class="ack" name="action" value="ack">Acknowledge</button>{{end}}
 <button class="resolve" name="action" value="resolve">Resolve</button>
</form>{{end}}
</body></html>`))

type ackView struct {
	Message   string
	Error     bool
	Incidents []store.Incident
	Token     string
	CanAck    bool
}

func (s *Server) ackPage(w http.ResponseWriter, r *http.Request) {
	if !s.perIP.allow(s.clientIP(r)) {
		http.Error(w, "too many requests", http.StatusTooManyRequests)
		return
	}
	token := r.PathValue("token")
	view, err := s.eng.LookupToken(r.Context(), token)
	if err != nil {
		s.renderAck(w, http.StatusNotFound, ackView{Message: tokenErrMsg(err), Error: true})
		return
	}
	v := ackView{Incidents: view.Incidents, Token: token, CanAck: canAck(view.Incidents)}
	if !v.CanAck {
		v.Message = "Already acknowledged. Resolve it here once it is fixed."
	}
	s.renderAck(w, http.StatusOK, v)
}

func (s *Server) ackSubmit(w http.ResponseWriter, r *http.Request) {
	if !s.perIP.allow(s.clientIP(r)) {
		http.Error(w, "too many requests", http.StatusTooManyRequests)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	action := r.PostFormValue("action")
	if action != "ack" && action != "resolve" {
		s.renderAck(w, http.StatusBadRequest, ackView{Message: errBadAction.Error(), Error: true})
		return
	}
	changed, next, err := s.eng.UseToken(r.Context(), r.PathValue("token"), action)
	if err != nil {
		s.renderAck(w, http.StatusNotFound, ackView{Message: tokenErrMsg(err), Error: true})
		return
	}
	msg := "Resolved. Thanks!"
	if action == "ack" {
		msg = "Acknowledged. Paging has stopped. Use the button below once it is fixed."
	}
	if changed == 0 {
		msg = "Nothing to change: someone already handled this."
		if action == "ack" {
			msg = "Already acknowledged. Paging has stopped. Use the button below once it is fixed."
		}
	}
	view := ackView{Message: msg}
	if next != "" {
		if v, err := s.eng.LookupToken(r.Context(), next); err == nil {
			view.Incidents, view.Token = v.Incidents, next
		}
	}
	s.renderAck(w, http.StatusOK, view)
}

func (s *Server) renderAck(w http.ResponseWriter, status int, v ackView) {
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; form-action 'self'; frame-ancestors 'none'")
	w.WriteHeader(status)
	if err := ackTmpl.Execute(w, v); err != nil {
		s.log.Error("render ack page", "err", err)
	}
}

func canAck(incs []store.Incident) bool {
	for _, i := range incs {
		if i.Status == "triggered" {
			return true
		}
	}
	return false
}

func tokenErrMsg(err error) string {
	if errors.Is(err, engine.ErrTokenInvalid) {
		return "This link is invalid, already used, or expired."
	}
	return "Something went wrong. Please try again."
}
