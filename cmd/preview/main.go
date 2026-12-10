// Command preview serves Crate's web UI over fake data, for looking at the
// layout: about 30 search results, 30 inbox items, a queue with every job
// status (one failure with a long reason), two sources in trouble, and Ask
// over a canned model. It contacts nothing outside: no rip, Deezer,
// Navidrome, ListenBrainz, slskd or Meridian. Covers are SVGs it draws.
//
//	go run ./cmd/preview                 # http://127.0.0.1:8090
//	go run ./cmd/preview -addr :9000
//
// /ask?demo=<question> asks the question on load, so a screenshot shows an
// answer with its action buttons. ?probe=1 on any page records its scroll
// width and undersized tap targets on <body data-probe>, for --dump-dom;
// ?probe=show also prints them over the page, for a screenshot.
package main

import (
	"context"
	"flag"
	"fmt"
	"hash/fnv"
	"html"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"tlmsc/internal/ask"
	"tlmsc/internal/crate"
	"tlmsc/internal/download"
	"tlmsc/internal/health"
	"tlmsc/internal/match"
	"tlmsc/internal/store"
	"tlmsc/internal/streamrip"
	"tlmsc/internal/web"
)

func main() {
	addr := flag.String("addr", "127.0.0.1:8090", "address to listen on")
	flag.Parse()

	dir, err := os.MkdirTemp("", "crate-preview-")
	if err != nil {
		fmt.Println(err)
		os.Exit(1)
	}
	defer os.RemoveAll(dir)

	handler, err := newPreview(filepath.Join(dir, "crate.db"))
	if err != nil {
		fmt.Println(err)
		os.Exit(1)
	}
	fmt.Printf("[preview] Crate UI with fake data on http://%s\n", *addr)
	if err := http.ListenAndServe(*addr, handler); err != nil {
		fmt.Println(err)
		os.Exit(1)
	}
}

// albums are the fake search results: artist, title, year, tracks.
var albums = [][4]string{
	{"Boards of Canada", "Music Has the Right to Children", "1998", "18"},
	{"Boards of Canada", "Geogaddi", "2002", "23"},
	{"Boards of Canada", "Tomorrow's Harvest", "2013", "17"},
	{"Boards of Canada", "The Campfire Headphase", "2005", "15"},
	{"Aphex Twin", "Selected Ambient Works 85-92", "1992", "13"},
	{"Aphex Twin", "Richard D. James Album", "1996", "10"},
	{"Aphex Twin", "Syro", "2014", "12"},
	{"Autechre", "Tri Repetae", "1995", "10"},
	{"Autechre", "Amber", "1994", "11"},
	{"Burial", "Untrue", "2007", "13"},
	{"Burial", "Burial", "2006", "13"},
	{"Four Tet", "Rounds", "2003", "10"},
	{"Four Tet", "There Is Love in You", "2010", "9"},
	{"Caribou", "Swim", "2010", "9"},
	{"Caribou", "Our Love", "2014", "10"},
	{"Jon Hopkins", "Immunity", "2013", "8"},
	{"Jon Hopkins", "Singularity", "2018", "9"},
	{"Floating Points", "Elaenia", "2015", "7"},
	{"Floating Points, Pharoah Sanders & The London Symphony Orchestra", "Promises", "2021", "9"},
	{"Bonobo", "Black Sands (Deluxe Edition) [Remastered 2020]", "2010", "24"},
	{"Bonobo", "Migration", "2017", "12"},
	{"Tycho", "Dive", "2011", "10"},
	{"Röyksopp", "Melody A.M.", "2001", "10"},
	{"Air", "Moon Safari", "1998", "10"},
	{"Massive Attack", "Mezzanine", "1998", "11"},
	{"Portishead", "Dummy", "1994", "11"},
	{"DJ Shadow", "Endtroducing.....", "1996", "13"},
	{"The Avalanches", "Since I Left You", "2000", "18"},
	{"Daft Punk", "Discovery", "2001", "14"},
	{"Daft Punk", "Homework", "1997", "16"},
}

