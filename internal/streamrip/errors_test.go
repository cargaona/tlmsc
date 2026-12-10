package streamrip

import (
	"errors"
	"strings"
	"testing"
)

// deezerAuthTraceback is the shape of what rip prints to stdout when the
// Deezer ARL has expired: a rich-boxed traceback ending in AuthenticationError.
const deezerAuthTraceback = "\x1b[31m╭─────────────────── \x1b[1mTraceback (most recent call last)\x1b[0m\x1b[31m ───────────────────╮\x1b[0m\n" +
	"\x1b[31m│\x1b[0m /usr/lib/python3.11/site-packages/streamrip/client/deezer.py:51 in login \x1b[31m│\x1b[0m\n" +
	"\x1b[31m│\x1b[0m ❱ 51 │   │   success = self.client.login_via_arl(arl)                \x1b[31m│\x1b[0m\n" +
	"\x1b[31m│\x1b[0m   52 │   │   if not success:                                         \x1b[31m│\x1b[0m\n" +
	"\x1b[31m│\x1b[0m ❱ 53 │   │   │   raise AuthenticationError                           \x1b[31m│\x1b[0m\n" +
	"\x1b[31m╰──────────────────────────────────────────────────────────────────────╯\x1b[0m\n" +
	"\x1b[1;91mAuthenticationError\x1b[0m\n"

// qobuzEmailPrompt is what rip prints when Qobuz has no credentials and stdin
// is closed: the prompt, then EOFError.
const qobuzEmailPrompt = "Enter your Qobuz email: Traceback (most recent call last):\n" +
	"  File \"/usr/bin/rip\", line 8, in <module>\n" +
	"EOFError\n"

// normalFailure is an ordinary failure with nothing to do with logins.
const normalFailure = "Traceback (most recent call last):\n" +
	"  File \"/usr/lib/python3.11/site-packages/aiohttp/connector.py\", line 1, in connect\n" +
	"aiohttp.client_exceptions.ClientConnectorError: Cannot connect to host api.deezer.com:443\n"

func TestAuthFailure(t *testing.T) {
	cases := []struct {
		name   string
		output string
		want   bool
	}{
		{"deezer auth traceback", deezerAuthTraceback, true},
		{"qobuz email prompt", qobuzEmailPrompt, true},
		{"deezer arl prompt", "Invalid arl, try again.\nEnter your \x1b[1mARL\x1b[0m: ", true},
		{"normal failure", normalFailure, false},
		{"empty", "", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := AuthFailure(c.output); got != c.want {
				t.Errorf("AuthFailure() = %v, want %v", got, c.want)
			}
		})
	}
}

func TestRipErrorQuotesStdout(t *testing.T) {
	exit := errors.New("exit status 1")

	err := ripError("search", "deezer", exit, deezerAuthTraceback, "")
	msg := err.Error()
	if !errors.Is(err, exit) {
		t.Errorf("error does not wrap the exit error: %v", err)
	}
	if !strings.Contains(msg, "AuthenticationError") {
		t.Errorf("stdout traceback missing from error: %q", msg)
	}
	if strings.ContainsAny(msg, "\x1b╭╰│─") {
		t.Errorf("ANSI escapes or box drawing left in error: %q", msg)
	}
	if !AuthFailure(msg) {
		t.Errorf("auth failure not recognised from the error text: %q", msg)
	}

	err = ripError("download", "deezer", exit, "", normalFailure)
	if !strings.Contains(err.Error(), "ClientConnectorError") {
		t.Errorf("stderr missing from error: %q", err.Error())
	}
	if AuthFailure(err.Error()) {
		t.Errorf("normal failure flagged as auth failure: %q", err.Error())
	}
}

func TestOutputTailIsBounded(t *testing.T) {
	var b strings.Builder
	for i := 0; i < 200; i++ {
		b.WriteString(strings.Repeat("x", 50))
		b.WriteString("\n")
	}
	b.WriteString("the last line")

	tail := outputTail(b.String())
	if len(tail) > outputTailChars+3 {
		t.Errorf("tail is %d chars, want at most %d", len(tail), outputTailChars+3)
	}
	if n := strings.Count(tail, " | ") + 1; n > outputTailLines {
		t.Errorf("tail has %d lines, want at most %d", n, outputTailLines)
	}
	if !strings.HasSuffix(tail, "the last line") {
		t.Errorf("tail lost the last line: %q", tail)
	}
}

func TestAuthFailureMessageNamesSource(t *testing.T) {
	if m := AuthFailureMessage("deezer"); !strings.Contains(m, "Deezer") || !strings.Contains(m, "ARL") {
		t.Errorf("deezer message = %q", m)
	}
	if m := AuthFailureMessage("qobuz"); !strings.Contains(m, "Qobuz") {
		t.Errorf("qobuz message = %q", m)
	}
}

func TestTailBufferKeepsTail(t *testing.T) {
	var tb tailBuffer
	tb.Write([]byte(strings.Repeat("a", captureLimit)))
	tb.Write([]byte("end"))
	if len(tb.String()) != captureLimit || !strings.HasSuffix(tb.String(), "end") {
		t.Errorf("tailBuffer kept %d bytes, suffix %q", len(tb.String()), tb.String()[len(tb.String())-3:])
	}
}

func TestProblemLines(t *testing.T) {
	out := "\x1b[2K\r[12:00:01] INFO     Downloading album\n" +
		"[12:00:02] WARNING  Track 123 not available for stream on deezer\n" +
		"Downloading ━━━━━━━━ 100%\n" +
		"[12:00:03] ERROR    Error downloading track: quality not allowed\n"
	got := ProblemLines(out)
	want := "[12:00:02] WARNING  Track 123 not available for stream on deezer | [12:00:03] ERROR    Error downloading track: quality not allowed"
	if got != want {
		t.Errorf("ProblemLines = %q, want %q", got, want)
	}
	if got := ProblemLines("INFO all good\n"); got != "" {
		t.Errorf("ProblemLines(clean run) = %q", got)
	}
}

// urllib3's pool warning shows up on every healthy Deezer download, wrapped
// by rich; it must not pass for the reason a download failed.
func TestNoiseIsDropped(t *testing.T) {
	out := "[21:50:01] WARNING  Connection pool is full, discarding            connectionpool.py:333\n" +
		"                    connection: e-cdns-proxy-1.dzcdn.net.\n" +
		"                    Connection pool size: 10\n" +
		"[21:50:02] WARNING  Connection pool is full, discarding connection: e-cdns-proxy-1.dzcdn.net. Connection pool size: 10\n"
	if got := ProblemLines(out); got != "" {
		t.Errorf("ProblemLines = %q, want nothing", got)
	}
	if got := outputTail(out); got != "" {
		t.Errorf("outputTail = %q, want nothing", got)
	}
	real := out + "[21:50:03] ERROR    Track 4 not available for stream on deezer\n"
	if got := ProblemLines(real); !strings.Contains(got, "Track 4 not available") || strings.Contains(got, "pool") {
		t.Errorf("ProblemLines = %q", got)
	}
}
