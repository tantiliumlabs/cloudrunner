package llm

import (
	"context"
	"encoding/json"
)

type toolCallKey struct{}

// WithToolCall tells a tool which call it is serving. RunLoop sets it on every
// tool call.
func WithToolCall(ctx context.Context, c ToolCall) context.Context {
	return context.WithValue(ctx, toolCallKey{}, c)
}

// ToolCallFrom returns the call a tool is serving. Its ID is stable across a
// resumed loop, so a tool that changes something can use it, with the run's
// ID, as an idempotency key.
func ToolCallFrom(ctx context.Context) (ToolCall, bool) {
	c, ok := ctx.Value(toolCallKey{}).(ToolCall)
	return c, ok
}

// storedMessage is a Message as a checkpoint keeps it. Native is kept when it
// is raw JSON blocks (the gateway's encoding, which carries Claude's signed
// thinking); any other native value is dropped and the neutral parts are
// replayed instead.
type storedMessage struct {
	Role   Role          `json:"role"`
	Parts  []Part        `json:"parts"`
	Native *storedNative `json:"native,omitempty"`
}

type storedNative struct {
	Provider string            `json:"provider"`
	Model    string            `json:"model"`
	Blocks   []json.RawMessage `json:"blocks"`
}

// EncodeMessages serialises a conversation for a checkpoint. A document with
// a Ref is stored without its bytes.
func EncodeMessages(msgs []Message) ([]byte, error) {
	out := make([]storedMessage, len(msgs))
	for i, m := range msgs {
		out[i] = storedMessage{Role: m.Role, Parts: storedParts(m.Parts)}
		if m.Native != nil {
			if blocks, ok := m.Native.Value.([]json.RawMessage); ok {
				out[i].Native = &storedNative{Provider: m.Native.Provider, Model: m.Native.Model, Blocks: blocks}
			}
		}
	}
	return json.Marshal(out)
}

// DecodeMessages reads a conversation EncodeMessages wrote.
func DecodeMessages(b []byte) ([]Message, error) {
	var in []storedMessage
	if err := json.Unmarshal(b, &in); err != nil {
		return nil, err
	}
	out := make([]Message, len(in))
	for i, m := range in {
		out[i] = Message{Role: m.Role, Parts: m.Parts}
		if m.Native != nil {
			out[i].Native = &Native{Provider: m.Native.Provider, Model: m.Native.Model, Value: m.Native.Blocks}
		}
	}
	return out, nil
}
