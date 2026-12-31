package llm

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
)

// ErrMaxIterations means the loop hit its model-call limit before the model
// finished.
var ErrMaxIterations = errors.New("llm: iteration limit reached")

// LoopConfig bounds a tool loop.
type LoopConfig struct {
	MaxIterations   int // model calls; default 10
	ToolConcurrency int // parallel tool calls per turn; default 4
	MaxToolOutput   int // bytes of tool output passed back; default 60,000
	// OnSuspicious is told when a tool's output looks written to steer the
	// model (see InjectionSigns), before the model sees it. It may be called
	// from several goroutines.
	OnSuspicious func(tool string, signs []string)
	// Checkpoint, if set, is given the whole conversation each time it
	// grows: after a model turn that asks for tools, and again once their
	// results are in. Passing those messages back as Request.Messages, with
	// iterations as PriorIterations, resumes the loop where it stopped.
	Checkpoint func(messages []Message, iterations int)
	// PriorIterations are model calls an earlier, interrupted loop already
	// made for this conversation; they count against MaxIterations.
	PriorIterations int
	// ContextWindow is the model's context size in tokens; 0 turns
	// compaction off. When a turn's context passes CompactAt of it (default
	// 0.7), the outputs of older tool calls are cleared, keeping the last
	// KeepToolResults turns of results (default 2). Calls and results stay
	// paired: a cleared result says what was removed.
	ContextWindow   int64
	CompactAt       float64
	KeepToolResults int
	// OnCompact, if set, is told how many tool results were cleared and the
	// context size that triggered it.
	OnCompact func(cleared int, contextTokens int64)
	// Check, if set, runs before every model call; an error ends the loop
	// with that error (a run's token or spend limit, say).
	Check func(ctx context.Context) error
}

func (c LoopConfig) withDefaults() LoopConfig {
	if c.MaxIterations <= 0 {
		c.MaxIterations = 10
	}
	if c.ToolConcurrency <= 0 {
		c.ToolConcurrency = 4
	}
	if c.MaxToolOutput <= 0 {
		c.MaxToolOutput = 60000
	}
	if c.CompactAt <= 0 || c.CompactAt >= 1 {
		c.CompactAt = 0.7
	}
	if c.KeepToolResults <= 0 {
		c.KeepToolResults = 2
	}
	return c
}

// LoopResult is the outcome of a tool loop. It is returned with any error, so
// a failed run still reports what it consumed and said.
type LoopResult struct {
	Messages   []Message  // the request's messages plus every turn the loop added
	Final      *Response  // last model response; nil if the first call failed
	Usage      Usage      // summed over every call
	Iterations int        // model calls made
	Stop       StopReason // why the loop ended
	// Compactions counts the times old tool results were cleared.
	Compactions int
}

// Text is the final answer.
func (r *LoopResult) Text() string {
	if r.Final == nil {
		return ""
	}
	return r.Final.Message.Text()
}

// RunLoop calls m, runs the tools it asks for, sends the results back and
// repeats until the model stops asking for tools. req.Tools is replaced by the
// specs of tools. Tool calls within one turn run in parallel; their results
// are returned in call order, marked as untrusted data (see UntrustedRule).
func RunLoop(ctx context.Context, m Model, req Request, tools []Tool, cfg LoopConfig, onEvent func(Event)) (*LoopResult, error) {
	cfg = cfg.withDefaults()
	byName := make(map[string]Tool, len(tools))
	for _, t := range tools {
		byName[t.Spec().Name] = t
	}
	req.Tools = Specs(tools)
	if len(tools) > 0 {
		req.System = strings.TrimLeft(req.System+"\n\n"+UntrustedRule, "\n")
	}
	req.Messages = append([]Message(nil), req.Messages...)
	res := &LoopResult{Iterations: cfg.PriorIterations}
	checkpoint := func() {
		if cfg.Checkpoint != nil {
			cfg.Checkpoint(append([]Message(nil), req.Messages...), res.Iterations)
		}
	}

	// A resumed conversation can end on the model's last turn: either its
	// tool calls never got their results, or it had already answered.
	if n := len(req.Messages); n > 0 && req.Messages[n-1].Role == RoleAssistant {
		last := req.Messages[n-1]
		calls := last.ToolCalls()
		if len(calls) == 0 {
			res.Final = &Response{Message: last, Stop: StopEnd}
			res.Stop = StopEnd
			res.Messages = req.Messages
			return res, nil
		}
		req.Messages = append(req.Messages, Message{Role: RoleUser, Parts: runTools(ctx, byName, calls, cfg)})
		checkpoint()
	}

	for res.Iterations < cfg.MaxIterations {
		if cfg.Check != nil {
			if err := cfg.Check(ctx); err != nil {
				res.Messages = req.Messages
				return res, err
			}
		}
		res.Iterations++
		resp, err := m.Generate(ctx, &req, onEvent)
		if resp != nil {
			res.Usage = res.Usage.Add(resp.Usage)
		}
		if err != nil {
			res.Messages = req.Messages
			return res, err
		}
		res.Final = resp
		res.Stop = resp.Stop
		req.Messages = append(req.Messages, resp.Message)

		calls := resp.Message.ToolCalls()
		// A turn cut off by max_tokens can hold a half-written tool call;
		// never run that.
		if resp.Stop != StopToolUse || len(calls) == 0 {
			res.Messages = req.Messages
			return res, nil
		}
		if used := contextTokens(resp.Usage); cfg.ContextWindow > 0 && float64(used) > cfg.CompactAt*float64(cfg.ContextWindow) {
			if n := clearOldToolResults(req.Messages, cfg.KeepToolResults); n > 0 {
				res.Compactions++
				slog.Info("compacted context", "cleared_tool_results", n, "context_tokens", used, "window", cfg.ContextWindow)
				if cfg.OnCompact != nil {
					cfg.OnCompact(n, used)
				}
			}
		}
		// Saved before the tools run, so a resumed loop replays these exact
		// calls (same IDs) instead of asking the model again.
		checkpoint()
		req.Messages = append(req.Messages, Message{Role: RoleUser, Parts: runTools(ctx, byName, calls, cfg)})
		checkpoint()
	}
	res.Messages = req.Messages
	return res, ErrMaxIterations
}

