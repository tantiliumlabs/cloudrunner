package domain

import (
	"sort"
	"time"
)

// Roles of a stored AgentMessage.
const (
	MessageThinking  = "thinking"
	MessageAssistant = "assistant"
)

// RunStep is one entry in a run's history: something the model thought or
// said, or a tool call it made. A type is named after the live event it
// matches.
type RunStep struct {
	Type       string    `json:"type"` // "thinking", "text", "tool"
	At         time.Time `json:"at"`
	Attempt    int       `json:"attempt"`
	Content    string    `json:"content,omitempty"`
	Tool       string    `json:"tool,omitempty"`
	Input      string    `json:"input,omitempty"`
	Output     string    `json:"output,omitempty"`
	IsError    bool      `json:"is_error,omitempty"`
	DurationMs int64     `json:"duration_ms,omitempty"`
}

// History puts a run's messages and tool calls in the order they happened.
// A message is stored before the tool calls that its turn asked for.
func History(msgs []*AgentMessage, calls []*AgentToolCall) []RunStep {
	steps := make([]RunStep, 0, len(msgs)+len(calls))
	for _, m := range msgs {
		kind := "text"
		if m.Role == MessageThinking {
			kind = "thinking"
		}
		steps = append(steps, RunStep{Type: kind, At: m.CreatedAt, Attempt: m.Attempt, Content: m.Content})
	}
	for _, c := range calls {
		steps = append(steps, RunStep{Type: "tool", At: c.CreatedAt, Attempt: c.Attempt, Tool: c.ToolName,
			Input: c.Input, Output: c.Output, IsError: c.IsError, DurationMs: c.DurationMs})
	}
	sort.SliceStable(steps, func(i, j int) bool { return steps[i].At.Before(steps[j].At) })
	return steps
}
