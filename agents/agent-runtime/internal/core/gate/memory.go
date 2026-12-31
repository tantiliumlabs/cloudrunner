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
	mu    sync.Mutex
	rows  map[string]domain.Approval
	calls map[string]domain.ToolCallKey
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

// BeginCall and FinishCall make MemoryRepository a ports.CallLedger.
func (m *MemoryRepository) BeginCall(_ context.Context, c domain.ToolCallKey) (*domain.ToolCallKey, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.calls == nil {
		m.calls = map[string]domain.ToolCallKey{}
	}
	k := c.RunID + "/" + c.CallID
	if existing, ok := m.calls[k]; ok {
		return &existing, false, nil
	}
	c.Status = domain.ToolCallStarted
	m.calls[k] = c
	return &c, true, nil
}

func (m *MemoryRepository) FinishCall(_ context.Context, runID, callID, output string, isError bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	k := runID + "/" + callID
	c, ok := m.calls[k]
	if !ok {
		return nil
	}
	now := time.Now().UTC()
	c.Status, c.Output, c.IsError, c.FinishedAt = domain.ToolCallDone, output, isError, &now
	m.calls[k] = c
	return nil
}
