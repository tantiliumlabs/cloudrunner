package services

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/rca-engine/internal/adapters/repository/postgres"
	"github.com/tantiliumlabs/cloudrunner/services/rca-engine/internal/adapters/upstream"
	"github.com/tantiliumlabs/cloudrunner/services/rca-engine/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/services/rca-engine/internal/llm"
)

var (
	// ErrIncidentNotFound means the incident doesn't exist or the caller
	// can't see it; the two are deliberately not told apart.
	ErrIncidentNotFound = errors.New("incident not found")
	ErrReportNotFound   = errors.New("report not found")
)

// Caller is who asked for the analysis. Incident-scoped reads go to
// incident-manager as the caller, so its tenant checks apply here too.
type Caller struct {
	Authorization string // the caller's Authorization header, forwarded
	Customer      bool   // a tenant user rather than platform staff
}

type reportStore interface {
	SaveReport(ctx context.Context, report *domain.RCAReport) error
	GetReport(ctx context.Context, id string) (*domain.RCAReport, error)
	GetReportByIncident(ctx context.Context, incidentID string) (*domain.RCAReport, error)
	ListChanges(ctx context.Context, clusterID string, limit int) ([]domain.ChangeEvent, error)
}

type RCAService struct {
	repo     reportStore
	urls     *upstream.ServiceURLs
	complete func(ctx context.Context, prompt string) (string, error)

	// incidentScope (RCA_INCIDENT_SCOPE=on) analyses an incident that names
	// its namespace from that incident's own app, events and logs only, and
	// never gives a tenant cluster-wide signals.
	incidentScope bool
}

func NewRCAService(repo *postgres.Repository, urls *upstream.ServiceURLs) *RCAService {
	s := &RCAService{urls: urls}
	if repo != nil {
		s.repo = repo
	}
	// The model gateway picks the model for the fast tier (LLM_TIER_FAST,
	// default Claude Haiku) and falls back down that list on an outage. A
	// configuration error surfaces on the first analysis, not at startup.
	gateway, gwErr := llm.NewRouterFromEnv()
	s.complete = func(ctx context.Context, prompt string) (string, error) {
		if gwErr != nil {
			return "", fmt.Errorf("model gateway: %w", gwErr)
		}
		// 4096 leaves room for adaptive thinking ahead of the JSON answer.
		out, err := llm.Complete(ctx, gateway, llm.TierFast, "", prompt, 4096)
		if err != nil {
			return "", fmt.Errorf("llm: %w", err)
		}
		return out, nil
	}
	return s
}

// WithIncidentScope turns on incident-scoped analysis.
func (s *RCAService) WithIncidentScope(on bool) *RCAService {
	s.incidentScope = on
	return s
}

func (s *RCAService) RunRCA(ctx context.Context, incidentID string, caller Caller) (*domain.RCAReport, error) {
	if !s.incidentScope {
		return s.runClusterRCA(ctx, incidentID)
	}
	inc, err := s.loadIncident(ctx, incidentID, caller)
	switch {
	case errors.Is(err, ErrIncidentNotFound):
		return nil, err
	case err != nil && caller.Customer:
		return nil, err
	case err != nil:
		return s.runClusterRCA(ctx, incidentID)
	}
	// Staff analysing an incident with no namespace keep the cluster-wide
	// view; a tenant never gets it.
	if inc.Namespace == "" && !caller.Customer {
		return s.runClusterRCA(ctx, incidentID)
	}
	return s.runIncidentRCA(ctx, inc, caller)
}

