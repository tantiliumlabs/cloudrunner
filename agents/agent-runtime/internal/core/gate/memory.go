package gate

import (
	"context"
	"sort"
	"sync"
	"time"

	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/core/ports"
)

// MemoryRepository is an in-memory ApprovalRepository for tests and evals.
type MemoryRepository struct {
	mu   sync.Mutex
	rows map[string]domain.Approval
}

func NewMemoryRepository() *MemoryRepository {
	return &MemoryRepository{rows: map[string]domain.Approval{}}
}

func (m *MemoryRepository) CreateApproval(_ context.Context, a *domain.Approval) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.rows[a.ID] = *a
	return nil
}

func (m *MemoryRepository) GetApproval(_ context.Context, id string) (*domain.Approval, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	a, ok := m.rows[id]
	if !ok {
		return nil, domain.ErrApprovalNotFound
	}
	return &a, nil
}

func (m *MemoryRepository) ListApprovals(_ context.Context, f ports.ApprovalFilter) ([]*domain.Approval, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []*domain.Approval
	for _, a := range m.rows {
		if (f.Status == "" || a.Status == f.Status) && (f.TenantID == "" || a.TenantID == f.TenantID) && (f.RunID == "" || a.RunID == f.RunID) {
			cp := a
			out = append(out, &cp)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	return out, nil
}

func (m *MemoryRepository) TransitionApproval(_ context.Context, id string, from, to domain.ApprovalStatus, decidedBy, note, result string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	a, ok := m.rows[id]
	if !ok || a.Status != from {
		return domain.ErrApprovalNotPending
	}
	a.Status = to
	if decidedBy != "" {
		a.DecidedBy = decidedBy
		now := time.Now().UTC()
		a.DecidedAt = &now
	}
	if note != "" {
		a.DecisionNote = note
	}
	if result != "" {
		a.Result = result
	}
	m.rows[id] = a
	return nil
}
