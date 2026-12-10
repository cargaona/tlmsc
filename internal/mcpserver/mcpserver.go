// Package mcpserver serves the crate tool layer as MCP tools over
// Streamable HTTP, so agents (Claude Code, OpenCode, small local models) can
// search, request and follow downloads.
package mcpserver

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"tlmsc/internal/crate"
	"tlmsc/internal/match"
	"tlmsc/internal/store"
)

// maxAlbums caps search_release so a small model's context is not flooded.
const maxAlbums = 10

// maxJobs is how many recent jobs list_jobs returns.
const maxJobs = 20

// instructions tells the client how the tools fit together.
const instructions = "Crate downloads albums into a music library. " +
	"Use search_release to find an album, then request_download with its source and album_id. " +
	"Follow progress with list_jobs; cancel_job only works while a job is still queued. " +
	"If a job failed and its album is in staging, retry_import runs the import again. " +
	"library_has checks whether the library already holds an album. " +
	"inbox_list shows albums suggested by ListenBrainz; inbox_accept downloads one, inbox_dismiss hides it. " +
	"If downloads fail, source_status says whether the Deezer login, Soulseek or Navidrome is down."

// Album is one search_release result.
type Album struct {
	Source    string `json:"source" jsonschema:"backend the album comes from; pass it to request_download"`
	AlbumID   string `json:"album_id" jsonschema:"album id on that source; pass it to request_download"`
	Artist    string `json:"artist"`
	Title     string `json:"title"`
	Year      int    `json:"year,omitempty"`
	Tracks    int    `json:"tracks,omitempty" jsonschema:"number of tracks"`
	CoverURL  string `json:"cover_url,omitempty"`
	InLibrary bool   `json:"in_library" jsonschema:"true if the library already holds this album"`
	// EditionMatch is set with InLibrary when the library has the album
	// under another edition's name.
	EditionMatch bool `json:"edition_match" jsonschema:"true if the library holds this album only as another edition, e.g. 'Perfecth (24 bits)' for 'Perfecth'"`
}

// Job is a download request and how far it got.
type Job struct {
	ID        int64  `json:"job_id"`
	Source    string `json:"source"`
	AlbumID   string `json:"album_id"`
	Artist    string `json:"artist"`
	Title     string `json:"title"`
	Year      int    `json:"year,omitempty"`
	Status    string `json:"status" jsonschema:"queued, downloading, importing, done, failed or canceled"`
	Percent   int    `json:"percent" jsonschema:"download progress, 0 to 100"`
	Reason    string `json:"reason,omitempty" jsonschema:"why the job failed, or a note on how it ended"`
	ServedBy  string `json:"served_by,omitempty" jsonschema:"where the album actually came from once downloaded: slskd (Soulseek) or deezer"`
	UpdatedAt string `json:"updated_at"`
}

// SearchInput is search_release's argument.
type SearchInput struct {
	Query string `json:"query" jsonschema:"artist and/or album title, e.g. 'fleetwood mac rumours'"`
}

// SearchOutput is search_release's result.
type SearchOutput struct {
	Albums   []Album  `json:"albums"`
	Warnings []string `json:"warnings,omitempty" jsonschema:"sources that could not be searched, e.g. a dead login"`
}

// RequestInput is request_download's arguments.
type RequestInput struct {
	Source  string `json:"source" jsonschema:"source from search_release, e.g. deezer"`
	AlbumID string `json:"album_id" jsonschema:"album_id from search_release"`
}

// ListJobsInput is list_jobs' (empty) argument object.
type ListJobsInput struct{}

// ListJobsOutput is list_jobs' result.
type ListJobsOutput struct {
	Jobs []Job `json:"jobs"`
}

// CancelInput is cancel_job's argument.
type CancelInput struct {
	JobID int64 `json:"job_id" jsonschema:"job_id from request_download or list_jobs"`
}

// RetryImportInput is retry_import's argument.
type RetryImportInput struct {
	JobID int64 `json:"job_id" jsonschema:"job_id of a failed job from list_jobs"`
}

