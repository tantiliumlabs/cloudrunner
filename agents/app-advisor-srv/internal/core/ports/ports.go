package ports

import (
	"context"

	"github.com/tantiliumlabs/cloudrunner/agents/app-advisor-srv/internal/core/domain"
)

// ProfileRepository manages application domain profiles.
type ProfileRepository interface {
	UpsertProfile(ctx context.Context, p *domain.AppProfile) error
	GetProfile(ctx context.Context, appID string) (*domain.AppProfile, error)
	ListProfiles(ctx context.Context) ([]*domain.AppProfile, error)
}

// AdviceRepository manages advice items for applications.
type AdviceRepository interface {
	CreateAdvice(ctx context.Context, a *domain.AppAdvice) error
	GetAdvice(ctx context.Context, id string) (*domain.AppAdvice, error)
	ListAdvice(ctx context.Context, appID string, status domain.AdviceStatus, limit int) ([]*domain.AppAdvice, error)
	UpdateAdviceStatus(ctx context.Context, id string, status domain.AdviceStatus) error
}

// SessionRepository manages chat sessions and their messages.
type SessionRepository interface {
	CreateSession(ctx context.Context, s *domain.AdvisorSession) error
	GetSession(ctx context.Context, id string) (*domain.AdvisorSession, error)
	ListSessions(ctx context.Context, appID string) ([]*domain.AdvisorSession, error)
	CloseSession(ctx context.Context, id string) error
	AppendMessage(ctx context.Context, m *domain.SessionMessage) error
	GetMessages(ctx context.Context, sessionID string) ([]*domain.SessionMessage, error)
}

// AIAdvisor generates domain-aware advice and streams chat responses using Claude.
type AIAdvisor interface {
	ClassifyDomain(ctx context.Context, app *domain.DiscoveredApp) (domain.DomainType, float32, error)
	GenerateAdvice(ctx context.Context, profile *domain.AppProfile, live *domain.AppLiveData) ([]*domain.AppAdvice, error)
	StreamChat(ctx context.Context, profile *domain.AppProfile, messages []*domain.SessionMessage, query string, sink chan<- string) error
	ValidateChange(ctx context.Context, profile *domain.AppProfile, proposedChange string) (*domain.AppAdvice, error)
}

// LiveDataFetcher retrieves real-time app telemetry from the vCluster.
type LiveDataFetcher interface {
	FetchAppLiveData(ctx context.Context, appName, namespace string) (*domain.AppLiveData, error)
}

// AppDiscoverer scans the vCluster K8s API for deployed workloads.
type AppDiscoverer interface {
	DiscoverApps(ctx context.Context) ([]*domain.DiscoveredApp, error)
}
