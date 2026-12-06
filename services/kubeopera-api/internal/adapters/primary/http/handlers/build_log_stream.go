package handlers

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/render"
	"go.uber.org/zap"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/adapters/primary/http/dto"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/adapters/primary/http/middleware"
)

// How the build log stream follows build-service. build-service only
// serves whole-log snapshots, so the stream re-reads them and sends what's
// new; the snapshot route stays the fallback.
var (
	buildStreamPoll      = 2 * time.Second
	buildStreamKeepalive = 15 * time.Second
	buildStreamMaxAge    = 30 * time.Minute
)

func isTerminalBuild(status string) bool {
	return status == "succeeded" || status == "failed" || status == "cancelled"
}

// StreamBuildLogs (GET /builds/{id}/logs/stream) follows a build as
// server-sent events until it finishes:
//
//	event: status  data: {"status":"building"}      when the status changes
//	event: log     data: {"text":"..."}  id: <bytes sent so far>
//	event: reset   data: {}                         the log restarted (new pod); start again
//	event: end     data: {"status":"succeeded"}     the build is finished
//	event: error   data: {"message":"..."}          the build can't be followed
//
// Each log event's id is the byte offset reached, so a reconnecting
// EventSource (which sends it back as Last-Event-ID) only gets the rest.
func (h *BuildHandler) StreamBuildLogs(w http.ResponseWriter, r *http.Request) {
	tenantID := middleware.GetTenantID(r.Context())
	id := chi.URLParam(r, "id")
	buildPath := fmt.Sprintf("/api/v1/builds/%s?tenant_id=%s", url.PathEscape(id), url.QueryEscape(tenantID))
	logsPath := fmt.Sprintf("/api/v1/builds/%s/logs?tenant_id=%s", url.PathEscape(id), url.QueryEscape(tenantID))

	// Check the build is the caller's before switching to a stream, so a
	// wrong ID gets an ordinary 404.
	status, code, err := h.buildStatus(r.Context(), buildPath)
	if err != nil {
		render.Status(r, http.StatusBadGateway)
		render.JSON(w, r, dto.ErrorResponse{Error: "Bad Gateway", Message: "build-service is unreachable", Code: http.StatusBadGateway})
		return
	}
	if code != http.StatusOK {
		render.Status(r, code)
		render.JSON(w, r, dto.ErrorResponse{Error: http.StatusText(code), Message: "build not found", Code: code})
		return
	}

	rc := http.NewResponseController(w)
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	send := func(event, eventID string, data interface{}) bool {
		// The server's WriteTimeout would cut a long stream; each write
		// gets its own deadline instead.
		_ = rc.SetWriteDeadline(time.Now().Add(buildStreamKeepalive * 2))
		b, _ := json.Marshal(data)
		var sb strings.Builder
		if eventID != "" {
			sb.WriteString("id: " + eventID + "\n")
		}
		sb.WriteString("event: " + event + "\ndata: ")
		sb.Write(b)
		sb.WriteString("\n\n")
		if _, err := io.WriteString(w, sb.String()); err != nil {
			return false
		}
		return rc.Flush() == nil
	}

	sent := 0
	if last, err := strconv.Atoi(r.Header.Get("Last-Event-ID")); err == nil && last > 0 {
		sent = last
	}
	lastStatus := ""
	lastWrite := time.Now()
	deadline := time.Now().Add(buildStreamMaxAge)

	sendLogs := func() bool {
		text, ok := h.buildLogs(r.Context(), logsPath)
		if !ok {
			return true // no job/pod yet; try again next tick
		}
		if len(text) < sent {
			if !send("reset", "0", struct{}{}) {
				return false
			}
			sent = 0
		}
		if len(text) > sent {
			if !send("log", strconv.Itoa(len(text)), map[string]string{"text": text[sent:]}) {
				return false
			}
			sent = len(text)
			lastWrite = time.Now()
		}
		return true
	}

	ticker := time.NewTicker(buildStreamPoll)
	defer ticker.Stop()
	for {
		if status != lastStatus {
			if !send("status", "", map[string]string{"status": status}) {
				return
			}
			lastStatus = status
			lastWrite = time.Now()
		}
		if !sendLogs() {
			return
		}
		if isTerminalBuild(status) {
			send("end", "", map[string]string{"status": status})
			return
		}
		if time.Now().After(deadline) {
			send("error", "", map[string]string{"message": "stopped following the build after 30 minutes; refresh to keep watching"})
			return
		}
		if time.Since(lastWrite) >= buildStreamKeepalive {
			_ = rc.SetWriteDeadline(time.Now().Add(buildStreamKeepalive * 2))
			if _, err := io.WriteString(w, ": keepalive\n\n"); err != nil || rc.Flush() != nil {
				return
			}
			lastWrite = time.Now()
		}

		select {
		case <-r.Context().Done():
			return
		case <-ticker.C:
		}

		next, code, err := h.buildStatus(r.Context(), buildPath)
		switch {
		case err != nil:
			// build-service blipped; keep the last status and try again.
		case code == http.StatusOK:
			status = next
		default:
			send("error", "", map[string]string{"message": "the build is no longer available"})
			return
		}
	}
}

// buildStatus reads a build's status from build-service.
func (h *BuildHandler) buildStatus(ctx context.Context, path string) (string, int, error) {
	body, code, err := h.get(ctx, path)
	if err != nil || code != http.StatusOK {
		return "", code, err
	}
	var b struct {
		Status string `json:"status"`
	}
	if err := json.Unmarshal(body, &b); err != nil {
		return "", 0, err
	}
	return b.Status, code, nil
}

// buildLogs reads the build's whole log so far; false when there's none
// yet (no job or pod).
func (h *BuildHandler) buildLogs(ctx context.Context, path string) (string, bool) {
	body, code, err := h.get(ctx, path)
	if err != nil || code != http.StatusOK {
		if err != nil {
			h.logger.Debug("build log poll failed", zap.String("path", path), zap.Error(err))
		}
		return "", false
	}
	var l struct {
		Logs string `json:"logs"`
	}
	if err := json.Unmarshal(body, &l); err != nil {
		return "", false
	}
	return l.Logs, true
}

func (h *BuildHandler) get(ctx context.Context, path string) ([]byte, int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, h.baseURL+path, nil)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("X-Api-Key", h.apiKey)
	resp, err := h.httpClient.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	return body, resp.StatusCode, err
}
