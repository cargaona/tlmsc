package mcpserver

import (
	"context"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"tlmsc/internal/health"
)

// SourceStatus is one source's last health check.
type SourceStatus struct {
	Source    string `json:"source" jsonschema:"deezer, slskd or navidrome"`
	Status    string `json:"status" jsonschema:"ok, degraded (works, but not as Crate needs, e.g. a Free Deezer account) or down"`
	Message   string `json:"message"`
	Details   string `json:"details,omitempty"`
	CheckedAt string `json:"checked_at"`
}

// SourceStatusInput is source_status' argument.
type SourceStatusInput struct {
	Refresh bool `json:"refresh,omitempty" jsonschema:"check the sources now instead of returning the last check (hourly)"`
}

// SourceStatusOutput is source_status' result.
type SourceStatusOutput struct {
	Sources []SourceStatus `json:"sources"`
}

// sourceStatusDescription is source_status' tool description.
const sourceStatusDescription = "Report whether the download and library sources work: the Deezer login and its tier " +
	"(a Free account cannot download lossless), Soulseek (slskd) and Navidrome. Checked hourly; refresh checks now."

func (t *tools) sourceStatus(ctx context.Context, _ *mcp.CallToolRequest, in SourceStatusInput) (*mcp.CallToolResult, SourceStatusOutput, error) {
	var results []health.Result
	if in.Refresh {
		results = t.crate.CheckSources(ctx)
	} else {
		results = t.crate.SourceStatus()
	}
	out := SourceStatusOutput{Sources: []SourceStatus{}}
	for _, r := range results {
		out.Sources = append(out.Sources, SourceStatus{
			Source:    r.Source,
			Status:    r.Status,
			Message:   r.Message,
			Details:   r.Details,
			CheckedAt: r.CheckedAt.UTC().Format(time.RFC3339),
		})
	}
	return nil, out, nil
}
