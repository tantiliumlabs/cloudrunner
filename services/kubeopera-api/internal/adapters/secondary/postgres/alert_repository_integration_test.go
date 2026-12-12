package postgres

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/ports"
)

var _ ports.AlertRepository = (*AlertRepository)(nil)

func TestAlertRules(t *testing.T) {
	repo, ctx := NewAlertRepository(openTestDB(t)), context.Background()
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	rule := func(id, app string, kind models.AlertKind) models.AlertRule {
		return models.AlertRule{ID: id, TenantID: "t1", CloudSpaceID: "cs1", AppID: app, Kind: kind, Threshold: 5,
			WindowMinutes: 5, Severity: models.AlertCritical, Enabled: true, CreatedAt: now, UpdatedAt: now}
	}
	defaults := []models.AlertRule{rule("r1", "", models.AlertAppDown), rule("r2", "", models.AlertErrorRate)}
	if first, err := repo.ApplyAlertDefaults(ctx, "cs1", defaults); err != nil || !first {
		t.Fatalf("defaults: %v %v", first, err)
	}
	if err := repo.DeleteAlertRule(ctx, "t2", "r1"); !errors.Is(err, ports.ErrAlertNotFound) {
		t.Fatalf("another tenant deleted it: %v", err)
	}
	if err := repo.DeleteAlertRule(ctx, "t1", "r1"); err != nil {
		t.Fatal(err)
	}
	if first, err := repo.ApplyAlertDefaults(ctx, "cs1", defaults); err != nil || first {
		t.Fatalf("a deleted default came back: %v %v", first, err)
	}
	dup := rule("r3", "", models.AlertErrorRate)
	if err := repo.CreateAlertRule(ctx, &dup); !errors.Is(err, ports.ErrAlertRuleExists) {
		t.Fatalf("second rule of a kind: %v", err)
	}
	own := rule("r4", "a1", models.AlertErrorRate)
	if err := repo.CreateAlertRule(ctx, &own); err != nil {
		t.Fatalf("an app's own rule: %v", err)
	}
	own.Threshold, own.Enabled = 9, false
	if err := repo.UpdateAlertRule(ctx, &own); err != nil {
		t.Fatal(err)
	}
	if got, err := repo.GetAlertRule(ctx, "t1", "r4"); err != nil || got.Threshold != 9 || got.Enabled || !got.CreatedAt.Equal(now) {
		t.Fatalf("get: %+v %v", got, err)
	}
	if _, err := repo.GetAlertRule(ctx, "t2", "r4"); !errors.Is(err, ports.ErrAlertNotFound) {
		t.Fatalf("another tenant read it: %v", err)
	}
	if mine, _ := repo.ListAlertRules(ctx, "t2", "cs1"); len(mine) != 0 {
		t.Fatal("another tenant listed them")
	}
	if all, err := repo.ListAllAlertRules(ctx); err != nil || len(all) != 2 {
		t.Fatalf("all: %d %v", len(all), err)
	}
}

func TestAlertChannels(t *testing.T) {
	repo, ctx := NewAlertRepository(openTestDB(t)), context.Background()
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	c := &models.AlertChannel{ID: "c1", TenantID: "t1", CloudSpaceID: "cs1", Kind: models.AlertChannelSlack, Name: "ops",
		Target: "hooks.slack.com", Sealed: []byte{1, 2, 3}, Enabled: true, CreatedAt: now}
	if err := repo.CreateAlertChannel(ctx, c); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.GetAlertChannel(ctx, "t2", "c1"); !errors.Is(err, ports.ErrAlertNotFound) {
		t.Fatalf("another tenant read it: %v", err)
	}
	c.Name, c.CriticalOnly = "on call", true
	if err := repo.UpdateAlertChannel(ctx, c); err != nil {
		t.Fatal(err)
	}
	if err := repo.RecordAlertChannelSend(ctx, "c1", now, ""); err != nil {
		t.Fatal(err)
	}
	if err := repo.RecordAlertChannelSend(ctx, "c1", now.Add(time.Hour), "status 500"); err != nil {
		t.Fatal(err)
	}
	got, err := repo.GetAlertChannel(ctx, "t1", "c1")
	if err != nil || got.Name != "on call" || !got.CriticalOnly || string(got.Sealed) != "\x01\x02\x03" ||
		got.LastError != "status 500" || got.LastSentAt == nil || !got.LastSentAt.Equal(now) {
		t.Fatalf("get: %+v %v", got, err)
	}
	if ok, err := repo.ClaimAlertChannelTest(ctx, "c1", now, now.Add(-time.Minute)); err != nil || !ok {
		t.Fatalf("first test: %v %v", ok, err)
	}
	if ok, _ := repo.ClaimAlertChannelTest(ctx, "c1", now, now.Add(-time.Minute)); ok {
		t.Fatal("a second test straight after the first")
	}
	if list, err := repo.ListAlertChannels(ctx, "t1", "cs1"); err != nil || len(list) != 1 {
		t.Fatalf("list: %v %v", list, err)
	}
}

