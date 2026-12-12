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
	res := &LoopResult{}

	for res.Iterations < cfg.MaxIterations {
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
		req.Messages = append(req.Messages, Message{Role: RoleUser, Parts: runTools(ctx, byName, calls, cfg)})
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
			out := callTool(ctx, byName[c.Name], c)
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
