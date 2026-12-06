package services

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/tantiliumlabs/cloudrunner/services/slo-manager/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/services/slo-manager/internal/core/ports"
)

var ErrInvalid = errors.New("invalid SLO")

// Burn-rate alerting (Google SRE workbook): a fast burn of 14.4x over 1h
// and 5m pages; a slow burn of 6x over 6h and 30m warns.
const (
	fastBurn    = 14.4
	slowBurn    = 6.0
	atRiskBurn  = 2.0
	alertPeriod = 6 * time.Hour
)

type SLOService struct {
	repo     ports.SLORepository
	prom     ports.MetricsClient
	notifier ports.Notifier // nil: alerts are only logged
	logf     func(format string, args ...any)
	now      func() time.Time
}

func NewSLOService(repo ports.SLORepository, prom ports.MetricsClient) *SLOService {
	return &SLOService{repo: repo, prom: prom, logf: func(string, ...any) {}, now: time.Now}
}

// WithNotifier sends burn alerts to on-call.
func (s *SLOService) WithNotifier(n ports.Notifier, logf func(string, ...any)) *SLOService {
	s.notifier = n
	if logf != nil {
		s.logf = logf
	}
	return s
}

// Validate checks an SLO's settings and fills defaults.
func Validate(slo *domain.SLO) error {
	slo.Name = strings.TrimSpace(slo.Name)
	slo.Service = strings.TrimSpace(slo.Service)
	switch {
	case slo.Name == "":
		return fmt.Errorf("%w: name is required", ErrInvalid)
	case slo.Service == "":
		return fmt.Errorf("%w: service is required", ErrInvalid)
	case slo.Target <= 0.5 || slo.Target >= 1:
		return fmt.Errorf("%w: target must be between 0.5 and 1 (e.g. 0.999)", ErrInvalid)
	}
	switch slo.Type {
	case domain.SLOTypeAvailability, domain.SLOTypeLatency, domain.SLOTypeErrorRate, domain.SLOTypeThroughput:
	case "":
		slo.Type = domain.SLOTypeAvailability
	default:
		return fmt.Errorf("%w: unknown type %q", ErrInvalid, slo.Type)
	}
	if slo.WindowDays == 0 {
		slo.WindowDays = 30
	}
	if slo.WindowDays < 1 || slo.WindowDays > 90 {
		return fmt.Errorf("%w: window must be 1 to 90 days", ErrInvalid)
	}
	counters := slo.GoodQuery != "" || slo.TotalQuery != ""
	switch {
	case counters && (slo.GoodQuery == "" || slo.TotalQuery == ""):
		return fmt.Errorf("%w: good_query and total_query go together", ErrInvalid)
	case counters && (!strings.Contains(slo.GoodQuery, domain.WindowPlaceholder) || !strings.Contains(slo.TotalQuery, domain.WindowPlaceholder)):
		return fmt.Errorf("%w: good_query and total_query must use %s for the range", ErrInvalid, domain.WindowPlaceholder)
	case !counters && strings.TrimSpace(slo.PromQuery) == "":
		return fmt.Errorf("%w: give good_query and total_query, or prom_query", ErrInvalid)
	}
	return nil
}

func (s *SLOService) Create(ctx context.Context, slo *domain.SLO) error {
	if err := Validate(slo); err != nil {
		return err
	}
	now := s.now().UTC()
	if slo.ID == "" {
		slo.ID = uuid.NewString()
	}
	slo.Enabled = true
	slo.CreatedAt, slo.UpdatedAt = now, now
	return s.repo.Save(ctx, slo)
}

// Update replaces an SLO's settings; ID and creation time stay.
func (s *SLOService) Update(ctx context.Context, id string, in *domain.SLO) (*domain.SLO, error) {
	cur, err := s.repo.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	in.ID, in.CreatedAt, in.UpdatedAt = cur.ID, cur.CreatedAt, s.now().UTC()
	if err := Validate(in); err != nil {
		return nil, err
	}
	if err := s.repo.Update(ctx, in); err != nil {
		return nil, err
	}
	return in, nil
}

func (s *SLOService) Delete(ctx context.Context, id string) error {
	if _, err := s.repo.Get(ctx, id); err != nil {
		return err
	}
	return s.repo.Delete(ctx, id)
}