func runTools(ctx context.Context, byName map[string]Tool, calls []ToolCall, cfg LoopConfig) []Part {
	parts := make([]Part, len(calls))
	sem := make(chan struct{}, cfg.ToolConcurrency)
	var wg sync.WaitGroup
	for i, c := range calls {
		wg.Add(1)
		go func(i int, c ToolCall) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			out := callTool(WithToolCall(ctx, c), byName[c.Name], c)
			if len(out.Content) > cfg.MaxToolOutput {
				out.Content = strings.ToValidUTF8(out.Content[:cfg.MaxToolOutput], "") + "\n[output truncated]"
			}
			if signs := InjectionSigns(out.Content); len(signs) > 0 {
				slog.Warn("tool output looks written to steer the model", "tool", c.Name, "signs", signs)
				if cfg.OnSuspicious != nil {
					cfg.OnSuspicious(c.Name, signs)
				}
			}
			parts[i] = Part{Kind: PartToolResult, ToolResult: &ToolResult{CallID: c.ID, Content: Untrusted(c.Name, out.Content), IsError: out.IsError}}
		}(i, c)
	}
	wg.Wait()
	return parts
}

func callTool(ctx context.Context, t Tool, c ToolCall) (out ToolOutput) {
	if t == nil {
		return ToolOutput{Content: fmt.Sprintf("error: unknown tool %q", c.Name), IsError: true}
	}
	defer func() {
		if r := recover(); r != nil {
			out = ToolOutput{Content: fmt.Sprintf("error: tool %s failed: %v", c.Name, r), IsError: true}
		}
	}()
	return t.Call(ctx, c.Input)
}

// contextTokens is the size of the context the next call will send: this
// call's whole prompt plus the turn it produced.
func contextTokens(u Usage) int64 {
	return u.InputTokens + u.CacheReadTokens + u.CacheWriteTokens + u.OutputTokens
}

// clearedPrefix marks a tool result whose output compaction removed.
const clearedPrefix = "[output cleared to save context"

// clearOldToolResults replaces the content of tool results older than the
// last keep turns of results with a short note, in place, and returns how
// many it cleared. The result parts stay, so every tool call keeps its
// answer. Assistant turns (and their signed thinking) are left alone.
func clearOldToolResults(msgs []Message, keep int) int {
	var turns []int
	for i, m := range msgs {
		if m.Role == RoleUser && hasToolResult(m) {
			turns = append(turns, i)
		}
	}
	if len(turns) <= keep {
		return 0
	}
	cleared := 0
	for _, i := range turns[:len(turns)-keep] {
		parts := append([]Part(nil), msgs[i].Parts...)
		for j, p := range parts {
			if p.Kind != PartToolResult || p.ToolResult == nil || strings.HasPrefix(p.ToolResult.Content, clearedPrefix) {
				continue
			}
			tr := *p.ToolResult
			tr.Content = fmt.Sprintf("%s: %d bytes. Call the tool again if you need it.]", clearedPrefix, len(tr.Content))
			parts[j].ToolResult = &tr
			cleared++
		}
		msgs[i].Parts = parts
	}
	return cleared
}

func hasToolResult(m Message) bool {
	for _, p := range m.Parts {
		if p.Kind == PartToolResult {
			return true
		}
	}
	return false
}
