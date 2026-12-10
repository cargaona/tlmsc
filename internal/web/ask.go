package web

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"tlmsc/internal/ask"
)

// WithAsk turns on the Ask tab. A nil a leaves it hidden and its routes 404.
func (s *Server) WithAsk(a *ask.Service) *Server {
	s.ask = a
	return s
}

// askRoutes adds the Ask page, the streaming answer and the reset. The
// answer is a POST, so it goes through the same cross-origin protection as
// every other write, and streams back as text/event-stream.
func (s *Server) askRoutes(mux *http.ServeMux, protect func(http.HandlerFunc) http.Handler) {
	mux.Handle("GET /ask", protect(s.requireSession(s.handleAskPage)))
	mux.Handle("POST /ask", protect(s.requireSession(s.handleAsk)))
	mux.Handle("POST /ask/reset", protect(s.requireSession(s.handleAskReset)))
}

// askKey names the chat of the request's session. The cookie is hashed so
// the raw session value is not kept in memory as a map key; without a
// token there is one shared chat.
func askKey(r *http.Request) string {
	c, err := r.Cookie(sessionCookie)
	if err != nil || c.Value == "" {
		return "open"
	}
	sum := sha256.Sum256([]byte(c.Value))
	return hex.EncodeToString(sum[:])
}

func (s *Server) handleAskPage(w http.ResponseWriter, r *http.Request) {
	if s.ask == nil {
		http.NotFound(w, r)
		return
	}
	data := pageData{Queue: s.queue(), LoggedIn: s.token != "", Skeletons: make([]int, 6), Tab: "ask",
		Inbox: s.inbox(), PushKey: s.pushKey(), Ask: true}
	s.render(w, http.StatusOK, "page", data)
}

// askActionsData is what the buttons and notes under an answer need.
type askActionsData struct {
	Actions []ask.Action
	Notes   []string
}

// handleAsk answers one question as a stream of events, each with JSON
// data: "text" (a piece of the answer, to be shown as text), "status"
// (lookups between rounds), "actions" (server-rendered, escaped HTML for
// the buttons and notes), "error", then "done".
func (s *Server) handleAsk(w http.ResponseWriter, r *http.Request) {
	if s.ask == nil {
		http.NotFound(w, r)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxFormBytes)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	question := strings.TrimSpace(r.PostForm.Get("q"))
	if question == "" {
		http.Error(w, "empty question", http.StatusBadRequest)
		return
	}

	flusher, _ := w.(http.Flusher)
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	send := func(event string, data any) {
		b, err := json.Marshal(data)
		if err != nil {
			return
		}
		fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, b)
		if flusher != nil {
			flusher.Flush()
		}
	}

	res, err := s.ask.Ask(r.Context(), askKey(r), question, func(e ask.Event) {
		send(e.Kind, map[string]string{"text": e.Text})
	})
	if err != nil {
		fmt.Printf("[ask] Question failed: %v\n", err)
		msg := "Couldn't get an answer. Try again."
		if strings.Contains(err.Error(), "still answering") {
			msg = "Still answering the last question."
		}
		send("error", map[string]string{"text": msg})
		send("done", map[string]string{})
		return
	}
	if len(res.Actions) > 0 || len(res.Notes) > 0 {
		var buf bytes.Buffer
		if err := s.tmpl.ExecuteTemplate(&buf, "ask-actions", askActionsData{Actions: res.Actions, Notes: res.Notes}); err != nil {
			fmt.Printf("[web] Failed to render ask-actions: %v\n", err)
		} else {
			send("actions", map[string]string{"html": buf.String()})
		}
	}
	send("done", map[string]string{})
}

func (s *Server) handleAskReset(w http.ResponseWriter, r *http.Request) {
	if s.ask == nil {
		http.NotFound(w, r)
		return
	}
	s.ask.Reset(askKey(r))
	w.WriteHeader(http.StatusNoContent)
}
