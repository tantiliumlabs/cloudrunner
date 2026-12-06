package services

import (
	"sync"

	"github.com/tantiliumlabs/cloudrunner/services/workflow-manager/internal/core/domain"
)

// Hub fans run events out to SSE subscribers. Events arrive through
// Postgres LISTEN/NOTIFY (the watcher's upserts), so every replica's hub
// sees every change, whichever replica holds the watcher lease.
type Hub struct {
	mu   sync.Mutex
	next int
	subs map[int]*subscriber
}

type subscriber struct {
	ch     chan domain.RunEvent
	filter func(domain.RunEvent) bool
}

func NewHub() *Hub { return &Hub{subs: map[int]*subscriber{}} }

// Publish delivers ev to every subscriber whose filter accepts it. A slow
// subscriber drops events rather than stalling the others; the UI treats
// the stream as a hint and refetches on reconnect.
func (h *Hub) Publish(ev domain.RunEvent) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, s := range h.subs {
		if !s.filter(ev) {
			continue
		}
		select {
		case s.ch <- ev:
		default:
		}
	}
}

// Subscribe returns a channel of events passing filter and a func that
// unsubscribes (and closes the channel).
func (h *Hub) Subscribe(filter func(domain.RunEvent) bool) (<-chan domain.RunEvent, func()) {
	h.mu.Lock()
	defer h.mu.Unlock()
	id := h.next
	h.next++
	s := &subscriber{ch: make(chan domain.RunEvent, 64), filter: filter}
	h.subs[id] = s
	return s.ch, func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		if _, ok := h.subs[id]; ok {
			delete(h.subs, id)
			close(s.ch)
		}
	}
}

// StreamFilter narrows a subscription beyond the caller's scope.
type StreamFilter struct {
	ClusterID string
	Namespace string
	Name      string
}

// EventFilter combines the scope check with the optional narrowing.
func EventFilter(scope domain.Scope, f StreamFilter) func(domain.RunEvent) bool {
	return func(ev domain.RunEvent) bool {
		if !scope.Sees(ev.TenantID, ev.ClusterID, ev.Namespace) {
			return false
		}
		if f.ClusterID != "" && f.ClusterID != ev.ClusterID {
			return false
		}
		if f.Namespace != "" && f.Namespace != ev.Namespace {
			return false
		}
		if f.Name != "" && f.Name != ev.Name {
			return false
		}
		return true
	}
}
