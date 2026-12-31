package http

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/tantiliumlabs/cloudrunner/agents/llm-gateway/internal/domain"
	"github.com/tantiliumlabs/cloudrunner/agents/llm-gateway/internal/llm"
)

// format is the API dialect of a request.
type format int

const (
	fmtAnthropic format = iota
	fmtOpenAI
)

// callerKey carries the authenticated workload on the request context.
type callerKey struct{}

func callerFrom(ctx context.Context) string {
	s, _ := ctx.Value(callerKey{}).(string)
	return s
}

// bearer takes the caller's service-account token from Authorization or,
// for the Anthropic SDKs that send their key there, x-api-key.
func bearer(r *http.Request) string {
	if t, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); ok {
		return strings.TrimSpace(t)
	}
	return strings.TrimSpace(r.Header.Get("x-api-key"))
}

// callFrom builds a Call from the request's identity headers.
func callFrom(r *http.Request, op domain.Operation, model string) domain.Call {
	h := r.Header
	run := strings.TrimSpace(h.Get("X-Run-ID"))
	return domain.Call{
		Caller: callerFrom(r.Context()),
		Tenant: strings.TrimSpace(h.Get("X-Tenant-ID")),
		Agent:  strings.TrimSpace(h.Get("X-Agent-ID")),
		Run:    run,
		// Limits only mean something for a run.
		RunMaxUSD:    headerFloat(h, "X-Run-Max-Cost-USD", run),
		RunMaxTokens: int64(headerFloat(h, "X-Run-Max-Tokens", run)),
		Kind:         domain.ParseUsageKind(strings.TrimSpace(h.Get("X-Usage-Kind")), run),
		Op:           op,
		Model:        model,
	}
}

// upstreamError is a provider's error response, kept so it can be relayed
// to a caller using the same API format.
type upstreamError struct {
	provider  string
	status    int
	body      []byte
	header    http.Header
	format    format
	retryable bool
	// unhealthy means the provider itself is failing (5xx, overload,
	// transport), which counts against its circuit breaker.
	unhealthy bool
	msg       string
}

func (e *upstreamError) Error() string {
	if e.msg != "" {
		return fmt.Sprintf("%s: status %d: %s", e.provider, e.status, e.msg)
	}
	return fmt.Sprintf("%s: status %d", e.provider, e.status)
}

// errUnsupported means a request uses something this model's API cannot
// carry (an image for a text-only translation, a server tool); the next
// model is tried.
type errUnsupported struct{ what string }

func (e errUnsupported) Error() string { return "not supported when translating: " + e.what }

// classify says whether err allows the next model, and whether it counts
// against the provider's breaker.
func classify(err error) (retryable, unhealthy bool) {
	var ue *upstreamError
	var pe *llm.ProviderError
	var un errUnsupported
	var de *domain.UserError
	switch {
	case err == nil:
		return false, false
	case errors.As(err, &de):
		return false, false
	case errors.As(err, &un):
		return true, false
	case errors.As(err, &ue):
		return ue.retryable, ue.unhealthy
	case errors.As(err, &pe):
		return pe.Retryable, pe.Retryable && (pe.Status == 0 || pe.Status >= 500)
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return false, false
	}
	// Transport failures.
	return true, true
}

func newUpstreamError(provider string, f format, resp *http.Response) *upstreamError {
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	e := &upstreamError{provider: provider, status: resp.StatusCode, body: body, header: resp.Header, format: f,
		retryable: retryableStatus(resp.StatusCode), unhealthy: resp.StatusCode >= 500}
	e.msg = errorMessage(body)
	// No credit, a refused key or a retired model: another model may serve.
	e.retryable = e.retryable || llm.AccountError(resp.StatusCode, e.msg)
	return e
}

func retryableStatus(s int) bool { return s == 408 || s == 409 || s == 429 || s >= 500 }

// errorMessage pulls error.message out of either API's error body.
func errorMessage(body []byte) string {
	var v struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(body, &v) == nil {
		return v.Error.Message
	}
	return ""
}

// writeError answers with err in the caller's API format.
func writeError(w http.ResponseWriter, f format, err error) {
	var ue *upstreamError
	if errors.As(err, &ue) && ue.format == f && len(ue.body) > 0 {
		if ra := ue.header.Get("Retry-After"); ra != "" {
			w.Header().Set("Retry-After", ra)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(ue.status)
		_, _ = w.Write(ue.body)
		return
	}
	status, typ, msg := http.StatusBadGateway, "api_error", "The model provider failed."
	var de *domain.UserError
	var un errUnsupported
	switch {
	case errors.As(err, &de):
		status, typ, msg = de.Status, de.Type, de.Msg
		if de.RetryAfter > 0 {
			w.Header().Set("Retry-After", strconv.Itoa(de.RetryAfter))
		}
	case errors.As(err, &un):
		status, typ, msg = http.StatusBadRequest, "invalid_request_error", "No model for this alias can serve the request: "+un.what
	case errors.As(err, &ue):
		status = ue.status
		if ue.msg != "" {
			msg = ue.provider + ": " + ue.msg
		}
		if status == 529 {
			typ = "overloaded_error"
		} else if status == http.StatusTooManyRequests {
			typ = "rate_limit_error"
		} else if status < 500 {
			typ = "invalid_request_error"
		}
	case errors.Is(err, context.DeadlineExceeded):
		status, typ, msg = http.StatusGatewayTimeout, "timeout_error", "The model call timed out."
	}
	if status == 529 && f == fmtOpenAI {
		status = http.StatusServiceUnavailable
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if f == fmtAnthropic {
		_ = json.NewEncoder(w).Encode(map[string]any{"type": "error", "error": map[string]string{"type": typ, "message": msg}})
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"message": msg, "type": typ, "code": nil}})
}

