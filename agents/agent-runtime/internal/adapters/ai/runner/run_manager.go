package runner

import (
	"sync"

	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/core/domain"
)

// RunManager broadcasts SSE events to all subscribers for a given run.
type RunManager struct {
	mu          sync.Mutex
	subscribers map[string][]chan domain.SSEEvent
}

func NewRunManager() *RunManager {
	return &RunManager{subscribers: make(map[string][]chan domain.SSEEvent)}
}

func (m *RunManager) Subscribe(runID string) <-chan domain.SSEEvent {
	ch := make(chan domain.SSEEvent, 64)
	m.mu.Lock()
	m.subscribers[runID] = append(m.subscribers[runID], ch)
	m.mu.Unlock()
	return ch
}

func (m *RunManager) Unsubscribe(runID string, ch <-chan domain.SSEEvent) {
	m.mu.Lock()
	defer m.mu.Unlock()
	subs := m.subscribers[runID]
	for i, s := range subs {
		if s == ch {
			m.subscribers[runID] = append(subs[:i], subs[i+1:]...)
			close(s)
			break
		}
	}
}

func (m *RunManager) Broadcast(event domain.SSEEvent) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, ch := range m.subscribers[event.RunID] {
		select {
		case ch <- event:
		default:
		}
	}
}

func (m *RunManager) NewSink(runID string) (chan<- domain.SSEEvent, func()) {
	sink := make(chan domain.SSEEvent, 128)
	go func() {
		for event := range sink {
			m.Broadcast(event)
		}
	}()
	return sink, func() { close(sink) }
}
