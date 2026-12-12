package runner

import (
	"context"
	"log/slog"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/core/ports"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/llm"
)

// maxStored bounds each stored message, tool input and tool output.
const maxStored = 64 * 1024

// storable makes text safe for a Postgres TEXT column, which rejects NUL
// bytes and invalid UTF-8, and bounds its size.
func storable(s string) string {
	cut := len(s) > maxStored
	if cut {
		s = s[:maxStored]
	}
	s = strings.ReplaceAll(strings.ToValidUTF8(s, ""), "\x00", "")
	if cut {
		s += "\n[cut short]"
	}
	return s
}

// recordingModel stores what the model thinks and says on each turn of a
// run. A failure to store never fails the run.
type recordingModel struct {
	llm.Model
	run  *domain.AgentRun
	repo ports.RunRepository
}

func (m recordingModel) Generate(ctx context.Context, req *llm.Request, onEvent func(llm.Event)) (*llm.Response, error) {
	var thinking, text strings.Builder
	resp, err := m.Model.Generate(ctx, req, func(e llm.Event) {
		switch e.Kind {
		case llm.EventThinking:
			thinking.WriteString(e.Text)
		case llm.EventText:
			text.WriteString(e.Text)
		}
		if onEvent != nil {
			onEvent(e)
		}
	})
	// The streamed text includes what a failed call managed to say; a
	// complete answer is taken from the response.
	said := text.String()
	if err == nil && resp != nil {
		said = resp.Message.Text()
	}
	now := time.Now().UTC()
	var msgs []*domain.AgentMessage
	for i, t := range []struct{ role, content string }{
		{domain.MessageThinking, thinking.String()},
		{domain.MessageAssistant, said},
	} {
		if strings.TrimSpace(t.content) == "" {
			continue
		}
		msgs = append(msgs, &domain.AgentMessage{
			ID: uuid.New().String(), RunID: m.run.ID, Attempt: m.run.Attempts,
			Role: t.role, Content: storable(t.content),
			// Keeps a turn's thinking ahead of its text.
			CreatedAt: now.Add(time.Duration(i) * time.Microsecond),
		})
	}
	if len(msgs) > 0 {
		// Also when a shutdown has cancelled ctx.
		sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), saveTimeout)
		defer cancel()
		if serr := m.repo.SaveMessages(sctx, msgs); serr != nil {
			slog.Warn("save run messages", "run_id", m.run.ID, "err", serr)
		}
	}
	return resp, err
}

const saveTimeout = 5 * time.Second