func badRequest(w http.ResponseWriter, f format, msg string) {
	writeError(w, f, &domain.UserError{Status: http.StatusBadRequest, Type: "invalid_request_error", Msg: msg})
}

// commitWriter holds back the response until an attempt commits to it, so
// the gateway can still fall back to the next model before the first token.
type commitWriter struct {
	w           http.ResponseWriter
	committed   bool
	committedAt time.Time
}

func (c *commitWriter) commit(status int, contentType, model string) {
	if c.committed {
		return
	}
	c.committed = true
	c.committedAt = time.Now()
	h := c.w.Header()
	h.Set("Content-Type", contentType)
	h.Set("X-LLM-Model", model)
	if strings.HasPrefix(contentType, "text/event-stream") {
		h.Set("Cache-Control", "no-cache")
		h.Set("X-Accel-Buffering", "no")
	}
	c.w.WriteHeader(status)
}

func (c *commitWriter) write(b []byte) error {
	_, err := c.w.Write(b)
	return err
}

func (c *commitWriter) flush() {
	if f, ok := c.w.(http.Flusher); ok {
		f.Flush()
	}
}

// sseEvent is one server-sent event, with its exact bytes for relaying.
type sseEvent struct {
	raw   []byte
	event string
	data  []byte
}

// readEvent reads the next event, or io.EOF at the end of the stream.
func readEvent(br *bufio.Reader) (*sseEvent, error) {
	ev := &sseEvent{}
	var data [][]byte
	for {
		line, err := br.ReadBytes('\n')
		if len(line) > 0 {
			ev.raw = append(ev.raw, line...)
			trimmed := bytes.TrimRight(line, "\r\n")
			switch {
			case len(trimmed) == 0:
				if len(ev.raw) > len(line) {
					ev.data = bytes.Join(data, []byte("\n"))
					return ev, nil
				}
				ev.raw = ev.raw[:0] // a stray blank line
			case bytes.HasPrefix(trimmed, []byte("event:")):
				ev.event = string(bytes.TrimSpace(trimmed[6:]))
			case bytes.HasPrefix(trimmed, []byte("data:")):
				d := trimmed[5:]
				if len(d) > 0 && d[0] == ' ' {
					d = d[1:]
				}
				data = append(data, d)
			}
		}
		if err != nil {
			if err == io.EOF && len(ev.raw) > 0 {
				ev.data = bytes.Join(data, []byte("\n"))
				return ev, nil
			}
			return nil, err
		}
	}
}

// writeSSE writes one event.
func writeSSE(c *commitWriter, event string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	var buf bytes.Buffer
	if event != "" {
		buf.WriteString("event: ")
		buf.WriteString(event)
		buf.WriteByte('\n')
	}
	buf.WriteString("data: ")
	buf.Write(b)
	buf.WriteString("\n\n")
	if err := c.write(buf.Bytes()); err != nil {
		return err
	}
	c.flush()
	return nil
}

// setModel replaces the model field of a JSON body, keeping every other
// field as the caller sent it, and applies extra top-level fields.
func setModel(body []byte, model string, extra map[string]any) ([]byte, error) {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(body, &m); err != nil {
		return nil, err
	}
	b, _ := json.Marshal(model)
	m["model"] = b
	for k, v := range extra {
		b, err := json.Marshal(v)
		if err != nil {
			return nil, err
		}
		m[k] = b
	}
	return json.Marshal(m)
}

// estimateTokens guesses a call's tokens before it runs: about four bytes a
// token for the prompt, plus up to 4096 of the output allowance. The
// reservation is corrected with the real count afterwards.
func estimateTokens(body []byte, maxTokens int64) int64 {
	if maxTokens <= 0 {
		maxTokens = 1024
	}
	files := base64Bytes(body)
	return int64(len(body)-files)/4 + min(int64(files)/fileBytesPerToken, maxFileTokens) + min(maxTokens, 4096)
}

// fileBytesPerToken is a rough size of an attached PDF or image, in base64
// bytes per token: a slide or page is about 3,000 tokens and 120 KB. Counting
// it as text would make a 5 MB deck look like 1.7 million tokens and refuse
// it. The real count replaces the estimate once the call ends.
const fileBytesPerToken = 40

// maxFileTokens caps the guess, so a file full of large pictures is not
// refused outright by a limit its real token count would fit.
const maxFileTokens = 100_000

// base64Bytes counts the bytes of the "data" strings that hold attached files.
func base64Bytes(body []byte) int {
	n := 0
	for {
		i := bytes.Index(body, dataKey)
		if i < 0 {
			return n
		}
		body = bytes.TrimLeft(body[i+len(dataKey):], " \t\r\n:")
		if len(body) == 0 || body[0] != '"' {
			continue
		}
		end := bytes.IndexByte(body[1:], '"')
		if end < 0 {
			return n
		}
		if end >= minFileBytes && isBase64(body[1:1+minFileBytes]) {
			n += end
		}
		body = body[1+end:]
	}
}

var dataKey = []byte(`"data"`)

// minFileBytes keeps short "data" strings in tool inputs counted as text.
const minFileBytes = 1024

func isBase64(b []byte) bool {
	for _, c := range b {
		switch {
		case c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z', c >= '0' && c <= '9', c == '+', c == '/', c == '=':
		default:
			return false
		}
	}
	return true
}

// headerFloat reads a non-negative number from a header; anything else, or
// a call outside a run, is 0 (no limit).
func headerFloat(h http.Header, name, run string) float64 {
	if run == "" {
		return 0
	}
	v, err := strconv.ParseFloat(strings.TrimSpace(h.Get(name)), 64)
	if err != nil || v < 0 || math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	return v
}
