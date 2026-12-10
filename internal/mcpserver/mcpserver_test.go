package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"tlmsc/internal/api"
	"tlmsc/internal/cover"
	"tlmsc/internal/crate"
	"tlmsc/internal/download"
	"tlmsc/internal/match"
	"tlmsc/internal/store"
	"tlmsc/internal/streamrip"
)

// newTestService builds the crate layer over a temp store and fake rip,
// Deezer and Navidrome. The worker is not started, so requested jobs stay
// queued. A search for "many" returns 30 albums; HasAlbum fails for the
// artist "down".
func newTestService(t *testing.T) (*crate.Service, *store.Store) {
	t.Helper()
	st, err := store.NewStore(filepath.Join(t.TempDir(), "crate.db"))
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	t.Cleanup(func() { st.Close() })

	svc := crate.NewService(st, crate.Deps{
		Sources: []string{"deezer"},
		Search: func(q, source string) ([]streamrip.Album, error) {
			if q == "many" {
				var albums []streamrip.Album
				for i := range 30 {
					albums = append(albums, streamrip.Album{ID: fmt.Sprint(1000 + i), Artist: "Many", Title: fmt.Sprint("Vol ", i)})
				}
				return albums, nil
			}
			return []streamrip.Album{{ID: "302127", Artist: "Daft Punk", Title: "Discovery"}}, nil
		},
		Lookup: func(id, source, artist, title string) cover.Info {
			return cover.Info{CoverURL: "http://cover/" + id, Artist: "Daft Punk", Title: "Discovery", Year: 2001, TrackCount: 14}
		},
		Download: func(job *streamrip.DownloadJob, cb download.DownloadCallback) error {
			t.Error("download ran in an MCP test")
			return nil
		},
		MatchAlbum: func(artist, album string) (match.Kind, error) {
			if artist == "down" {
				return match.None, errors.New("navidrome unreachable")
			}
			return match.Titles(album, "Discovery"), nil
		},
	}, false)
	return svc, st
}

// connect starts the server on an in-memory transport and returns a client
// session to it.
func connect(t *testing.T, svc *crate.Service) *mcp.ClientSession {
	t.Helper()
	ctx := context.Background()
	clientT, serverT := mcp.NewInMemoryTransports()
	ss, err := NewServer(svc).Connect(ctx, serverT, nil)
	if err != nil {
		t.Fatalf("server connect: %v", err)
	}
	t.Cleanup(func() { ss.Close() })
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0"}, nil).Connect(ctx, clientT, nil)
	if err != nil {
		t.Fatalf("client connect: %v", err)
	}
	t.Cleanup(func() { cs.Close() })
	return cs
}

// call runs a tool and decodes its structured result into out (if not nil).
func call(t *testing.T, cs *mcp.ClientSession, name string, args map[string]any, out any) *mcp.CallToolResult {
	t.Helper()
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("%s: protocol error: %v", name, err)
	}
	if out != nil && !res.IsError {
		raw, _ := json.Marshal(res.StructuredContent)
		if err := json.Unmarshal(raw, out); err != nil {
			t.Fatalf("%s: decode %s: %v", name, raw, err)
		}
	}
	return res
}

func errorText(res *mcp.CallToolResult) string {
	var parts []string
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			parts = append(parts, tc.Text)
		}
	}
	return strings.Join(parts, " ")
}

func TestListTools(t *testing.T) {
	svc, _ := newTestService(t)
	cs := connect(t, svc)

	res, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	var names []string
	for _, tool := range res.Tools {
		names = append(names, tool.Name)
		if tool.Description == "" || tool.InputSchema == nil || tool.OutputSchema == nil {
			t.Errorf("%s: missing description or schema", tool.Name)
		}
	}
	slices.Sort(names)
	want := []string{"cancel_job", "inbox_accept", "inbox_dismiss", "inbox_list", "library_has", "list_jobs", "request_download", "retry_import", "search_release", "source_status"}
	if !slices.Equal(names, want) {
		t.Errorf("tools = %v, want %v", names, want)
	}
}

func TestSearchRelease(t *testing.T) {
	svc, _ := newTestService(t)
	cs := connect(t, svc)

	var out SearchOutput
	call(t, cs, "search_release", map[string]any{"query": "discovery"}, &out)
	if len(out.Albums) != 1 {
		t.Fatalf("albums = %+v", out.Albums)
	}
	got := out.Albums[0]
	want := Album{Source: "deezer", AlbumID: "302127", Artist: "Daft Punk", Title: "Discovery", Year: 2001, Tracks: 14, CoverURL: "http://cover/302127", InLibrary: true}
	if got != want {
		t.Errorf("album = %+v, want %+v", got, want)
	}

	call(t, cs, "search_release", map[string]any{"query": "many"}, &out)
	if len(out.Albums) != maxAlbums {
		t.Errorf("many: %d albums, want %d", len(out.Albums), maxAlbums)
	}

	if res := call(t, cs, "search_release", map[string]any{"query": "  "}, nil); !res.IsError {
		t.Error("blank query was not a tool error")
	}
}

