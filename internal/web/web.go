// Package web is Crate's browser UI: search with covers, Get, and the
// queue. Pages are rendered with html/template and updated with htmx; the
// templates, htmx and the stylesheet are embedded, so there is no build
// step. htmx is vendored at static/htmx.min.js (version and 0BSD license in
// static/htmx.LICENSE).
package web

import (
	"bytes"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"fmt"
	"html/template"
	"io/fs"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"tlmsc/internal/ask"
	"tlmsc/internal/crate"
	"tlmsc/internal/push"
	"tlmsc/internal/store"
)

//go:embed templates/*.html
var templateFS embed.FS

//go:embed static
var staticFS embed.FS

// assetVersions maps each static file to a short hash of its content. Pages
// link /static/<name>?v=<hash>, so a new build changes every URL whose file
// changed and a browser or home-screen app never keeps a stale script or
// stylesheet.
var assetVersions = func() map[string]string {
	out := map[string]string{}
	err := fs.WalkDir(staticFS, "static", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := staticFS.ReadFile(path)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(b)
		out[strings.TrimPrefix(path, "static/")] = hex.EncodeToString(sum[:])[:12]
		return nil
	})
	if err != nil {
		panic(err)
	}
	return out
}()

// asset is the versioned URL of a static file.
func asset(name string) string {
	if v, ok := assetVersions[name]; ok {
		return "/static/" + name + "?v=" + v
	}
	return "/static/" + name
}

// queueLimit is how many recent jobs the queue reads.
const queueLimit = 60

// recentLimit is how many finished jobs the queue's Recent section shows.
const recentLimit = 20

// maxFormBytes bounds a form post; the UI only posts a few short fields.
const maxFormBytes = 16 << 10

// pollInterval is how often the queue refreshes while a job is active.
const pollInterval = "3s"

// contentSecurityPolicy allows only our own scripts and styles, and images
// from anywhere over https (covers come straight from Deezer's CDN).
const contentSecurityPolicy = "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; " +
	"img-src 'self' https: data:; connect-src 'self'; manifest-src 'self'; " +
	"base-uri 'none'; form-action 'self'; frame-ancestors 'none'"

// Server renders the UI on top of the crate service.
type Server struct {
	crate *crate.Service
	token string
	debug bool
	tmpl  *template.Template
	// now is the clock, swappable in tests.
	now func() time.Time
	// push is nil when Web Push is not configured.
	push *push.Service
	// ask is nil when Ask is not configured.
	ask *ask.Service
}

// NewServer builds the UI. An empty token leaves it open, like the API.
func NewServer(svc *crate.Service, token string, debug bool) *Server {
	tmpl := template.Must(template.New("").Funcs(template.FuncMap{
		"sourceName":  sourceName,
		"statusName":  statusName,
		"ago":         ago,
		"card":        newCardData,
		"originName":  originName,
		"inboxCard":   func(it store.InboxItem) inboxCardData { return inboxCardData{InboxItem: it} },
		"inboxBadges": func(n int, oob bool) badgeData { return badgeData{N: n, OOB: oob} },
		"shortReason": shortReason,
		"moreReason":  moreReason,
		"jobIDs":      jobIDs,
		"asset":       asset,
		// sourceProblems feeds the source-health banner on every full page.
		"sourceProblems": svc.SourceProblems,
	}).ParseFS(templateFS, "templates/*.html"))
	return &Server{crate: svc, token: token, debug: debug, tmpl: tmpl, now: time.Now}
}

