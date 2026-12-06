package services

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/security-api/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/services/security-api/internal/core/ports"
)

// ScannerService decides when the cluster scanners run and keeps the
// cluster in line with that: on a timer, and right after every change.
type ScannerService struct {
	repo    ports.ScannerControlRepository
	runtime ports.ScannerRuntime
	now     func() time.Time
	// mu serialises changes so a manual start and a reconcile don't race.
	mu sync.Mutex
}

func NewScannerService(repo ports.ScannerControlRepository, runtime ports.ScannerRuntime) *ScannerService {
	return &ScannerService{repo: repo, runtime: runtime, now: time.Now}
}

// ScannerStatus is what the control page shows.
type ScannerStatus struct {
	domain.ScannerControl
	domain.ScannerDecision
	Now      time.Time             `json:"now"`
	Scanners []domain.ScannerState `json:"scanners"`
	// ApplyError is set when the last attempt to change the cluster failed.
	ApplyError string `json:"apply_error,omitempty"`
}

func (s *ScannerService) Status(ctx context.Context) (*ScannerStatus, error) {
	c, err := s.repo.GetScannerControl(ctx)
	if err != nil {
		return nil, err
	}
	return s.status(ctx, c, nil), nil
}

func (s *ScannerService) status(ctx context.Context, c *domain.ScannerControl, applyErr error) *ScannerStatus {
	now := s.now()
	st := &ScannerStatus{ScannerControl: *c, ScannerDecision: c.Decide(now), Now: now, Scanners: s.runtime.States(ctx)}
	if st.Override != nil && !now.Before(st.Override.Until) {
		st.Override = nil // expired; not worth showing
	}
	if applyErr != nil {
		st.ApplyError = applyErr.Error()
	}
	return st
}

// UpdateSchedule replaces the schedule, keeping any manual override.
func (s *ScannerService) UpdateSchedule(ctx context.Context, sched domain.ScannerSchedule, by string) (*ScannerStatus, error) {
	if err := sched.Validate(); err != nil {
		return nil, &ValidationError{Err: err}
	}
	return s.change(ctx, by, func(c domain.ScannerControl, _ time.Time) (domain.ScannerControl, error) {
		c.Schedule = sched
		return c, nil
	})
}

// Start runs the scanners now for d.
func (s *ScannerService) Start(ctx context.Context, d time.Duration, by string) (*ScannerStatus, error) {
	return s.change(ctx, by, func(c domain.ScannerControl, now time.Time) (domain.ScannerControl, error) {
		next, err := c.Start(now, d, by)
		if err != nil {
			return c, &ValidationError{Err: err}
		}
		return next, nil
	})
}

// Stop stops the scanners now.
func (s *ScannerService) Stop(ctx context.Context, by string) (*ScannerStatus, error) {
	return s.change(ctx, by, func(c domain.ScannerControl, now time.Time) (domain.ScannerControl, error) {
		return c.Stop(now, by), nil
	})
}

func (s *ScannerService) change(ctx context.Context, by string, fn func(domain.ScannerControl, time.Time) (domain.ScannerControl, error)) (*ScannerStatus, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, err := s.repo.GetScannerControl(ctx)
	if err != nil {
		return nil, err
	}
	now := s.now()
	next, err := fn(*c, now)
	if err != nil {
		return nil, err
	}
	next.UpdatedAt, next.UpdatedBy = now, by
	if err := s.repo.SaveScannerControl(ctx, &next); err != nil {
		return nil, err
	}
	applyErr := s.runtime.Apply(ctx, next.Decide(now).Run)
	if applyErr != nil {
		slog.Warn("scanner change saved but not applied yet", "error", applyErr)
	}
	return s.status(ctx, &next, applyErr), nil
}

// Reconcile brings the cluster in line with the stored decision.
func (s *ScannerService) Reconcile(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, err := s.repo.GetScannerControl(ctx)
	if err != nil {
		return err
	}
	return s.runtime.Apply(ctx, c.Decide(s.now()).Run)
}

// Run reconciles every interval until ctx ends. It also puts back any
// change made outside this service (a Helm upgrade resetting replicas).
func (s *ScannerService) Run(ctx context.Context, interval time.Duration) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		if err := s.Reconcile(ctx); err != nil && ctx.Err() == nil {
			slog.Warn("scanner reconcile failed", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// ValidationError is a request the caller can fix.
type ValidationError struct{ Err error }

func (e *ValidationError) Error() string { return e.Err.Error() }
func (e *ValidationError) Unwrap() error { return e.Err }
