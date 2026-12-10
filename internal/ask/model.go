// Package ask is Crate Ask: a chat with a language model over Crate's
// tools. The model cannot call tools itself (Meridian strips client tools),
// so it asks for them in a fenced crate-actions block. Read-only actions run
// here and their results go back to the model; write actions are only ever
// returned as buttons for Charlie to tap.
//
// The package owns two ports: Model, the language model (implemented by
// internal/meridian), and Crate, the read-only slice of Crate's tool layer
// it needs (implemented by *crate.Service). Both are faked in tests.
package ask

import "context"

// Message is one conversation message: role "user" or "assistant".
type Message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// Request is one call to the model.
type Request struct {
	System   string
	Messages []Message
}

// Model is a language model that streams its answer. Stream calls onText
// with each piece of text as it arrives and returns the whole text.
type Model interface {
	Stream(ctx context.Context, req Request, onText func(string)) (string, error)
}