func (s *SLOService) Get(ctx context.Context, id string) (*domain.SLO, error) {
	return s.repo.Get(ctx, id)
}

func (s *SLOService) List(ctx context.Context, namespace string) ([]domain.SLO, error) {
	return s.repo.List(ctx, namespace)
}

func (s *SLOService) History(ctx context.Context, id string, days int) ([]domain.Evaluation, error) {
	if _, err := s.repo.Get(ctx, id); err != nil {
		return nil, err
	}
	if days <= 0 || days > 90 {
		days = 30
	}
	return s.repo.Evaluations(ctx, id, s.now().UTC().Add(-time.Duration(days)*24*time.Hour))
}

func (s *SLOService) GetStatus(ctx context.Context, id string) (*domain.SLOStatus, error) {
	slo, err := s.repo.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	return s.evaluate(ctx, slo), nil
}

func (s *SLOService) GetSummary(ctx context.Context, namespace string) (*domain.SLOSummary, error) {
	slos, err := s.repo.List(ctx, namespace)
	if err != nil {
		return nil, err
	}
	summary := &domain.SLOSummary{Total: len(slos), SLOs: []domain.SLOStatus{}}
	for i := range slos {
		st := s.evaluate(ctx, &slos[i])
		summary.SLOs = append(summary.SLOs, *st)
		switch st.Status {
		case domain.StatusBreaching:
			summary.Breaching++
		case domain.StatusAtRisk:
			summary.AtRisk++
		case domain.StatusNoData:
			summary.NoData++
		default:
			summary.Healthy++
		}
	}
	return summary, nil
}

// promRange is a PromQL range for d: "30d", "6h", "5m".
func promRange(d time.Duration) string {
	switch {
	case d%(24*time.Hour) == 0:
		return strconv.Itoa(int(d/(24*time.Hour))) + "d"
	case d%time.Hour == 0:
		return strconv.Itoa(int(d/time.Hour)) + "h"
	}
	return strconv.Itoa(int(d/time.Minute)) + "m"
}

// ratio is good/total over d for a counters SLO, or the SLI from
// PromQuery for the whole window. ok is false with nothing to count.
func (s *SLOService) ratio(ctx context.Context, slo *domain.SLO, d time.Duration) (float64, bool, error) {
	if !slo.UsesCounters() {
		v, ok, err := s.prom.QueryInstant(ctx, slo.PromQuery)
		if err != nil || !ok || math.IsNaN(v) {
			return 0, false, err
		}
		return math.Max(0, math.Min(1, v)), true, nil
	}
	r := promRange(d)
	total, ok, err := s.prom.QueryInstant(ctx, strings.ReplaceAll(slo.TotalQuery, domain.WindowPlaceholder, r))
	if err != nil || !ok || total <= 0 {
		return 0, false, err
	}
	good, _, err := s.prom.QueryInstant(ctx, strings.ReplaceAll(slo.GoodQuery, domain.WindowPlaceholder, r))
	if err != nil {
		return 0, false, err
	}
	return math.Max(0, math.Min(1, good/total)), true, nil
}

// burn is the error ratio over the budget.
func burn(sli, target float64) float64 {
	budget := 1 - target
	if budget <= 0 {
		return 0
	}
	return (1 - sli) / budget
}

func (s *SLOService) burnOver(ctx context.Context, slo *domain.SLO, d time.Duration) (*float64, error) {
	if !slo.UsesCounters() {
		return nil, nil
	}
	sli, ok, err := s.ratio(ctx, slo, d)
	if err != nil || !ok {
		return nil, err
	}
	b := burn(sli, slo.Target)
	return &b, nil
}

func (s *SLOService) evaluate(ctx context.Context, slo *domain.SLO) *domain.SLOStatus {
	st := &domain.SLOStatus{
		SLOID: slo.ID, Name: slo.Name, Service: slo.Service, Type: slo.Type, Target: slo.Target,
		WindowDays: slo.WindowDays, EvaluatedAt: s.now().UTC(),
	}
	sli, ok, err := s.ratio(ctx, slo, time.Duration(slo.WindowDays)*24*time.Hour)
	if err != nil {
		st.Error = "Prometheus couldn't be read"
	}
	if !ok {
		st.NoData, st.Status = true, domain.StatusNoData
		return st
	}
	st.CurrentSLI = sli
	st.BurnRate = burn(sli, slo.Target)
	st.ErrorBudget = 1 - st.BurnRate
	st.Breaching = sli < slo.Target
	st.Burn1h, _ = s.burnOver(ctx, slo, time.Hour)
	st.Burn6h, _ = s.burnOver(ctx, slo, 6*time.Hour)
	switch {
	case st.Breaching:
		st.Status = domain.StatusBreaching
	case (st.Burn6h != nil && *st.Burn6h >= atRiskBurn) || st.ErrorBudget < 0.25:
		st.Status = domain.StatusAtRisk
	default:
		st.Status = domain.StatusHealthy
	}
	return st
}

