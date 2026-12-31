package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/core/usage"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/llm"
)

// ServerConfig is one external MCP server agent-runtime uses as a client.
type ServerConfig struct {
	Name  string // short prefix for its tools, e.g. "k8s"
	URL   string // streamable HTTP endpoint
	Token string // optional bearer token
	// TokenFile, if set and Token is not, is a projected service-account
	// token for the server's audience, re-read as the kubelet rotates it.
	TokenFile string
}

var namePattern = regexp.MustCompile(`^[a-z][a-z0-9_]{0,15}$`)

// ParseServers reads MCP_SERVERS, a comma-separated list of name=url pairs,
// e.g. "k8s=http://kubeopera-mcp-server.kubeopera:8080/mcp". A server's bearer
// token, if any, comes from MCP_SERVER_<NAME>_TOKEN, or from the file
// MCP_SERVER_<NAME>_TOKEN_FILE (a projected service-account token).
func ParseServers(getenv func(string) string) ([]ServerConfig, error) {
	var out []ServerConfig
	for _, entry := range strings.Split(getenv("MCP_SERVERS"), ",") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		name, url, ok := strings.Cut(entry, "=")
		name, url = strings.TrimSpace(name), strings.TrimSpace(url)
		if !ok || !namePattern.MatchString(name) || url == "" {
			return nil, fmt.Errorf("MCP_SERVERS entry %q: want name=url with a lowercase name of up to 16 characters", entry)
		}
		prefix := "MCP_SERVER_" + strings.ToUpper(name)
		out = append(out, ServerConfig{Name: name, URL: url,
			Token:     strings.TrimSpace(getenv(prefix + "_TOKEN")),
			TokenFile: strings.TrimSpace(getenv(prefix + "_TOKEN_FILE"))})
	}
	return out, nil
}

// Remote is a connection to one external MCP server.
type Remote struct {
	cfg    ServerConfig
	client *mcp.Client
	http   *http.Client

	mu      sync.Mutex
	session *mcp.ClientSession
}

// Headers that say whom a tool call is for, taken from the run or chat the
// call is made in. Servers that serve tenant data (the knowledge service)
// filter on them; they are trusted because only allowed workloads can
// authenticate.
const (
	HeaderTenant = "X-Tenant-ID" // the run's tenant, or "platform"
	HeaderRun    = "X-Run-ID"
	HeaderAgent  = "X-Agent-ID"
)

// PlatformTenant is sent for platform runs, which have no tenant.
const PlatformTenant = "platform"

// identityTransport adds the bearer token and, from the request's context,
// the tenant, run and agent. A request with no run or chat on its context
// (connecting, listing tools) carries no tenant, so a server that needs one
// refuses the call rather than guessing.
type identityTransport struct {
	token *tokenSource
	base  http.RoundTripper
}

func (t identityTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	if t.token != nil {
		tok, err := t.token.get()
		if err != nil {
			return nil, err
		}
		if tok != "" {
			r.Header.Set("Authorization", "Bearer "+tok)
		}
	}
	if a := usage.From(r.Context()); a != nil {
		tenant := a.TenantID
		if tenant == "" {
			tenant = PlatformTenant
		}
		r.Header.Set(HeaderTenant, tenant)
		if a.RunID != "" {
			r.Header.Set(HeaderRun, a.RunID)
		}
		if a.AgentType != "" {
			r.Header.Set(HeaderAgent, a.AgentType)
		}
	}
	return t.base.RoundTrip(r)
}

// tokenSource is a fixed token or a file re-read at most once a minute.
type tokenSource struct {
	fixed string
	file  string

	mu  sync.Mutex
	tok string
	at  time.Time
}

func (s *tokenSource) get() (string, error) {
	if s.fixed != "" || s.file == "" {
		return s.fixed, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.tok != "" && time.Since(s.at) < time.Minute {
		return s.tok, nil
	}
	b, err := os.ReadFile(s.file)
	if err != nil {
		return "", fmt.Errorf("mcp token: %w", err)
	}
	s.tok, s.at = strings.TrimSpace(string(b)), time.Now()
	return s.tok, nil
}

// Connect opens a session to an external server.
func Connect(ctx context.Context, cfg ServerConfig) (*Remote, error) {
	hc := &http.Client{Timeout: 2 * time.Minute, Transport: identityTransport{
		token: &tokenSource{fixed: cfg.Token, file: cfg.TokenFile},
		base:  http.DefaultTransport,
	}}
	r := &Remote{cfg: cfg, http: hc, client: mcp.NewClient(&mcp.Implementation{Name: "github.com/tantiliumlabs/cloudrunner/agents/agent-runtime", Version: "1"}, nil)}
	if _, err := r.sessionFor(ctx); err != nil {
		return nil, err
	}
	return r, nil
}

func (r *Remote) sessionFor(ctx context.Context) (*mcp.ClientSession, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.session != nil {
		return r.session, nil
	}
	s, err := r.client.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: r.cfg.URL, HTTPClient: r.http}, nil)
	if err != nil {
		return nil, fmt.Errorf("mcp %s: connect: %w", r.cfg.Name, err)
	}
	r.session = s
	return s, nil
}