// LibraryHasInput is library_has' arguments.
type LibraryHasInput struct {
	Artist string `json:"artist"`
	Album  string `json:"album" jsonschema:"album title"`
}

// LibraryHasOutput is library_has' result.
type LibraryHasOutput struct {
	InLibrary    bool `json:"in_library"`
	EditionMatch bool `json:"edition_match" jsonschema:"true if the library holds the album only as another edition"`
}

// tools binds the MCP tools to the crate service.
type tools struct {
	crate *crate.Service
}

// NewServer builds the MCP server with Crate's tools.
func NewServer(svc *crate.Service) *mcp.Server {
	t := &tools{crate: svc}
	server := mcp.NewServer(&mcp.Implementation{Name: "crate", Version: "1.0.0"}, &mcp.ServerOptions{
		Instructions: instructions,
	})
	mcp.AddTool(server, &mcp.Tool{
		Name:        "search_release",
		Description: fmt.Sprintf("Search for albums to download. Returns up to %d matches with source, album_id and whether the library already has each.", maxAlbums),
	}, t.searchRelease)
	mcp.AddTool(server, &mcp.Tool{
		Name:        "request_download",
		Description: "Queue an album from search_release for download and import into the library. Returns the job.",
	}, t.requestDownload)
	mcp.AddTool(server, &mcp.Tool{
		Name:        "list_jobs",
		Description: fmt.Sprintf("List the %d most recent download jobs, newest first, with status, percent and reason.", maxJobs),
	}, t.listJobs)
	mcp.AddTool(server, &mcp.Tool{
		Name:        "cancel_job",
		Description: "Cancel a download job that is still queued. Jobs already downloading cannot be canceled.",
	}, t.cancelJob)
	mcp.AddTool(server, &mcp.Tool{
		Name:        "retry_import",
		Description: "Run the library import again for a failed job whose album was downloaded and is still in staging. Returns the job, now importing; follow it with list_jobs.",
	}, t.retryImport)
	mcp.AddTool(server, &mcp.Tool{
		Name:        "library_has",
		Description: "Check whether the music library already holds an album, by artist and album title.",
	}, t.libraryHas)
	mcp.AddTool(server, &mcp.Tool{
		Name:        "inbox_list",
		Description: "List albums suggested by ListenBrainz (fresh releases, weekly exploration, followed users). Defaults to the new ones waiting for a decision.",
	}, t.inboxList)
	mcp.AddTool(server, &mcp.Tool{
		Name:        "inbox_accept",
		Description: "Download a new inbox album: queues its Deezer match and returns the item with the job. Fails if the item is not new or has no Deezer match.",
	}, t.inboxAccept)
	mcp.AddTool(server, &mcp.Tool{
		Name:        "inbox_dismiss",
		Description: "Hide a new inbox album for good.",
	}, t.inboxDismiss)
	mcp.AddTool(server, &mcp.Tool{Name: "source_status", Description: sourceStatusDescription}, t.sourceStatus)
	return server
}

// NewHandler serves the MCP server over Streamable HTTP. It is stateless:
// every POST stands alone, so a pod restart never strands a client session.
// Authentication is the caller's job.
func NewHandler(svc *crate.Service) http.Handler {
	server := NewServer(svc)
	return mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, &mcp.StreamableHTTPOptions{
		Stateless:    true,
		JSONResponse: true,
	})
}

func toJob(j *store.Job) Job {
	return Job{
		ID:        j.ID,
		Source:    j.Source,
		AlbumID:   j.AlbumID,
		Artist:    j.Artist,
		Title:     j.Title,
		Year:      j.Year,
		Status:    j.Status,
		Percent:   j.Percent,
		Reason:    j.Reason,
		ServedBy:  j.ServedBy,
		UpdatedAt: j.UpdatedAt.UTC().Format(time.RFC3339),
	}
}

// internal logs an unexpected error and hides its details from the client.
func internal(tool string, err error) error {
	fmt.Printf("[mcp] %s: %v\n", tool, err)
	return fmt.Errorf("%s failed: internal error", tool)
}