func TestAlertsAndDeliveries(t *testing.T) {
	repo, ctx := NewAlertRepository(openTestDB(t)), context.Background()
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	for _, c := range []models.AlertChannel{
		{ID: "all", TenantID: "t1", CloudSpaceID: "cs1", Enabled: true},
		{ID: "critical", TenantID: "t1", CloudSpaceID: "cs1", Enabled: true, CriticalOnly: true},
		{ID: "off", TenantID: "t1", CloudSpaceID: "cs1"},
		{ID: "elsewhere", TenantID: "t1", CloudSpaceID: "cs2", Enabled: true},
		{ID: "stranger", TenantID: "t2", CloudSpaceID: "cs1", Enabled: true},
	} {
		c.Kind, c.Name, c.CreatedAt = models.AlertChannelEmail, c.ID, now
		if err := repo.CreateAlertChannel(ctx, &c); err != nil {
			t.Fatal(err)
		}
	}
	event := func(id, severity string) *models.AlertEvent {
		return &models.AlertEvent{ID: id, RuleID: "r1", TenantID: "t1", CloudSpaceID: "cs1", AppID: "a1", AppName: "shop",
			Kind: models.AlertErrorRate, Severity: severity, Threshold: 5, Value: 12, WindowMinutes: 5, Summary: "bad", StartedAt: now}
	}
	if first, err := repo.OpenAlert(ctx, event("e1", models.AlertWarning)); err != nil || !first {
		t.Fatalf("open: %v %v", first, err)
	}
	if first, err := repo.OpenAlert(ctx, event("e2", models.AlertWarning)); err != nil || first {
		t.Fatalf("a second open alert for the rule and app: %v %v", first, err)
	}
	later := now.Add(time.Minute)
	due, err := repo.ClaimAlertDeliveries(ctx, now, later, 10)
	if err != nil || len(due) != 1 || due[0].Channel.ID != "all" || due[0].Attempts != 1 || due[0].Event.Summary != "bad" {
		t.Fatalf("due: %+v %v", due, err)
	}
	if again, _ := repo.ClaimAlertDeliveries(ctx, now, later, 10); len(again) != 0 {
		t.Fatal("a claimed message was claimed again")
	}
	// Not finished: due again.
	due, _ = repo.ClaimAlertDeliveries(ctx, later, later.Add(time.Minute), 10)
	if len(due) != 1 || due[0].Attempts != 2 {
		t.Fatalf("retry: %+v", due)
	}
	if err := repo.RetryAlertDelivery(ctx, &due[0], time.Time{}, later); err != nil {
		t.Fatal(err)
	}
	if due, _ = repo.ClaimAlertDeliveries(ctx, later.Add(time.Hour), later.Add(2*time.Hour), 10); len(due) != 0 {
		t.Fatalf("a sent message is due: %+v", due)
	}

	ok := later
	if err := repo.SetAlertOKSince(ctx, "e1", &ok); err != nil {
		t.Fatal(err)
	}
	if open, err := repo.ListOpenAlerts(ctx); err != nil || len(open) != 1 || open[0].OKSince == nil || !open[0].OKSince.Equal(ok) {
		t.Fatalf("open: %+v %v", open, err)
	}
	if done, err := repo.ResolveAlert(ctx, "e1", later, true); err != nil || !done {
		t.Fatalf("resolve: %v %v", done, err)
	}
	if done, _ := repo.ResolveAlert(ctx, "e1", later, true); done {
		t.Fatal("resolved twice")
	}
	due, _ = repo.ClaimAlertDeliveries(ctx, later, later.Add(time.Hour), 10)
	if len(due) != 1 || due[0].Type != models.AlertResolved || due[0].Channel.ID != "all" {
		t.Fatalf("resolved message: %+v", due)
	}

	// It can fire again; a critical one reaches both channels.
	if first, err := repo.OpenAlert(ctx, event("e3", models.AlertCritical)); err != nil || !first {
		t.Fatalf("reopen: %v %v", first, err)
	}
	if due, _ = repo.ClaimAlertDeliveries(ctx, now, later, 10); len(due) != 2 {
		t.Fatalf("critical: %+v", due)
	}
	list, err := repo.ListAlerts(ctx, "t1", "cs1", 10)
	if err != nil || len(list) != 2 || list[0].ID != "e3" || list[1].ResolvedAt == nil {
		t.Fatalf("list: %+v %v", list, err)
	}
	if list, _ := repo.ListAlerts(ctx, "t2", "cs1", 10); len(list) != 0 {
		t.Fatal("another tenant listed them")
	}
	// A quiet close owes nobody a message.
	if done, err := repo.ResolveAlert(ctx, "e3", later, false); err != nil || !done {
		t.Fatal(done, err)
	}
	if err := repo.PruneAlerts(ctx, later.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if list, _ := repo.ListAlerts(ctx, "t1", "cs1", 10); len(list) != 0 {
		t.Fatalf("not pruned: %+v", list)
	}
	// Deleting a channel takes its messages with it.
	if err := repo.DeleteAlertChannel(ctx, "t1", "all"); err != nil {
		t.Fatal(err)
	}
}
