package telegram

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"tlmsc/internal/beets"
	"tlmsc/internal/cover"
	"tlmsc/internal/crate"
	"tlmsc/internal/store"
	"tlmsc/internal/streamrip"
)

type Handlers struct {
	bot         *Bot
	crate       *crate.Service
	stagingPath string
	debug       bool

	// jobMsgs maps a crate job to the status message tracking it, for jobs
	// requested from Telegram. Jobs requested elsewhere have no entry and are
	// not reported here.
	jobsMu           sync.Mutex
	jobMsgs          map[int64]jobMessage
	lastProgressEdit map[int64]time.Time
}

// jobMessage is where a job's status message lives. The topic has to travel
// with the job: the worker reports progress from another goroutine, long
// after the update that started it is gone, and without the thread id its
// edits would be aimed at the wrong place.
type jobMessage struct {
	Target    Target
	MessageID int
}

func NewHandlers(bot *Bot, svc *crate.Service, stagingPath string, debug bool) *Handlers {
	h := &Handlers{
		bot:              bot,
		crate:            svc,
		stagingPath:      stagingPath,
		debug:            debug,
		jobMsgs:          make(map[int64]jobMessage),
		lastProgressEdit: make(map[int64]time.Time),
	}
	svc.Subscribe(h.OnJob)
	return h
}

// escapeMarkdownV2 escapes special characters for Telegram MarkdownV2 format
func escapeMarkdownV2(text string) string {
	// Characters that need escaping in MarkdownV2:
	// _ * [ ] ( ) ~ ` > # + - = | { } . !
	specialChars := []string{"_", "*", "[", "]", "(", ")", "~", "`", ">", "#", "+", "-", "=", "|", "{", "}", ".", "!"}
	result := text
	for _, char := range specialChars {
		result = strings.ReplaceAll(result, char, "\\"+char)
	}
	return result
}

// sourceEmoji returns a colored emoji for the given music source
func sourceEmoji(source string) string {
	switch source {
	case "qobuz":
		return "🟣"
	case "deezer":
		return "🟢"
	default:
		return "⚪"
	}
}

// buildCarouselKeyboard builds an inline keyboard for carousel navigation
func buildCarouselKeyboard(currentIndex int, totalCount int, albumID string, source string) tgbotapi.InlineKeyboardMarkup {
	var navButtons []tgbotapi.InlineKeyboardButton

	// Previous button
	if currentIndex > 0 {
		navButtons = append(navButtons, tgbotapi.NewInlineKeyboardButtonData("◀ Prev", "carousel_prev"))
	} else {
		navButtons = append(navButtons, tgbotapi.NewInlineKeyboardButtonData("  •  ", "_disabled"))
	}

	// Download button
	navButtons = append(navButtons, tgbotapi.NewInlineKeyboardButtonData(
		"⬇ Download",
		fmt.Sprintf("download_%s_%s", albumID, source),
	))

	// Next button
	if currentIndex < totalCount-1 {
		navButtons = append(navButtons, tgbotapi.NewInlineKeyboardButtonData("Next ▶", "carousel_next"))
	} else {
		navButtons = append(navButtons, tgbotapi.NewInlineKeyboardButtonData("  •  ", "_disabled"))
	}

	// Counter row
	counterBtn := tgbotapi.NewInlineKeyboardButtonData(
		fmt.Sprintf("Album %d of %d", currentIndex+1, totalCount),
		"_page_info",
	)

	return tgbotapi.NewInlineKeyboardMarkup(navButtons, []tgbotapi.InlineKeyboardButton{counterBtn})
}

// buildCarouselCaption builds the MarkdownV2 caption for a carousel album
func buildCarouselCaption(result *albumResult) string {
	var yearStr string
	if result.Album.Year > 0 {
		yearStr = fmt.Sprintf(" \\(%d\\)", result.Album.Year)
	}
	var libraryStr string
	if result.InLibrary {
		libraryStr = "\n📚 Already in the library"
		if result.EditionMatch {
			libraryStr += " \\(another edition\\)"
		}
	}
	return fmt.Sprintf("*%s* \\- %s%s\n%s %s%s",
		escapeMarkdownV2(result.Album.Artist),
		escapeMarkdownV2(result.Album.Title),
		yearStr,
		sourceEmoji(result.Source),
		escapeMarkdownV2(strings.ToUpper(result.Source[:1])+result.Source[1:]),
		libraryStr,
	)
}

