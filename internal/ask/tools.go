package ask

import (
	"encoding/json"
	"fmt"
	"strconv"

	"tlmsc/internal/crate"
	"tlmsc/internal/store"
)

// Crate is the read-only part of Crate's tool layer that Ask uses. It has
// no Request, Cancel or InboxAccept on purpose: Ask cannot write, only
// offer buttons that go through the UI's own routes.
type Crate interface {
	Search(query string) crate.SearchResult
	LibraryHas(artist, album string) (bool, error)
	Jobs(limit int) ([]store.Job, error)
	Inbox(state string) ([]store.InboxItem, error)
}

// Limits on what one tool result sends back to the model.
const (
	searchLimit   = 10
	jobsLimit     = 15
	inboxLimit    = 20
	maxQueryRunes = 200
)

// Action is a write the model proposed, checked and ready to render as a
// button. Label comes from Crate's own data (search results, jobs, inbox),
// never from the model; it is empty when Crate has not seen the item.
type Action struct {
	Tool    string
	Source  string
	AlbumID string
	ID      int64
	Label   string
}

// key identifies an action, to drop duplicates.
func (a Action) key() string {
	return a.Tool + "|" + a.Source + "|" + a.AlbumID + "|" + strconv.FormatInt(a.ID, 10)
}

// toolResult is one read action's outcome as the model sees it.
type toolResult struct {
	Tool   string                     `json:"tool"`
	Args   map[string]json.RawMessage `json:"args,omitempty"`
	Result any                        `json:"result,omitempty"`
	Error  string                     `json:"error,omitempty"`
}

type albumResult struct {
	Source    string `json:"source"`
	ID        string `json:"id"`
	Artist    string `json:"artist"`
	Title     string `json:"title"`
	Year      int    `json:"year,omitempty"`
	Tracks    int    `json:"tracks,omitempty"`
	InLibrary bool   `json:"in_library"`
}

type jobResult struct {
	ID      int64  `json:"id"`
	Source  string `json:"source"`
	AlbumID string `json:"album_id"`
	Artist  string `json:"artist"`
	Title   string `json:"title"`
	Status  string `json:"status"`
	Percent int    `json:"percent,omitempty"`
	Reason  string `json:"reason,omitempty"`
}

type inboxResult struct {
	ID          int64  `json:"id"`
	Origin      string `json:"origin"`
	Artist      string `json:"artist"`
	Title       string `json:"title"`
	ReleaseDate string `json:"release_date,omitempty"`
	DeezerID    string `json:"deezer_id,omitempty"`
	State       string `json:"state"`
}

func albumLabel(artist, title string) string {
	switch {
	case artist == "":
		return title
	case title == "":
		return artist
	}
	return artist + " – " + title
}

// runRead runs one read-only action, recording labels for anything it
// returns so later buttons can name it.
func runRead(c Crate, call Call, labels map[string]string) toolResult {
	res := toolResult{Tool: call.Tool, Args: call.Args}
	switch call.Tool {
	case "search_release":
		q := argString(call.Args, "query")
		if q == "" || len([]rune(q)) > maxQueryRunes {
			res.Error = "query must be 1 to 200 characters"
			return res
		}
		found := c.Search(q)
		albums := []albumResult{}
		for _, a := range found.Candidates {
			if len(albums) == searchLimit {
				break
			}
			albums = append(albums, albumResult{Source: a.Source, ID: a.AlbumID, Artist: a.Artist, Title: a.Title,
				Year: a.Year, Tracks: a.TrackCount, InLibrary: a.InLibrary})
			labels["album:"+a.Source+"/"+a.AlbumID] = albumLabel(a.Artist, a.Title)
		}
		res.Result = map[string]any{"albums": albums, "warnings": found.Warnings}
	case "library_has":
		artist, title := argString(call.Args, "artist"), argString(call.Args, "title")
		if artist == "" || title == "" {
			res.Error = "artist and title are required"
			return res
		}
		has, err := c.LibraryHas(artist, title)
		if err != nil {
			res.Error = "library check failed"
			return res
		}
		res.Result = map[string]any{"artist": artist, "title": title, "in_library": has}
	case "list_jobs":
		jobs, err := c.Jobs(jobsLimit)
		if err != nil {
			res.Error = "couldn't read the queue"
			return res
		}
		out := []jobResult{}
		for _, j := range jobs {
			out = append(out, jobResult{ID: j.ID, Source: j.Source, AlbumID: j.AlbumID, Artist: j.Artist, Title: j.Title,
				Status: j.Status, Percent: j.Percent, Reason: j.Reason})
			labels["job:"+strconv.FormatInt(j.ID, 10)] = albumLabel(j.Artist, j.Title)
		}
		res.Result = map[string]any{"jobs": out}
	case "inbox_list":
		state := argString(call.Args, "state")
		if state == "" {
			state = store.InboxNew
		}
		items, err := c.Inbox(state)
		if err != nil {
			res.Error = fmt.Sprintf("couldn't read the inbox: %v", err)
			return res
		}
		out := []inboxResult{}
		for _, it := range items {
			if len(out) == inboxLimit {
				break
			}
			out = append(out, inboxResult{ID: it.ID, Origin: it.Origin, Artist: it.Artist, Title: it.Title,
				ReleaseDate: it.ReleaseDate, DeezerID: it.DeezerID, State: it.State})
			label := albumLabel(it.Artist, it.Title)
			labels["inbox:"+strconv.FormatInt(it.ID, 10)] = label
			if it.DeezerID != "" {
				labels["album:deezer/"+it.DeezerID] = label
			}
		}
		res.Result = map[string]any{"items": out}
	}
	return res
}

// checkWrite turns a proposed write into a button, or says why not.
func checkWrite(call Call, labels map[string]string) (Action, string) {
	switch call.Tool {
	case "request_download":
		source, id := argString(call.Args, "source"), argString(call.Args, "id")
		if source == "" {
			source = "deezer"
		}
		if err := crate.CheckRequest(source, id); err != nil {
			return Action{}, "Ignored a download with an invalid album."
		}
		return Action{Tool: call.Tool, Source: source, AlbumID: id, Label: labels["album:"+source+"/"+id]}, ""
	case "cancel_job":
		id, ok := argID(call.Args, "id")
		if !ok {
			return Action{}, "Ignored a cancel without a valid job id."
		}
		return Action{Tool: call.Tool, ID: id, Label: labels["job:"+strconv.FormatInt(id, 10)]}, ""
	case "inbox_accept":
		id, ok := argID(call.Args, "id")
		if !ok {
			return Action{}, "Ignored an inbox accept without a valid item id."
		}
		return Action{Tool: call.Tool, ID: id, Label: labels["inbox:"+strconv.FormatInt(id, 10)]}, ""
	}
	return Action{}, fmt.Sprintf("Ignored unknown action %q.", shorten(call.Tool, 40))
}