// Handler serves the UI and hands every other path (/api/, /healthz, /mcp)
// to next untouched. The UI's own state-changing routes go through Go's
// cross-origin protection, which rejects a POST whose Sec-Fetch-Site or
// Origin says it came from another site.
func (s *Server) Handler(next http.Handler) http.Handler {
	csrf := http.NewCrossOriginProtection()
	csrf.SetDenyHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Printf("[web] Rejected cross-origin %s %s (Origin %q, Sec-Fetch-Site %q)\n",
			r.Method, r.URL.Path, r.Header.Get("Origin"), r.Header.Get("Sec-Fetch-Site"))
		http.Error(w, "cross-origin request rejected", http.StatusForbidden)
	}))
	protect := func(h http.HandlerFunc) http.Handler {
		return securityHeaders(csrf.Handler(h))
	}

	static, err := fs.Sub(staticFS, "static")
	if err != nil {
		panic(err)
	}
	files := http.FileServerFS(static)

	mux := http.NewServeMux()
	mux.Handle("GET /{$}", protect(s.requireSession(s.handleIndex)))
	mux.Handle("GET /search", protect(s.requireSession(s.handleSearch)))
	mux.Handle("POST /get", protect(s.requireSession(s.handleGet)))
	mux.Handle("GET /queue", protect(s.requireSession(s.handleQueue)))
	mux.Handle("GET /queue/active", protect(s.requireSession(s.handleQueueActive)))
	mux.Handle("POST /queue/clear", protect(s.requireSession(s.handleQueueClear)))
	mux.Handle("POST /queue/show-all", protect(s.requireSession(s.handleQueueShowAll)))
	mux.Handle("POST /sources/refresh", protect(s.requireSession(s.handleSourcesRefresh)))
	mux.Handle("POST /jobs/{id}/cancel", protect(s.requireSession(s.handleCancel)))
	mux.Handle("POST /jobs/{id}/retry-import", protect(s.requireSession(s.handleRetryImport)))
	mux.Handle("GET /inbox", protect(s.requireSession(s.handleInbox)))
	mux.Handle("POST /inbox/{id}/accept", protect(s.requireSession(s.handleInboxAccept)))
	mux.Handle("POST /inbox/{id}/dismiss", protect(s.requireSession(s.handleInboxDismiss)))
	s.pushRoutes(mux, protect)
	s.askRoutes(mux, protect)
	mux.Handle("GET /login", protect(s.handleLoginPage))
	mux.Handle("POST /login", protect(s.handleLogin))
	mux.Handle("POST /logout", protect(s.handleLogout))

	// Static files, the manifest and icons are open: iOS fetches the
	// home-screen icon without cookies.
	mux.Handle("GET /static/", http.StripPrefix("/static/", staticCache(files)))
	mux.HandleFunc("GET /manifest.webmanifest", s.handleManifest)
	mux.HandleFunc("GET /icons/{name}", s.handleIcon)
	mux.HandleFunc("GET /apple-touch-icon.png", func(w http.ResponseWriter, r *http.Request) {
		s.writeIcon(w, 180)
	})
	mux.HandleFunc("GET /favicon.ico", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/static/icon.svg", http.StatusMovedPermanently)
	})

	mux.Handle("/", next)
	return mux
}

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", contentSecurityPolicy)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "same-origin")
		h.Set("Cache-Control", "no-store")
		next.ServeHTTP(w, r)
	})
}

// staticCache lets a browser keep a static file for good when the URL
// carries its current version (?v=, see asset), and makes it revalidate
// otherwise. The ETag is the content hash, so a revalidation is a 304.
func staticCache(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		v, known := assetVersions[r.URL.Path]
		if known {
			h.Set("ETag", `"`+v+`"`)
		}
		if known && r.URL.Query().Get("v") == v {
			h.Set("Cache-Control", "public, max-age=31536000, immutable")
		} else {
			h.Set("Cache-Control", "no-cache")
		}
		next.ServeHTTP(w, r)
	})
}

