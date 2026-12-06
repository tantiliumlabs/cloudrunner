package services

import (
	"context"
	"fmt"
	"log/slog"
	"net/url"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/workflow-manager/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/services/workflow-manager/internal/core/ports"
)

// Secret keys notification rules read from their data secret.
const (
	SlackWebhookKey     = "SLACK_WEBHOOK_URL"
	PagerDutyRoutingKey = "PAGERDUTY_ROUTING_KEY"
)

// notifyWindow: a run that finished longer ago than this is history (e.g.
// first seen after a restart or the first deploy), not news.
const notifyWindow = time.Hour

// NotificationService sends Slack / PagerDuty notifications when a data
// pipeline run finishes. It is fed by the watcher, so it works for every
// run however it was started (manual, schedule, event, retry) and for
// YAML-mode templates alike -- and webhook URLs and routing keys never
// enter a pipeline pod. Each (run, channel) is sent at most once.
type NotificationService struct {
	pipelines ports.PipelineRepository
	claims    ports.NotificationRepository
	actions   ports.ActionRepository
	plane     ports.DataPlane
	sender    ports.Notifier
	uiBaseURL string
	log       *slog.Logger
	queue     chan *domain.WorkflowRecord
}

func NewNotificationService(pipelines ports.PipelineRepository, claims ports.NotificationRepository, actions ports.ActionRepository,
	plane ports.DataPlane, sender ports.Notifier, uiBaseURL string, log *slog.Logger) *NotificationService {
	return &NotificationService{pipelines: pipelines, claims: claims, actions: actions, plane: plane, sender: sender,
		uiBaseURL: uiBaseURL, log: log, queue: make(chan *domain.WorkflowRecord, 256)}
}

// Observe is the watcher hook: it never blocks the watch.
func (s *NotificationService) Observe(rec *domain.WorkflowRecord) {
	if rec.Source != domain.SourceDataPipeline || rec.DataPipelineID == nil || !domain.IsTerminalPhase(rec.Phase) {
		return
	}
	if rec.FinishedAt == nil || time.Since(*rec.FinishedAt) > notifyWindow {
		return
	}
	select {
	case s.queue <- rec:
	default:
		s.log.Warn("notification queue full; dropping", "workflow", rec.Name)
	}
}

// Run delivers queued notifications until ctx is done.
func (s *NotificationService) Run(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case rec := <-s.queue:
			s.handle(ctx, rec)
		}
	}
}

func (s *NotificationService) handle(ctx context.Context, rec *domain.WorkflowRecord) {
	p, err := s.pipelines.GetPipeline(ctx, "", *rec.DataPipelineID)
	if err != nil || p == nil || len(p.Notifications) == 0 {
		return
	}
	failed := rec.Phase != domain.PhaseSucceeded
	msg := s.message(p, rec)
	for _, rule := range p.Notifications {
		wantsFailed, wantsSucceeded := contains(rule.On, "failed"), contains(rule.On, "succeeded")
		var send func() error
		switch rule.Type {
		case domain.NotifySlack:
			if (failed && !wantsFailed) || (!failed && !wantsSucceeded) {
				continue
			}
			send = func() error {
				hook, err := s.secretValue(ctx, p, rule.Secret, SlackWebhookKey)
				if err != nil {
					return err
				}
				return s.sender.Slack(ctx, hook, msg)
			}
		case domain.NotifyPagerDuty:
			// Pages on failure; the next success resolves the incident.
			if !wantsFailed {
				continue
			}
			send = func() error {
				key, err := s.secretValue(ctx, p, rule.Secret, PagerDutyRoutingKey)
				if err != nil {
					return err
				}
				return s.sender.PagerDuty(ctx, key, msg, !failed)
			}
		default:
			continue
		}

		channel := rule.Type + ":" + rule.Secret
		claimed, err := s.claims.ClaimNotification(ctx, rec.UID, channel)
		if err != nil || !claimed {
			continue
		}
		err = retry(ctx, 3, send)
		result, detail := "ok", fmt.Sprintf("%s via %s", rule.Type, rule.Secret)
		if err != nil {
			result, detail = "error", truncate(fmt.Sprintf("%s via %s: %v", rule.Type, rule.Secret, err), 500)
			s.log.Warn("sending run notification failed", "pipeline", p.Name, "workflow", rec.Name, "channel", rule.Type, "error", err)
		}
		_ = s.claims.FinishNotification(ctx, rec.UID, channel, result, detail)
		_ = s.actions.CreateAction(ctx, &domain.WorkflowAction{
			ClusterID: rec.ClusterID, Namespace: rec.Namespace, Name: rec.Name, Action: "notify",
			TenantID: p.TenantID, ActorEmail: "kubeopera", Result: result, Detail: detail,
		})
	}
}

func (s *NotificationService) secretValue(ctx context.Context, p *domain.DataPipeline, name, key string) (string, error) {
	data, ok, err := s.plane.ReadSecret(ctx, p.Namespace, domain.SecretObjectName(name))
	if err != nil {
		return "", err
	}
	if !ok || len(data[key]) == 0 {
		return "", fmt.Errorf("secret %s has no %s", name, key)
	}
	return string(data[key]), nil
}

func (s *NotificationService) message(p *domain.DataPipeline, rec *domain.WorkflowRecord) ports.NotificationMessage {
	m := ports.NotificationMessage{
		Pipeline: p.Name, TenantID: p.TenantID, Run: rec.Name, Phase: rec.Phase, Reason: rec.Message,
		DedupKey: "kubeopera-data-pipeline-" + p.ID,
	}
	if rec.StartedAt != nil && rec.FinishedAt != nil {
		m.Duration = rec.FinishedAt.Sub(*rec.StartedAt)
	}
	// The step that failed first, and why.
	var first *domain.DAGNode
	for i := range rec.DAGSnapshot {
		n := &rec.DAGSnapshot[i]
		if n.Type != "Pod" || (n.Phase != domain.PhaseFailed && n.Phase != domain.PhaseError) {
			continue
		}
		if first == nil || (n.FinishedAt != nil && first.FinishedAt != nil && n.FinishedAt.Before(*first.FinishedAt)) {
			first = n
		}
	}
	if first != nil {
		m.FailedStep = first.DisplayName
		if first.Message != "" {
			m.Reason = first.Message
		}
	}
	if s.uiBaseURL != "" {
		m.URL = fmt.Sprintf("%s/workflows/%s/%s/%s", s.uiBaseURL, url.PathEscape(rec.ClusterID), url.PathEscape(rec.Namespace), url.PathEscape(rec.Name))
	}
	return m
}

func retry(ctx context.Context, attempts int, fn func() error) error {
	var err error
	for i := 0; i < attempts; i++ {
		if err = fn(); err == nil {
			return nil
		}
		if !sleep(ctx, time.Duration(i+1)*2*time.Second) {
			return err
		}
	}
	return err
}

func contains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}
