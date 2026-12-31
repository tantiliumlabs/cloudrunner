package services

import (
	"context"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/tantiliumlabs/cloudrunner/services/incident-manager/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/services/incident-manager/internal/core/ports"
)

// changeLookback is how far before an incident's start a change to the app
// is shown on its timeline.
const changeLookback = 30 * time.Minute

// AppSignal is one health change of a tenant app, from kubeopera-api's
// app.signal.
type AppSignal struct {
	SignalID     string
	Kind         string // image_pull_failed | oom_killed | crash_loop | unavailable | recovered
	Severity     string
	TenantID     string
	CloudSpaceID string
	AppID        string
	AppName      string
	Namespace    string // the vCluster's host namespace
	Summary      string
	Evidence     []domain.Evidence
	DetectedAt   time.Time
}

const (
	signalRecovered = "recovered"
	// signalMemoryForecast says the app will run out of memory, before it has.
	signalMemoryForecast = "alert_memory_forecast"
	changeDeleted        = "delete"
)

// AppSignalService keeps one open incident per tenant app: the first bad
// signal opens it, later signals and app changes are added to its timeline.
// Recovery is recorded but never resolves the incident by itself. Deleting the
// app does: nobody could act on the incident any more.
type AppSignalService struct {
	incidentSvc *IncidentService
	repo        ports.Repository
	apps        ports.AppIncidentRepository
	agents      ports.AgentRuns // nil: no investigations
}

// WithAgents has an agent investigate failures that are predicted, while
// there is still time to prevent them.
func (s *AppSignalService) WithAgents(a ports.AgentRuns) *AppSignalService {
	s.agents = a
	return s
}

func NewAppSignalService(incidentSvc *IncidentService, repo ports.Repository, apps ports.AppIncidentRepository) *AppSignalService {
	return &AppSignalService{incidentSvc: incidentSvc, repo: repo, apps: apps}
}

// ProcessSignal opens or updates the app's incident.
func (s *AppSignalService) ProcessSignal(ctx context.Context, sig AppSignal) error {
	if sig.AppID == "" {
		return nil
	}
	if sig.DetectedAt.IsZero() {
		sig.DetectedAt = time.Now().UTC()
	}
	open, err := s.apps.FindOpenAppIncident(ctx, sig.AppID)
	if err != nil {
		return fmt.Errorf("find open incident: %w", err)
	}

	if sig.Kind == signalRecovered {
		if open == nil {
			return nil
		}
		return s.appendSignal(ctx, open.ID, sig)
	}

	if open != nil {
		if severityRank(domain.Severity(sig.Severity)) > severityRank(open.Severity) {
			open.Severity = domain.Severity(sig.Severity)
			if err := s.repo.UpdateIncident(ctx, open); err != nil {
				return fmt.Errorf("raise severity: %w", err)
			}
		}
		if err := s.appendSignal(ctx, open.ID, sig); err != nil {
			return err
		}
		s.investigate(ctx, open.ID, sig)
		return nil
	}

	severity := domain.Severity(sig.Severity)
	if severityRank(severity) == 0 {
		severity = domain.SeverityHigh
	}
	inc := &domain.Incident{
		Title:           signalTitle(sig.AppName, sig.Kind),
		Description:     sig.Summary,
		Severity:        severity,
		Status:          domain.StatusOpen,
		Category:        signalCategory(sig.Kind),
		Namespace:       sig.Namespace,
		AffectedService: sig.AppName,
		SourceEventIDs:  []string{sig.SignalID},
		CreatedAt:       sig.DetectedAt,
		AppID:           sig.AppID,
		AppName:         sig.AppName,
		TenantID:        sig.TenantID,
		CloudSpaceID:    sig.CloudSpaceID,
		Summary:         sig.Summary,
		SummaryEvidence: sig.Evidence,
	}
	if err := s.incidentSvc.Create(ctx, inc); err != nil {
		return err
	}
	if err := s.appendSignal(ctx, inc.ID, sig); err != nil {
		return err
	}

	// What changed shortly before: the likeliest cause, shown first.
	changes, err := s.apps.ListAppChanges(ctx, sig.AppID, sig.DetectedAt.Add(-changeLookback), sig.DetectedAt)
	if err != nil {
		return fmt.Errorf("list recent changes: %w", err)
	}
	for i := range changes {
		if err := s.repo.AppendEvent(ctx, changeEvent(inc.ID, &changes[i])); err != nil {
			return err
		}
	}
	s.investigate(ctx, inc.ID, sig)
	return nil
}

// investigate starts an agent run for a predicted failure and links it from
// the timeline. It never fails the signal: the incident and its rule-based
// fix stand without it.
func (s *AppSignalService) investigate(ctx context.Context, incidentID string, sig AppSignal) {
	if s.agents == nil || sig.Kind != signalMemoryForecast {
		return
	}
	res, err := s.agents.Investigate(ctx, ports.Investigation{
		ID: sig.SignalID, Namespace: sig.Namespace, AppName: sig.AppName, Metric: "memory_forecast",
		Severity: sig.Severity, Message: sig.Summary, DetectedAt: sig.DetectedAt,
	})
	if err != nil {
		log.Printf("[incidents] incident=%s: agent run not started: %v", incidentID, err)
		return
	}
	if res.RunID == "" {
		log.Printf("[incidents] incident=%s: agent run not started: %s %s", incidentID, res.Status, res.Reason)
		return
	}
	if err := s.repo.AppendEvent(ctx, &domain.IncidentEvent{
		ID: uuid.New().String(), IncidentID: incidentID, EventType: "investigation",
		Message: "An AI agent is looking for the cause. It can suggest a fix, but only you can approve it.",
		Author:  "system", Metadata: map[string]interface{}{"run_id": res.RunID}, OccurredAt: time.Now().UTC(),
	}); err != nil {
		log.Printf("[incidents] incident=%s run=%s: timeline: %v", incidentID, res.RunID, err)
	}
}