// render executes a template into a buffer first, so a template error is a
// clean 500 instead of half a page.
func (s *Server) render(w http.ResponseWriter, status int, name string, data any) {
	var buf bytes.Buffer
	if err := s.tmpl.ExecuteTemplate(&buf, name, data); err != nil {
		fmt.Printf("[web] Failed to render %s: %v\n", name, err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	if _, err := w.Write(buf.Bytes()); err != nil && s.debug {
		fmt.Printf("[web] Failed to write %s: %v\n", name, err)
	}
}

// pageData is what the full page needs.
type pageData struct {
	Query    string
	Searched bool
	Results  resultsData
	Queue    queueData
	LoggedIn bool
	// PushKey is the VAPID public key; empty hides the notifications toggle.
	PushKey string
	// Skeletons is how many placeholder cards the loading state shows.
	Skeletons []int
	// Tab is the view shown: search, inbox, queue or ask.
	Tab   string
	Inbox inboxData
	// Ask shows the Ask tab.
	Ask bool
}

// resultsData is the search results fragment.
type resultsData struct {
	Query      string
	Candidates []crate.Candidate
	Warnings   []string
	// Queued maps "source/album id" to the status of an active job for it,
	// so a card shows "Queued" instead of Get after a reload.
	Queued map[string]string
	Error  string
}

// queueData is the queue fragment, in sections: Active (queued,
// downloading, importing), Failed, and Recent (done or canceled, newest
// first, at most recentLimit).
type queueData struct {
	Active []store.Job
	Failed []store.Job
	Recent []store.Job
	// Cleared is how many finished jobs "Clear finished" hides.
	Cleared int
	// Poll is the Active section's refresh interval, empty with nothing
	// active.
	Poll  string
	Error string
	// OOB adds the nav badge as an out-of-band swap, for fragment responses.
	OOB bool
}

// cardData is one album card.
type cardData struct {
	crate.Candidate
	Get getData
}

// newCardData pairs a candidate with its Get button state.
func newCardData(c crate.Candidate, queued map[string]string) cardData {
	return cardData{
		Candidate: c,
		Get:       getData{Source: c.Source, AlbumID: c.AlbumID, Status: queued[c.Source+"/"+c.AlbumID]},
	}
}

type loginData struct {
	Next  string
	Error string
}

// getData is the Get button fragment.
type getData struct {
	Source  string
	AlbumID string
	Status  string
	Error   string
}

// page is the whole page, opened on tab.
func (s *Server) page(r *http.Request, tab string) pageData {
	return pageData{Queue: s.queue(clearedAt(r)), LoggedIn: s.token != "", Skeletons: make([]int, 12),
		Tab: tab, Inbox: s.inbox(), PushKey: s.pushKey(), Ask: s.ask != nil}
}

// fullPage reports whether a GET wants the whole page rather than an htmx
// fragment: a reload, a plain link, or htmx restoring a missed history entry.
func fullPage(r *http.Request) bool {
	return r.Header.Get("HX-Request") == "" || r.Header.Get("HX-History-Restore-Request") != ""
}

func (s *Server) handleIndex(w http.ResponseWriter, r *http.Request) {
	s.renderPage(w, r, strings.TrimSpace(r.URL.Query().Get("q")))
}

func (s *Server) renderPage(w http.ResponseWriter, r *http.Request, query string) {
	data := s.page(r, "search")
	data.Query = query
	if query != "" {
		data.Searched = true
		data.Results = s.search(query)
	}
	s.render(w, http.StatusOK, "page", data)
}

// handleSearch answers htmx with the results fragment and anyone else (a
// reload of a pushed URL, or no JavaScript) with the whole page.
func (s *Server) handleSearch(w http.ResponseWriter, r *http.Request) {
	query := strings.TrimSpace(r.URL.Query().Get("q"))
	if fullPage(r) {
		s.renderPage(w, r, query)
		return
	}
	if query == "" {
		s.render(w, http.StatusOK, "results", resultsData{})
		return
	}
	s.render(w, http.StatusOK, "results", s.search(query))
}

// deezerAlbumPath matches the path of a Deezer album link, with or without
// a locale: /album/302127 or /en/album/302127.
var deezerAlbumPath = regexp.MustCompile(`^/(?:[a-z]{2}(?:-[a-z]{2})?/)?album/([0-9]+)/?$`)

// deezerAlbumID returns the album id if the query is a Deezer album link.
func deezerAlbumID(query string) (string, bool) {
	raw := query
	if !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", false
	}
	host := strings.TrimPrefix(strings.ToLower(u.Hostname()), "www.")
	if host != "deezer.com" {
		return "", false
	}
	m := deezerAlbumPath.FindStringSubmatch(u.Path)
	if m == nil {
		return "", false
	}
	return m[1], true
}

func (s *Server) search(query string) resultsData {
	data := resultsData{Query: query, Queued: s.activeJobs()}
	if id, ok := deezerAlbumID(query); ok {
		c, err := s.crate.Album("deezer", id)
		if err != nil {
			if s.debug {
				fmt.Printf("[web] Album lookup failed: %v\n", err)
			}
			data.Error = "Couldn't find that Deezer album."
			return data
		}
		data.Candidates = []crate.Candidate{c}
		return data
	}
	res := s.crate.Search(query)
	data.Candidates = res.Candidates
	data.Warnings = res.Warnings
	return data
}

// activeJobs maps each album with a queued or running job to its status.
func (s *Server) activeJobs() map[string]string {
	active := map[string]string{}
	jobs, err := s.crate.Jobs(queueLimit)
	if err != nil {
		fmt.Printf("[web] %v\n", err)
		return active
	}
	for _, j := range jobs {
		if j.Active() {
			active[j.Source+"/"+j.AlbumID] = j.Status
		}
	}
	return active
}

// queue reads the jobs into the queue's sections. Finished jobs last
// changed at or before cleared are left out and counted in Cleared.
func (s *Server) queue(cleared time.Time) queueData {
	jobs, err := s.crate.Jobs(queueLimit)
	if err != nil {
		fmt.Printf("[web] %v\n", err)
		return queueData{Error: "Couldn't read the queue."}
	}
	var data queueData
	for _, j := range jobs {
		switch {
		case j.Active():
			data.Active = append(data.Active, j)
		case !cleared.IsZero() && !j.UpdatedAt.After(cleared):
			data.Cleared++
		case j.Status == store.StatusFailed:
			data.Failed = append(data.Failed, j)
		case len(data.Recent) < recentLimit:
			data.Recent = append(data.Recent, j)
		}
	}
	if len(data.Active) > 0 {
		data.Poll = pollInterval
	}
	return data
}

// handleQueue answers htmx with the queue fragment and anyone else with
// the whole page, opened on the queue.
func (s *Server) handleQueue(w http.ResponseWriter, r *http.Request) {
	if fullPage(r) {
		s.render(w, http.StatusOK, "page", s.page(r, "queue"))
		return
	}
	s.renderQueue(w, clearedAt(r))
}

// renderQueue writes the queue fragment with the nav badge alongside.
func (s *Server) renderQueue(w http.ResponseWriter, cleared time.Time) {
	data := s.queue(cleared)
	data.OOB = true
	s.render(w, http.StatusOK, "queue", data)
}

// handleQueueActive answers the Active section's poll. ids is the active
// job ids the page shows; when the set has changed (a job finished or was
// added) HX-Trigger makes the whole queue refresh, so the finished job
// moves to Failed or Recent. Polling only this section leaves an open
// "details" on a failed job alone.
func (s *Server) handleQueueActive(w http.ResponseWriter, r *http.Request) {
	data := s.queue(clearedAt(r))
	data.OOB = true
	if r.URL.Query().Get("ids") != jobIDs(data.Active) {
		w.Header().Set("HX-Trigger", "queue-changed")
	}
	s.render(w, http.StatusOK, "queue-active-oob", data)
}

// clearedCookie holds when "Clear finished" was last pressed, in Unix
// milliseconds. It only filters the view; no job is deleted.
const clearedCookie = "crate_queue_cleared"

// clearedAt reads the "Clear finished" time, zero if never pressed.
func clearedAt(r *http.Request) time.Time {
	c, err := r.Cookie(clearedCookie)
	if err != nil {
		return time.Time{}
	}
	ms, err := strconv.ParseInt(c.Value, 10, 64)
	if err != nil || ms <= 0 {
		return time.Time{}
	}
	return time.UnixMilli(ms)
}

// handleQueueClear hides every finished job from the queue view, for this
// browser, and answers with the queue.
func (s *Server) handleQueueClear(w http.ResponseWriter, r *http.Request) {
	now := s.now()
	http.SetCookie(w, &http.Cookie{
		Name:     clearedCookie,
		Value:    strconv.FormatInt(now.UnixMilli(), 10),
		Path:     "/",
		MaxAge:   int(sessionTTL / time.Second),
		HttpOnly: true,
		Secure:   true,
		SameSite: http.SameSiteLaxMode,
	})
	s.renderQueue(w, now)
}

// handleQueueShowAll undoes "Clear finished".
func (s *Server) handleQueueShowAll(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{
		Name:     clearedCookie,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   true,
		SameSite: http.SameSiteLaxMode,
	})
	s.renderQueue(w, time.Time{})
}