func TestRequestListCancel(t *testing.T) {
	svc, st := newTestService(t)
	cs := connect(t, svc)

	var job Job
	call(t, cs, "request_download", map[string]any{"source": "deezer", "album_id": "302127"}, &job)
	if job.ID == 0 || job.Status != store.StatusQueued || job.Artist != "Daft Punk" {
		t.Fatalf("request_download = %+v", job)
	}

	var jobs ListJobsOutput
	call(t, cs, "list_jobs", map[string]any{}, &jobs)
	if len(jobs.Jobs) != 1 || jobs.Jobs[0].ID != job.ID {
		t.Fatalf("list_jobs = %+v", jobs)
	}

	var canceled Job
	call(t, cs, "cancel_job", map[string]any{"job_id": job.ID}, &canceled)
	if canceled.Status != store.StatusCanceled {
		t.Errorf("cancel_job = %+v", canceled)
	}

	// A job that already started cannot be canceled.
	call(t, cs, "request_download", map[string]any{"source": "deezer", "album_id": "999"}, &job)
	if _, err := st.Start(job.ID); err != nil {
		t.Fatalf("Start: %v", err)
	}
	res := call(t, cs, "cancel_job", map[string]any{"job_id": job.ID}, nil)
	if !res.IsError || !strings.Contains(errorText(res), "only queued") {
		t.Errorf("cancel of started job: %+v %q", res.IsError, errorText(res))
	}
}

func TestToolErrors(t *testing.T) {
	svc, _ := newTestService(t)
	cs := connect(t, svc)

	cases := []struct {
		name string
		args map[string]any
		want string
	}{
		{"request_download", map[string]any{"source": "napster", "album_id": "1"}, "unknown source"},
		{"request_download", map[string]any{"source": "deezer", "album_id": "--config"}, "invalid album id"},
		{"cancel_job", map[string]any{"job_id": 4242}, "no job"},
		{"retry_import", map[string]any{"job_id": 4242}, "no job"},
		{"library_has", map[string]any{"artist": "down", "album": "x"}, "library check failed"},
		{"library_has", map[string]any{"artist": "", "album": "x"}, "required"},
	}
	for _, c := range cases {
		res := call(t, cs, c.name, c.args, nil)
		if !res.IsError || !strings.Contains(errorText(res), c.want) {
			t.Errorf("%s %v: IsError=%v text=%q, want error containing %q", c.name, c.args, res.IsError, errorText(res), c.want)
		}
	}

	// A missing required argument is rejected before the handler runs.
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "library_has", Arguments: map[string]any{"artist": "x"}})
	if err == nil && !res.IsError {
		t.Error("library_has without album succeeded")
	}
}

func TestLibraryHas(t *testing.T) {
	svc, _ := newTestService(t)
	cs := connect(t, svc)

	var out LibraryHasOutput
	call(t, cs, "library_has", map[string]any{"artist": "Daft Punk", "album": "Discovery"}, &out)
	if !out.InLibrary || out.EditionMatch {
		t.Errorf("Discovery = %+v, want an exact match", out)
	}
	out = LibraryHasOutput{}
	call(t, cs, "library_has", map[string]any{"artist": "Daft Punk", "album": "Discovery (24 bits)"}, &out)
	if !out.InLibrary || !out.EditionMatch {
		t.Errorf("Discovery (24 bits) = %+v, want an edition match", out)
	}
	out = LibraryHasOutput{}
	call(t, cs, "library_has", map[string]any{"artist": "Daft Punk", "album": "Homework"}, &out)
	if out.InLibrary || out.EditionMatch {
		t.Errorf("Homework = %+v, want no match", out)
	}
}

type bearer struct{ token string }

func (b bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.token)
	return http.DefaultTransport.RoundTrip(r)
}

// TestHTTPAuth mounts /mcp the way main does and checks the bearer token
// guards it, then talks to it with the SDK's own HTTP client.
func TestHTTPAuth(t *testing.T) {
	svc, _ := newTestService(t)
	apiServer := api.NewServer(svc, "s3cret")
	mux := http.NewServeMux()
	mux.Handle("/mcp", apiServer.RequireToken(NewHandler(svc)))
	mux.Handle("/", apiServer.Handler())
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	init := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"curl","version":"0"}}}`
	for _, tok := range []string{"", "wrong"} {
		req, _ := http.NewRequest("POST", srv.URL+"/mcp", strings.NewReader(init))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		if tok != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("POST /mcp: %v", err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("token %q: %d, want 401", tok, resp.StatusCode)
		}
	}

	ctx := context.Background()
	transport := &mcp.StreamableClientTransport{
		Endpoint:   srv.URL + "/mcp",
		HTTPClient: &http.Client{Transport: bearer{"s3cret"}},
	}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0"}, nil).Connect(ctx, transport, nil)
	if err != nil {
		t.Fatalf("connect over HTTP: %v", err)
	}
	defer cs.Close()
	var out SearchOutput
	call(t, cs, "search_release", map[string]any{"query": "discovery"}, &out)
	if len(out.Albums) != 1 {
		t.Errorf("search over HTTP = %+v", out)
	}

	// /api/* still works on the same mux.
	req, _ := http.NewRequest("GET", srv.URL+"/api/jobs", nil)
	req.Header.Set("Authorization", "Bearer s3cret")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET /api/jobs: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("/api/jobs = %d", resp.StatusCode)
	}
}

func TestRetryImport(t *testing.T) {
	svc, st := newTestService(t)
	cs := connect(t, svc)

	failed := &store.Job{Source: "deezer", AlbumID: "1", Artist: "A", Title: "T"}
	st.Create(failed)
	st.Update(failed.ID, store.StatusFailed, 100, "Downloaded, but the import failed: beets imported nothing")
	st.SetFolder(failed.ID, t.TempDir())

	var job Job
	call(t, cs, "retry_import", map[string]any{"job_id": failed.ID}, &job)
	if job.ID != failed.ID || job.Status != store.StatusImporting {
		t.Errorf("retry_import = %+v", job)
	}

	queued := &store.Job{Source: "deezer", AlbumID: "2"}
	st.Create(queued)
	res := call(t, cs, "retry_import", map[string]any{"job_id": queued.ID}, nil)
	if !res.IsError || !strings.Contains(errorText(res), "only failed") {
		t.Errorf("retry_import of queued: %v %q", res.IsError, errorText(res))
	}
}