// inboxItems are the fake ListenBrainz suggestions: origin, artist, title.
var inboxItems = [][3]string{
	{"fresh", "Floating Points", "Cascade"}, {"fresh", "Kelly Lee Owens", "Dreamstate"},
	{"weekly", "Hiatus Kaiyote", "Mood Valiant"}, {"friend:contre95", "Khruangbin", "A La Sala"},
	{"weekly", "Nala Sinephro", "Endlessness"}, {"fresh", "Jamie xx", "In Waves"},
	{"friend:contre95", "Mount Kimbie", "The Sunset Violent"}, {"weekly", "Bicep", "Isles"},
	{"fresh", "Four Tet", "Three"}, {"weekly", "Sault", "Untitled (Black Is)"},
	{"friend:mati", "Arca", "KiCk i"}, {"weekly", "Shabaka", "Perceive Its Beauty, Acknowledge Its Grace"},
	{"fresh", "Fred again..", "Actual Life 3 (January 1 - September 9 2022)"}, {"weekly", "Little Simz", "Sometimes I Might Be Introvert"},
	{"friend:contre95", "Yussef Dayes", "Black Classical Music"}, {"weekly", "Kamasi Washington", "Fearless Movement"},
	{"fresh", "Burial", "Dreamfear / Boy Sent From Above"}, {"weekly", "Moderat", "More D4ta"},
	{"friend:mati", "Rosalía", "Motomami"}, {"weekly", "Nils Frahm", "Day"},
	{"fresh", "Overmono", "Good Lies"}, {"weekly", "Loraine James", "Gentle Confrontation"},
	{"friend:contre95", "Beach House", "Once Twice Melody"}, {"weekly", "Caroline Polachek", "Desire, I Want to Turn Into You"},
	{"fresh", "Tirzah", "trip9love...???"}, {"weekly", "Alabaster DePlume", "Gold"},
	{"friend:mati", "Ichiko Aoba", "Windswept Adan"}, {"weekly", "Sampha", "Lahai"},
	{"fresh", "The Smile", "Wall of Eyes"}, {"weekly", "Blood Orange", "Negro Swan"},
}

// longFailure is a real-looking beets failure, long enough to wrap.
const longFailure = "Downloaded, but the import failed: beet import exited with status 1. " +
	"Traceback (most recent call last):\n  File \"/usr/lib/python3.11/site-packages/beets/ui/__init__.py\", line 1865, in main\n" +
	"    _raw_main(args)\n  File \"/usr/lib/python3.11/site-packages/beets/importer.py\", line 412, in run\n" +
	"    pl.run_parallel(QUEUE_SIZE)\nbeets.importer.ImportAbortError: no matching release found for " +
	"/data/staging/Bonobo - Black Sands (Deluxe Edition) [Remastered 2020] (2010) [FLAC] [24B-44.1kHz]; " +
	"candidates: Black Sands (2010, 12 tracks, 78.4%), Black Sands Remixed (2012, 12 tracks, 41.0%)"

// newPreview builds the UI over a fresh store at dbPath filled with fakes.
func newPreview(dbPath string) (http.Handler, error) {
	st, err := store.NewStore(dbPath)
	if err != nil {
		return nil, fmt.Errorf("failed to open the preview store: %w", err)
	}

	var results []streamrip.Album
	for i, a := range albums {
		year, _ := strconv.Atoi(a[2])
		tracks, _ := strconv.Atoi(a[3])
		id := strconv.Itoa(1000 + i)
		results = append(results, streamrip.Album{ID: id, Artist: a[0], Title: a[1], Year: year, TrackCount: tracks, CoverURL: "/preview/cover/" + id + ".svg"})
	}

	checker := health.NewChecker(
		health.Check{Source: health.SourceDeezer, Run: func(context.Context) health.Result {
			return health.Result{Status: health.StatusDegraded, Message: "Deezer account is Free: downloads will be MP3 128, not lossless",
				Details: "Offer: Deezer Free. Lossless needs Premium or HiFi. ARL expiry unknown: Deezer does not expose it."}
		}},
		health.Check{Source: health.SourceSlskd, Run: func(context.Context) health.Result {
			return health.Result{Status: health.StatusDown, Message: "Soulseek is not logged in"}
		}},
	)
	checker.CheckNow(context.Background())

	svc := crate.NewService(st, crate.Deps{
		Sources: []string{"deezer"},
		Search: func(query, source string) ([]streamrip.Album, error) {
			return results, nil
		},
		Download: func(*streamrip.DownloadJob, download.DownloadCallback) error {
			return fmt.Errorf("the preview downloads nothing")
		},
		MatchAlbum: func(artist, album string) (match.Kind, error) {
			switch album {
			case "Discovery", "Mezzanine":
				return match.Exact, nil
			case "Black Sands (Deluxe Edition) [Remastered 2020]":
				return match.Edition, nil
			}
			return match.None, nil
		},
		Health: checker,
	}, false)

	if err := fillInbox(st); err != nil {
		return nil, err
	}
	// A search fills the service's cache, so Get and the queue's jobs have
	// titles and covers.
	svc.Search("preview")
	if err := fillQueue(st, svc); err != nil {
		return nil, err
	}

	ui := web.NewServer(svc, "", true).WithAsk(ask.New(&cannedModel{}, svc, ask.Options{}))
	return withDemo(ui.Handler(http.HandlerFunc(serveFakes))), nil
}