func (t *tools) searchRelease(_ context.Context, _ *mcp.CallToolRequest, in SearchInput) (*mcp.CallToolResult, SearchOutput, error) {
	query := strings.TrimSpace(in.Query)
	if query == "" {
		return nil, SearchOutput{}, fmt.Errorf("query is required")
	}
	res := t.crate.Search(query)
	out := SearchOutput{Albums: []Album{}, Warnings: res.Warnings}
	for _, c := range res.Candidates {
		if len(out.Albums) >= maxAlbums {
			break
		}
		out.Albums = append(out.Albums, Album{
			Source:       c.Source,
			AlbumID:      c.AlbumID,
			Artist:       c.Artist,
			Title:        c.Title,
			Year:         c.Year,
			Tracks:       c.TrackCount,
			CoverURL:     c.CoverURL,
			InLibrary:    c.InLibrary,
			EditionMatch: c.EditionMatch,
		})
	}
	return nil, out, nil
}

func (t *tools) requestDownload(_ context.Context, _ *mcp.CallToolRequest, in RequestInput) (*mcp.CallToolResult, Job, error) {
	if err := crate.CheckRequest(in.Source, in.AlbumID); err != nil {
		return nil, Job{}, err
	}
	job, err := t.crate.Request(in.Source, in.AlbumID)
	if err != nil {
		return nil, Job{}, internal("request_download", err)
	}
	return nil, toJob(job), nil
}

func (t *tools) listJobs(_ context.Context, _ *mcp.CallToolRequest, _ ListJobsInput) (*mcp.CallToolResult, ListJobsOutput, error) {
	jobs, err := t.crate.Jobs(maxJobs)
	if err != nil {
		return nil, ListJobsOutput{}, internal("list_jobs", err)
	}
	out := ListJobsOutput{Jobs: make([]Job, 0, len(jobs))}
	for i := range jobs {
		out.Jobs = append(out.Jobs, toJob(&jobs[i]))
	}
	return nil, out, nil
}

func (t *tools) cancelJob(_ context.Context, _ *mcp.CallToolRequest, in CancelInput) (*mcp.CallToolResult, Job, error) {
	job, err := t.crate.Cancel(in.JobID)
	if err != nil {
		return nil, Job{}, internal("cancel_job", err)
	}
	if job == nil {
		return nil, Job{}, fmt.Errorf("no job with id %d", in.JobID)
	}
	if job.Status != store.StatusCanceled {
		return nil, Job{}, fmt.Errorf("job %d is %s; only queued jobs can be canceled", job.ID, job.Status)
	}
	return nil, toJob(job), nil
}

func (t *tools) retryImport(_ context.Context, _ *mcp.CallToolRequest, in RetryImportInput) (*mcp.CallToolResult, Job, error) {
	job, err := t.crate.RetryImport(in.JobID)
	if err != nil {
		return nil, Job{}, internal("retry_import", err)
	}
	if job == nil {
		return nil, Job{}, fmt.Errorf("no job with id %d", in.JobID)
	}
	if job.Status == store.StatusFailed {
		return nil, Job{}, fmt.Errorf("job %d cannot retry its import: %s", job.ID, job.Reason)
	}
	if job.Status != store.StatusImporting {
		return nil, Job{}, fmt.Errorf("job %d is %s; only failed jobs can retry their import", job.ID, job.Status)
	}
	return nil, toJob(job), nil
}

func (t *tools) libraryHas(_ context.Context, _ *mcp.CallToolRequest, in LibraryHasInput) (*mcp.CallToolResult, LibraryHasOutput, error) {
	artist, album := strings.TrimSpace(in.Artist), strings.TrimSpace(in.Album)
	if artist == "" || album == "" {
		return nil, LibraryHasOutput{}, fmt.Errorf("artist and album are required")
	}
	kind, err := t.crate.LibraryMatch(artist, album)
	if err != nil {
		fmt.Printf("[mcp] library_has: %v\n", err)
		return nil, LibraryHasOutput{}, fmt.Errorf("library check failed; the library server may be down")
	}
	return nil, LibraryHasOutput{InLibrary: kind.Found(), EditionMatch: kind == match.Edition}, nil
}
