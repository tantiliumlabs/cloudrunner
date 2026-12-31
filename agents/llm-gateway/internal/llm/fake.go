package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
)

// Step is one scripted model turn. Respond, if set, decides the turn from the
// request (to react to tool results); otherwise Text and Calls are returned.
type Step struct {
	Text    string
	Calls   []ToolCall
	Stop    StopReason // default: tool_use when Calls is set, else end
	Usage   Usage
	Err     error
	Respond func(req *Request) Step
}

// Call is a convenience for building a scripted tool call.
func Call(id, name string, input any) ToolCall {
	raw, err := json.Marshal(input)
	if err != nil {
		panic(err)
	}
	return ToolCall{ID: id, Name: name, Input: raw}
}

// Scripted is a deterministic Model for tests and evals: it plays back steps
// in order and records every request it received.
type Scripted struct {
	Ref   string // Name(); default "fake/scripted"
	Caps  Capabilities
	Steps []Step

	mu       sync.Mutex
	next     int
	Requests []Request
}

// NewScripted builds a scripted model with tool support.
func NewScripted(steps ...Step) *Scripted {
	return &Scripted{Steps: steps, Caps: Capabilities{Tools: true}}
}

func (s *Scripted) Name() string {
	if s.Ref == "" {
		return "fake/scripted"
	}
	return s.Ref
}

func (s *Scripted) Capabilities() Capabilities { return s.Caps }

func (s *Scripted) Generate(ctx context.Context, req *Request, onEvent func(Event)) (*Response, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	cp := *req
	cp.Messages = append([]Message(nil), req.Messages...)
	s.Requests = append(s.Requests, cp)
	if s.next >= len(s.Steps) {
		s.mu.Unlock()
		return nil, fmt.Errorf("scripted model: no step %d (script has %d)", s.next+1, len(s.Steps))
	}
	step := s.Steps[s.next]
	s.next++
	s.mu.Unlock()

	if step.Respond != nil {
		step = step.Respond(&cp)
	}
	if step.Err != nil {
		return nil, step.Err
	}
	msg := Message{Role: RoleAssistant}
	if step.Text != "" {
		msg.Parts = append(msg.Parts, Part{Kind: PartText, Text: step.Text})
		if onEvent != nil {
			onEvent(Event{Kind: EventText, Text: step.Text})
		}
	}
	for i := range step.Calls {
		c := step.Calls[i]
		if len(c.Input) == 0 {
			c.Input = json.RawMessage(`{}`)
		}
		msg.Parts = append(msg.Parts, Part{Kind: PartToolCall, ToolCall: &c})
	}
	stop := step.Stop
	if stop == "" {
		stop = StopEnd
		if len(step.Calls) > 0 {
			stop = StopToolUse
		}
	}
	return &Response{Message: msg, Stop: stop, Usage: step.Usage, Model: s.Name()}, nil
}

// Calls returns how many requests the model has received.
func (s *Scripted) Calls() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.Requests)
}
