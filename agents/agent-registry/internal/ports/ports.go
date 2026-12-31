// Package ports are the registry's interfaces to storage and identity.
package ports

import (
	"context"

	"github.com/tantiliumlabs/cloudrunner/agents/agent-registry/internal/domain"
)

// Store keeps the catalogue.
type Store interface {
	// AgentVersion returns one published version.
	AgentVersion(ctx context.Context, id, version string) (*domain.AgentVersion, error)
	// InsertAgentVersion adds a version and, when current is true, makes it
	// the agent's current version, in one transaction.
	InsertAgentVersion(ctx context.Context, v domain.AgentVersion, current bool) error
	// CurrentVersion is the agent's current version string, or ErrNotFound.
	CurrentVersion(ctx context.Context, id string) (string, error)
	// Agents returns every agent at its current version.
	Agents(ctx context.Context) ([]domain.Agent, error)
	Agent(ctx context.Context, id string) (*domain.Agent, error)

	PutMCPServer(ctx context.Context, s domain.MCPServer) error
	MCPServers(ctx context.Context) ([]domain.MCPServer, error)
	MCPServer(ctx context.Context, name string) (*domain.MCPServer, error)

	PutModels(ctx context.Context, models []domain.ModelEntry) error
	Models(ctx context.Context) ([]domain.ModelEntry, error)

	Ping(ctx context.Context) error
}

// Publishers authenticates the workloads allowed to publish, by their
// Kubernetes service account token. It returns the publisher's name, such
// as kubeopera-core/agent-runtime.
type Publishers interface {
	Authenticate(ctx context.Context, bearer string) (string, error)
}