func (s *RCAService) runClusterRCA(ctx context.Context, incidentID string) (*domain.RCAReport, error) {
	// Parallel fetch of all signals
	type result struct {
		data []byte
		err  error
	}
	anomalyCh := make(chan result, 1)
	logCh := make(chan result, 1)
	incidentCh := make(chan result, 1)

	go func() {
		d, err := upstream.FetchJSON(ctx, s.urls.AnomalyDetector+"/api/v1/anomalies?limit=20")
		anomalyCh <- result{d, err}
	}()
	go func() {
		d, err := upstream.FetchJSON(ctx, s.urls.LogGateway+"/api/v1/logs/patterns?limit=20")
		logCh <- result{d, err}
	}()
	go func() {
		d, err := upstream.FetchJSON(ctx, s.urls.IncidentManager+"/api/v1/incidents/"+incidentID)
		incidentCh <- result{d, err}
	}()

	ar, lr, ir := <-anomalyCh, <-logCh, <-incidentCh

	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("[%s] RCA requested for incident %s\n\n", time.Now().Format(time.RFC3339), incidentID))
	if ir.err == nil {
		sb.WriteString("## Incident\n")
		sb.Write(ir.data)
		sb.WriteString("\n\n")
	}
	if ar.err == nil {
		sb.WriteString("## Recent Anomalies\n")
		sb.Write(ar.data)
		sb.WriteString("\n\n")
	}
	if lr.err == nil {
		sb.WriteString("## Log Patterns\n")
		sb.Write(lr.data)
		sb.WriteString("\n\n")
	}

	prompt := `You are an SRE expert performing root cause analysis.

Given the following signals, identify the root cause and contributing factors.

` + sb.String() + `

Respond ONLY with valid JSON:
{
  "root_cause": "...",
  "contributing_factors": [{"factor":"...","confidence":0.9,"evidence":"..."}],
  "confidence": 0.85
}`

	raw, err := s.complete(ctx, prompt)
	if err != nil {
		return nil, err
	}
	parsed := parseAnswer(raw)

	report := &domain.RCAReport{
		IncidentID:          incidentID,
		RootCause:           parsed.RootCause,
		ContributingFactors: parsed.ContributingFactors,
		Confidence:          parsed.Confidence,
		Timeline:            sb.String(),
		Scope:               domain.ScopeCluster,
	}
	return report, s.save(ctx, report)
}

// incident is the part of incident-manager's incident the analysis reads.
type incident struct {
	ID              string            `json:"id"`
	Title           string            `json:"title"`
	Description     string            `json:"description"`
	Severity        string            `json:"severity"`
	Status          string            `json:"status"`
	Namespace       string            `json:"namespace"`
	AppID           string            `json:"app_id"`
	AppName         string            `json:"app_name"`
	Summary         string            `json:"summary"`
	SummaryEvidence []domain.Evidence `json:"summary_evidence"`
	CreatedAt       time.Time         `json:"created_at"`
}

type timelineEvent struct {
	ID         string    `json:"id"`
	EventType  string    `json:"event_type"`
	Message    string    `json:"message"`
	OccurredAt time.Time `json:"occurred_at"`
}

type logLine struct {
	Timestamp time.Time `json:"timestamp"`
	Message   string    `json:"message"`
}

const (
	maxTimelineEvidence = 20
	maxLogLines         = 40
	maxLogLineChars     = 300
)

func (s *RCAService) loadIncident(ctx context.Context, incidentID string, caller Caller) (*incident, error) {
	data, err := upstream.FetchAs(ctx, s.incidentURL(incidentID), caller.Authorization)
	if err != nil {
		var se *upstream.StatusError
		if errors.As(err, &se) && (se.Status == 404 || se.Status == 403) {
			return nil, ErrIncidentNotFound
		}
		return nil, fmt.Errorf("load incident: %w", err)
	}
	var inc incident
	if err := json.Unmarshal(data, &inc); err != nil || inc.ID == "" {
		return nil, fmt.Errorf("load incident: unexpected response")
	}
	return &inc, nil
}

func (s *RCAService) incidentURL(id string) string {
	return s.urls.IncidentManager + "/api/v1/incidents/" + url.PathEscape(id)
}

