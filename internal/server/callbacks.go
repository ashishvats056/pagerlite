package server

import (
	"net/http"

	"pagerlite/internal/notify"
)

// callback handles replies from providers: a keypress on a call, a WhatsApp
// button or text reply, and provider webhook verification handshakes.
// Authentication is the provider's job (signature check in ParseCallback).
func (s *Server) callback(w http.ResponseWriter, r *http.Request) {
	if !s.perIP.allow(s.clientIP(r)) {
		http.Error(w, "too many requests", http.StatusTooManyRequests)
		return
	}
	name := r.PathValue("channel")
	n, ok := s.eng.Notifier(name)
	in, accepts := n.(notify.Inbound)
	if !ok || !accepts {
		http.NotFound(w, r)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxBody)
	reply, err := in.ParseCallback(r, r.PathValue("token"))
	if err != nil {
		s.log.Warn("callback rejected", "channel", name, "err", err)
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	result := s.applyReply(r, name, reply)
	for _, more := range reply.More {
		s.applyReply(r, name, more)
	}
	in.WriteCallbackResponse(w, reply, result)
}

// applyReply performs the action and returns a short human result, which
// call channels read out ("Acknowledged. Goodbye.").
func (s *Server) applyReply(r *http.Request, channel string, reply notify.Reply) string {
	if reply.Action == "" {
		return ""
	}
	var (
		changed int
		err     error
	)
	switch {
	case reply.Token != "":
		changed, err = s.eng.ReplyWithToken(r.Context(), channel, reply.Token, reply.FromAddress, reply.Action)
	case reply.FromAddress != "":
		changed, err = s.eng.ActByAddress(r.Context(), channel, reply.FromAddress, reply.Action)
	default:
		return "Sorry, this reply could not be matched to an alert."
	}
	switch {
	case err != nil:
		s.log.Warn("callback action failed", "channel", channel, "action", reply.Action, "err", err)
		return "Sorry, that did not work. The link may have expired."
	case changed == 0:
		return "Nothing to change. Someone already handled it."
	case reply.Action == "ack":
		return "Acknowledged. Goodbye."
	default:
		return "Resolved. Goodbye."
	}
}
