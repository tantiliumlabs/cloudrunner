package http

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"go.uber.org/zap"

	"github.com/tantiliumlabs/cloudrunner/agents/agent-registry/internal/adapters/http/middleware"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-registry/internal/adapters/memory"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-registry/internal/application"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-registry/internal/domain"
)

const secret = "test-secret-at-least-32-bytes-long!!"

type fakePublishers struct{}

func (fakePublishers) Authenticate(_ context.Context, bearer string) (string, error) {
	if bearer == "runtime-token" {
		return "kubeopera-core/agent-runtime", nil
	}
	return "", errors.New("no")
}

func token(t *testing.T, userType string) string {
	t.Helper()
	s, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
		"user_id": "u1", "email": "u@example.com", "user_type": userType, "exp": time.Now().Add(time.Hour).Unix(),
	}).SignedString([]byte(secret))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func do(t *testing.T, h http.Handler, method, path, bearer string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		_ = json.NewEncoder(&buf).Encode(body)
	}
	req := httptest.NewRequest(method, path, &buf)
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func definition(id, version string, scope ...string) domain.Definition {
	return domain.Definition{ID: id, Version: version, Name: "Agent " + id, Purpose: "P", Owner: "O", Kind: "llm-agent",
		Status: "draft", Runtime: "agent-core", Interface: "run", Scope: scope, Autonomy: "propose",
		Tools: []domain.ToolGrant{{Name: "get_x", Access: "read"}}, Digest: "sha256:" + id + version}
}

func TestPublishAndRead(t *testing.T) {
	h := Router(Deps{Service: application.New(memory.New()), Auth: middleware.NewJWTAuth(secret),
		Publishers: fakePublishers{}, Ready: func(context.Context) error { return nil }, Log: zap.NewNop()})

	pub := PublishAgentRequest{Definition: definition("sre-orchestrator", "1.0.0", "tenant", "platform"), Endpoint: "http://agent-runtime:8111"}
	if rec := do(t, h, http.MethodPut, "/internal/v1/agents/sre-orchestrator/versions/1.0.0", "", pub); rec.Code != http.StatusUnauthorized {
		t.Fatalf("no token: %d", rec.Code)
	}
	if rec := do(t, h, http.MethodPut, "/internal/v1/agents/sre-orchestrator/versions/1.0.0", token(t, "super_admin"), pub); rec.Code != http.StatusUnauthorized {
		t.Fatalf("a person's token must not publish: %d", rec.Code)
	}
	if rec := do(t, h, http.MethodPut, "/internal/v1/agents/sre-orchestrator/versions/2.0.0", "runtime-token", pub); rec.Code != http.StatusBadRequest {
		t.Fatalf("path mismatch: %d", rec.Code)
	}
	if rec := do(t, h, http.MethodPut, "/internal/v1/agents/sre-orchestrator/versions/1.0.0", "runtime-token", pub); rec.Code != http.StatusOK {
		t.Fatalf("publish: %d %s", rec.Code, rec.Body)
	}
	changed := pub
	changed.Definition.Digest = "sha256:other"
	if rec := do(t, h, http.MethodPut, "/internal/v1/agents/sre-orchestrator/versions/1.0.0", "runtime-token", changed); rec.Code != http.StatusConflict {
		t.Fatalf("changed definition, same version: %d", rec.Code)
	}
	platformOnly := PublishAgentRequest{Definition: definition("node-operations", "1.0.0", "platform")}
	if rec := do(t, h, http.MethodPut, "/internal/v1/agents/node-operations/versions/1.0.0", "runtime-token", platformOnly); rec.Code != http.StatusOK {
		t.Fatalf("publish 2: %d", rec.Code)
	}

	if rec := do(t, h, http.MethodGet, "/api/v1/agents", "", nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("read without sign-in: %d", rec.Code)
	}
	var list struct {
		Agents []agentSummary `json:"agents"`
	}
	rec := do(t, h, http.MethodGet, "/api/v1/agents", token(t, "customer"), nil)
	_ = json.Unmarshal(rec.Body.Bytes(), &list)
	if rec.Code != http.StatusOK || len(list.Agents) != 1 || list.Agents[0].ID != "sre-orchestrator" {
		t.Fatalf("customer list: %d %s", rec.Code, rec.Body)
	}
	if list.Agents[0].Identity != "spiffe://tcr/agent/sre-orchestrator" {
		t.Fatalf("identity %q", list.Agents[0].Identity)
	}
	rec = do(t, h, http.MethodGet, "/api/v1/agents", token(t, "super_admin"), nil)
	_ = json.Unmarshal(rec.Body.Bytes(), &list)
	if len(list.Agents) != 2 {
		t.Fatalf("staff list: %s", rec.Body)
	}
	if rec := do(t, h, http.MethodGet, "/api/v1/agents/node-operations", token(t, "customer"), nil); rec.Code != http.StatusNotFound {
		t.Fatalf("customer reading a platform agent: %d", rec.Code)
	}

	var card domain.AgentCard
	rec = do(t, h, http.MethodGet, "/api/v1/agents/sre-orchestrator/.well-known/agent-card.json", token(t, "customer"), nil)
	if err := json.Unmarshal(rec.Body.Bytes(), &card); err != nil || card.Name != "Agent sre-orchestrator" || card.URL != "http://agent-runtime:8111" || card.ProtocolVersion == "" || card.Extension.Identity == "" {
		t.Fatalf("card: %d %s", rec.Code, rec.Body)
	}

	server := domain.MCPServer{Name: "platform-tools", Owner: "Platform SRE", Scope: []string{"platform"}, Tools: []domain.MCPTool{{Name: "get_x", Effect: "read"}}}
	if rec := do(t, h, http.MethodPut, "/internal/v1/mcp-servers/platform-tools", "runtime-token", server); rec.Code != http.StatusOK {
		t.Fatalf("publish mcp: %d %s", rec.Code, rec.Body)
	}
	if rec := do(t, h, http.MethodPut, "/internal/v1/models", "runtime-token", map[string]any{"models": []domain.ModelEntry{{Ref: "anthropic/claude-sonnet-5-5", Tiers: []string{"standard"}}}}); rec.Code != http.StatusOK {
		t.Fatalf("publish models: %d %s", rec.Code, rec.Body)
	}
	if rec := do(t, h, http.MethodGet, "/api/v1/mcp-servers", token(t, "customer"), nil); rec.Code != http.StatusForbidden {
		t.Fatalf("customer reading mcp servers: %d", rec.Code)
	}
	rec = do(t, h, http.MethodGet, "/api/v1/models", token(t, "super_admin"), nil)
	var models struct {
		Models []domain.ModelEntry `json:"models"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &models)
	if len(models.Models) != 1 || models.Models[0].Provider != "anthropic" || models.Models[0].PublishedBy != "kubeopera-core/agent-runtime" {
		t.Fatalf("models: %s", rec.Body)
	}
}
