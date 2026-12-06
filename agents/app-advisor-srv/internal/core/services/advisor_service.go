package services

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/tantiliumlabs/cloudrunner/agents/app-advisor-srv/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/agents/app-advisor-srv/internal/core/ports"
)

// AdvisorService orchestrates profile management, advice generation, and chat sessions.
type AdvisorService struct {
	profiles ports.ProfileRepository
	advice   ports.AdviceRepository
	sessions ports.SessionRepository
	ai       ports.AIAdvisor
	fetcher  ports.LiveDataFetcher
}

func NewAdvisorService(
	profiles ports.ProfileRepository,
	advice ports.AdviceRepository,
	sessions ports.SessionRepository,
	ai ports.AIAdvisor,
	fetcher ports.LiveDataFetcher,
) *AdvisorService {
	return &AdvisorService{
		profiles: profiles,
		advice:   advice,
		sessions: sessions,
		ai:       ai,
		fetcher:  fetcher,
	}
}

// UpsertProfile saves or updates a domain profile. User-provided overrides are always preserved.
func (s *AdvisorService) UpsertProfile(ctx context.Context, p *domain.AppProfile) (*domain.AppProfile, error) {
	if p.AppID == "" {
		return nil, fmt.Errorf("app_id is required")
	}
	now := time.Now().UTC()
	p.UpdatedAt = now
	if p.CreatedAt.IsZero() {
		p.CreatedAt = now
	}
	if p.ClassifiedBy == "" {
		p.ClassifiedBy = "user"
	}
	if err := s.profiles.UpsertProfile(ctx, p); err != nil {
		return nil, fmt.Errorf("upsert profile: %w", err)
	}
	return p, nil
}

// GetProfile retrieves the domain profile for an app.
func (s *AdvisorService) GetProfile(ctx context.Context, appID string) (*domain.AppProfile, error) {
	p, err := s.profiles.GetProfile(ctx, appID)
	if err != nil {
		return nil, fmt.Errorf("get profile: %w", err)
	}
	return p, nil
}

// ListProfiles returns all profiles in this tenant's vCluster.
func (s *AdvisorService) ListProfiles(ctx context.Context) ([]*domain.AppProfile, error) {
	return s.profiles.ListProfiles(ctx)
}

// GenerateProactiveAdvice fetches live data and produces domain-specific advice.
func (s *AdvisorService) GenerateProactiveAdvice(ctx context.Context, appID string) ([]*domain.AppAdvice, error) {
	profile, err := s.profiles.GetProfile(ctx, appID)
	if err != nil {
		return nil, fmt.Errorf("profile not found for app %s: %w", appID, err)
	}

	live, err := s.fetcher.FetchAppLiveData(ctx, profile.AppName, profile.Namespace)
	if err != nil {
		live = &domain.AppLiveData{AppID: appID, Namespace: profile.Namespace, FetchedAt: time.Now().UTC()}
	}

	items, err := s.ai.GenerateAdvice(ctx, profile, live)
	if err != nil {
		return nil, fmt.Errorf("generate advice: %w", err)
	}

	now := time.Now().UTC()
	for _, item := range items {
		item.ID = uuid.New().String()
		item.AppID = appID
		item.Mode = domain.AdviceModeProactive
		item.Status = domain.AdviceStatusActive
		item.GeneratedAt = now
		item.CreatedAt = now
		if err := s.advice.CreateAdvice(ctx, item); err != nil {
			return nil, fmt.Errorf("save advice: %w", err)
		}
	}
	return items, nil
}

// ListAdvice returns stored advice for an app.
func (s *AdvisorService) ListAdvice(ctx context.Context, appID string, status domain.AdviceStatus, limit int) ([]*domain.AppAdvice, error) {
	if limit <= 0 {
		limit = 20
	}
	return s.advice.ListAdvice(ctx, appID, status, limit)
}

// DismissAdvice marks an advice item as dismissed.
func (s *AdvisorService) DismissAdvice(ctx context.Context, id string) error {
	return s.advice.UpdateAdviceStatus(ctx, id, domain.AdviceStatusDismissed)
}

// ImplementAdvice marks an advice item as implemented.
func (s *AdvisorService) ImplementAdvice(ctx context.Context, id string) error {
	return s.advice.UpdateAdviceStatus(ctx, id, domain.AdviceStatusImplemented)
}

// StartSession creates a new chat or validation session.
func (s *AdvisorService) StartSession(ctx context.Context, appID string, mode domain.AdviceMode) (*domain.AdvisorSession, error) {
	sess := &domain.AdvisorSession{
		ID:        uuid.New().String(),
		AppID:     appID,
		Mode:      mode,
		CreatedAt: time.Now().UTC(),
	}
	if err := s.sessions.CreateSession(ctx, sess); err != nil {
		return nil, fmt.Errorf("create session: %w", err)
	}
	return sess, nil
}

// StreamQuery streams a chat response for a query. Writes text chunks to sink.
func (s *AdvisorService) StreamQuery(ctx context.Context, sessionID, query string, sink chan<- string) error {
	sess, err := s.sessions.GetSession(ctx, sessionID)
	if err != nil {
		return fmt.Errorf("session not found: %w", err)
	}

	profile, err := s.profiles.GetProfile(ctx, sess.AppID)
	if err != nil {
		return fmt.Errorf("profile not found: %w", err)
	}

	msgs, err := s.sessions.GetMessages(ctx, sessionID)
	if err != nil {
		return fmt.Errorf("get messages: %w", err)
	}

	// Persist user message
	userMsg := &domain.SessionMessage{
		ID:        uuid.New().String(),
		SessionID: sessionID,
		Role:      "user",
		Content:   query,
		CreatedAt: time.Now().UTC(),
	}
	_ = s.sessions.AppendMessage(ctx, userMsg)

	// Stream response, collecting full text for persistence
	var fullResponse string
	wrappedSink := make(chan string, 64)
	go func() {
		for chunk := range wrappedSink {
			fullResponse += chunk
			sink <- chunk
		}
	}()

	if err := s.ai.StreamChat(ctx, profile, msgs, query, wrappedSink); err != nil {
		return err
	}
	close(wrappedSink)

	// Persist assistant response
	assistantMsg := &domain.SessionMessage{
		ID:        uuid.New().String(),
		SessionID: sessionID,
		Role:      "assistant",
		Content:   fullResponse,
		CreatedAt: time.Now().UTC(),
	}
	_ = s.sessions.AppendMessage(ctx, assistantMsg)

	return nil
}

// ValidateChange generates a validation advice item for a proposed configuration change.
func (s *AdvisorService) ValidateChange(ctx context.Context, appID, proposedChange string) (*domain.AppAdvice, error) {
	profile, err := s.profiles.GetProfile(ctx, appID)
	if err != nil {
		return nil, fmt.Errorf("profile not found: %w", err)
	}
	item, err := s.ai.ValidateChange(ctx, profile, proposedChange)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	item.ID = uuid.New().String()
	item.AppID = appID
	item.Mode = domain.AdviceModeValidation
	item.Status = domain.AdviceStatusActive
	item.GeneratedAt = now
	item.CreatedAt = now
	if err := s.advice.CreateAdvice(ctx, item); err != nil {
		return nil, fmt.Errorf("save validation advice: %w", err)
	}
	return item, nil
}