// sendCarouselItem sends the current carousel album as a photo message
// Returns the sent message so the caller can track its ID
func (h *Handlers) sendCarouselItem(t Target, state *searchState) (tgbotapi.Message, error) {
	result := &state.Albums[state.Index]

	// Fetch cover URL if not cached
	if result.Album.CoverURL == "" {
		result.Album.CoverURL = cover.FetchCoverURL(result.Album.ID, result.Source, result.Album.Artist, result.Album.Title)
	}

	markup := buildCarouselKeyboard(state.Index, len(state.Albums), result.Album.ID, result.Source)
	caption := buildCarouselCaption(result)

	// Send as photo if cover URL available, otherwise text
	if result.Album.CoverURL != "" {
		return h.bot.SendPhoto(t, result.Album.CoverURL, caption, markup)
	}

	// Fallback: text-only message
	return h.bot.SendText(t, caption, &markup)
}

// editCarouselItem edits the current carousel message in-place with a new photo
func (h *Handlers) editCarouselItem(chatID int64, messageID int, state *searchState) error {
	result := &state.Albums[state.Index]

	// Fetch cover URL if not cached
	if result.Album.CoverURL == "" {
		result.Album.CoverURL = cover.FetchCoverURL(result.Album.ID, result.Source, result.Album.Artist, result.Album.Title)
	}

	// Can only edit media if we have a photo URL
	if result.Album.CoverURL == "" {
		return fmt.Errorf("no cover URL for edit")
	}

	markup := buildCarouselKeyboard(state.Index, len(state.Albums), result.Album.ID, result.Source)
	caption := buildCarouselCaption(result)

	return h.bot.EditMessageMedia(chatID, messageID, result.Album.CoverURL, caption, markup)
}

// buildListKeyboard builds an inline keyboard for the paginated album list
// Each album button uses jump_{globalIndex} callback data
func buildListKeyboard(albums []albumResult, currentPage int) tgbotapi.InlineKeyboardMarkup {
	totalResults := len(albums)
	totalPages := (totalResults + resultsPerPage - 1) / resultsPerPage

	startIdx := currentPage * resultsPerPage
	endIdx := startIdx + resultsPerPage
	if endIdx > totalResults {
		endIdx = totalResults
	}

	var rows [][]tgbotapi.InlineKeyboardButton
	for i, result := range albums[startIdx:endIdx] {
		globalIdx := startIdx + i
		label := fmt.Sprintf("%s %d. %s - %s (%d)", sourceEmoji(result.Source), globalIdx+1, result.Album.Artist, result.Album.Title, result.Album.Year)
		// Telegram button labels have a 64-byte limit for callback data, truncate label if needed
		if len(label) > 60 {
			label = label[:57] + "..."
		}
		button := tgbotapi.NewInlineKeyboardButtonData(
			label,
			fmt.Sprintf("jump_%d", globalIdx),
		)
		rows = append(rows, []tgbotapi.InlineKeyboardButton{button})
	}

	// Navigation row
	var navButtons []tgbotapi.InlineKeyboardButton

	if currentPage > 0 {
		navButtons = append(navButtons, tgbotapi.NewInlineKeyboardButtonData("◀ Prev", "list_prev"))
	} else {
		navButtons = append(navButtons, tgbotapi.NewInlineKeyboardButtonData("  •  ", "_disabled"))
	}

	navButtons = append(navButtons, tgbotapi.NewInlineKeyboardButtonData(
		fmt.Sprintf("Page %d/%d", currentPage+1, totalPages),
		"_page_info",
	))

	if currentPage < totalPages-1 {
		navButtons = append(navButtons, tgbotapi.NewInlineKeyboardButtonData("Next ▶", "list_next"))
	} else {
		navButtons = append(navButtons, tgbotapi.NewInlineKeyboardButtonData("  •  ", "_disabled"))
	}

	rows = append(rows, navButtons)
	return tgbotapi.NewInlineKeyboardMarkup(rows...)
}

// listText returns the header text for the album list
func listText(totalAlbums int, currentPage int) string {
	totalPages := (totalAlbums + resultsPerPage - 1) / resultsPerPage
	return fmt.Sprintf("Found %d albums\\. Page %d/%d:\n_Tap an album to preview its cover_", totalAlbums, currentPage+1, totalPages)
}