func (s *RCAService) runIncidentRCA(ctx context.Context, inc *incident, caller Caller) (*domain.RCAReport, error) {
	var events []timelineEvent
	if d, err := upstream.FetchAs(ctx, s.incidentURL(inc.ID)+"/timeline", caller.Authorization); err == nil {
		var t struct {
			Events []timelineEvent `json:"events"`
		}
		if json.Unmarshal(d, &t) == nil {
			events = t.Events
		}
	}
	// Only the app's own logs: the namespace is the tenant's vCluster and the
	// service label narrows it to this app.
	var logs []logLine
	if inc.Namespace != "" && inc.AppName != "" {
		q := url.Values{"namespace": {inc.Namespace}, "service": {inc.AppName}}
		if d, err := upstream.FetchAs(ctx, s.urls.LogGateway+"/api/v1/logs/context?"+q.Encode(), ""); err == nil {
			var r struct {
				Lines []logLine `json:"lines"`
			}
			if json.Unmarshal(d, &r) == nil {
				logs = r.Lines
			}
		}
	}
	if len(logs) > maxLogLines {
		logs = logs[:maxLogLines]
	}

	evidence := buildEvidence(inc, events, len(logs))
	prompt := incidentPrompt(inc, evidence, logs)
	raw, err := s.complete(ctx, prompt)
	if err != nil {
		return nil, err
	}
	parsed := parseAnswer(raw)

	known := make(map[string]bool, len(evidence))
	for _, e := range evidence {
		known[e.ID] = true
	}
	for i := range parsed.ContributingFactors {
		f := &parsed.ContributingFactors[i]
		ids := f.EvidenceIDs[:0]
		for _, id := range f.EvidenceIDs {
			if known[id] { // never point at evidence that doesn't exist
				ids = append(ids, id)
			}
		}
		f.EvidenceIDs = ids
		f.Confidence = clamp01(f.Confidence)
	}

	report := &domain.RCAReport{
		IncidentID:          inc.ID,
		RootCause:           parsed.RootCause,
		ContributingFactors: parsed.ContributingFactors,
		Confidence:          clamp01(parsed.Confidence),
		Timeline:            prompt,
		Evidence:            evidence,
		Scope:               domain.ScopeIncident,
	}
	return report, s.save(ctx, report)
}

// buildEvidence numbers everything the analysis may cite: the incident's
// own evidence, then its signal and change events, then the app's logs.
func buildEvidence(inc *incident, events []timelineEvent, logLines int) []domain.Evidence {
	out := []domain.Evidence{}
	add := func(e domain.Evidence) {
		e.ID = fmt.Sprintf("e%d", len(out)+1)
		out = append(out, e)
	}
	for _, e := range inc.SummaryEvidence {
		add(domain.Evidence{Kind: e.Kind, Label: e.Label, Ref: e.Ref, URL: e.URL})
	}
	var kept []timelineEvent
	for _, ev := range events {
		if ev.EventType == "signal" || ev.EventType == "change" {
			kept = append(kept, ev)
		}
	}
	if len(kept) > maxTimelineEvidence {
		kept = kept[len(kept)-maxTimelineEvidence:]
	}
	for _, ev := range kept {
		add(domain.Evidence{
			Kind:  ev.EventType,
			Label: fmt.Sprintf("%s (%s)", ev.Message, ev.OccurredAt.UTC().Format("2 Jan 15:04 UTC")),
			Ref:   "event/" + ev.ID,
		})
	}
	if logLines > 0 {
		add(domain.Evidence{
			Kind:  "logs",
			Label: fmt.Sprintf("%d recent log lines from %s", logLines, inc.AppName),
			Ref:   "logs/" + inc.Namespace + "/" + inc.AppName,
		})
	}
	return out
}

