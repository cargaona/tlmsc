package telegram

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
)

// Target is where a reply goes: a chat, plus the forum topic inside it.
//
// The pinned library (v5.5.1) predates Bot API 6.3, so it has no notion of
// topics at all — `message_thread_id` is neither parsed from incoming updates
// nor sent with outgoing ones. Without this type every reply would land in the
// supergroup's General topic no matter which one the command came from, which
// defeats the point of the bot living in a channel of the group.
//
// ThreadID 0 means "no topic": a private chat, or General. Telegram sends no
// message_thread_id for General, and rejects message_thread_id=0 on send, so
// zero is the correct representation of both and needs no special case.
type Target struct {
	ChatID   int64
	ThreadID int
}

// apply writes the target into an outgoing request's parameters.
func (t Target) apply(p tgbotapi.Params) {
	p.AddNonZero64("chat_id", t.ChatID)
	p.AddNonZero("message_thread_id", t.ThreadID)
}

// Update is a library Update plus the topic it arrived in.
//
// Handlers take this instead of *tgbotapi.Update; the embedded struct means
// update.Message and friends keep working unchanged.
type Update struct {
	tgbotapi.Update
	Target Target
}

// topicFields picks the Bot API 6.3 fields out of a raw update.
//
// Unmarshalling the raw bytes a second time is deliberate: embedding a struct
// that redeclares Message would shadow the library's own field and we would
// lose everything it parses. This way the library keeps doing all the work and
// we only reach for the one field it predates.
type topicFields struct {
	MessageThreadID int  `json:"message_thread_id"`
	IsTopicMessage  bool `json:"is_topic_message"`
}

type topicEnvelope struct {
	Message       *topicFields `json:"message"`
	CallbackQuery *struct {
		Message *topicFields `json:"message"`
	} `json:"callback_query"`
}

// threadOf returns the forum topic a raw update came from, or 0.
//
// Gated on is_topic_message on purpose: outside a forum, Telegram also sets
// message_thread_id on replies inside a reply-thread, and echoing that id back
// on send is an error. Only a real forum topic is a routable destination.
func threadOf(raw json.RawMessage) int {
	var env topicEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return 0
	}
	for _, f := range []*topicFields{env.Message, msgOf(env.CallbackQuery)} {
		if f != nil && f.IsTopicMessage {
			return f.MessageThreadID
		}
	}
	return 0
}

func msgOf(cb *struct {
	Message *topicFields `json:"message"`
}) *topicFields {
	if cb == nil {
		return nil
	}
	return cb.Message
}

// poll runs one getUpdates call and returns the raw updates.
//
// This replaces the library's GetUpdatesChan, which parses into a struct that
// drops message_thread_id — by the time an update reaches a handler the topic
// is already gone. Polling raw is the only way to keep it.
func (b *Bot) poll(offset int, timeout int) ([]json.RawMessage, error) {
	p := tgbotapi.Params{}
	p.AddNonZero("offset", offset)
	p.AddNonZero("timeout", timeout)

	resp, err := b.api.MakeRequest("getUpdates", p)
	if err != nil {
		return nil, err
	}
	var raws []json.RawMessage
	if err := json.Unmarshal(resp.Result, &raws); err != nil {
		return nil, fmt.Errorf("getUpdates: %w", err)
	}
	return raws, nil
}

// sendRaw issues a request and parses the resulting Message.
func (b *Bot) sendRaw(endpoint string, p tgbotapi.Params) (tgbotapi.Message, error) {
	resp, err := b.api.MakeRequest(endpoint, p)
	if err != nil {
		return tgbotapi.Message{}, err
	}
	var m tgbotapi.Message
	if err := json.Unmarshal(resp.Result, &m); err != nil {
		return tgbotapi.Message{}, fmt.Errorf("%s: %w", endpoint, err)
	}
	return m, nil
}

// SendText sends a MarkdownV2 message into a target, keyboard optional.
func (b *Bot) SendText(t Target, text string, markup *tgbotapi.InlineKeyboardMarkup) (tgbotapi.Message, error) {
	p := tgbotapi.Params{"text": text, "parse_mode": tgbotapi.ModeMarkdownV2}
	t.apply(p)
	if markup != nil {
		if err := p.AddInterface("reply_markup", markup); err != nil {
			return tgbotapi.Message{}, err
		}
	}
	return b.sendRaw("sendMessage", p)
}

// SendPhoto sends a photo by URL with a caption and keyboard.
func (b *Bot) SendPhoto(t Target, photoURL, caption string, markup tgbotapi.InlineKeyboardMarkup) (tgbotapi.Message, error) {
	p := tgbotapi.Params{
		"photo":      photoURL,
		"caption":    caption,
		"parse_mode": tgbotapi.ModeMarkdownV2,
	}
	t.apply(p)
	if err := p.AddInterface("reply_markup", markup); err != nil {
		return tgbotapi.Message{}, err
	}
	return b.sendRaw("sendPhoto", p)
}

// SendChatAction shows a "typing"/"uploading" indicator in the right topic.
func (b *Bot) SendChatAction(t Target, action string) {
	p := tgbotapi.Params{"action": action}
	t.apply(p)
	if _, err := b.api.MakeRequest("sendChatAction", p); err != nil && b.debug {
		fmt.Printf("[telegram] chat action failed: %v\n", err)
	}
}

// allowed reports whether a user may command the bot.
func (b *Bot) allowed(userID int64) bool {
	_, ok := b.allowedUsers[userID]
	return ok
}

// deny tells an unknown user why nothing happened.
//
// Silence would be indistinguishable from the bot being down, and this bot now
// lives in a group: someone else's /search must fail visibly, not look broken.
func (b *Bot) deny(t Target, userID int64) {
	if b.debug {
		fmt.Printf("[telegram] rejected user %d\n", userID)
	}
	b.SendText(t, "No estás en la lista de este bot\\.", nil)
}

// waitOrDone sleeps unless the context is cancelled first.
func waitOrDone(ctx context.Context, d time.Duration) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(d):
		return true
	}
}

// parseUserIDs reads a comma-separated allow-list.
func parseUserIDs(raw string, out map[int64]struct{}) error {
	for _, s := range splitAndTrim(raw) {
		id, err := strconv.ParseInt(s, 10, 64)
		if err != nil {
			return fmt.Errorf("id inválido %q: %w", s, err)
		}
		out[id] = struct{}{}
	}
	return nil
}
