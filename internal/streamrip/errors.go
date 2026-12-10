package streamrip

import (
	"fmt"
	"regexp"
	"strings"
)

const (
	// outputTailLines and outputTailChars bound how much of rip's output goes
	// into an error: enough for the end of a rich traceback, not the whole run.
	outputTailLines = 15
	outputTailChars = 1500
	// captureLimit caps how much stdout is buffered while rip runs; only the
	// tail is ever used, and a download can print a lot of progress.
	captureLimit = 64 * 1024
)

// ansiEscape matches CSI sequences (colours, cursor moves) and OSC sequences
// (hyperlinks) that rich emits even when stdout is not a terminal.
var ansiEscape = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]|\x1b\][^\x07\x1b]*(\x07|\x1b\\)`)

// authMarkers are substrings, compared in lower case, that only show up when
// a provider login failed or rip fell back to asking for credentials. With
// stdin closed, the prompt dies with an EOFError right after printing.
var authMarkers = []string{
	"authenticationerror",
	"missingcredentialserror",
	"login_via_arl",
	"invalid arl",
	"invalid credentials",
	"enter your qobuz email",
	"enter your qobuz password",
	"enter your arl",
}

// AuthFailure reports whether rip's output (or an error carrying it) shows a
// dead or missing provider login rather than an ordinary failure.
func AuthFailure(output string) bool {
	lower := strings.ToLower(cleanOutput(output))
	for _, m := range authMarkers {
		if strings.Contains(lower, m) {
			return true
		}
	}
	return false
}

// AuthFailureMessage is the plain message shown to a Telegram user when the
// login for source is dead.
func AuthFailureMessage(source string) string {
	switch strings.ToLower(source) {
	case "deezer":
		return "Deezer login expired (ARL): ask the admin to renew it"
	case "qobuz":
		return "Qobuz login failed (email/password missing or rejected): ask the admin to fix it"
	default:
		return fmt.Sprintf("%s login failed: ask the admin to check its credentials", source)
	}
}

// ripError builds the error for a failed rip run, quoting the tail of both
// stdout and stderr: rip prints its traceback to stdout, so stderr alone is
// often empty. Auth failures are also logged, since they need an admin.
func ripError(action, source string, err error, stdout, stderr string) error {
	tail := outputTail(stdout + "\n" + stderr)
	if AuthFailure(tail) {
		fmt.Printf("[streamrip] %s on %s: %s\n", action, source, AuthFailureMessage(source))
	}
	return fmt.Errorf("%s failed on %s: %w: %s", action, source, err, tail)
}

// outputTail returns the last lines of rip's output, cleaned of escapes and
// box drawing, joined with " | " and capped in length.
func outputTail(s string) string {
	return OutputTail(dropNoise(s), outputTailLines, outputTailChars)
}

// noiseLine matches lines rip prints on every healthy download that say
// nothing about why one failed: urllib3's "Connection pool is full,
// discarding connection: <host>. Connection pool size: 10" warning, which
// rich wraps over several lines.
var noiseLine = regexp.MustCompile(`(?i)connection pool is full|connection pool size: \d+|^connection: [a-z0-9.-]+\.?$`)

// dropNoise removes noiseLine lines from rip's output.
func dropNoise(s string) string {
	var kept []string
	for _, l := range strings.Split(cleanOutput(s), "\n") {
		if !noiseLine.MatchString(strings.TrimSpace(l)) {
			kept = append(kept, l)
		}
	}
	return strings.Join(kept, "\n")
}

// OutputTail returns the last maxLines non-empty lines of a CLI's output,
// cleaned of ANSI escapes and box drawing, joined with " | " and cut to its
// last maxChars bytes (plus a "..." marker when cut).
func OutputTail(s string, maxLines, maxChars int) string {
	var kept []string
	for _, l := range strings.Split(cleanOutput(s), "\n") {
		if l = strings.TrimSpace(l); l != "" {
			kept = append(kept, l)
		}
	}
	if len(kept) > maxLines {
		kept = kept[len(kept)-maxLines:]
	}
	out := strings.Join(kept, " | ")
	if len(out) > maxChars {
		out = "..." + out[len(out)-maxChars:]
		out = strings.ToValidUTF8(out, "")
	}
	return out
}

// problemLine matches the lines of rip's output worth showing a user when a
// download went wrong: logged warnings and errors, and per-track refusals.
var problemLine = regexp.MustCompile(`(?i)\b(error|warning|warn|failed|unable|not available|non-?streamable|skipping|quality)\b`)

// ProblemLines returns the last few warning and error lines of rip's output,
// cleaned, without benign noise (see noiseLine), and joined with " | ", or
// "" if there are none.
func ProblemLines(output string) string {
	var kept []string
	for _, l := range strings.Split(dropNoise(output), "\n") {
		if l = strings.TrimSpace(l); l != "" && problemLine.MatchString(l) {
			kept = append(kept, l)
		}
	}
	return OutputTail(strings.Join(kept, "\n"), 6, 300)
}

// cleanOutput strips ANSI escapes and rich's box-drawing frame from rip's
// output and turns carriage returns (progress redraws) into line breaks.
func cleanOutput(s string) string {
	s = ansiEscape.ReplaceAllString(s, "")
	s = strings.ReplaceAll(s, "\r", "\n")
	return strings.Map(func(r rune) rune {
		// Box Drawing (U+2500-257F) and Block Elements (U+2580-259F).
		if r >= 0x2500 && r <= 0x259F {
			return ' '
		}
		return r
	}, s)
}

// tailBuffer keeps the last captureLimit bytes written to it.
type tailBuffer struct {
	buf []byte
}

// Write appends p, dropping the oldest bytes past captureLimit.
func (t *tailBuffer) Write(p []byte) (int, error) {
	t.buf = append(t.buf, p...)
	if len(t.buf) > captureLimit {
		t.buf = t.buf[len(t.buf)-captureLimit:]
	}
	return len(p), nil
}

// String returns the buffered bytes.
func (t *tailBuffer) String() string {
	return string(t.buf)
}