func incidentPrompt(inc *incident, evidence []domain.Evidence, logs []logLine) string {
	var sb strings.Builder
	sb.WriteString(`You are an SRE explaining an incident to the owner of the app. They are not a Kubernetes expert: do not mention pods, namespaces, nodes, containers, YAML or kubectl. Say "copy" for a running instance of the app.

Use ONLY the evidence below. Each item has an id in square brackets; cite the ids each factor rests on. If the evidence does not show the cause, say so plainly and give a low confidence.

## Incident
`)
	fmt.Fprintf(&sb, "Title: %s\n", inc.Title)
	if inc.AppName != "" {
		fmt.Fprintf(&sb, "App: %s\n", inc.AppName)
	}
	if inc.Summary != "" {
		fmt.Fprintf(&sb, "Summary: %s\n", inc.Summary)
	} else if inc.Description != "" {
		fmt.Fprintf(&sb, "Description: %s\n", inc.Description)
	}
	fmt.Fprintf(&sb, "Severity: %s, status: %s, started %s\n\n## Evidence\n", inc.Severity, inc.Status, inc.CreatedAt.UTC().Format(time.RFC3339))
	logsID := ""
	for _, e := range evidence {
		fmt.Fprintf(&sb, "[%s] (%s) %s\n", e.ID, e.Kind, e.Label)
		if e.Kind == "logs" {
			logsID = e.ID
		}
	}
	if len(evidence) == 0 {
		sb.WriteString("(none recorded)\n")
	}
	if logsID != "" {
		fmt.Fprintf(&sb, "\n## Log lines [%s], newest first\n", logsID)
		for _, l := range logs {
			msg := l.Message
			if len(msg) > maxLogLineChars {
				msg = msg[:maxLogLineChars] + "…"
			}
			fmt.Fprintf(&sb, "%s %s\n", l.Timestamp.UTC().Format("15:04:05"), msg)
		}
	}
	sb.WriteString(`
Respond ONLY with valid JSON:
{
  "root_cause": "one or two plain sentences",
  "contributing_factors": [{"factor":"...","confidence":0.9,"evidence":"why, in a few words","evidence_ids":["e1"]}],
  "confidence": 0.85
}`)
	return sb.String()
}

type answer struct {
	RootCause           string                `json:"root_cause"`
	ContributingFactors []domain.CausalFactor `json:"contributing_factors"`
	Confidence          float64               `json:"confidence"`
}

// parseAnswer takes the JSON object out of the model's reply; anything
// unparseable becomes the root cause text as it is.
func parseAnswer(raw string) answer {
	raw = strings.TrimSpace(raw)
	if i := strings.Index(raw, "{"); i >= 0 {
		raw = raw[i:]
	}
	if i := strings.LastIndex(raw, "}"); i >= 0 {
		raw = raw[:i+1]
	}
	var parsed answer
	if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
		parsed = answer{RootCause: raw}
	}
	return parsed
}

func clamp01(f float64) float64 {
	switch {
	case f < 0:
		return 0
	case f > 1:
		return 1
	}
	return f
}

func (s *RCAService) save(ctx context.Context, report *domain.RCAReport) error {
	if s.repo == nil {
		return nil
	}
	if err := s.repo.SaveReport(ctx, report); err != nil {
		return fmt.Errorf("save report: %w", err)
	}
	return nil
}

func (s *RCAService) GetReport(ctx context.Context, id string, caller Caller) (*domain.RCAReport, error) {
	if s.repo == nil {
		return nil, fmt.Errorf("no database configured")
	}
	report, err := s.repo.GetReport(ctx, id)
	if err != nil {
		return nil, err
	}
	if s.incidentScope && caller.Customer {
		if _, err := s.loadIncident(ctx, report.IncidentID, caller); err != nil {
			return nil, ErrReportNotFound
		}
	}
	return report, nil
}

// ReportByIncident returns the latest report for an incident the caller
// can see. Tenants are always checked against incident-manager here,
// whatever the flag says: this route is new and has no older behaviour.
func (s *RCAService) ReportByIncident(ctx context.Context, incidentID string, caller Caller) (*domain.RCAReport, error) {
	if s.repo == nil {
		return nil, fmt.Errorf("no database configured")
	}
	if caller.Customer {
		if _, err := s.loadIncident(ctx, incidentID, caller); err != nil {
			return nil, err
		}
	}
	report, err := s.repo.GetReportByIncident(ctx, incidentID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrReportNotFound
	}
	return report, err
}

func (s *RCAService) ListChanges(ctx context.Context, clusterID string, limit int) ([]domain.ChangeEvent, error) {
	if s.repo == nil {
		return nil, nil
	}
	return s.repo.ListChanges(ctx, clusterID, limit)
}
