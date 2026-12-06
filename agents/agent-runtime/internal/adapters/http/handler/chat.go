package handler

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"sync"

	authMiddleware "github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/adapters/http/middleware"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/llm"
)

type chatRequest struct {
	Messages []domain.ChatMessage `json:"messages"`
}

const maxChatBody = 2 << 20 // 2 MiB

// chat answers a conversation as NDJSON events: text, tool_start, tool_end,
// then done or error. A customer gets only their own app tools, called with
// their own token.
func (h *Handler) chat(w http.ResponseWriter, r *http.Request) {
	if h.chatter == nil {
		http.Error(w, "chat not configured", http.StatusServiceUnavailable)
		return
	}
	var req chatRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxChatBody)).Decode(&req); err != nil {
		http.Error(w, "invalid request body", http.StatusBadRequest)
		return
	}
	claims, _ := authMiddleware.ClaimsFromContext(r.Context())
	caller := domain.ChatCaller{Authorization: r.Header.Get("Authorization")}
	if claims != nil && claims.UserType == "customer" {
		caller.Customer = true
		caller.TenantID = callerTenantID(claims)
	}

	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming not supported", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/x-ndjson")
	w.Header().Set("Cache-Control", "no-cache, no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")

	var mu sync.Mutex
	enc := json.NewEncoder(w)
	emit := func(e domain.ChatEvent) {
		mu.Lock()
		defer mu.Unlock()
		if err := enc.Encode(e); err == nil {
			flusher.Flush()
		}
	}

	_, err := h.chatter.Chat(r.Context(), caller, req.Messages, emit)
	switch {
	case err == nil:
		emit(domain.ChatEvent{Type: "done"})
	case errors.Is(err, domain.ErrBadChat):
		emit(domain.ChatEvent{Type: "error", Message: err.Error()})
	case errors.Is(err, llm.ErrRefused):
		emit(domain.ChatEvent{Type: "error", Message: "The model declined this request."})
	default:
		slog.Error("chat failed", "err", err, "customer", caller.Customer)
		emit(domain.ChatEvent{Type: "error", Message: chatErrorMessage(err)})
	}
}

// chatErrorMessage keeps credential and quota messages (written for users)
// and hides everything else.
func chatErrorMessage(err error) string {
	var userErr interface{ UserMessage() string }
	if errors.As(err, &userErr) {
		return userErr.UserMessage()
	}
	return "The assistant could not answer right now. Please try again."
}