func fillInbox(st *store.Store) error {
	for i, it := range inboxItems {
		item := &store.InboxItem{Origin: it[0], Artist: it[1], Title: it[2],
			ReleaseDate: fmt.Sprintf("2026-%02d-%02d", 1+i%12, 1+i%28), CoverURL: "/preview/cover/" + strconv.Itoa(2000+i) + ".svg"}
		if i%7 != 3 {
			item.DeezerID = strconv.Itoa(5000 + i)
		}
		if _, err := st.AddInbox(item); err != nil {
			return fmt.Errorf("failed to add a preview inbox item: %w", err)
		}
	}
	return nil
}

// fillQueue adds a job in every state, oldest first so the list reads
// newest at the top.
func fillQueue(st *store.Store, svc *crate.Service) error {
	type fake struct {
		idx     int
		status  string
		percent int
		reason  string
		folder  string
	}
	fakes := []fake{
		{4, store.StatusDone, 100, "", "/staging/x [slskd]"},
		{5, store.StatusDone, 100, "", "/staging/x [FLAC]"},
		{9, store.StatusCanceled, 0, "", ""},
		{10, store.StatusDone, 100, "", "/staging/x [slskd]"},
		{12, store.StatusFailed, 37, "Download failed: rip exited with status 1: ConnectionResetError (104, 'Connection reset by peer')", ""},
		{19, store.StatusFailed, 100, longFailure, "/staging/x [FLAC]"},
		{15, store.StatusDone, 100, "", "/staging/x [FLAC]"},
		{23, store.StatusImporting, 100, "", "/staging/x [slskd]"},
		{24, store.StatusDownloading, 40, "", ""},
		{25, store.StatusQueued, 0, "", ""},
		{26, store.StatusQueued, 0, "", ""},
	}
	for _, f := range fakes {
		a := albums[f.idx]
		job := &store.Job{Source: "deezer", AlbumID: strconv.Itoa(1000 + f.idx), Artist: a[0], Title: a[1],
			CoverURL: "/preview/cover/" + strconv.Itoa(1000+f.idx) + ".svg"}
		if err := st.Create(job); err != nil {
			return fmt.Errorf("failed to add a preview job: %w", err)
		}
		if f.status != store.StatusQueued {
			if err := st.Update(job.ID, f.status, f.percent, f.reason); err != nil {
				return fmt.Errorf("failed to set a preview job: %w", err)
			}
		}
		if f.folder != "" {
			if err := st.SetFolder(job.ID, f.folder); err != nil {
				return fmt.Errorf("failed to set a preview folder: %w", err)
			}
		}
	}
	return nil
}

// cannedModel answers every question in two rounds: a search, then an
// answer offering a download, a cancel and an inbox accept.
type cannedModel struct{}

func (m *cannedModel) Stream(ctx context.Context, req ask.Request, onText func(string)) (string, error) {
	last := ""
	if n := len(req.Messages); n > 0 {
		last = req.Messages[n-1].Content
	}
	reply := "Let me look that up.\n```crate-actions\n{\"actions\":[{\"tool\":\"search_release\",\"args\":{\"query\":\"boards of canada\"}}]}\n```"
	if strings.HasPrefix(last, "Tool results") {
		reply = "Boards of Canada have four albums on Deezer. Geogaddi and Tomorrow's Harvest are not in the library yet; " +
			"tap a button to get one. The Portishead download is still queued, and there's a new Floating Points album in the inbox.\n" +
			"```crate-actions\n{\"actions\":[" +
			"{\"tool\":\"request_download\",\"args\":{\"source\":\"deezer\",\"id\":\"1001\"}}," +
			"{\"tool\":\"request_download\",\"args\":{\"source\":\"deezer\",\"id\":\"1002\"}}," +
			"{\"tool\":\"cancel_job\",\"args\":{\"id\":11}}," +
			"{\"tool\":\"inbox_accept\",\"args\":{\"id\":1}}]}\n```"
	}
	for _, word := range strings.SplitAfter(reply, " ") {
		onText(word)
	}
	return reply, nil
}