// handleSourcesRefresh checks every source now and answers with the
// source-health banner, empty when all is well.
func (s *Server) handleSourcesRefresh(w http.ResponseWriter, r *http.Request) {
	s.crate.CheckSources(r.Context())
	s.render(w, http.StatusOK, "source-banner", s.crate.SourceProblems())
}

// jobIDs lists job ids as "3,2,1", for the Active section's poll.
func jobIDs(jobs []store.Job) string {
	ids := make([]string, len(jobs))
	for i, j := range jobs {
		ids[i] = strconv.FormatInt(j.ID, 10)
	}
	return strings.Join(ids, ",")
}

// shortReasonLen bounds the one-line failure summary.
const shortReasonLen = 140

// shortReason is the first sentence of a failure reason, for the one line
// a failed queue row shows; the full text sits under "details".
func shortReason(reason string) string {
	reason = strings.TrimSpace(reason)
	if i := strings.IndexByte(reason, '\n'); i >= 0 {
		reason = strings.TrimSpace(reason[:i])
	}
	for i := 0; i+1 < len(reason); i++ {
		if reason[i] == '.' && reason[i+1] == ' ' {
			reason = reason[:i+1]
			break
		}
	}
	if r := []rune(reason); len(r) > shortReasonLen {
		reason = strings.TrimSpace(string(r[:shortReasonLen-1])) + "…"
	}
	return reason
}

