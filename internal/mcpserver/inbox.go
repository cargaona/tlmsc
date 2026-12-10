package mcpserver

import (
	"context"
	"fmt"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"tlmsc/internal/crate"
	"tlmsc/internal/store"
)

// InboxItem is one album suggested by ListenBrainz.
type InboxItem struct {
	ID          int64  `json:"inbox_id" jsonschema:"pass it to inbox_accept or inbox_dismiss"`
	Origin      string `json:"origin" jsonschema:"fresh (new release by an artist you listen to), weekly (Weekly Exploration) or friend:<user>"`
	Artist      string `json:"artist"`
	Title       string `json:"title"`
	ReleaseDate string `json:"release_date,omitempty"`
	CoverURL    string `json:"cover_url,omitempty"`
	DeezerID    string `json:"deezer_id,omitempty" jsonschema:"matched Deezer album; without it the item cannot be accepted"`
	State       string `json:"state" jsonschema:"new, accepted, dismissed or auto (requested automatically)"`
	JobID       int64  `json:"job_id,omitempty" jsonschema:"the download job, once requested"`
}

// InboxListInput is inbox_list's argument.
type InboxListInput struct {
	State string `json:"state,omitempty" jsonschema:"new (default), accepted, dismissed, auto or all"`
}

// InboxListOutput is inbox_list's result.
type InboxListOutput struct {
	Items []InboxItem `json:"items"`
}

// InboxIDInput is inbox_accept's and inbox_dismiss' argument.
type InboxIDInput struct {
	ID int64 `json:"inbox_id" jsonschema:"inbox_id from inbox_list"`
}

// InboxActionOutput is inbox_accept's and inbox_dismiss' result.
type InboxActionOutput struct {
	Item InboxItem `json:"item"`
	Job  *Job      `json:"job,omitempty"`
}

func toInboxItem(it *store.InboxItem) InboxItem {
	return InboxItem{
		ID:          it.ID,
		Origin:      it.Origin,
		Artist:      it.Artist,
		Title:       it.Title,
		ReleaseDate: it.ReleaseDate,
		CoverURL:    it.CoverURL,
		DeezerID:    it.DeezerID,
		State:       it.State,
		JobID:       it.JobID,
	}
}

func (t *tools) inboxList(_ context.Context, _ *mcp.CallToolRequest, in InboxListInput) (*mcp.CallToolResult, InboxListOutput, error) {
	state := in.State
	if state == "" {
		state = store.InboxNew
	}
	if err := crate.CheckInboxState(state); err != nil {
		return nil, InboxListOutput{}, err
	}
	items, err := t.crate.Inbox(state)
	if err != nil {
		return nil, InboxListOutput{}, internal("inbox_list", err)
	}
	out := InboxListOutput{Items: make([]InboxItem, 0, len(items))}
	for i := range items {
		out.Items = append(out.Items, toInboxItem(&items[i]))
	}
	return nil, out, nil
}

func inboxAction(tool string, id int64, res *crate.InboxResult, err error) (*mcp.CallToolResult, InboxActionOutput, error) {
	if err != nil {
		return nil, InboxActionOutput{}, internal(tool, err)
	}
	if res == nil {
		return nil, InboxActionOutput{}, fmt.Errorf("no inbox item with id %d", id)
	}
	if res.Refused != "" {
		return nil, InboxActionOutput{}, fmt.Errorf("inbox item %d: %s", id, res.Refused)
	}
	out := InboxActionOutput{Item: toInboxItem(res.Item)}
	if res.Job != nil {
		j := toJob(res.Job)
		out.Job = &j
	}
	return nil, out, nil
}

func (t *tools) inboxAccept(_ context.Context, _ *mcp.CallToolRequest, in InboxIDInput) (*mcp.CallToolResult, InboxActionOutput, error) {
	res, err := t.crate.InboxAccept(in.ID)
	return inboxAction("inbox_accept", in.ID, res, err)
}

func (t *tools) inboxDismiss(_ context.Context, _ *mcp.CallToolRequest, in InboxIDInput) (*mcp.CallToolResult, InboxActionOutput, error) {
	res, err := t.crate.InboxDismiss(in.ID)
	return inboxAction("inbox_dismiss", in.ID, res, err)
}
