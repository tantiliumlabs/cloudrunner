package postgres

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/uptrace/bun"

	"github.com/tantiliumlabs/cloudrunner/agents/app-advisor-srv/internal/core/domain"
)

type Repository struct {
	db *bun.DB
}

func New(db *bun.DB) *Repository {
	return &Repository{db: db}
}

// ─── ProfileRepository ────────────────────────────────────────────────────────

func (r *Repository) UpsertProfile(ctx context.Context, p *domain.AppProfile) error {
	_, err := r.db.NewInsert().Model(p).
		On("CONFLICT (app_id) DO UPDATE SET " +
			"app_name=EXCLUDED.app_name, namespace=EXCLUDED.namespace, kind=EXCLUDED.kind, " +
			"domain_type=EXCLUDED.domain_type, classified_by=EXCLUDED.classified_by, " +
			"classification_conf=EXCLUDED.classification_conf, " +
			"business_description=EXCLUDED.business_description, " +
			"priorities=EXCLUDED.priorities, sla_target_ms=EXCLUDED.sla_target_ms, " +
			"peak_traffic_pattern=EXCLUDED.peak_traffic_pattern, updated_at=EXCLUDED.updated_at").
		Exec(ctx)
	return err
}

func (r *Repository) GetProfile(ctx context.Context, appID string) (*domain.AppProfile, error) {
	p := new(domain.AppProfile)
	err := r.db.NewSelect().Model(p).Where("app_id = ?", appID).Scan(ctx)
	if err != nil {
		return nil, err
	}
	return p, nil
}

func (r *Repository) ListProfiles(ctx context.Context) ([]*domain.AppProfile, error) {
	var profiles []*domain.AppProfile
	err := r.db.NewSelect().Model(&profiles).OrderExpr("updated_at DESC").Scan(ctx)
	return profiles, err
}

// ─── AdviceRepository ─────────────────────────────────────────────────────────

func (r *Repository) CreateAdvice(ctx context.Context, a *domain.AppAdvice) error {
	if a.ID == "" {
		a.ID = uuid.New().String()
	}
	if a.CreatedAt.IsZero() {
		a.CreatedAt = time.Now().UTC()
	}
	_, err := r.db.NewInsert().Model(a).Exec(ctx)
	return err
}

func (r *Repository) GetAdvice(ctx context.Context, id string) (*domain.AppAdvice, error) {
	a := new(domain.AppAdvice)
	err := r.db.NewSelect().Model(a).Where("id = ?", id).Scan(ctx)
	return a, err
}

func (r *Repository) ListAdvice(ctx context.Context, appID string, status domain.AdviceStatus, limit int) ([]*domain.AppAdvice, error) {
	var items []*domain.AppAdvice
	q := r.db.NewSelect().Model(&items).Where("app_id = ?", appID)
	if status != "" {
		q = q.Where("status = ?", string(status))
	}
	q = q.OrderExpr("generated_at DESC").Limit(limit)
	err := q.Scan(ctx)
	return items, err
}

func (r *Repository) UpdateAdviceStatus(ctx context.Context, id string, status domain.AdviceStatus) error {
	_, err := r.db.NewUpdate().Model((*domain.AppAdvice)(nil)).
		Set("status = ?", string(status)).
		Where("id = ?", id).
		Exec(ctx)
	return err
}

// ─── SessionRepository ────────────────────────────────────────────────────────

func (r *Repository) CreateSession(ctx context.Context, s *domain.AdvisorSession) error {
	_, err := r.db.NewInsert().Model(s).Exec(ctx)
	return err
}

func (r *Repository) GetSession(ctx context.Context, id string) (*domain.AdvisorSession, error) {
	s := new(domain.AdvisorSession)
	err := r.db.NewSelect().Model(s).Where("id = ?", id).Scan(ctx)
	return s, err
}

func (r *Repository) ListSessions(ctx context.Context, appID string) ([]*domain.AdvisorSession, error) {
	var sessions []*domain.AdvisorSession
	err := r.db.NewSelect().Model(&sessions).Where("app_id = ?", appID).
		OrderExpr("created_at DESC").Limit(20).Scan(ctx)
	return sessions, err
}

func (r *Repository) CloseSession(ctx context.Context, id string) error {
	now := time.Now().UTC()
	_, err := r.db.NewUpdate().Model((*domain.AdvisorSession)(nil)).
		Set("finished_at = ?", now).Where("id = ?", id).Exec(ctx)
	return err
}

func (r *Repository) AppendMessage(ctx context.Context, m *domain.SessionMessage) error {
	if m.ID == "" {
		m.ID = uuid.New().String()
	}
	if m.CreatedAt.IsZero() {
		m.CreatedAt = time.Now().UTC()
	}
	_, err := r.db.NewInsert().Model(m).Exec(ctx)
	return fmt.Errorf("append message: %w", err)
}

func (r *Repository) GetMessages(ctx context.Context, sessionID string) ([]*domain.SessionMessage, error) {
	var msgs []*domain.SessionMessage
	err := r.db.NewSelect().Model(&msgs).Where("session_id = ?", sessionID).
		OrderExpr("created_at ASC").Scan(ctx)
	return msgs, err
}
