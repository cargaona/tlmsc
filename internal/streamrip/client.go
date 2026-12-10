package streamrip

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

type Client struct {
	Debug bool
}

func NewClient(debug bool) *Client {
	return &Client{Debug: debug}
}

// Search searches for albums on the given source
func (c *Client) Search(query string, source string) ([]Album, error) {
	// Create a temporary JSON file for output
	tmpFile, err := os.CreateTemp("", "rip-search-*.json")
	if err != nil {
		return nil, fmt.Errorf("failed to create temp file: %w", err)
	}
	tmpPath := tmpFile.Name()
	tmpFile.Close()
	defer os.Remove(tmpPath)

	// Run: rip search <source> album <query> -o <tmpfile>
	cmd := exec.Command("rip", "search", source, "album", query, "-o", tmpPath)

	// Capture stdout as well as stderr: rip prints its rich traceback (an
	// expired Deezer ARL ends in AuthenticationError) and its credential
	// prompts to stdout, so stderr alone left the error message empty.
	var stdout, stderr tailBuffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	// No stdin: a credentials prompt must fail with EOF, never wait forever.
	cmd.Stdin = nil

	if err := cmd.Run(); err != nil {
		return nil, ripError("search", source, err, stdout.String(), stderr.String())
	}

	// Read the JSON output file
	data, err := os.ReadFile(tmpPath)
	if err != nil {
		return nil, fmt.Errorf("failed to read search results: %w", err)
	}

	// Parse JSON output
	return ParseSearchJSON(data)
}

// Download downloads an album by ID from the given source. Progress is sent
// to progressCh. It returns rip's warning and error lines (see ProblemLines)
// whether or not rip failed: rip exits 0 when every track was refused.
func (c *Client) Download(albumID, source string, progressCh chan<- Progress) (string, error) {
	// Use: rip id <source> album <albumID>
	cmd := exec.Command("rip", "id", source, "album", albumID)

	// Keep stdout for the error message: rip prints tracebacks and credential
	// prompts there. No stdin, so a prompt fails with EOF instead of hanging.
	var stdout, stderrTail tailBuffer
	cmd.Stdout = &stdout
	cmd.Stdin = nil

	// Pipe stderr (streamrip writes progress to stderr, not stdout)
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return "", fmt.Errorf("failed to create stderr pipe: %w", err)
	}

	if err := cmd.Start(); err != nil {
		return "", fmt.Errorf("download failed to start: %w", err)
	}

	// Read stderr to the end whatever happens, then Wait: returning before
	// rip exits would let the caller look for audio while rip is still
	// writing it. Lines end in \n or in \r (rich redraws progress with \r).
	scanner := bufio.NewScanner(stderr)
	scanner.Buffer(make([]byte, 0, 64*1024), maxLineLength)
	scanner.Split(scanLinesOrReturns)
	for scanner.Scan() {
		line := scanner.Text()
		if line == "" {
			continue
		}
		stderrTail.Write([]byte(line + "\n"))
		if c.Debug {
			fmt.Printf("[streamrip] %s\n", line)
		}

		if progress, err := ParseDownloadProgress(line); err == nil && progress != nil {
			progressCh <- *progress
		}
	}
	scanErr := scanner.Err()
	if scanErr != nil {
		// Keep draining, or rip blocks on a full pipe and never exits.
		fmt.Printf("[streamrip] reading rip's stderr: %v (still waiting for rip to exit)\n", scanErr)
		io.Copy(&stderrTail, stderr)
	}

	waitErr := cmd.Wait()
	problems := ProblemLines(stdout.String() + "\n" + stderrTail.String())
	if waitErr != nil {
		return problems, ripError("download", source, waitErr, stdout.String(), stderrTail.String())
	}

	// Send explicit completion status
	progressCh <- Progress{
		Status:  "completed",
		Percent: 100,
	}

	return problems, nil
}

// maxLineLength is the longest stderr line Download parses; a longer one
// is kept in the output tail but not parsed for progress.
const maxLineLength = 1024 * 1024

// scanLinesOrReturns is bufio.ScanLines that also ends a line at a bare
// \r, so each progress redraw is its own line.
func scanLinesOrReturns(data []byte, atEOF bool) (advance int, token []byte, err error) {
	if atEOF && len(data) == 0 {
		return 0, nil, nil
	}
	if i := bytes.IndexAny(data, "\r\n"); i >= 0 {
		return i + 1, data[:i], nil
	}
	if atEOF {
		return len(data), data, nil
	}
	return 0, nil, nil
}

// CheckStreamripInstalled checks if streamrip is installed
func (c *Client) CheckStreamripInstalled() bool {
	cmd := exec.Command("rip", "--version")
	return cmd.Run() == nil
}

// GetStagingFolder returns the folder path for a downloaded album
func GetStagingFolder(stagingPath string, albumTitle string) string {
	// Sanitize album title for folder name
	sanitized := strings.Map(func(r rune) rune {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == ' ' || r == '-' || r == '_' {
			return r
		}
		return '_'
	}, albumTitle)

	return filepath.Join(stagingPath, strings.TrimSpace(sanitized))
}
