package health

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// DeezerGatewayURL is Deezer's private web gateway, the one deezer-py (and
// so streamrip) logs in through. Tests point it at a fake server.
var DeezerGatewayURL = "https://www.deezer.com/ajax/gw-light.php"

// deezerUserAgent is the browser deezer-py presents; the gateway is made
// for the web player.
const deezerUserAgent = "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/79.0.3945.130 Safari/537.36"

// maxGatewayBytes bounds the getUserData response read.
const maxGatewayBytes = 1 << 20

// deezerUserData is the part of deezer.getUserData's answer the check reads.
// USER_ID is 0 when the ARL is not logged in; it is a number, but read
// loosely in case it comes quoted.
type deezerUserData struct {
	Error   json.RawMessage `json:"error"`
	Results struct {
		OfferName string `json:"OFFER_NAME"`
		User      struct {
			UserID  json.RawMessage `json:"USER_ID"`
			Options struct {
				WebLossless    bool   `json:"web_lossless"`
				MobileLossless bool   `json:"mobile_lossless"`
				WebHQ          bool   `json:"web_hq"`
				MobileHQ       bool   `json:"mobile_hq"`
				LicenseToken   string `json:"license_token"`
			} `json:"OPTIONS"`
		} `json:"USER"`
	} `json:"results"`
}

// DeezerCheck checks the ARL rip downloads with, the way deezer-py's
// login_via_arl does: deezer.getUserData with the arl cookie. quality is
// rip's Deezer quality (0 MP3 128, 1 MP3 320, 2 FLAC); an account that
// cannot stream it is degraded. The ARL never appears in a result or log.
func DeezerCheck(arl string, quality int, client *http.Client) Check {
	if client == nil {
		client = &http.Client{}
	}
	return Check{
		Source: SourceDeezer,
		Run: func(ctx context.Context) Result {
			data, err := deezerUserDataCall(ctx, client, arl)
			if err != nil {
				return Result{
					Status:  StatusDegraded,
					Message: "Couldn't check the Deezer login",
					Details: err.Error(),
				}
			}
			return deezerResult(data, quality)
		},
	}
}

// deezerUserDataCall asks the gateway who the ARL belongs to. Errors never
// carry the ARL: it only travels in the cookie.
func deezerUserDataCall(ctx context.Context, client *http.Client, arl string) (*deezerUserData, error) {
	q := url.Values{}
	q.Set("method", "deezer.getUserData")
	q.Set("input", "3")
	q.Set("api_version", "1.0")
	// deezer-py sends the literal "null" for getUserData, which needs no
	// CSRF token.
	q.Set("api_token", "null")

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, DeezerGatewayURL+"?"+q.Encode(), strings.NewReader("{}"))
	if err != nil {
		return nil, fmt.Errorf("failed to build the gateway request")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", deezerUserAgent)
	req.AddCookie(&http.Cookie{Name: "arl", Value: strings.TrimSpace(arl)})

	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("gateway request failed: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("gateway returned HTTP %d", resp.StatusCode)
	}

	var data deezerUserData
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxGatewayBytes)).Decode(&data); err != nil {
		return nil, fmt.Errorf("failed to decode the gateway response: %w", err)
	}
	if e := strings.TrimSpace(string(data.Error)); e != "" && e != "[]" && e != "{}" && e != "null" {
		return nil, fmt.Errorf("gateway error: %s", e)
	}
	return &data, nil
}

// deezerResult judges a getUserData answer.
func deezerResult(data *deezerUserData, quality int) Result {
	if userID(data.Results.User.UserID) == 0 {
		return Result{
			Status:  StatusDown,
			Message: "Deezer ARL expired or invalid",
			Details: "Deezer says the ARL is not logged in. Get a fresh arl cookie from a logged-in browser and update DEEZER_ARL. Expiry unknown: Deezer does not expose it.",
		}
	}

	// deezer-py allows lossless or 320 if either the web or the mobile flag
	// says so.
	opts := data.Results.User.Options
	lossless := opts.WebLossless || opts.MobileLossless
	hq := opts.WebHQ || opts.MobileHQ
	offer := strings.TrimSpace(data.Results.OfferName)
	if offer == "" {
		offer = "unknown offer"
	}
	details := fmt.Sprintf("Offer: %s. Lossless: %s. 320 kbps: %s. License token: %s. Expiry unknown: Deezer does not expose it.",
		offer, yesNo(lossless), yesNo(hq), present(opts.LicenseToken != ""))

	switch {
	case opts.LicenseToken == "":
		return Result{Status: StatusDegraded, Message: "Deezer account has no license token: downloads may fail", Details: details}
	case quality >= 2 && !lossless:
		return Result{Status: StatusDegraded, Message: fmt.Sprintf("Deezer account is %s: no lossless", offer), Details: details}
	case quality == 1 && !hq:
		return Result{Status: StatusDegraded, Message: fmt.Sprintf("Deezer account is %s: no 320 kbps", offer), Details: details}
	}
	return Result{Status: StatusOK, Message: fmt.Sprintf("Deezer logged in (%s)", offer), Details: details}
}

// userID reads USER_ID, number or quoted; anything unreadable is 0.
func userID(raw json.RawMessage) int64 {
	s := strings.Trim(strings.TrimSpace(string(raw)), `"`)
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return 0
	}
	return n
}

func yesNo(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}

func present(b bool) string {
	if b {
		return "present"
	}
	return "missing"
}
