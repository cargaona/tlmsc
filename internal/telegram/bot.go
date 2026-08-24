package telegram

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
)

type Bot struct {
	api          *tgbotapi.BotAPI
	handlers     map[string]CommandHandler
	callbackHdlr CallbackHandler
	debug        bool
	allowedUsers map[int64]struct{}
}

type CommandHandler func(*Update) error
type CallbackHandler func(*Update) error

// NewBot builds the bot. allowedIDs is a comma-separated list of Telegram user
// ids; it may not be empty — see main.go for why that is a hard error.
func NewBot(token string, allowedIDs string, debug bool) (*Bot, error) {
	api, err := tgbotapi.NewBotAPI(token)
	if err != nil {
		return nil, fmt.Errorf("failed to create bot: %w", err)
	}
	api.Debug = debug

	allowed := make(map[int64]struct{})
	if err := parseUserIDs(allowedIDs, allowed); err != nil {
		return nil, fmt.Errorf("TELEGRAM_ALLOWED_IDS: %w", err)
	}

	return &Bot{
		api:          api,
		handlers:     make(map[string]CommandHandler),
		debug:        debug,
		allowedUsers: allowed,
	}, nil
}

func splitAndTrim(raw string) []string {
	var out []string
	for _, s := range strings.Split(raw, ",") {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	return out
}

// Start polls for updates until the context is cancelled.
//
// Hand-rolled rather than GetUpdatesChan because the pinned library drops
// message_thread_id when it parses; see topics.go. A failed poll is logged and
// retried instead of returned: this loop is the process, and a network hiccup
// must not take the bot down.
func (b *Bot) Start(ctx context.Context) error {
	offset := 0
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}

		raws, err := b.poll(offset, 60)
		if err != nil {
			fmt.Printf("[telegram] getUpdates failed, retrying in 5s: %v\n", err)
			if !waitOrDone(ctx, 5e9) {
				return ctx.Err()
			}
			continue
		}

		for _, raw := range raws {
			var u Update
			if err := json.Unmarshal(raw, &u.Update); err != nil {
				// Skip past it: leaving the offset behind would replay the same
				// unparseable update forever and the bot would never advance.
				fmt.Printf("[telegram] undecodable update: %v\n", err)
				continue
			}
			offset = u.UpdateID + 1
			u.Target = b.dispatch(&u, threadOf(raw))
		}
	}
}

// dispatch routes one update, returning the target it was answered in.
func (b *Bot) dispatch(u *Update, threadID int) Target {
	switch {
	case u.Message != nil:
		u.Target = Target{ChatID: u.Message.Chat.ID, ThreadID: threadID}
		if !u.Message.IsCommand() {
			return u.Target
		}
		if u.Message.From == nil || !b.allowed(u.Message.From.ID) {
			b.deny(u.Target, userIDOf(u.Message.From))
			return u.Target
		}
		if handler, ok := b.handlers[u.Message.Command()]; ok {
			if err := handler(u); err != nil && b.debug {
				fmt.Printf("[telegram] handler error for %s: %v\n", u.Message.Command(), err)
			}
		}

	case u.CallbackQuery != nil && u.CallbackQuery.Message != nil:
		u.Target = Target{ChatID: u.CallbackQuery.Message.Chat.ID, ThreadID: threadID}
		if u.CallbackQuery.From == nil || !b.allowed(u.CallbackQuery.From.ID) {
			// An alert, not a message: a button press by a stranger should not
			// leave a line in the topic for everyone else to read.
			b.AnswerCallbackQuery(u.CallbackQuery.ID, "No estás en la lista de este bot.", true)
			return u.Target
		}
		if b.callbackHdlr != nil {
			if err := b.callbackHdlr(u); err != nil && b.debug {
				fmt.Printf("[telegram] callback handler error: %v\n", err)
			}
		}
	}
	return u.Target
}

func userIDOf(u *tgbotapi.User) int64 {
	if u == nil {
		return 0
	}
	return u.ID
}

// RegisterHandler registers a command handler
func (b *Bot) RegisterHandler(command string, handler CommandHandler) {
	b.handlers[command] = handler
}

// RegisterCallbackHandler registers a callback query handler
func (b *Bot) RegisterCallbackHandler(handler CallbackHandler) {
	b.callbackHdlr = handler
}

// EditMessageText edits the text of a message.
//
// Edits and deletes address a message by id, so they need no topic: the
// message already lives in one. Only sends carry message_thread_id.
func (b *Bot) EditMessageText(chatID int64, messageID int, text string) error {
	edit := tgbotapi.NewEditMessageText(chatID, messageID, text)
	edit.ParseMode = tgbotapi.ModeMarkdownV2

	_, err := b.api.Send(edit)
	return err
}

// EditMessageTextWithMarkup edits message text and keyboard
func (b *Bot) EditMessageTextWithMarkup(chatID int64, messageID int, text string, markup tgbotapi.InlineKeyboardMarkup) error {
	edit := tgbotapi.NewEditMessageTextAndMarkup(chatID, messageID, text, markup)
	edit.ParseMode = tgbotapi.ModeMarkdownV2

	_, err := b.api.Send(edit)
	return err
}

// AnswerCallbackQuery sends a notification/alert to a callback query
func (b *Bot) AnswerCallbackQuery(callbackID string, text string, alert bool) error {
	answer := tgbotapi.NewCallbackWithAlert(callbackID, text)
	answer.ShowAlert = alert

	_, err := b.api.Request(answer)
	return err
}

// DeleteMessage deletes a message
func (b *Bot) DeleteMessage(chatID int64, messageID int) error {
	del := tgbotapi.NewDeleteMessage(chatID, messageID)
	_, err := b.api.Request(del)
	return err
}

// EditMessageMedia edits a photo message with a new photo, caption and keyboard
func (b *Bot) EditMessageMedia(chatID int64, messageID int, photoURL string, caption string, markup tgbotapi.InlineKeyboardMarkup) error {
	media := tgbotapi.InputMediaPhoto{
		BaseInputMedia: tgbotapi.BaseInputMedia{
			Type:      "photo",
			Media:     tgbotapi.FileURL(photoURL),
			Caption:   caption,
			ParseMode: tgbotapi.ModeMarkdownV2,
		},
	}
	edit := tgbotapi.EditMessageMediaConfig{
		BaseEdit: tgbotapi.BaseEdit{
			ChatID:      chatID,
			MessageID:   messageID,
			ReplyMarkup: &markup,
		},
		Media: media,
	}
	_, err := b.api.Send(edit)
	return err
}

// SetCommands registers the bot's command menu in Telegram
func (b *Bot) SetCommands() error {
	commands := tgbotapi.NewSetMyCommands(
		tgbotapi.BotCommand{Command: "search", Description: "Search for albums"},
		tgbotapi.BotCommand{Command: "queue", Description: "Show download queue status"},
		tgbotapi.BotCommand{Command: "import", Description: "Import staged albums to library"},
		tgbotapi.BotCommand{Command: "help", Description: "Show help and commands"},
	)
	_, err := b.api.Request(commands)
	return err
}

// GetMe returns bot information
func (b *Bot) GetMe() (tgbotapi.User, error) {
	return b.api.GetMe()
}
