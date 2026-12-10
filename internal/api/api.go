// Package api serves the crate tool layer as JSON over HTTP.
package api

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"tlmsc/internal/crate"
	"tlmsc/internal/match"
	"tlmsc/internal/store"
)

// maxBodyBytes bounds a request body; the API only takes tiny JSON objects.
const maxBodyBytes = 64 << 10

// Server routes HTTP requests to the crate service.
type Server struct {
	crate *crate.Service
	token string
}

// NewServer builds the API. An empty token leaves /api/* unauthenticated.
func NewServer(svc *crate.Service, token string) *Server {
	return &Server{crate: svc, token: token}
}

// Handler returns the routes. /healthz is always open and cheap: it touches
// neither rip nor Navidrome.
func (s *Server) Handler() http.Handler {
	api := http.NewServeMux()
	api.HandleFunc("GET /api/search", s.handleSearch)
	api.HandleFunc("POST /api/requests", s.handleRequest)
	api.HandleFunc("GET /api/jobs", s.handleJobs)
	api.HandleFunc("POST /api/jobs/{id}/cancel", s.handleCancel)
	api.HandleFunc("POST /api/jobs/{id}/retry-import", s.handleRetryImport)
	api.HandleFunc("GET /api/library/has", s.handleLibraryHas)
	api.HandleFunc("GET /api/inbox", s.handleInbox)
	api.HandleFunc("POST /api/inbox/{id}/accept", s.handleInboxAccept)
	api.HandleFunc("POST /api/inbox/{id}/dismiss", s.handleInboxDismiss)
	api.HandleFunc("GET /api/sources", s.handleSources)

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	mux.Handle("/api/", s.requireToken(api))
	return mux
}

// RequireToken wraps h in the same bearer auth as /api/*, for routes served
// outside this package (the MCP endpoint).
func (s *Server) RequireToken(h http.Handler) http.Handler {
	return s.requireToken(h)
}

// requireToken checks the bearer token when one is configured. Both sides
// are hashed first so the comparison takes the same time whatever the
// length of the guess.
func (s *Server) requireToken(next http.Handler) http.Handler {
	if s.token == "" {
		return next
	}
	want := sha256.Sum256([]byte(s.token))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		gotSum := sha256.Sum256([]byte(got))
		if !ok || subtle.ConstantTimeCompare(gotSum[:], want[:]) != 1 {
			w.Header().Set("WWW-Authenticate", `Bearer realm="crate"`)
			writeError(w, http.StatusUnauthorized, "missing or invalid bearer token")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		fmt.Printf("[api] failed to write response: %v\n", err)
	}
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

func (s *Server) internalError(w http.ResponseWriter, err error) {
	fmt.Printf("[api] %v\n", err)
	writeError(w, http.StatusInternalServerError, "internal error")
}

func (s *Server) handleSearch(w http.ResponseWriter, r *http.Request) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if q == "" {
		writeError(w, http.StatusBadRequest, "q is required")
		return
	}
	writeJSON(w, http.StatusOK, s.crate.Search(q))
}

type requestBody struct {
	Source  string `json:"source"`
	AlbumID string `json:"album_id"`
}

func (s *Server) handleRequest(w http.ResponseWriter, r *http.Request) {
	var body requestBody
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBodyBytes))
	if err := dec.Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "body must be JSON {\"source\", \"album_id\"}")
		return
	}
	if err := crate.CheckRequest(body.Source, body.AlbumID); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	job, err := s.crate.Request(body.Source, body.AlbumID)
	if err != nil {
		s.internalError(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, job)
}

func (s *Server) handleJobs(w http.ResponseWriter, r *http.Request) {
	limit := 0
	if raw := r.URL.Query().Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 {
			writeError(w, http.StatusBadRequest, "limit must be a positive integer")
			return
		}
		limit = n
	}
	jobs, err := s.crate.Jobs(limit)
	if err != nil {
		s.internalError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string][]store.Job{"jobs": jobs})
}

func (s *Server) handleCancel(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, "id must be an integer")
		return
	}
	job, err := s.crate.Cancel(id)
	if err != nil {
		s.internalError(w, err)
		return
	}
	if job == nil {
		writeError(w, http.StatusNotFound, "no such job")
		return
	}
	if job.Status != store.StatusCanceled {
		writeJSON(w, http.StatusConflict, map[string]any{
			"error": "only queued jobs can be canceled",
			"job":   job,
		})
		return
	}
	writeJSON(w, http.StatusOK, job)
}

// handleRetryImport re-runs the import of a failed job whose download is
// still in staging. It answers 202 with the job, now importing, or 409 with
// the job and why it could not be retried.
func (s *Server) handleRetryImport(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, "id must be an integer")
		return
	}
	job, err := s.crate.RetryImport(id)
	if err != nil {
		s.internalError(w, err)
		return
	}
	if job == nil {
		writeError(w, http.StatusNotFound, "no such job")
		return
	}
	if job.Status != store.StatusImporting {
		msg := "only failed jobs can retry their import"
		if job.Status == store.StatusFailed {
			msg = job.Reason
		}
		writeJSON(w, http.StatusConflict, map[string]any{"error": msg, "job": job})
		return
	}
	writeJSON(w, http.StatusAccepted, job)
}

func (s *Server) handleLibraryHas(w http.ResponseWriter, r *http.Request) {
	artist := strings.TrimSpace(r.URL.Query().Get("artist"))
	album := strings.TrimSpace(r.URL.Query().Get("album"))
	if artist == "" || album == "" {
		writeError(w, http.StatusBadRequest, "artist and album are required")
		return
	}
	kind, err := s.crate.LibraryMatch(artist, album)
	if err != nil {
		fmt.Printf("[api] %v\n", err)
		writeError(w, http.StatusBadGateway, "library check failed")
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"in_library": kind.Found(), "edition_match": kind == match.Edition})
}

// handleInbox lists inbox items, new ones unless ?state= says otherwise
// (new, accepted, dismissed, auto or all), with the count of new items.
func (s *Server) handleInbox(w http.ResponseWriter, r *http.Request) {
	state := r.URL.Query().Get("state")
	if state == "" {
		state = store.InboxNew
	}
	if err := crate.CheckInboxState(state); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	items, err := s.crate.Inbox(state)
	if err != nil {
		s.internalError(w, err)
		return
	}
	n, err := s.crate.InboxNewCount()
	if err != nil {
		s.internalError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items, "new": n})
}

// handleInboxAccept requests an inbox item's album: 202 with the item and
// its job, 409 with the item and why if it is not new or has no Deezer
// match, 404 if unknown.
func (s *Server) handleInboxAccept(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, "id must be an integer")
		return
	}
	res, err := s.crate.InboxAccept(id)
	s.writeInboxResult(w, res, err, http.StatusAccepted)
}

// handleInboxDismiss hides an inbox item: 200 with the item, 409 if it is
// not new, 404 if unknown.
func (s *Server) handleInboxDismiss(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, "id must be an integer")
		return
	}
	res, err := s.crate.InboxDismiss(id)
	s.writeInboxResult(w, res, err, http.StatusOK)
}

func (s *Server) writeInboxResult(w http.ResponseWriter, res *crate.InboxResult, err error, ok int) {
	if err != nil {
		s.internalError(w, err)
		return
	}
	if res == nil {
		writeError(w, http.StatusNotFound, "no such inbox item")
		return
	}
	if res.Refused != "" {
		writeJSON(w, http.StatusConflict, map[string]any{"error": res.Refused, "item": res.Item})
		return
	}
	writeJSON(w, ok, res)
}