func (r *Remote) reset(old *mcp.ClientSession) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.session == old {
		_ = old.Close()
		r.session = nil
	}
}

// Close ends the session.
func (r *Remote) Close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.session == nil {
		return nil
	}
	err := r.session.Close()
	r.session = nil
	return err
}

// Tools lists the server's tools as llm tools named "<server>__<tool>". A
// tool's effect comes from its annotations and fails closed: anything not
// marked read-only counts as a write, so the runner withholds it.
func (r *Remote) Tools(ctx context.Context) ([]llm.Tool, error) {
	s, err := r.sessionFor(ctx)
	if err != nil {
		return nil, err
	}
	var out []llm.Tool
	for t, err := range s.Tools(ctx, nil) {
		if err != nil {
			return nil, fmt.Errorf("mcp %s: list tools: %w", r.cfg.Name, err)
		}
		name := r.cfg.Name + "__" + t.Name
		if len(name) > 64 || !toolNamePattern.MatchString(name) {
			slog.Warn("skipping MCP tool with an unusable name", "server", r.cfg.Name, "tool", t.Name)
			continue
		}
		schema, err := json.Marshal(t.InputSchema)
		if err != nil || string(schema) == "null" {
			schema = llm.EmptySchema
		}
		effect := llm.EffectWrite
		if t.Annotations != nil && t.Annotations.ReadOnlyHint {
			effect = llm.EffectReadOnly
		}
		// A read-only tool whose server filters by the tenant header this
		// client sends may be offered to tenant runs. (MetaScope "tenant"
		// is not enough: it means the caller scopes the call by namespace.)
		filter, _ := t.Meta[MetaTenantFilter].(string)
		tenantScoped := effect == llm.EffectReadOnly && filter == HeaderTenant
		out = append(out, &remoteTool{remote: r, name: t.Name, effect: effect, tenantScoped: tenantScoped, spec: llm.ToolSpec{
			Name:        name,
			Description: "[" + r.cfg.Name + "] " + llm.CleanUntrusted(t.Description),
			Schema:      schema,
		}})
	}
	return out, nil
}

var toolNamePattern = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`)

type remoteTool struct {
	remote       *Remote
	name         string
	effect       llm.Effect
	tenantScoped bool
	spec         llm.ToolSpec
}

func (t *remoteTool) Spec() llm.ToolSpec { return t.spec }
func (t *remoteTool) Effect() llm.Effect { return t.effect }

// TenantScoped reports whether the server scopes this tool to the tenant
// sent with each call, which makes it safe for tenant runs.
func (t *remoteTool) TenantScoped() bool { return t.tenantScoped }

func (t *remoteTool) Call(ctx context.Context, input json.RawMessage) llm.ToolOutput {
	if len(input) == 0 {
		input = json.RawMessage(`{}`)
	}
	res, err := t.call(ctx, input)
	if err != nil {
		// One reconnect covers a server restart or an expired session.
		res, err = t.call(ctx, input)
	}
	if err != nil {
		return llm.ToolOutput{Content: "error: " + err.Error(), IsError: true}
	}
	var b strings.Builder
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			if b.Len() > 0 {
				b.WriteString("\n")
			}
			b.WriteString(tc.Text)
		}
	}
	if b.Len() == 0 && res.StructuredContent != nil {
		raw, _ := json.Marshal(res.StructuredContent)
		b.Write(raw)
	}
	return llm.ToolOutput{Content: b.String(), IsError: res.IsError}
}

func (t *remoteTool) call(ctx context.Context, input json.RawMessage) (*mcp.CallToolResult, error) {
	s, err := t.remote.sessionFor(ctx)
	if err != nil {
		return nil, err
	}
	res, err := s.CallTool(ctx, &mcp.CallToolParams{Name: t.name, Arguments: input})
	if err != nil && ctx.Err() == nil {
		t.remote.reset(s)
	}
	return res, err
}

// LoadAll connects to every configured server and returns their tools. A
// server that cannot be reached is logged and skipped, so one outage never
// stops agent-runtime from starting.
func LoadAll(ctx context.Context, cfgs []ServerConfig) ([]llm.Tool, []*Remote) {
	var all []llm.Tool
	var remotes []*Remote
	for _, cfg := range cfgs {
		cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		r, err := Connect(cctx, cfg)
		if err == nil {
			var ts []llm.Tool
			ts, err = r.Tools(cctx)
			if err == nil {
				all = append(all, ts...)
				remotes = append(remotes, r)
				slog.Info("MCP server attached", "server", cfg.Name, "tools", len(ts))
			} else {
				_ = r.Close()
			}
		}
		cancel()
		if err != nil {
			slog.Warn("MCP server unavailable; continuing without it", "server", cfg.Name, "err", err)
		}
	}
	return all, remotes
}