// serveFakes draws the covers and serves the demo script.
func serveFakes(w http.ResponseWriter, r *http.Request) {
	switch {
	case strings.HasPrefix(r.URL.Path, "/preview/cover/"):
		name := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/preview/cover/"), ".svg")
		w.Header().Set("Content-Type", "image/svg+xml")
		w.Header().Set("Cache-Control", "public, max-age=3600")
		fmt.Fprint(w, coverSVG(name))
	case r.URL.Path == "/preview/demo.js":
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		fmt.Fprint(w, demoJS)
	case r.URL.Path == "/preview/probe.js":
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		fmt.Fprint(w, probeJS)
	default:
		http.NotFound(w, r)
	}
}

// coverSVG is a square cover with a gradient picked from the name.
func coverSVG(name string) string {
	h := fnv.New32a()
	h.Write([]byte(name))
	hue := int(h.Sum32() % 360)
	return fmt.Sprintf(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 300 300">`+
		`<defs><linearGradient id="g" x1="0" y1="0" x2="1" y2="1">`+
		`<stop offset="0" stop-color="hsl(%d,55%%,55%%)"/><stop offset="1" stop-color="hsl(%d,60%%,22%%)"/></linearGradient></defs>`+
		`<rect width="300" height="300" fill="url(#g)"/>`+
		`<circle cx="210" cy="200" r="70" fill="none" stroke="rgba(255,255,255,.25)" stroke-width="10"/>`+
		`<text x="22" y="276" font-family="sans-serif" font-size="34" font-weight="700" fill="rgba(255,255,255,.85)">%s</text></svg>`,
		hue, (hue+40)%360, html.EscapeString(name))
}

// probeJS records what a layout check needs on <body>: the page's width
// against the window's (a horizontal scroll shows as the first being
// larger), and the visible buttons and links smaller than 44px tall.
const probeJS = `addEventListener("load", function () {
  // Re-measured as the window settles: headless Chrome sizes it after load.
  setInterval(function () {
    var small = [];
    document.querySelectorAll("button, a, summary, input, textarea").forEach(function (e) {
      var r = e.getBoundingClientRect();
      if (r.width && r.height && r.height < 44) small.push((e.textContent || e.name || e.tagName).trim().slice(0, 24) + ":" + Math.round(r.height));
    });
    var text = "scroll=" + document.documentElement.scrollWidth + " window=" + innerWidth + " small=" + JSON.stringify(small);
    document.body.setAttribute("data-probe", text);
    if (new URLSearchParams(location.search).get("probe") === "show") {
      var p = document.getElementById("probe") || document.createElement("pre");
      p.id = "probe";
      p.textContent = text;
      p.style.cssText = "position:fixed;top:0;left:0;right:0;z-index:99;margin:0;padding:8px;background:#ff0;color:#000;font:12px monospace;white-space:pre-wrap";
      document.body.appendChild(p);
    }
  }, 300);
});
`

// demoJS asks the ?demo= question once the page has loaded.
const demoJS = `(function () {
  var q = new URLSearchParams(location.search).get("demo");
  var form = document.getElementById("ask-form");
  if (!q || !form) return;
  form.querySelector("textarea").value = q;
  form.requestSubmit();
})();
`

// withDemo adds the demo script to /ask?demo= pages and the layout probe
// to any page with ?probe=1. It is the preview's only change to the UI's
// HTML.
func withDemo(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var scripts string
		if r.URL.Path == "/ask" && r.URL.Query().Get("demo") != "" {
			scripts += `<script src="/preview/demo.js" defer></script>`
		}
		if r.URL.Query().Get("probe") != "" {
			scripts += `<script src="/preview/probe.js" defer></script>`
		}
		if r.Method != http.MethodGet || scripts == "" {
			next.ServeHTTP(w, r)
			return
		}
		rec := httptest.NewRecorder()
		next.ServeHTTP(rec, r)
		body := strings.Replace(rec.Body.String(), "</head>", scripts+"\n</head>", 1)
		for k, v := range rec.Header() {
			w.Header()[k] = v
		}
		w.Header().Del("Content-Length")
		w.WriteHeader(rec.Code)
		fmt.Fprint(w, body)
	})
}