// sendAlbumList sends or edits the paginated album list message
func (h *Handlers) sendAlbumList(t Target, state *searchState) (tgbotapi.Message, error) {
	markup := buildListKeyboard(state.Albums, state.Page)
	text := listText(len(state.Albums), state.Page)

	return h.bot.SendText(t, text, &markup)
}

// updateAlbumList edits the existing album list message with a new page
func (h *Handlers) updateAlbumList(chatID int64, state *searchState) {
	markup := buildListKeyboard(state.Albums, state.Page)
	text := listText(len(state.Albums), state.Page)
	h.bot.EditMessageTextWithMarkup(chatID, state.ListMessageID, text, markup)
}

// Pagination constants
const resultsPerPage = 10

// HandleStart sends a welcome message
func (h *Handlers) HandleStart(update *Update) error {
	welcomeMsg := `Welcome to *TLMSC*\! 🎵

I can help you search for albums and download them to your library\.

Available commands:
• /search \<query\> \- Search for albums
• /queue \- Show download queue status
• /import \- Import staged albums to beets library

Example: /search rumours fleetwood mac`

	_, err := h.bot.SendText(update.Target, welcomeMsg, nil)
	return err
}

// HandleHelp sends help information and available commands
func (h *Handlers) HandleHelp(update *Update) error {
	helpMsg := `*TLMSC* \- Album Search & Download Bot 🎵

*Commands:*
• /search \<query\> \- Search for albums on Qobuz and Deezer
• /queue \- Show current download queue status
• /import \- Import staged albums to beets library
• /help \- Show this help message

*How it works:*
1\. Search for an album with /search
2\. Browse results and tap to preview cover art
3\. Hit Download to queue the album
4\. Albums are automatically imported after download
_Use /import for manual imports if needed_

Example: /search rumours fleetwood mac`

	_, err := h.bot.SendText(update.Target, helpMsg, nil)
	return err
}

// HandleSearch searches for albums on streamrip sources
func (h *Handlers) HandleSearch(update *Update) error {
	t := update.Target
	query := strings.TrimSpace(update.Message.CommandArguments())
	if query == "" {
		_, err := h.bot.SendText(t, "Please provide a search query\\. Example: /search rumours fleetwood mac", nil)
		return err
	}

	// Show typing indicator while searching
	h.bot.SendChatAction(t, tgbotapi.ChatTyping)

	// Search on all sources, through the same tool layer as the API
	result := h.crate.Search(query)

	var allAlbums []albumResult
	for _, c := range result.Candidates {
		allAlbums = append(allAlbums, albumResult{
			Album: streamrip.Album{
				ID:         c.AlbumID,
				Title:      c.Title,
				Artist:     c.Artist,
				Year:       c.Year,
				Source:     c.Source,
				CoverURL:   c.CoverURL,
				TrackCount: c.TrackCount,
			},
			Source:       c.Source,
			InLibrary:    c.InLibrary,
			EditionMatch: c.EditionMatch,
		})
	}

	var authNotes []string
	for _, w := range result.Warnings {
		authNotes = append(authNotes, "⚠️ "+escapeMarkdownV2(w))
	}

	// A dead provider login is the admin's to fix: say so plainly instead of
	// letting it pass for an empty result.
	if len(authNotes) > 0 {
		h.bot.SendText(t, strings.Join(authNotes, "\n"), nil)
	}

	// If no results found
	if len(allAlbums) == 0 {
		h.bot.SendText(t, "No albums found\\. Try a different query\\.", nil)
		return nil
	}

	// Store search results
	state := &searchState{
		Albums: allAlbums,
		Index:  0,
		Page:   0,
	}
	setSearchState(t, state)

	// Send album list
	listMsg, err := h.sendAlbumList(t, state)
	if err != nil {
		return err
	}
	state.ListMessageID = listMsg.MessageID

	// Send first carousel item below the list
	carouselMsg, err := h.sendCarouselItem(t, state)
	if err != nil {
		return err
	}
	state.MessageID = carouselMsg.MessageID

	return nil
}

