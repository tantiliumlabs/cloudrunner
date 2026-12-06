package services

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"go.uber.org/zap"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/ports"
)

type fakeBudgets struct {
	list []ports.CloudSpaceBudget
	err  error
}

func (f fakeBudgets) ListBudgets(context.Context) ([]ports.CloudSpaceBudget, error) {
	return f.list, f.err
}

type fakeBudgetSpend struct {
	reports map[string]*SpendReport
	err     map[string]error
	args    []string
}

func (f *fakeBudgetSpend) Spend(_ context.Context, tenantID, cloudSpaceID, month, region, currency string) (*SpendReport, error) {
	f.args = append(f.args, strings.Join([]string{tenantID, cloudSpaceID, month, region, currency}, "|"))
	if err := f.err[cloudSpaceID]; err != nil {
		return nil, err
	}
	return f.reports[cloudSpaceID], nil
}

type fakeAlertLog map[ports.BudgetAlertKey]bool

func (f fakeAlertLog) Mark(_ context.Context, k ports.BudgetAlertKey) (bool, error) {
	if f[k] {
		return false, nil
	}
	f[k] = true
	return true, nil
}

func (f fakeAlertLog) Unmark(_ context.Context, k ports.BudgetAlertKey) error {
	delete(f, k)
	return nil
}

type sentEmail struct{ to, subject, body string }

type fakeEmail struct {
	sent []sentEmail
	err  error
}

func (f *fakeEmail) SendEmail(_ context.Context, to, subject, body, _ string) error {
	if f.err != nil {
		return f.err
	}
	f.sent = append(f.sent, sentEmail{to, subject, body})
	return nil
}

func budgetReport(toDate, forecast, hours float64) *SpendReport {
	return &SpendReport{Month: "2026-11", Currency: "GBP", From: time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC),
		ToDate: toDate, ForecastMonthEnd: forecast, Coverage: SpendCoverage{MeteredHours: hours}}
}

func budgetFixture(rep *SpendReport) (*BudgetAlerter, *fakeBudgetSpend, fakeAlertLog, *fakeEmail) {
	spend := &fakeBudgetSpend{reports: map[string]*SpendReport{"cs1": rep}}
	log := fakeAlertLog{}
	email := &fakeEmail{}
	a := NewBudgetAlerter(fakeBudgets{list: []ports.CloudSpaceBudget{{
		CloudSpaceID: "cs1", Name: "Shop", TenantID: "t1", Region: "eu-west-2", CapCents: 10000, Currency: "GBP",
		AlertPcts: []int{100, 80}, Recipient: "owner@shop.test",
	}}}, spend, log, email, "https://app.test/home", zap.NewNop())
	return a, spend, log, email
}

func TestBudgetAlertThresholds(t *testing.T) {
	tests := []struct {
		name     string
		rep      *SpendReport
		subjects []string
	}{
		{"under every threshold", budgetReport(50, 60, 100), nil},
		{"nothing metered yet", budgetReport(90, 90, 0), nil},
		{"first threshold", budgetReport(85, 90, 100), []string{"Shop has used 80% of its monthly budget"}},
		{"over the cap sends only the highest", budgetReport(120, 300, 100), []string{"Shop has reached its monthly budget"}},
		{"forecast over the cap", budgetReport(40, 130, 100), []string{"Shop is on track to pass its monthly budget"}},
		{"forecast too early to trust", budgetReport(40, 400, 24), nil},
		{"threshold email carries the forecast", budgetReport(85, 130, 100), []string{"Shop has used 80% of its monthly budget"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a, spend, _, email := budgetFixture(tt.rep)
			a.CheckOnce(context.Background())
			a.CheckOnce(context.Background()) // a repeat check sends nothing new
			if len(email.sent) != len(tt.subjects) {
				t.Fatalf("sent = %+v, want %v", email.sent, tt.subjects)
			}
			for i, s := range tt.subjects {
				if email.sent[i].subject != s || email.sent[i].to != "owner@shop.test" {
					t.Errorf("email %d = %+v, want subject %q", i, email.sent[i], s)
				}
			}
			if spend.args[0] != "t1|cs1||eu-west-2|GBP" {
				t.Errorf("spend args = %q", spend.args[0])
			}
		})
	}
}

func TestBudgetAlertRisingSpend(t *testing.T) {
	a, spend, _, email := budgetFixture(budgetReport(85, 90, 100))
	a.CheckOnce(context.Background())
	spend.reports["cs1"] = budgetReport(101, 120, 200)
	a.CheckOnce(context.Background())
	if len(email.sent) != 2 || !strings.Contains(email.sent[1].subject, "reached") {
		t.Fatalf("sent = %+v", email.sent)
	}
}

func TestBudgetAlertBody(t *testing.T) {
	a, _, _, email := budgetFixture(budgetReport(85, 130, 100))
	a.CheckOnce(context.Background())
	body := email.sent[0].body
	for _, want := range []string{"£85.00", "November", "85%", "£100.00", "about £130.00", "Nothing is paused", "https://app.test/home", "Tantilium"} {
		if !strings.Contains(body, want) {
			t.Errorf("body missing %q:\n%s", want, body)
		}
	}
}

func TestBudgetAlertRetriesAFailedSend(t *testing.T) {
	a, _, log, email := budgetFixture(budgetReport(85, 90, 100))
	email.err = errors.New("mail is down")
	a.CheckOnce(context.Background())
	if len(log) != 0 {
		t.Fatalf("log after failure = %v", log)
	}
	email.err = nil
	a.CheckOnce(context.Background())
	if len(email.sent) != 1 {
		t.Fatalf("sent after retry = %+v", email.sent)
	}
}

func TestBudgetAlertOneFailureDoesNotStopTheRest(t *testing.T) {
	spend := &fakeBudgetSpend{
		reports: map[string]*SpendReport{"good": budgetReport(85, 90, 100)},
		err:     map[string]error{"bad": errors.New("database is down")},
	}
	email := &fakeEmail{}
	a := NewBudgetAlerter(fakeBudgets{list: []ports.CloudSpaceBudget{
		{CloudSpaceID: "bad", Name: "Bad", CapCents: 10000, Recipient: "a@x.test"},
		{CloudSpaceID: "good", Name: "Good", CapCents: 10000, Recipient: "b@x.test"},
	}}, spend, fakeAlertLog{}, email, "", zap.NewNop())
	a.CheckOnce(context.Background())
	if len(email.sent) != 1 || email.sent[0].to != "b@x.test" {
		t.Fatalf("sent = %+v", email.sent)
	}
}

func TestBudgetAlertRaisedCapWarnsAgain(t *testing.T) {
	a, _, _, email := budgetFixture(budgetReport(85, 90, 100))
	a.CheckOnce(context.Background())
	a.budgets = fakeBudgets{list: []ports.CloudSpaceBudget{{
		CloudSpaceID: "cs1", Name: "Shop", TenantID: "t1", CapCents: 10500, Currency: "GBP", AlertPcts: []int{80, 100}, Recipient: "owner@shop.test",
	}}}
	a.CheckOnce(context.Background())
	if len(email.sent) != 2 {
		t.Fatalf("sent = %+v", email.sent)
	}
}
