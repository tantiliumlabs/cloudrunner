package services

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os/exec"
	"strings"
	"time"

	"go.uber.org/zap"

	"github.com/tantiliumlabs/cloudrunner/services/incident-manager/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/services/incident-manager/internal/core/ports"
	"github.com/tantiliumlabs/cloudrunner/services/incident-manager/internal/llm"
)

// RunbookService executes runbooks and generates post-incident reports.
type RunbookService struct {
	repo ports.Repository
	// gateway is the model gateway (LLM_TIER_FAST picks the model); nil with
	// gatewayErr set when its configuration is invalid.
	gateway    llm.Model
	gatewayErr error
	log        *zap.Logger
}

// NewRunbookService creates a RunbookService.
func NewRunbookService(repo ports.Repository, log *zap.Logger) *RunbookService {
	gw, err := llm.NewRouterFromEnv()
	if err != nil {
		log.Warn("model gateway misconfigured; post-incident reports will fail", zap.Error(err))
	}
	s := &RunbookService{repo: repo, log: log, gatewayErr: err}
	if gw != nil {
		s.gateway = gw
	}
	return s
}

// ExecuteRunbook creates an execution record and runs all steps asynchronously.
func (s *RunbookService) ExecuteRunbook(ctx context.Context, incidentID, runbookID, startedBy string) (*domain.RunbookExecution, error) {
	rb, err := s.repo.GetRunbook(ctx, runbookID)
	if err != nil {
		return nil, fmt.Errorf("runbook not found: %w", err)
	}

	stepResults := make([]domain.StepResult, len(rb.Steps))
	for i, step := range rb.Steps {
		stepResults[i] = domain.StepResult{
			Order:  step.Order,
			Name:   step.Name,
			Status: "pending",
		}
	}

	exec := &domain.RunbookExecution{
		IncidentID:  incidentID,
		RunbookID:   runbookID,
		Status:      domain.ExecStatusPending,
		StepResults: stepResults,
		StartedBy:   startedBy,
		StartedAt:   time.Now().UTC(),
	}
	if err := s.repo.SaveExecution(ctx, exec); err != nil {
		return nil, fmt.Errorf("save execution: %w", err)
	}

	// Run async — caller gets the ID immediately
	go s.runSteps(context.Background(), exec, rb)

	return exec, nil
}

// runSteps executes each runbook step sequentially in a background goroutine.
func (s *RunbookService) runSteps(ctx context.Context, execution *domain.RunbookExecution, rb *domain.Runbook) {
	execution.Status = domain.ExecStatusRunning
	_ = s.repo.UpdateExecution(ctx, execution)

	for i, step := range rb.Steps {
		now := time.Now().UTC()
		execution.StepResults[i].Status = "running"
		execution.StepResults[i].StartedAt = now
		_ = s.repo.UpdateExecution(ctx, execution)

		output, err := s.executeStep(ctx, step)

		fin := time.Now().UTC()
		execution.StepResults[i].FinishedAt = &fin
		execution.StepResults[i].Output = output

		if err != nil {
			execution.StepResults[i].Status = "failed"
			execution.StepResults[i].Error = err.Error()
			s.log.Warn("runbook step failed",
				zap.String("execution_id", execution.ID),
				zap.String("step", step.Name),
				zap.Error(err),
			)
			if !step.ContinueOnError {
				execution.Status = domain.ExecStatusFailed
				execution.Error = fmt.Sprintf("step %q failed: %v", step.Name, err)
				fin2 := time.Now().UTC()
				execution.FinishedAt = &fin2
				_ = s.repo.UpdateExecution(ctx, execution)
				return
			}
		} else {
			execution.StepResults[i].Status = "success"
		}
		_ = s.repo.UpdateExecution(ctx, execution)
	}

	execution.Status = domain.ExecStatusSuccess
	fin := time.Now().UTC()
	execution.FinishedAt = &fin
	_ = s.repo.UpdateExecution(ctx, execution)
	s.log.Info("runbook execution completed", zap.String("execution_id", execution.ID))
}

// executeStep dispatches a single step to the appropriate executor.
func (s *RunbookService) executeStep(ctx context.Context, step domain.RunbookStep) (string, error) {
	timeout := 30 * time.Second
	if step.TimeoutSecs > 0 {
		timeout = time.Duration(step.TimeoutSecs) * time.Second
	}
	stepCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	switch step.Type {
	case domain.StepKubectl:
		return s.runKubectl(stepCtx, step.Command)
	case domain.StepHTTP:
		return s.runHTTP(stepCtx, step.Method, step.URL, step.Payload)
	case domain.StepNotify:
		s.log.Info("runbook notify step", zap.String("message", step.Payload))
		return "notification sent", nil
	case domain.StepWait:
		time.Sleep(timeout)
		return fmt.Sprintf("waited %d seconds", step.TimeoutSecs), nil
	default:
		return "", fmt.Errorf("unknown step type: %s", step.Type)
	}
}