// ProcessDeploy records an app change and, when the app has an open
// incident, adds it to that incident's timeline.
func (s *AppSignalService) ProcessDeploy(ctx context.Context, c domain.AppChange) error {
	if c.AppID == "" || c.EventID == "" {
		return nil
	}
	if c.OccurredAt.IsZero() {
		c.OccurredAt = time.Now().UTC()
	}
	inserted, err := s.apps.SaveAppChange(ctx, &c)
	if err != nil {
		return fmt.Errorf("save app change: %w", err)
	}
	// A redelivered delete still goes on: it may be retrying a failed resolve,
	// and once resolved there's no open incident left to repeat it on.
	if !inserted && c.Kind != changeDeleted {
		return nil // redelivered
	}
	open, err := s.apps.FindOpenAppIncident(ctx, c.AppID)
	if err != nil || open == nil {
		return err
	}
	if err := s.repo.AppendEvent(ctx, changeEvent(open.ID, &c)); err != nil {
		return err
	}
	if c.Kind != changeDeleted {
		return nil
	}
	by := c.ActorEmail
	if by == "" {
		by = "system"
	}
	return s.incidentSvc.Resolve(ctx, open.ID, by)
}

func (s *AppSignalService) appendSignal(ctx context.Context, incidentID string, sig AppSignal) error {
	evidence := make([]interface{}, 0, len(sig.Evidence))
	for _, e := range sig.Evidence {
		evidence = append(evidence, map[string]interface{}{"kind": e.Kind, "label": e.Label, "ref": e.Ref})
	}
	return s.repo.AppendEvent(ctx, &domain.IncidentEvent{
		ID:         uuid.New().String(),
		IncidentID: incidentID,
		EventType:  "signal",
		Message:    sig.Summary,
		Author:     "system",
		Metadata:   map[string]interface{}{"kind": sig.Kind, "signal_id": sig.SignalID, "severity": sig.Severity, "evidence": evidence},
		OccurredAt: sig.DetectedAt,
	})
}

func changeEvent(incidentID string, c *domain.AppChange) *domain.IncidentEvent {
	meta := map[string]interface{}{"kind": c.Kind, "deploy_event_id": c.EventID}
	for k, v := range map[string]string{"version": c.Version, "image": c.Image, "commit": c.CommitSHA, "actor_email": c.ActorEmail} {
		if v != "" {
			meta[k] = v
		}
	}
	author := c.ActorEmail
	if author == "" {
		author = "system"
	}
	return &domain.IncidentEvent{
		ID:         uuid.New().String(),
		IncidentID: incidentID,
		EventType:  "change",
		Message:    changeMessage(c),
		Author:     author,
		Metadata:   meta,
		OccurredAt: c.OccurredAt,
	}
}

func changeMessage(c *domain.AppChange) string {
	what := c.Version
	if what == "" {
		what = c.Image
	}
	var msg string
	switch c.Kind {
	case "create":
		msg = c.AppName + " was created"
	case "rollback":
		msg = c.AppName + " was rolled back"
	case "scale":
		msg = c.AppName + " was resized"
	case "image":
		msg = c.AppName + " got a new image"
	case changeDeleted:
		msg = c.AppName + " was deleted"
		what = ""
	default:
		msg = c.AppName + " was updated"
	}
	if what != "" && c.Kind != "scale" {
		msg += " to " + what
	}
	if c.ActorEmail != "" {
		msg += " by " + c.ActorEmail
	}
	return msg
}

// signalCategory is performance for an SLO burn and most alert rules (the app
// may be up but slow or failing some requests), pod_crash for the rest.
func signalCategory(kind string) domain.IncidentCategory {
	switch kind {
	case "slo_burn", "alert_error_rate", "alert_latency_p95", "alert_cpu", "alert_memory", signalMemoryForecast:
		return domain.CategoryPerformance
	}
	return domain.CategoryPodCrash
}

func signalTitle(appName, kind string) string {
	switch kind {
	case "image_pull_failed":
		return appName + " can't download its image"
	case "oom_killed":
		return appName + " is running out of memory"
	case "crash_loop":
		return appName + " keeps crashing"
	case "unavailable":
		return appName + " is down"
	case "job_failed":
		return appName + "'s last run failed"
	case "slo_burn":
		return appName + " is using its error budget too fast"
	// The tenant's own alert rules.
	case "alert_app_down":
		return appName + " isn't answering"
	case "alert_error_rate":
		return appName + " is failing requests"
	case "alert_latency_p95":
		return appName + " is slow"
	case "alert_cpu":
		return appName + " is close to its CPU limit"
	case "alert_memory":
		return appName + " is close to its memory limit"
	case signalMemoryForecast:
		return appName + " is going to run out of memory"
	case "alert_restarts":
		return appName + " keeps restarting"
	}
	return appName + ": " + strings.ReplaceAll(kind, "_", " ")
}

func severityRank(s domain.Severity) int {
	switch s {
	case domain.SeverityLow:
		return 1
	case domain.SeverityMedium:
		return 2
	case domain.SeverityHigh:
		return 3
	case domain.SeverityCritical:
		return 4
	}
	return 0
}