// HandleQueue shows the jobs in progress and waiting, from every client
func (h *Handlers) HandleQueue(update *Update) error {
	jobs, err := h.crate.Jobs(100)
	if err != nil {
		h.bot.SendText(update.Target, "❌ Failed to read the queue", nil)
		return err
	}

	var running, waiting []string
	for _, j := range jobs {
		line := fmt.Sprintf("%s \\- %s", escapeMarkdownV2(j.Artist), escapeMarkdownV2(j.Title))
		switch j.Status {
		case store.StatusDownloading:
			running = append(running, fmt.Sprintf("⏳ %s \\(%d%%\\)", line, j.Percent))
		case store.StatusImporting:
			running = append(running, "📦 "+line+" \\(importing\\)")
		case store.StatusQueued:
			// Newest first from the store; show the queue in the order it runs.
			waiting = append([]string{"• " + line}, waiting...)
		}
	}

	if len(running) == 0 && len(waiting) == 0 {
		_, err := h.bot.SendText(update.Target, "No active downloads\\. Use /search to find albums\\.", nil)
		return err
	}

	msg := ""
	if len(running) > 0 {
		msg += "*Currently downloading:*\n" + strings.Join(running, "\n")
	}
	if len(waiting) > 0 {
		if msg != "" {
			msg += "\n\n"
		}
		msg += "*Queued:*\n" + strings.Join(waiting, "\n")
	}
	_, err = h.bot.SendText(update.Target, msg, nil)
	return err
}

// HandleImport runs beet import on the staging directory and cleans up after
func (h *Handlers) HandleImport(update *Update) error {
	t := update.Target
	chatID := t.ChatID

	// Check if there's anything to import
	entries, err := os.ReadDir(h.stagingPath)
	if err != nil {
		h.bot.SendText(t, "❌ Failed to read staging directory", nil)
		return err
	}

	// Filter to directories only (album folders)
	var dirs []os.DirEntry
	for _, e := range entries {
		if e.IsDir() {
			dirs = append(dirs, e)
		}
	}

	if len(dirs) == 0 {
		h.bot.SendText(t, "No albums in staging to import\\.", nil)
		return nil
	}

	// Send importing message
	sentMsg, err := h.bot.SendText(t, fmt.Sprintf("⏳ Importing %d album\\(s\\) to beets\\.\\.\\.", len(dirs)), nil)
	if err != nil {
		return err
	}

	// Show uploading indicator while importing
	h.bot.SendChatAction(t, tgbotapi.ChatUploadDocument)

	// Run beet import -q with asis fallback so weak matches are imported with original tags
	cmd := exec.Command("beet", "import", "-q", "--quiet-fallback=asis", h.stagingPath)
	output, err := cmd.CombinedOutput()
	if err != nil {
		errText := fmt.Sprintf("❌ *Import failed*\n\n```\n%s\n```", escapeMarkdownV2(string(output)))
		h.bot.EditMessageText(chatID, sentMsg.MessageID, errText)
		return err
	}

	if h.debug {
		fmt.Printf("[import] beet import output: %s\n", string(output))
	}

	// Let Navidrome know; a refusal is logged and otherwise ignored.
	h.crate.Rescan()

	// Clean up album directories from staging
	// Only remove dirs where beets has moved the music files out (move: yes in beets config)
	cleaned := 0
	skipped := 0
	for _, d := range dirs {
		dirPath := filepath.Join(h.stagingPath, d.Name())
		if beets.HasMusicFiles(dirPath) {
			skipped++
			if h.debug {
				fmt.Printf("[import] Skipping cleanup of %s: still contains music files\n", dirPath)
			}
			continue
		}
		if err := os.RemoveAll(dirPath); err != nil {
			if h.debug {
				fmt.Printf("[import] Failed to remove %s: %v\n", dirPath, err)
			}
			skipped++
			continue
		}
		cleaned++
	}

	var resultText string
	if skipped > 0 {
		resultText = fmt.Sprintf("⚠️ *Import done*\n\nCleaned up %d album\\(s\\), %d still in staging \\(check manually\\)", cleaned, skipped)
	} else {
		resultText = fmt.Sprintf("✅ *Import complete*\n\nImported and cleaned up %d album\\(s\\)", cleaned)
	}
	h.bot.EditMessageText(chatID, sentMsg.MessageID, resultText)
	return nil
}