func (s *RunbookService) runKubectl(ctx context.Context, command string) (string, error) {
	args := strings.Fields(command)
	if len(args) == 0 {
		return "", fmt.Errorf("empty kubectl command")
	}
	cmd := exec.CommandContext(ctx, "kubectl", args...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func (s *RunbookService) runHTTP(ctx context.Context, method, url, payload string) (string, error) {
	if method == "" {
		method = http.MethodGet
	}
	var body *bytes.Reader
	if payload != "" {
		body = bytes.NewReader([]byte(payload))
	} else {
		body = bytes.NewReader(nil)
	}
	req, err := http.NewRequestWithContext(ctx, method, url, body)
	if err != nil {
		return "", err
	}
	if payload != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return "", fmt.Errorf("HTTP %d from %s", resp.StatusCode, url)
	}
	return fmt.Sprintf("HTTP %d", resp.StatusCode), nil
}

// ─── Post-Incident Report ─────────────────────────────────────────────────────

// GeneratePIR uses Claude to produce a post-incident report from the incident timeline.
func (s *RunbookService) GeneratePIR(ctx context.Context, incidentID string) (*domain.PostIncidentReport, error) {
	inc, err := s.repo.GetIncident(ctx, incidentID)
	if err != nil {
		return nil, fmt.Errorf("incident not found: %w", err)
	}

	events, err := s.repo.ListEvents(ctx, incidentID)
	if err != nil {
		return nil, fmt.Errorf("list events: %w", err)
	}

	executions, err := s.repo.ListExecutions(ctx, incidentID)
	if err != nil {
		return nil, fmt.Errorf("list executions: %w", err)
	}

	timeline := buildTimeline(inc, events, executions)

	prompt := fmt.Sprintf(`You are an SRE assistant generating a post-incident report.

Incident: %s (severity: %s, category: %s)
Cluster: %s
Affected service: %s

Timeline:
%s

Respond ONLY with valid JSON in this exact format:
{
  "summary": "...",
  "root_cause": "...",
  "impact": "...",
  "action_items": ["...", "..."]
}`, inc.Title, inc.Severity, inc.Category, inc.ClusterID, inc.AffectedService, timeline)

	if s.gatewayErr != nil {
		return nil, fmt.Errorf("model gateway: %w", s.gatewayErr)
	}
	// 4096 leaves room for adaptive thinking ahead of the JSON answer.
	raw, err := llm.Complete(ctx, s.gateway, llm.TierFast, "", prompt, 4096)
	if err != nil {
		return nil, fmt.Errorf("llm: %w", err)
	}

	// Extract JSON from response (strip any markdown fences)
	raw = strings.TrimSpace(raw)
	if i := strings.Index(raw, "{"); i >= 0 {
		raw = raw[i:]
	}
	if i := strings.LastIndex(raw, "}"); i >= 0 {
		raw = raw[:i+1]
	}

	var parsed struct {
		Summary     string   `json:"summary"`
		RootCause   string   `json:"root_cause"`
		Impact      string   `json:"impact"`
		ActionItems []string `json:"action_items"`
	}
	if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
		// Fallback to raw text as summary
		parsed.Summary = raw
	}

	pir := &domain.PostIncidentReport{
		IncidentID:  incidentID,
		Summary:     parsed.Summary,
		RootCause:   parsed.RootCause,
		Impact:      parsed.Impact,
		ActionItems: parsed.ActionItems,
		GeneratedAt: time.Now().UTC(),
	}
	if err := s.repo.SavePIR(ctx, pir); err != nil {
		return nil, fmt.Errorf("save PIR: %w", err)
	}
	return pir, nil
}

func buildTimeline(inc *domain.Incident, events []domain.IncidentEvent, execs []domain.RunbookExecution) string {
	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("[%s] INCIDENT CREATED: %s\n", inc.CreatedAt.Format(time.RFC3339), inc.Description))
	for _, ev := range events {
		sb.WriteString(fmt.Sprintf("[%s] %s: %s (by %s)\n", ev.OccurredAt.Format(time.RFC3339), ev.EventType, ev.Message, ev.Author))
	}
	for _, ex := range execs {
		sb.WriteString(fmt.Sprintf("[%s] RUNBOOK EXECUTION (runbook=%s) status=%s by %s\n",
			ex.StartedAt.Format(time.RFC3339), ex.RunbookID, ex.Status, ex.StartedBy))
	}
	if inc.ResolvedAt != nil {
		sb.WriteString(fmt.Sprintf("[%s] INCIDENT RESOLVED\n", inc.ResolvedAt.Format(time.RFC3339)))
	}
	return sb.String()
}
