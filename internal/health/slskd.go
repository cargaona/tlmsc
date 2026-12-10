package health

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// maxSlskdBytes bounds the application-state response read.
const maxSlskdBytes = 256 << 10

// slskdApplicationState is the part of slskd's application State (GET
// /api/v0/application) the check reads. That endpoint takes any API key;
// /api/v0/server needs an Administrator key, and Crate's is ReadWrite.
type slskdApplicationState struct {
	Server slskdServerState `json:"server"`
}

// slskdServerState is slskd's ServerState, the "server" of its State.
type slskdServerState struct {
	State       string `json:"state"`
	IsConnected bool   `json:"isConnected"`
	IsLoggedIn  bool   `json:"isLoggedIn"`
}

// SlskdCheck asks slskd whether it is connected and logged in to the
// Soulseek network. The API key never appears in a result or log.
func SlskdCheck(baseURL, apiKey string, client *http.Client) Check {
	if client == nil {
		client = &http.Client{}
	}
	baseURL = strings.TrimRight(baseURL, "/")
	return Check{
		Source: SourceSlskd,
		Run: func(ctx context.Context) Result {
			st, err := slskdServer(ctx, client, baseURL, apiKey)
			if err != nil {
				return Result{Status: StatusDown, Message: "Soulseek (slskd) is unreachable or refused the API key", Details: err.Error()}
			}
			details := fmt.Sprintf("slskd server state: %s.", st.State)
			if !st.IsConnected || !st.IsLoggedIn {
				return Result{Status: StatusDown, Message: "Soulseek (slskd) is not logged in to the Soulseek network", Details: details}
			}
			return Result{Status: StatusOK, Message: "Soulseek (slskd) connected and logged in", Details: details}
		},
	}
}

func slskdServer(ctx context.Context, client *http.Client, baseURL, apiKey string) (*slskdServerState, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+"/api/v0/application", nil)
	if err != nil {
		return nil, fmt.Errorf("bad SLSKD_URL")
	}
	req.Header.Set("X-API-Key", apiKey)
	req.Header.Set("Accept", "application/json")

	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("request failed: %w", err)
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		return nil, fmt.Errorf("slskd refused the API key (HTTP %d)", resp.StatusCode)
	case resp.StatusCode != http.StatusOK:
		return nil, fmt.Errorf("slskd returned HTTP %d", resp.StatusCode)
	}
	var st slskdApplicationState
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxSlskdBytes)).Decode(&st); err != nil {
		return nil, fmt.Errorf("failed to decode slskd's answer: %w", err)
	}
	return &st.Server, nil
}