// HandleCallback handles inline button presses
func (h *Handlers) HandleCallback(update *Update) error {
	callbackID := update.CallbackQuery.ID
	data := update.CallbackQuery.Data
	t := update.Target
	chatID := t.ChatID
	messageID := update.CallbackQuery.Message.MessageID

	// Get the search state for this topic
	state, ok := getSearchState(t)
	if !ok {
		h.bot.AnswerCallbackQuery(callbackID, "Session expired, please search again", true)
		return nil
	}

	// Handle list pagination
	if data == "list_next" {
		totalPages := (len(state.Albums) + resultsPerPage - 1) / resultsPerPage
		if state.Page < totalPages-1 {
			state.Page++
			h.updateAlbumList(chatID, state)
		}
		h.bot.AnswerCallbackQuery(callbackID, "", false)
		return nil
	}

	if data == "list_prev" {
		if state.Page > 0 {
			state.Page--
			h.updateAlbumList(chatID, state)
		}
		h.bot.AnswerCallbackQuery(callbackID, "", false)
		return nil
	}

	// Handle jump to album from list
	if strings.HasPrefix(data, "jump_") {
		idxStr := strings.TrimPrefix(data, "jump_")
		idx, err := strconv.Atoi(idxStr)
		if err != nil || idx < 0 || idx >= len(state.Albums) {
			h.bot.AnswerCallbackQuery(callbackID, "Invalid album", true)
			return nil
		}
		state.Index = idx
		// Delete old carousel message and send new one
		if state.MessageID != 0 {
			h.bot.DeleteMessage(chatID, state.MessageID)
		}
		newMsg, err := h.sendCarouselItem(t, state)
		if err != nil {
			return err
		}
		state.MessageID = newMsg.MessageID
		h.bot.AnswerCallbackQuery(callbackID, "", false)
		return nil
	}

	// Handle carousel navigation
	if data == "carousel_next" {
		if state.Index < len(state.Albums)-1 {
			state.Index++
			if err := h.editCarouselItem(chatID, messageID, state); err != nil {
				// Fallback to delete+send if edit fails
				h.bot.DeleteMessage(chatID, messageID)
				newMsg, err := h.sendCarouselItem(t, state)
				if err != nil {
					return err
				}
				state.MessageID = newMsg.MessageID
			}
		}
		h.bot.AnswerCallbackQuery(callbackID, "", false)
		return nil
	}

	if data == "carousel_prev" {
		if state.Index > 0 {
			state.Index--
			if err := h.editCarouselItem(chatID, messageID, state); err != nil {
				h.bot.DeleteMessage(chatID, messageID)
				newMsg, err := h.sendCarouselItem(t, state)
				if err != nil {
					return err
				}
				state.MessageID = newMsg.MessageID
			}
		}
		h.bot.AnswerCallbackQuery(callbackID, "", false)
		return nil
	}

	// Ignore disabled or info buttons
	if strings.HasPrefix(data, "_") {
		h.bot.AnswerCallbackQuery(callbackID, "", false)
		return nil
	}

	// Handle download button: format is "download_<albumID>_<source>"
	if !strings.HasPrefix(data, "download_") {
		h.bot.AnswerCallbackQuery(callbackID, "Unknown action", false)
		return nil
	}

	// Parse callback data: split on last underscore to separate source
	parts := strings.Split(data, "_")
	if len(parts) < 3 {
		h.bot.AnswerCallbackQuery(callbackID, "Invalid selection", true)
		return nil
	}

	// Album ID is everything between "download_" and the last "_"
	source := parts[len(parts)-1]
	albumID := strings.Join(parts[1:len(parts)-1], "_")

	// Find the album in search results
	var selectedAlbum *albumResult
	for i := range state.Albums {
		if state.Albums[i].Album.ID == albumID && state.Albums[i].Source == source {
			selectedAlbum = &state.Albums[i]
			break
		}
	}

	if selectedAlbum == nil {
		h.bot.AnswerCallbackQuery(callbackID, "Album not found", true)
		return nil
	}

	album := selectedAlbum.Album

	// Send the status message BEFORE requesting, so its id is known by the
	// time the worker reports on the job.
	h.bot.DeleteMessage(chatID, messageID)
	escapedArtist := escapeMarkdownV2(album.Artist)
	escapedTitle := escapeMarkdownV2(album.Title)
	downloadingText := fmt.Sprintf("*%s \\- %s*\n\n⏳ Queued for download", escapedArtist, escapedTitle)
	sentMsg, err := h.bot.SendText(t, downloadingText, nil)
	if err != nil {
		h.bot.AnswerCallbackQuery(callbackID, "Download queued", false)
		return err
	}

	// Holding jobsMu across Request makes OnJob wait until the job is mapped
	// to its message. Request never blocks on the worker, so this cannot
	// deadlock.
	h.jobsMu.Lock()
	job, err := h.crate.Request(source, albumID)
	if err == nil {
		h.jobMsgs[job.ID] = jobMessage{Target: t, MessageID: sentMsg.MessageID}
	}
	h.jobsMu.Unlock()
	if err != nil {
		h.bot.EditMessageText(chatID, sentMsg.MessageID, fmt.Sprintf("*%s \\- %s*\n\n❌ %s", escapedArtist, escapedTitle, escapeMarkdownV2(err.Error())))
		h.bot.AnswerCallbackQuery(callbackID, "Could not queue the download", true)
		return err
	}
	if job.Status != store.StatusQueued {
		// Already in progress from an earlier request; show where it is now.
		h.OnJob(*job)
	}

	h.bot.AnswerCallbackQuery(callbackID, "Download queued", false)
	return nil
}

