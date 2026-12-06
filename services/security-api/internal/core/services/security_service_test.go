package services

import (
	"context"
	"testing"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/security-api/internal/core/domain"
)

// fakeRepository is an in-memory ports.SecurityRepository. Its
// GetLatestReport mirrors the real Postgres adapter's post-fix contract:
// no report yet for a cluster is a zero-value report + nil error, not an
// error -- GetSummary must be able to build a dashboard around that
// without panicking or propagating a 500.
type fakeRepository struct {
	reports map[string]*domain.SecurityPostureReport
}

func (f *fakeRepository) UpsertReport(ctx context.Context, report *domain.SecurityPostureReport) error {
	return nil
}

func (f *fakeRepository) GetLatestReport(ctx context.Context, clusterID string) (*domain.SecurityPostureReport, error) {
	if r, ok := f.reports[clusterID]; ok {
		return r, nil
	}
	return &domain.SecurityPostureReport{ClusterID: clusterID}, nil
}

func (f *fakeRepository) GetHistoricalReports(ctx context.Context, clusterID string, start, end time.Time, limit int) ([]*domain.SecurityPostureReport, error) {
	return nil, nil
}

func (f *fakeRepository) GetTrendPoints(ctx context.Context, clusterID string, start, end time.Time) ([]domain.ScoreTrendPoint, error) {
	return nil, nil
}

func TestGetSummary_NoReportForCluster_ReturnsEmptyDashboardNotError(t *testing.T) {
	repo := &fakeRepository{reports: map[string]*domain.SecurityPostureReport{}}
	svc := NewSecurityService(repo)

	summary, err := svc.GetSummary(context.Background(), "brand-new-cluster")

	if err != nil {
		t.Fatalf("expected no error for a cluster with no scans yet, got %v", err)
	}
	if summary == nil {
		t.Fatal("expected a non-nil empty dashboard summary")
	}
	if summary.ClusterID != "brand-new-cluster" {
		t.Fatalf("expected ClusterID to be threaded through, got %q", summary.ClusterID)
	}
	if summary.OverallScore != 0 {
		t.Fatalf("expected zero-value score for an unscanned cluster, got %v", summary.OverallScore)
	}
}

func TestGetSummary_ExistingReport_ReturnsItsScore(t *testing.T) {
	repo := &fakeRepository{reports: map[string]*domain.SecurityPostureReport{
		"prod": {ClusterID: "prod", OverallScore: 82},
	}}
	svc := NewSecurityService(repo)

	summary, err := svc.GetSummary(context.Background(), "prod")

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if summary.OverallScore != 82 {
		t.Fatalf("expected score 82, got %v", summary.OverallScore)
	}
}

func TestNormalizeVulnerabilitySummary_SortsAndTrimsTop10(t *testing.T) {
	var imgs []domain.AffectedImage
	for i := 0; i < 12; i++ {
		imgs = append(imgs, domain.AffectedImage{
			ImageName:     "img-" + string(rune('a'+i)),
			CriticalCount: i % 3,
			HighCount:     i,
		})
	}

	out := normalizeVulnerabilitySummary(domain.VulnerabilitySummary{TopAffectedImages: imgs})
	if len(out.TopAffectedImages) != 10 {
		t.Fatalf("expected 10 images, got %d", len(out.TopAffectedImages))
	}
	// Highest (critical+high) should be first.
	first := out.TopAffectedImages[0]
	last := out.TopAffectedImages[len(out.TopAffectedImages)-1]
	firstTotal := first.CriticalCount + first.HighCount
	lastTotal := last.CriticalCount + last.HighCount
	if firstTotal < lastTotal {
		t.Fatalf("expected sorted desc by total, first=%d last=%d", firstTotal, lastTotal)
	}
}

func TestNormalizeComplianceSummary_SortsAndTrimsTop10(t *testing.T) {
	var failures []domain.PolicyFailure
	for i := 0; i < 12; i++ {
		sev := "low"
		if i%4 == 0 {
			sev = "critical"
		}
		failures = append(failures, domain.PolicyFailure{
			PolicyName:   "p" + string(rune('a'+i)),
			Namespace:    "ns",
			FailureCount: i,
			Severity:     sev,
		})
	}

	out := normalizeComplianceSummary(domain.ComplianceSummary{TopFailingPolicies: failures})
	if len(out.TopFailingPolicies) != 10 {
		t.Fatalf("expected 10 policies, got %d", len(out.TopFailingPolicies))
	}
	if out.TopFailingPolicies[0].FailureCount < out.TopFailingPolicies[len(out.TopFailingPolicies)-1].FailureCount {
		t.Fatalf("expected sorted desc by failure_count")
	}
}

func TestNormalizeRuntimeThreatsSummary_ComputesSlidingWindowAndMitre(t *testing.T) {
	now := time.Now().UTC()
	summary := domain.RuntimeThreatsSummary{
		RecentAlerts: []domain.RuntimeAlert{
			{Rule: "old", Timestamp: now.Add(-25 * time.Hour), Tags: []string{"mitre_execution"}},
			{Rule: "new", Timestamp: now.Add(-1 * time.Hour), Tags: []string{"MITRE_ATT&CK_T1059"}},
		},
	}

	out := normalizeRuntimeThreatsSummary(summary)
	if out.Alerts24h != 1 {
		t.Fatalf("expected alerts24h=1, got %d", out.Alerts24h)
	}
	if out.MITRETactics["execution"] != 1 {
		t.Fatalf("expected mitre execution=1, got %d", out.MITRETactics["execution"])
	}
	if out.MITRETactics["MITRE_ATT&CK_T1059"] != 1 {
		t.Fatalf("expected MITRE_ATT&CK_T1059=1, got %d", out.MITRETactics["MITRE_ATT&CK_T1059"])
	}
	// Ensure newest first.
	if len(out.RecentAlerts) != 2 || out.RecentAlerts[0].Rule != "new" {
		t.Fatalf("expected newest alert first")
	}
}
