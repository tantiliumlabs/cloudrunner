package services

import (
	"context"
	"math"
	"sort"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/ports"
)

// MonthlyReport is a cloudspace's month. A section is null when its data
// isn't available, so the page can say so instead of showing a zero.
type MonthlyReport struct {
	Month         string                `json:"month"`
	From          time.Time             `json:"from"`
	To            time.Time             `json:"to"`
	AsOf          time.Time             `json:"as_of"`
	Uptime        *UptimeReport         `json:"uptime"`
	Incidents     *ports.IncidentCounts `json:"incidents"`
	Deploys       *int                  `json:"deploys"`
	Spend         *SpendReport          `json:"spend"`
	PreviousSpend *SpendReport          `json:"previous_spend"`
}

// UptimeReport covers only the time apps were meant to be serving and
// checks ran. DownMinutes counts one app down for one minute as one.
type UptimeReport struct {
	Pct         float64     `json:"pct"`
	Checks      int         `json:"checks"`
	DownMinutes int         `json:"down_minutes"`
	Days        []UptimeDay `json:"days"`
	Apps        []UptimeApp `json:"apps"`
	Method      string      `json:"method"`
}

type UptimeDay struct {
	Date        string  `json:"date"`
	Pct         float64 `json:"pct"`
	Checks      int     `json:"checks"`
	DownMinutes int     `json:"down_minutes"`
}

type UptimeApp struct {
	AppID       string  `json:"app_id"`
	AppName     string  `json:"app_name"`
	Pct         float64 `json:"pct"`
	Checks      int     `json:"checks"`
	DownMinutes int     `json:"down_minutes"`
}

const uptimeMethod = "Each web app's address is checked once a minute while it should be serving. An answer below 500 over a trusted certificate counts as up. Counting starts once an app has answered for the first time."

// ReportSpend is the part of SpendService the report needs.
type ReportSpend interface {
	Spend(ctx context.Context, tenantID, cloudSpaceID, month, region, currency string) (*SpendReport, error)
}

// MonthlyReportService puts a cloudspace's month together.
type MonthlyReportService struct {
	uptime    ports.UptimeRepository
	spend     ReportSpend
	deploys   ports.DeployCounter
	incidents ports.IncidentReporter // nil: counts aren't available
	now       func() time.Time
}

func NewMonthlyReportService(uptime ports.UptimeRepository, spend ReportSpend, deploys ports.DeployCounter, incidents ports.IncidentReporter) *MonthlyReportService {
	return &MonthlyReportService{uptime: uptime, spend: spend, deploys: deploys, incidents: incidents, now: time.Now}
}

// Report builds month ("YYYY-MM", default this month). An invalid month is
// an error; a section that can't be read comes back null.
func (s *MonthlyReportService) Report(ctx context.Context, authorization, tenantID, cloudSpaceID, month, region, currency string) (*MonthlyReport, error) {
	spend, err := s.spend.Spend(ctx, tenantID, cloudSpaceID, month, region, currency)
	if err != nil {
		return nil, err
	}
	rep := &MonthlyReport{Month: spend.Month, From: spend.From, To: spend.To, AsOf: s.now().UTC(), Spend: spend}
	if previous, err := s.spend.Spend(ctx, tenantID, cloudSpaceID, spend.From.AddDate(0, -1, 0).Format("2006-01"), region, currency); err == nil {
		rep.PreviousSpend = previous
	}
	if totals, err := s.uptime.UptimeByAppDay(ctx, tenantID, cloudSpaceID, spend.From, spend.To); err == nil {
		rep.Uptime = buildUptimeReport(totals)
	}
	if n, err := s.deploys.CountDeploys(ctx, tenantID, cloudSpaceID, spend.From, spend.To); err == nil {
		rep.Deploys = &n
	}
	if s.incidents != nil {
		if counts, err := s.incidents.Counts(ctx, authorization, cloudSpaceID, spend.From, spend.To); err == nil {
			rep.Incidents = counts
		}
	}
	return rep, nil
}

func uptimePct(up, checks int) float64 {
	if checks == 0 {
		return 0
	}
	// Rounded down, so a few bad minutes never display as a perfect 100%.
	return math.Floor(float64(up)/float64(checks)*10000) / 100
}

func buildUptimeReport(totals []models.UptimeTotal) *UptimeReport {
	rep := &UptimeReport{Days: []UptimeDay{}, Apps: []UptimeApp{}, Method: uptimeMethod}
	if len(totals) == 0 {
		return rep
	}
	type tally struct {
		name       string
		checks, up int
	}
	days := map[string]*tally{}
	apps := map[string]*tally{}
	up := 0
	for _, t := range totals {
		key := t.Day.UTC().Format("2006-01-02")
		if days[key] == nil {
			days[key] = &tally{}
		}
		if apps[t.AppID] == nil {
			apps[t.AppID] = &tally{name: t.AppName}
		}
		days[key].checks += t.Checks
		days[key].up += t.UpChecks
		apps[t.AppID].checks += t.Checks
		apps[t.AppID].up += t.UpChecks
		rep.Checks += t.Checks
		up += t.UpChecks
	}
	rep.Pct = uptimePct(up, rep.Checks)
	rep.DownMinutes = rep.Checks - up
	for date, d := range days {
		rep.Days = append(rep.Days, UptimeDay{Date: date, Pct: uptimePct(d.up, d.checks), Checks: d.checks, DownMinutes: d.checks - d.up})
	}
	sort.Slice(rep.Days, func(i, j int) bool { return rep.Days[i].Date < rep.Days[j].Date })
	for id, a := range apps {
		rep.Apps = append(rep.Apps, UptimeApp{AppID: id, AppName: a.name, Pct: uptimePct(a.up, a.checks), Checks: a.checks, DownMinutes: a.checks - a.up})
	}
	sort.Slice(rep.Apps, func(i, j int) bool {
		if rep.Apps[i].Pct != rep.Apps[j].Pct {
			return rep.Apps[i].Pct < rep.Apps[j].Pct
		}
		return rep.Apps[i].AppName < rep.Apps[j].AppName
	})
	return rep
}
