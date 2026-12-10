package ask

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

// fence opens the block the model puts its actions in.
const fence = "```crate-actions"

// maxCalls bounds the actions taken from one reply.
const maxCalls = 8

// Call is one action the model asked for. Args are kept raw: the model may
// send an id as a string or a number.
type Call struct {
	Tool string                     `json:"tool"`
	Args map[string]json.RawMessage `json:"args"`
}

// readTools run automatically; writeTools only become buttons.
var (
	readTools  = map[string]bool{"search_release": true, "library_has": true, "list_jobs": true, "inbox_list": true}
	writeTools = map[string]bool{"request_download": true, "cancel_job": true, "inbox_accept": true}
)

// ParseReply splits a model reply into its prose and the actions in its
// crate-actions block. Anything wrong with the block (bad JSON, a second
// block, too many actions) is dropped with a note for the user.
func ParseReply(text string) (prose string, calls []Call, notes []string) {
	start := strings.Index(text, fence)
	if start < 0 {
		return strings.TrimSpace(text), nil, nil
	}
	prose = strings.TrimSpace(text[:start])
	body := text[start+len(fence):]
	// The tag line may carry trailing spaces; the JSON starts on the next line.
	if nl := strings.IndexByte(body, '\n'); nl >= 0 {
		body = body[nl+1:]
	} else {
		body = ""
	}
	rest := ""
	if end := strings.Index(body, "```"); end >= 0 {
		rest = body[end+3:]
		body = body[:end]
	}
	if strings.Contains(rest, fence) {
		notes = append(notes, "Ignored a second actions block.")
	}

	var block struct {
		Actions []Call `json:"actions"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(body)), &block); err != nil {
		return prose, nil, append(notes, "Ignored an actions block that wasn't valid JSON.")
	}
	calls = block.Actions
	if len(calls) > maxCalls {
		notes = append(notes, fmt.Sprintf("Ignored %d actions over the limit of %d.", len(calls)-maxCalls, maxCalls))
		calls = calls[:maxCalls]
	}
	return prose, calls, notes
}

// argString reads a string argument, accepting a JSON number too.
func argString(args map[string]json.RawMessage, key string) string {
	raw, ok := args[key]
	if !ok {
		return ""
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return strings.TrimSpace(s)
	}
	var n json.Number
	if err := json.Unmarshal(raw, &n); err == nil {
		return n.String()
	}
	return ""
}

// argID reads a positive integer id, as a number or a string.
func argID(args map[string]json.RawMessage, key string) (int64, bool) {
	n, err := strconv.ParseInt(argString(args, key), 10, 64)
	return n, err == nil && n > 0
}

// shorten keeps model-chosen text in a note short.
func shorten(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}

// fenceFilter passes streamed text through until the actions block starts,
// holding back any tail that might be the start of the fence, so the raw
// JSON never reaches the page.
type fenceFilter struct {
	pending string
	closed  bool
}

// Write takes the next piece of model text and returns what may be shown.
func (f *fenceFilter) Write(s string) string {
	if f.closed {
		return ""
	}
	f.pending += s
	if i := strings.Index(f.pending, fence); i >= 0 {
		out := f.pending[:i]
		f.pending, f.closed = "", true
		return out
	}
	// Hold back the longest suffix that is a prefix of the fence.
	keep := 0
	for n := min(len(fence)-1, len(f.pending)); n > 0; n-- {
		if strings.HasSuffix(f.pending, fence[:n]) {
			keep = n
			break
		}
	}
	out := f.pending[:len(f.pending)-keep]
	f.pending = f.pending[len(f.pending)-keep:]
	return out
}

// Flush returns whatever was held back once the reply is complete.
func (f *fenceFilter) Flush() string {
	out := f.pending
	f.pending = ""
	if f.closed {
		return ""
	}
	return out
}