// albumResult stores album info with its source
type albumResult struct {
	Album     streamrip.Album
	Source    string
	InLibrary bool
	// EditionMatch is set when the library has another edition.
	EditionMatch bool
}

// searchState stores carousel state for search results
type searchState struct {
	Albums        []albumResult
	Index         int
	Page          int
	MessageID     int // carousel photo message
	ListMessageID int // album list text message
}

// searchResults holds the live carousel per destination.
//
// Keyed by Target, not by chat: in a supergroup every topic shares one chat id,
// so keying by chat would make a search in one topic overwrite the carousel in
// another — and the buttons of the clobbered one would then drive the wrong
// album list.
//
// The mutex is not paranoia: handlers run on the polling goroutine, but a
// cleanup or a future worker callback would not, and this map has no other
// guard.
var (
	searchMu      sync.Mutex
	searchResults = make(map[Target]*searchState)
)

func setSearchState(t Target, st *searchState) {
	searchMu.Lock()
	defer searchMu.Unlock()
	searchResults[t] = st
}

func getSearchState(t Target) (*searchState, bool) {
	searchMu.Lock()
	defer searchMu.Unlock()
	st, ok := searchResults[t]
	return st, ok
}

// OnJob edits a job's Telegram status message to match its new state. It
// is subscribed to the crate service, so it runs on the worker goroutine.
// Intermediate progress is throttled to one edit per 3 seconds.
func (h *Handlers) OnJob(job store.Job) {
	h.jobsMu.Lock()
	ref, ok := h.jobMsgs[job.ID]
	if !ok {
		h.jobsMu.Unlock()
		return
	}
	if job.Status == store.StatusDownloading && job.Percent > 0 {
		now := time.Now()
		if last, seen := h.lastProgressEdit[job.ID]; seen && now.Sub(last) < 3*time.Second {
			h.jobsMu.Unlock()
			return
		}
		h.lastProgressEdit[job.ID] = now
	}
	if !job.Active() {
		delete(h.jobMsgs, job.ID)
		delete(h.lastProgressEdit, job.ID)
	}
	h.jobsMu.Unlock()

	if job.Status == store.StatusImporting {
		h.bot.SendChatAction(ref.Target, tgbotapi.ChatUploadDocument)
	}

	if err := h.bot.EditMessageText(ref.Target.ChatID, ref.MessageID, jobStatusText(job)); err != nil {
		if h.debug {
			fmt.Printf("[handlers] Failed to update message: %v\n", err)
		}
	}
}

// jobStatusText renders a job's status message in MarkdownV2.
func jobStatusText(job store.Job) string {
	var status string
	switch job.Status {
	case store.StatusQueued:
		status = "⏳ Queued for download"
	case store.StatusDownloading:
		status = "⏳ Downloading\\.\\.\\."
		if job.Percent > 0 {
			status += fmt.Sprintf(" %d%%", job.Percent)
		}
	case store.StatusImporting:
		status = "✅ Downloaded\n⏳ Importing to library\\.\\.\\."
	case store.StatusDone:
		status = "✅ Imported to library"
		if job.Reason != "" {
			status = "✅ " + escapeMarkdownV2(job.Reason)
		}
	case store.StatusFailed:
		status = "❌ " + escapeMarkdownV2(job.Reason)
		if job.Reason == "" {
			status = "❌ Download failed"
		}
		if strings.HasPrefix(job.Reason, "Downloaded, but the import failed") {
			status += "\n\nUse /import to retry\\."
		}
	case store.StatusCanceled:
		status = "🚫 Canceled"
	default:
		status = escapeMarkdownV2(job.Status)
	}
	return fmt.Sprintf("*%s \\- %s*\n\n%s", escapeMarkdownV2(job.Artist), escapeMarkdownV2(job.Title), status)
}