// BurnAlert is "critical", "high" or "".
func BurnAlert(b5m, b30m, b1h, b6h *float64) string {
	over := func(x, y *float64, rate float64) bool { return x != nil && y != nil && *x >= rate && *y >= rate }
	switch {
	case over(b1h, b5m, fastBurn):
		return "critical"
	case over(b6h, b30m, slowBurn):
		return "high"
	}
	return ""
}

// Run checks burn rates every minute and records every SLO once an hour.
func (s *SLOService) Run(ctx context.Context) {
	tick := time.NewTicker(time.Minute)
	defer tick.Stop()
	var lastHour time.Time
	for {
		s.CheckBurnOnce(ctx)
		if hour := s.now().UTC().Truncate(time.Hour); hour.After(lastHour) {
			lastHour = hour
			s.RecordOnce(ctx)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// RecordOnce stores this hour's evaluation of every enabled SLO.
func (s *SLOService) RecordOnce(ctx context.Context) {
	slos, err := s.repo.List(ctx, "")
	if err != nil {
		s.logf("slo: list failed: %v", err)
		return
	}
	hour := s.now().UTC().Truncate(time.Hour)
	var evals []domain.Evaluation
	for i := range slos {
		if !slos[i].Enabled {
			continue
		}
		st := s.evaluate(ctx, &slos[i])
		e := domain.Evaluation{SLOID: st.SLOID, Hour: hour, Burn1h: st.Burn1h, Burn6h: st.Burn6h}
		if !st.NoData {
			sli, rem := st.CurrentSLI, st.ErrorBudget
			e.SLI, e.BudgetRemaining = &sli, &rem
		}
		evals = append(evals, e)
	}
	if err := s.repo.RecordEvaluations(ctx, evals); err != nil {
		s.logf("slo: record evaluations failed: %v", err)
	}
}

// CheckBurnOnce alerts on-call about fast and slow burns.
func (s *SLOService) CheckBurnOnce(ctx context.Context) {
	slos, err := s.repo.List(ctx, "")
	if err != nil {
		s.logf("slo: list failed: %v", err)
		return
	}
	now := s.now().UTC()
	for i := range slos {
		slo := &slos[i]
		if !slo.Enabled || !slo.UsesCounters() {
			continue
		}
		var b [4]*float64
		failed := false
		for j, d := range []time.Duration{5 * time.Minute, 30 * time.Minute, time.Hour, 6 * time.Hour} {
			if b[j], err = s.burnOver(ctx, slo, d); err != nil {
				failed = true
				break
			}
		}
		if failed {
			continue
		}
		severity := BurnAlert(b[0], b[1], b[2], b[3])
		if severity == "" {
			continue
		}
		first, err := s.repo.MarkAlert(ctx, slo.ID, severity, now.Truncate(alertPeriod))
		if err != nil || !first {
			continue
		}
		rate := b[2]
		window := "hour"
		if severity == "high" {
			rate, window = b[3], "6 hours"
		}
		subject := fmt.Sprintf("[%s] %s is burning its error budget", strings.ToUpper(severity), slo.Name)
		body := fmt.Sprintf("%s (%s) has failed at %.0f times the rate its %.2f%% objective allows over the last %s.\n\n%s\n\nAt most one alert per severity every 6 hours.",
			slo.Name, slo.Service, *rate, slo.Target*100, window, slo.Description)
		s.logf("slo burn alert: %s %s", slo.ID, severity)
		if s.notifier != nil {
			if err := s.notifier.Notify(ctx, subject, body); err != nil {
				s.logf("slo: on-call notify failed: %v", err)
			}
		}
	}
}
