package web

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"tlmsc/internal/push"
)

// serviceWorkerCSP is the policy for the service worker script itself.
const serviceWorkerCSP = "default-src 'self'; img-src 'self' https: data:"

// WithPush turns on Web Push: the notifications toggle and the subscribe
// routes. A nil p leaves push off.
func (s *Server) WithPush(p *push.Service) *Server {
	s.push = p
	return s
}

// pushKey is the VAPID public key for the page, or "" with push off.
func (s *Server) pushKey() string {
	if s.push == nil {
		return ""
	}
	return s.push.PublicKey()
}

// pushRoutes adds the service worker and the subscription API. They are
// registered on the UI's mux, not the API's, because the browser holds a
// session cookie, not the bearer token; a bearer token works too.
func (s *Server) pushRoutes(mux *http.ServeMux, protect func(http.HandlerFunc) http.Handler) {
	// The worker is served from the root so its default scope is the whole
	// app; no Service-Worker-Allowed header is needed for that.
	mux.HandleFunc("GET /sw.js", s.handleServiceWorker)
	mux.Handle("POST /api/push/subscribe", protect(s.requirePushAuth(s.handlePushSubscribe)))
	mux.Handle("DELETE /api/push/subscribe", protect(s.requirePushAuth(s.handlePushUnsubscribe)))
	mux.Handle("POST /api/push/unsubscribe", protect(s.requirePushAuth(s.handlePushUnsubscribe)))
}

func (s *Server) handleServiceWorker(w http.ResponseWriter, r *http.Request) {
	b, err := staticFS.ReadFile("static/sw.js")
	if err != nil {
		fmt.Printf("[web] %v\n", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/javascript; charset=utf-8")
	// Browsers revalidate the worker on their own; no-cache makes an
	// updated one land on the next check.
	h.Set("Cache-Control", "no-cache")
	h.Set("Service-Worker-Allowed", "/")
	h.Set("Content-Security-Policy", serviceWorkerCSP)
	h.Set("X-Content-Type-Options", "nosniff")
	w.Write(b)
}

// requirePushAuth answers 401 JSON, not a login redirect, to a caller with
// neither a session nor the bearer token, and 404 when push is off.
func (s *Server) requirePushAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.push == nil {
			writeJSONError(w, http.StatusNotFound, "push notifications are not configured")
			return
		}
		bearer, hasBearer := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !s.authed(r) && !(hasBearer && s.tokenMatches(bearer)) {
			writeJSONError(w, http.StatusUnauthorized, "sign in first")
			return
		}
		next(w, r)
	}
}

func writeJSONError(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(map[string]string{"error": msg})
}

// handlePushSubscribe stores the browser's PushSubscription.toJSON().
func (s *Server) handlePushSubscribe(w http.ResponseWriter, r *http.Request) {
	var sub push.Subscription
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxFormBytes)).Decode(&sub); err != nil {
		writeJSONError(w, http.StatusBadRequest, "body must be a PushSubscription as JSON")
		return
	}
	if err := push.CheckSubscription(sub); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := s.push.Subscribe(sub); err != nil {
		fmt.Printf("[web] %v\n", err)
		writeJSONError(w, http.StatusInternalServerError, "internal error")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handlePushUnsubscribe forgets a subscription by its endpoint; an unknown
// one is fine.
func (s *Server) handlePushUnsubscribe(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Endpoint string `json:"endpoint"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxFormBytes)).Decode(&body); err != nil || body.Endpoint == "" {
		writeJSONError(w, http.StatusBadRequest, `body must be JSON {"endpoint"}`)
		return
	}
	if err := s.push.Unsubscribe(body.Endpoint); err != nil {
		fmt.Printf("[web] %v\n", err)
		writeJSONError(w, http.StatusInternalServerError, "internal error")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
