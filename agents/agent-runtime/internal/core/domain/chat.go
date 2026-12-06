package domain

import "errors"

// ChatMessage is one turn of the conversation the chat client keeps.
type ChatMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// ChatEvent is streamed to the chat client as NDJSON: text, tool_start,
// tool_end, done or error, the shapes the frontend chat renders.
type ChatEvent struct {
	Type    string `json:"type"`
	Text    string `json:"text,omitempty"`
	Tool    string `json:"tool,omitempty"`
	Message string `json:"message,omitempty"`
}

// ChatCaller is who a chat answer is for.
type ChatCaller struct {
	Customer      bool
	TenantID      string // set for a customer
	Authorization string // the caller's own Authorization header, forwarded to tools
}

// ErrBadChat wraps a chat request the caller must fix.
var ErrBadChat = errors.New("bad chat request")

// UserError carries a message written for the end user (a missing API key,
// an exhausted quota), safe to show as is.
type UserError struct{ Msg string }

func (e *UserError) Error() string       { return e.Msg }
func (e *UserError) UserMessage() string { return e.Msg }
