package services

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"go.uber.org/zap"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/ports"
)

const (
	budgetAlertInterval = time.Hour
	budgetKindSpent     = "spent"
	budgetKindForecast  = "forecast"
	// forecastMinHours is how much of a month must be metered before a
	// forecast is worth emailing: early averages swing too much.
	forecastMinHours = 72
)

// BudgetSpend is the part of SpendService budget alerts need.
type BudgetSpend interface {
	Spend(ctx context.Context, tenantID, cloudSpaceID, month, region, currency string) (*SpendReport, error)
}

// BudgetAlerter emails tenants as a cloudspace's measured spend reaches its
// alert thresholds, and once if the month-end forecast passes the cap. It
// only warns: nothing is paused, whatever the cloudspace's budget mode says.
type BudgetAlerter struct {
	budgets ports.BudgetSource
	spend   BudgetSpend
	log     ports.BudgetAlertLog
	email   ports.EmailSender
	appURL  string
	logger  *zap.Logger
	now     func() time.Time
}

func NewBudgetAlerter(budgets ports.BudgetSource, spend BudgetSpend, log ports.BudgetAlertLog, email ports.EmailSender, appURL string, logger *zap.Logger) *BudgetAlerter {
	return &BudgetAlerter{budgets: budgets, spend: spend, log: log, email: email, appURL: appURL, logger: logger, now: time.Now}
}

// Run checks every hour until ctx ends. Checks are repeatable: each email is
// recorded before it's sent, so several replicas can't send it twice.
func (a *BudgetAlerter) Run(ctx context.Context) {
	tick := time.NewTicker(budgetAlertInterval)
	defer tick.Stop()
	for {
		a.CheckOnce(ctx)
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// CheckOnce looks at every budget. One cloudspace failing doesn't stop the rest.
func (a *BudgetAlerter) CheckOnce(ctx context.Context) {
	budgets, err := a.budgets.ListBudgets(ctx)
	if err != nil {
		a.logger.Error("budget alerts: couldn't list budgets", zap.Error(err))
		return
	}
	for _, b := range budgets {
		if err := a.check(ctx, b); err != nil {
			a.logger.Error("budget alerts: check failed", zap.String("cloud_space_id", b.CloudSpaceID), zap.Error(err))
		}
	}
}

func (a *BudgetAlerter) check(ctx context.Context, b ports.CloudSpaceBudget) error {
	if b.CapCents <= 0 || b.Recipient == "" {
		return nil
	}
	rep, err := a.spend.Spend(ctx, b.TenantID, b.CloudSpaceID, "", b.Region, b.Currency)
	if err != nil {
		return err
	}
	if rep.Coverage.MeteredHours <= 0 {
		return nil
	}
	capAmount := float64(b.CapCents) / 100
	usedPct := rep.ToDate / capAmount * 100
	forecastOver := usedPct < 100 && rep.ForecastMonthEnd >= capAmount && rep.Coverage.MeteredHours >= forecastMinHours
	key := func(kind string, pct int) ports.BudgetAlertKey {
		return ports.BudgetAlertKey{CloudSpaceID: b.CloudSpaceID, Month: rep.Month, Kind: kind, Pct: pct, CapCents: b.CapCents}
	}

	crossed := crossedThresholds(b.AlertPcts, usedPct)
	if len(crossed) > 0 {
		highest := crossed[len(crossed)-1]
		// Lower thresholds count as reached, so a later check never warns
		// about 80% after an email about 100%.
		for _, pct := range crossed[:len(crossed)-1] {
			if _, err := a.log.Mark(ctx, key(budgetKindSpent, pct)); err != nil {
				return err
			}
		}
		first, err := a.log.Mark(ctx, key(budgetKindSpent, highest))
		if err != nil {
			return err
		}
		if first {
			if err := a.send(ctx, b, rep, usedPct, highest, forecastOver, key(budgetKindSpent, highest)); err != nil {
				return err
			}
			if forecastOver {
				_, err = a.log.Mark(ctx, key(budgetKindForecast, 100))
			}
			return err
		}
	}

	if !forecastOver {
		return nil
	}
	first, err := a.log.Mark(ctx, key(budgetKindForecast, 100))
	if err != nil || !first {
		return err
	}
	return a.send(ctx, b, rep, usedPct, 0, true, key(budgetKindForecast, 100))
}

func (a *BudgetAlerter) send(ctx context.Context, b ports.CloudSpaceBudget, rep *SpendReport, usedPct float64, threshold int, forecastOver bool, sent ports.BudgetAlertKey) error {
	subject, body := a.budgetEmail(b, rep, usedPct, threshold, forecastOver)
	if err := a.email.SendEmail(ctx, b.Recipient, subject, body, "budget_alert"); err != nil {
		if unmarkErr := a.log.Unmark(ctx, sent); unmarkErr != nil {
			a.logger.Error("budget alerts: couldn't reset after a failed send", zap.Error(unmarkErr))
		}
		return err
	}
	a.logger.Info("budget alert sent", zap.String("cloud_space_id", b.CloudSpaceID), zap.String("kind", sent.Kind), zap.Int("pct", sent.Pct))
	return nil
}

// crossedThresholds returns the thresholds usedPct has reached, lowest first.
func crossedThresholds(pcts []int, usedPct float64) []int {
	sorted := append([]int(nil), pcts...)
	if len(sorted) == 0 {
		sorted = []int{80, 100}
	}
	sort.Ints(sorted)
	var out []int
	for _, p := range sorted {
		if p > 0 && usedPct >= float64(p) {
			out = append(out, p)
		}
	}
	return out
}

func (a *BudgetAlerter) budgetEmail(b ports.CloudSpaceBudget, rep *SpendReport, usedPct float64, threshold int, forecastOver bool) (string, string) {
	capText := budgetMoney(float64(b.CapCents)/100, rep.Currency)
	spent := budgetMoney(rep.ToDate, rep.Currency)
	monthName := rep.From.Format("January")
	var subject string
	switch {
	case threshold >= 100:
		subject = fmt.Sprintf("%s has reached its monthly budget", b.Name)
	case threshold > 0:
		subject = fmt.Sprintf("%s has used %d%% of its monthly budget", b.Name, threshold)
	default:
		subject = fmt.Sprintf("%s is on track to pass its monthly budget", b.Name)
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "Hi,\n\n%s has spent %s so far in %s, which is %.0f%% of its %s monthly budget.\n\n",
		b.Name, spent, monthName, usedPct, capText)
	if forecastOver {
		fmt.Fprintf(&sb, "At this rate it will reach about %s by the end of the month.\n\n", budgetMoney(rep.ForecastMonthEnd, rep.Currency))
	}
	sb.WriteString("Your apps keep running. Nothing is paused or changed automatically.\n\n")
	if a.appURL != "" {
		fmt.Fprintf(&sb, "See what's using the budget: %s\n\n", a.appURL)
	}
	sb.WriteString("— Tantilium")
	return subject, sb.String()
}

func budgetMoney(v float64, currency string) string {
	switch strings.ToUpper(currency) {
	case "GBP":
		return fmt.Sprintf("£%.2f", v)
	case "EUR":
		return fmt.Sprintf("€%.2f", v)
	case "USD":
		return fmt.Sprintf("$%.2f", v)
	}
	return fmt.Sprintf("%.2f %s", v, currency)
}