// detailsMin is how long a reason may be before its row offers "details"
// even when it is a single sentence: the line is cut with an ellipsis.
const detailsMin = 60

// moreReason reports whether a failed row should offer the full reason.
func moreReason(reason string) bool {
	reason = strings.TrimSpace(reason)
	return shortReason(reason) != reason || len([]rune(reason)) > detailsMin
}

// handleGet queues an album and answers with the card's new button. The
// HX-Trigger makes the queue refresh itself.
func (s *Server) handleGet(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxFormBytes)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	data := getData{Source: r.PostForm.Get("source"), AlbumID: r.PostForm.Get("album_id")}
	if err := crate.CheckRequest(data.Source, data.AlbumID); err != nil {
		data.Error = "Can't get that album."
		s.render(w, http.StatusOK, "get", data)
		return
	}
	job, err := s.crate.Request(data.Source, data.AlbumID)
	if err != nil {
		fmt.Printf("[web] Request failed: %v\n", err)
		data.Error = "Couldn't queue it. Try again."
		s.render(w, http.StatusOK, "get", data)
		return
	}
	data.Status = job.Status
	w.Header().Set("HX-Trigger", "queue-changed")
	s.render(w, http.StatusOK, "get", data)
}

// handleCancel cancels a queued job and answers with the refreshed queue.
func (s *Server) handleCancel(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.Error(w, "bad job id", http.StatusBadRequest)
		return
	}
	if _, err := s.crate.Cancel(id); err != nil {
		fmt.Printf("[web] Cancel failed: %v\n", err)
	}
	s.renderQueue(w, clearedAt(r))
}

// handleRetryImport re-runs a failed job's import and answers with the
// refreshed queue, where the job shows as importing or with why it could not
// be retried.
func (s *Server) handleRetryImport(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.Error(w, "bad job id", http.StatusBadRequest)
		return
	}
	if _, err := s.crate.RetryImport(id); err != nil {
		fmt.Printf("[web] Retry import failed: %v\n", err)
	}
	s.renderQueue(w, clearedAt(r))
}

func (s *Server) handleIcon(w http.ResponseWriter, r *http.Request) {
	size, ok := iconSizes[r.PathValue("name")]
	if !ok {
		http.NotFound(w, r)
		return
	}
	s.writeIcon(w, size)
}

func (s *Server) writeIcon(w http.ResponseWriter, size int) {
	b, err := iconPNG(size)
	if err != nil {
		fmt.Printf("[web] %v\n", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "public, max-age=86400")
	w.Write(b)
}

const manifest = `{
  "name": "Crate",
  "short_name": "Crate",
  "description": "Find an album and get it into the library.",
  "start_url": "/",
  "scope": "/",
  "display": "standalone",
  "background_color": "#141210",
  "theme_color": "#141210",
  "icons": [
    {"src": "/icons/180.png", "sizes": "180x180", "type": "image/png"},
    {"src": "/icons/192.png", "sizes": "192x192", "type": "image/png", "purpose": "any maskable"},
    {"src": "/icons/512.png", "sizes": "512x512", "type": "image/png", "purpose": "any maskable"}
  ]
}
`

func (s *Server) handleManifest(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/manifest+json")
	w.Header().Set("Cache-Control", "public, max-age=3600")
	fmt.Fprint(w, manifest)
}

func sourceName(source string) string {
	switch source {
	case "deezer":
		return "Deezer"
	case "qobuz":
		return "Qobuz"
	case "tidal":
		return "Tidal"
	case "soundcloud":
		return "SoundCloud"
	case "slskd":
		return "Soulseek"
	}
	return source
}

func statusName(status string) string {
	switch status {
	case store.StatusQueued:
		return "Queued"
	case store.StatusDownloading:
		return "Downloading"
	case store.StatusImporting:
		return "Importing"
	case store.StatusDone:
		return "Done"
	case store.StatusFailed:
		return "Failed"
	case store.StatusCanceled:
		return "Canceled"
	}
	return status
}

// ago renders a short relative time: "now", "5m", "3h", "2d".
func ago(t time.Time) string {
	d := time.Since(t)
	switch {
	case t.IsZero():
		return ""
	case d < time.Minute:
		return "now"
	case d < time.Hour:
		return strconv.Itoa(int(d/time.Minute)) + "m ago"
	case d < 24*time.Hour:
		return strconv.Itoa(int(d/time.Hour)) + "h ago"
	}
	return strconv.Itoa(int(d/(24*time.Hour))) + "d ago"
}
