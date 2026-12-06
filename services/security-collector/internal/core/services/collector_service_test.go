package services

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/security-collector/internal/core/domain"
)

type fakeRepo struct {
	latest         *domain.SecurityPostureReport
	latestErr      error
	trend          []domain.ScoreTrendPoint
	trendErr       error
	saved          []*domain.SecurityPostureReport
	getLatestCalls int
	saveCalls      int
}

func (f *fakeRepo) SavePostureReport(ctx context.Context, report *domain.SecurityPostureReport) error {
	f.saveCalls++
	f.saved = append(f.saved, report)
	return nil
}

func (f *fakeRepo) GetLatestPostureReport(ctx context.Context, clusterID string) (*domain.SecurityPostureReport, error) {
	f.getLatestCalls++
	if f.latestErr != nil {
		return nil, f.latestErr
	}
	return f.latest, nil
}

func (f *fakeRepo) GetPostureReportByID(ctx context.Context, reportID string) (*domain.SecurityPostureReport, error) {
	return nil, nil
}

func (f *fakeRepo) GetPostureReportsByCluster(ctx context.Context, clusterID string, limit int) ([]*domain.SecurityPostureReport, error) {
	return nil, nil
}

func (f *fakeRepo) GetPostureReportsByTimeRange(ctx context.Context, clusterID string, startTime, endTime time.Time) ([]*domain.SecurityPostureReport, error) {
	return nil, nil
}

func TestMapTrivyToVulnerabilities_AccumulatesAndNormalizesSeverity(t *testing.T) {
	svc := &CollectorService{}
	report := &domain.SecurityPostureReport{}

	// First ingestion (lowercase severities)
	trivy1 := &domain.TrivyReport{
		ArtifactName: "img-a",
		Namespace:    "ns-a",
		Vulnerabilities: []domain.TrivyVulnerability{
			{Severity: "critical"},
			{Severity: "HIGH"},
			{Severity: "medium"},
			{Severity: "low"},
		},
	}
	svc.mapTrivyToVulnerabilities(report, trivy1)

	if report.Vulnerabilities.CriticalCount != 1 {
		t.Fatalf("expected critical=1, got %d", report.Vulnerabilities.CriticalCount)
	}
	if report.Vulnerabilities.HighCount != 1 {
		t.Fatalf("expected high=1, got %d", report.Vulnerabilities.HighCount)
	}
	if report.Vulnerabilities.MediumCount != 1 {
		t.Fatalf("expected medium=1, got %d", report.Vulnerabilities.MediumCount)
	}
	if report.Vulnerabilities.LowCount != 1 {
		t.Fatalf("expected low=1, got %d", report.Vulnerabilities.LowCount)
	}

	// Second ingestion for a different image/namespace
	trivy2 := &domain.TrivyReport{
		ArtifactName: "img-b",
		Namespace:    "ns-b",
		Vulnerabilities: []domain.TrivyVulnerability{
			{Severity: "CRITICAL"},
			{Severity: "CRITICAL"},
			{Severity: "HIGH"},
		},
	}
	svc.mapTrivyToVulnerabilities(report, trivy2)

	// Totals should accumulate.
	if report.Vulnerabilities.CriticalCount != 3 {
		t.Fatalf("expected critical=3, got %d", report.Vulnerabilities.CriticalCount)
	}
	if report.Vulnerabilities.HighCount != 2 {
		t.Fatalf("expected high=2, got %d", report.Vulnerabilities.HighCount)
	}

	// We should have both images represented (not just the latest ingestion).
	if len(report.Vulnerabilities.TopAffectedImages) != 2 {
		t.Fatalf("expected 2 images, got %d", len(report.Vulnerabilities.TopAffectedImages))
	}
	// img-b should rank ahead of img-a by critical+high.
	if report.Vulnerabilities.TopAffectedImages[0].ImageName != "img-b" {
		t.Fatalf("expected top image img-b, got %q", report.Vulnerabilities.TopAffectedImages[0].ImageName)
	}

	// Namespaces should accumulate as well.
	if len(report.Vulnerabilities.TopAffectedNamespaces) != 2 {
		t.Fatalf("expected 2 namespaces, got %d", len(report.Vulnerabilities.TopAffectedNamespaces))
	}
}

func TestMapKyvernoToCompliance_CountsAndTopFailures(t *testing.T) {
	svc := &CollectorService{}
	report := &domain.SecurityPostureReport{}

	kyverno := &domain.KyvernoReport{
		Namespace: "ns-x",
		Results: []domain.PolicyResult{
			{Policy: "p1", Result: "FAIL", Severity: "high"},
			{Policy: "p1", Result: "fail", Severity: "critical"},
			{Policy: "p2", Result: "pass", Severity: "low"},
		},
	}
	svc.mapKyvernoToCompliance(report, kyverno)

	if report.Compliance.TotalWorkloads != 1 {
		t.Fatalf("expected total_workloads=1, got %d", report.Compliance.TotalWorkloads)
	}
	if report.Compliance.FailingWorkloads != 1 {
		t.Fatalf("expected failing_workloads=1, got %d", report.Compliance.FailingWorkloads)
	}
	if report.Compliance.PassingWorkloads != 0 {
		t.Fatalf("expected passing_workloads=0, got %d", report.Compliance.PassingWorkloads)
	}
	if len(report.Compliance.TopFailingPolicies) != 1 {
		t.Fatalf("expected 1 top failing policy group, got %d", len(report.Compliance.TopFailingPolicies))
	}
	pf := report.Compliance.TopFailingPolicies[0]
	if pf.PolicyName != "p1" || pf.Namespace != "ns-x" {
		t.Fatalf("unexpected policy group: %+v", pf)
	}
	if pf.FailureCount != 2 {
		t.Fatalf("expected failure_count=2, got %d", pf.FailureCount)
	}
	// Highest severity should win for the group.
	if pf.Severity != "critical" {
		t.Fatalf("expected severity=critical, got %q", pf.Severity)
	}
}

func TestMapFalcoToRuntimeThreats_WindowAndMitre(t *testing.T) {
	svc := &CollectorService{}
	report := &domain.SecurityPostureReport{
		RuntimeThreats: domain.RuntimeThreatsSummary{MITRETactics: map[string]int{}},
	}

	now := time.Now().UTC()
	oldEvent := &domain.FalcoEvent{
		Rule:     "Old",
		Priority: "Warning",
		Output:   "old",
		Time:     now.Add(-30 * time.Hour),
		OutputFields: map[string]string{
			"k8s.ns.name":  "default",
			"k8s.pod.name": "pod-old",
		},
		Tags: []string{"mitre_execution"},
	}
	newEvent := &domain.FalcoEvent{
		Rule:     "New",
		Priority: "Critical",
		Output:   "new",
		Time:     now.Add(-1 * time.Hour),
		OutputFields: map[string]string{
			"k8s.ns.name":  "default",
			"k8s.pod.name": "pod-new",
		},
		Tags: []string{"MITRE_ATT&CK_T1059"},
	}

	svc.mapFalcoToRuntimeThreats(report, oldEvent)
	svc.mapFalcoToRuntimeThreats(report, newEvent)

	if len(report.RuntimeThreats.RecentAlerts) != 2 {
		t.Fatalf("expected 2 recent alerts, got %d", len(report.RuntimeThreats.RecentAlerts))
	}
	// Newest first
	if report.RuntimeThreats.RecentAlerts[0].Rule != "New" {
		t.Fatalf("expected newest alert first, got %q", report.RuntimeThreats.RecentAlerts[0].Rule)
	}

	// Only the recent event should count in the last 24h.
	if report.RuntimeThreats.Alerts24h != 1 {
		t.Fatalf("expected alerts24h=1, got %d", report.RuntimeThreats.Alerts24h)
	}

	// MITRE aggregation should include both tag formats.
	if report.RuntimeThreats.MITRETactics["execution"] != 1 {
		t.Fatalf("expected mitre execution=1, got %d", report.RuntimeThreats.MITRETactics["execution"])
	}
	if report.RuntimeThreats.MITRETactics["MITRE_ATT&CK_T1059"] != 1 {
		t.Fatalf("expected MITRE_ATT&CK_T1059=1, got %d", report.RuntimeThreats.MITRETactics["MITRE_ATT&CK_T1059"])
	}
}

func (f *fakeRepo) GetPostureScoreTrend(ctx context.Context, clusterID string, startTime, endTime time.Time) ([]domain.ScoreTrendPoint, error) {
	if f.trendErr != nil {
		return nil, f.trendErr
	}
	return f.trend, nil
}

func (f *fakeRepo) DeletePostureReport(ctx context.Context, reportID string) error {
	return nil
}

func (f *fakeRepo) Close() error {
	return nil
}

func resetWeightEnv(t *testing.T) {
	t.Helper()
	keys := []string{
		"SECURITY_SCORING_WEIGHTS_JSON",
		"SECURITY_WEIGHT_VULNERABILITIES",
		"SECURITY_WEIGHT_COMPLIANCE",
		"SECURITY_WEIGHT_RUNTIME",
		"SECURITY_WEIGHT_RBAC",
		"SECURITY_WEIGHT_NETWORK",
		"SECURITY_WEIGHT_CONFIG",
		"SECURITY_WEIGHT_SECRETS",
		"SECURITY_WEIGHT_SUPPLY_CHAIN",
	}
	for _, key := range keys {
		t.Setenv(key, "")
	}
}

func TestIngestTrivyReportUpdatesVulnerabilities(t *testing.T) {
	resetWeightEnv(t)
	repo := &fakeRepo{latestErr: errors.New("not found")}
	service := NewCollectorService(repo)

	trivy := domain.TrivyReport{
		ArtifactName: "image-1",
		Vulnerabilities: []domain.TrivyVulnerability{
			{Severity: "CRITICAL"},
			{Severity: "CRITICAL"},
			{Severity: "HIGH"},
			{Severity: "MEDIUM"},
			{Severity: "LOW"},
		},
	}
	payload, err := json.Marshal(trivy)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}

	if err := service.IngestTrivyReport(context.Background(), "cluster-a", payload); err != nil {
		t.Fatalf("ingest: %v", err)
	}

	if repo.saveCalls != 1 || len(repo.saved) != 1 {
		t.Fatalf("expected save once, got %d", repo.saveCalls)
	}

	report := repo.saved[0]
	if report.Vulnerabilities.CriticalCount != 2 {
		t.Fatalf("critical count = %d", report.Vulnerabilities.CriticalCount)
	}
	if report.Vulnerabilities.HighCount != 1 {
		t.Fatalf("high count = %d", report.Vulnerabilities.HighCount)
	}
	if report.Vulnerabilities.MediumCount != 1 {
		t.Fatalf("medium count = %d", report.Vulnerabilities.MediumCount)
	}
	if report.Vulnerabilities.LowCount != 1 {
		t.Fatalf("low count = %d", report.Vulnerabilities.LowCount)
	}
	if len(report.Vulnerabilities.TopAffectedImages) != 1 {
		t.Fatalf("top affected images len = %d", len(report.Vulnerabilities.TopAffectedImages))
	}
	if report.OverallScore < 0 || report.OverallScore > 100 {
		t.Fatalf("overall score out of range: %f", report.OverallScore)
	}
}

// TestIngestTrivyReport_UnknownSeverity_DoesNotRejectWholeReport is a
// regression test for KUB-102: a live cluster had real Trivy vulnerabilities
// classified UNKNOWN (a genuine severity, not malformed data), and rejecting
// the whole report over one of them discarded the valid CRITICAL/HIGH data
// in the same report too.
func TestIngestTrivyReport_UnknownSeverity_DoesNotRejectWholeReport(t *testing.T) {
	resetWeightEnv(t)
	repo := &fakeRepo{latestErr: errors.New("not found")}
	service := NewCollectorService(repo)

	trivy := domain.TrivyReport{
		ArtifactName: "image-1",
		Vulnerabilities: []domain.TrivyVulnerability{
			{Severity: "CRITICAL"},
			{Severity: "UNKNOWN"},
		},
	}
	payload, err := json.Marshal(trivy)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}

	if err := service.IngestTrivyReport(context.Background(), "cluster-a", payload); err != nil {
		t.Fatalf("ingest should not fail on an UNKNOWN-severity entry: %v", err)
	}

	report := repo.saved[0]
	if report.Vulnerabilities.CriticalCount != 1 {
		t.Fatalf("expected the CRITICAL entry to still be counted, got critical=%d", report.Vulnerabilities.CriticalCount)
	}
}

func TestIngestKyvernoReportComputesCompliance(t *testing.T) {
	resetWeightEnv(t)
	repo := &fakeRepo{latestErr: errors.New("not found")}
	service := NewCollectorService(repo)

	kyverno := domain.KyvernoReport{
		Namespace: "ns-1",
		Results: []domain.PolicyResult{
			{Policy: "policy-1", Result: "fail", Severity: "HIGH"},
			{Policy: "policy-1", Result: "pass", Severity: "LOW"},
		},
	}
	payload, err := json.Marshal(kyverno)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}

	if err := service.IngestKyvernoReport(context.Background(), "cluster-a", payload); err != nil {
		t.Fatalf("ingest: %v", err)
	}

	report := repo.saved[0]
	if report.Compliance.TotalWorkloads != 1 {
		t.Fatalf("total workloads = %d", report.Compliance.TotalWorkloads)
	}
	if report.Compliance.FailingWorkloads != 1 {
		t.Fatalf("failing workloads = %d", report.Compliance.FailingWorkloads)
	}
	if report.Compliance.PassingWorkloads != 0 {
		t.Fatalf("passing workloads = %d", report.Compliance.PassingWorkloads)
	}
	if len(report.Compliance.TopFailingPolicies) != 1 {
		t.Fatalf("top failing policies len = %d", len(report.Compliance.TopFailingPolicies))
	}
}

func TestIngestFalcoEventUpdatesRuntimeThreats(t *testing.T) {
	resetWeightEnv(t)
	repo := &fakeRepo{latestErr: errors.New("not found")}
	service := NewCollectorService(repo)

	event := domain.FalcoEvent{
		Rule:     "Write below etc",
		Priority: "CRITICAL",
		Output:   "test output",
		Time:     time.Now().UTC(),
		Tags:     []string{"mitre_execution"},
		OutputFields: map[string]string{
			"k8s.ns.name":  "ns-1",
			"k8s.pod.name": "pod-1",
		},
	}
	payload, err := json.Marshal(event)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}

	if err := service.IngestFalcoEvent(context.Background(), "cluster-a", payload); err != nil {
		t.Fatalf("ingest: %v", err)
	}

	report := repo.saved[0]
	if report.RuntimeThreats.Alerts24h != 1 {
		t.Fatalf("alerts24h = %d", report.RuntimeThreats.Alerts24h)
	}
	if report.RuntimeThreats.MITRETactics["execution"] != 1 {
		t.Fatalf("mitre execution count = %d", report.RuntimeThreats.MITRETactics["execution"])
	}
	if len(report.RuntimeThreats.RecentAlerts) == 0 {
		t.Fatal("expected recent alerts")
	}
	if report.RuntimeThreats.RecentAlerts[0].Rule != event.Rule {
		t.Fatalf("alert rule = %s", report.RuntimeThreats.RecentAlerts[0].Rule)
	}
}

func TestGetPostureTrendDelegates(t *testing.T) {
	resetWeightEnv(t)
	trend := []domain.ScoreTrendPoint{{Timestamp: time.Now().UTC(), Score: 95}}
	repo := &fakeRepo{trend: trend}
	service := NewCollectorService(repo)

	start := time.Now().Add(-time.Hour)
	end := time.Now()
	result, err := service.GetPostureTrend(context.Background(), "cluster-a", start, end)
	if err != nil {
		t.Fatalf("trend: %v", err)
	}
	if len(result) != 1 || result[0].Score != 95 {
		t.Fatalf("unexpected trend result: %+v", result)
	}
}

// The next three tests use the exact JSON shape security-cron's real
// scanners send (privileged_roles/risky_bindings/stale_service_accounts,
// namespaces_without_policies/network_policies,
// unmanaged_secrets/stale_secrets/secrets_expiring_soon) -- not the
// findings/summary/metadata envelope validateGenericReport used to require
// unconditionally. This is a regression test for KUB-98: every one of these
// three report types was rejected with a 500 by every real caller before
// the fix, and even where accepted, the RBAC/Network/Secrets fields were
// never actually populated.

func TestIngestGenericReport_RBAC_RealShapeIsAcceptedAndMapped(t *testing.T) {
	resetWeightEnv(t)
	repo := &fakeRepo{latestErr: errors.New("not found")}
	service := NewCollectorService(repo)

	payload := []byte(`{
		"privileged_roles": [
			{"name": "cluster-admin-binding", "namespace": "", "permissions": ["*"], "risk_level": "critical"}
		],
		"risky_bindings": [
			{"name": "risky-1", "namespace": "default", "role_name": "cluster-admin", "subjects": ["system:serviceaccount:default:default"], "risk_score": 9.5, "risk_reasons": ["default SA bound to cluster-admin"]}
		],
		"stale_service_accounts": [
			{"name": "old-sa", "namespace": "default", "age_days": 400}
		]
	}`)

	if err := service.IngestGenericReport(context.Background(), "cluster-a", "rbac", payload); err != nil {
		t.Fatalf("ingest: %v", err)
	}

	report := repo.saved[0]
	if report.RBACRisks.PrivilegedRoleCount != 1 {
		t.Fatalf("privileged role count = %d", report.RBACRisks.PrivilegedRoleCount)
	}
	if report.RBACRisks.StaleServiceAccounts != 1 {
		t.Fatalf("stale service accounts = %d", report.RBACRisks.StaleServiceAccounts)
	}
	if len(report.RBACRisks.RiskyBindings) != 1 || report.RBACRisks.RiskyBindings[0].Name != "risky-1" {
		t.Fatalf("risky bindings = %+v", report.RBACRisks.RiskyBindings)
	}
	if len(report.RBACRisks.TopPrivilegedRoles) != 1 || report.RBACRisks.TopPrivilegedRoles[0].Name != "cluster-admin-binding" {
		t.Fatalf("top privileged roles = %+v", report.RBACRisks.TopPrivilegedRoles)
	}
}

func TestIngestGenericReport_Network_RealShapeIsAcceptedAndMapped(t *testing.T) {
	resetWeightEnv(t)
	repo := &fakeRepo{latestErr: errors.New("not found")}
	service := NewCollectorService(repo)

	payload := []byte(`{
		"namespaces_without_policies": ["default", "kube-public"],
		"network_policies": []
	}`)

	if err := service.IngestGenericReport(context.Background(), "cluster-a", "network", payload); err != nil {
		t.Fatalf("ingest: %v", err)
	}

	report := repo.saved[0]
	if len(report.NetworkSecurity.NamespacesWithoutPolicies) != 2 {
		t.Fatalf("namespaces without policies = %+v", report.NetworkSecurity.NamespacesWithoutPolicies)
	}
}

func TestIngestGenericReport_Secrets_RealShapeIsAcceptedAndMapped(t *testing.T) {
	resetWeightEnv(t)
	repo := &fakeRepo{latestErr: errors.New("not found")}
	service := NewCollectorService(repo)

	payload := []byte(`{
		"unmanaged_secrets": [{"name": "raw-secret", "namespace": "default"}],
		"stale_secrets": [{"name": "old-secret", "namespace": "default", "age_days": 500, "is_managed": true, "is_used": true}],
		"secrets_expiring_soon": [],
		"average_rotation_age_days": 45.5
	}`)

	if err := service.IngestGenericReport(context.Background(), "cluster-a", "secrets", payload); err != nil {
		t.Fatalf("ingest: %v", err)
	}

	report := repo.saved[0]
	if report.SecretsHygiene.UnmanagedSecrets != 1 {
		t.Fatalf("unmanaged secrets = %d", report.SecretsHygiene.UnmanagedSecrets)
	}
	if report.SecretsHygiene.StaleSecrets != 1 {
		t.Fatalf("stale secrets = %d", report.SecretsHygiene.StaleSecrets)
	}
	if report.SecretsHygiene.AverageRotationAge != 45.5 {
		t.Fatalf("average rotation age = %f", report.SecretsHygiene.AverageRotationAge)
	}
	if len(report.SecretsHygiene.TopStaleSecrets) != 1 || report.SecretsHygiene.TopStaleSecrets[0].Name != "old-secret" {
		t.Fatalf("top stale secrets = %+v", report.SecretsHygiene.TopStaleSecrets)
	}
}

func TestIngestGenericReport_RBAC_RejectsPayloadMissingAllKnownFields(t *testing.T) {
	resetWeightEnv(t)
	repo := &fakeRepo{latestErr: errors.New("not found")}
	service := NewCollectorService(repo)

	if err := service.IngestGenericReport(context.Background(), "cluster-a", "rbac", []byte(`{"unrelated": true}`)); err == nil {
		t.Fatal("expected an error for a payload with none of the known rbac fields")
	}
}

func TestGetOrCreateUsesRecentReport(t *testing.T) {
	resetWeightEnv(t)
	recent := &domain.SecurityPostureReport{
		ID:        "r1",
		ClusterID: "cluster-a",
		Timestamp: time.Now().Add(-30 * time.Minute),
		RuntimeThreats: domain.RuntimeThreatsSummary{
			MITRETactics: map[string]int{},
		},
	}
	repo := &fakeRepo{latest: recent}
	service := NewCollectorService(repo)

	payload, err := json.Marshal(domain.TrivyReport{ArtifactName: "image-1", Vulnerabilities: []domain.TrivyVulnerability{}})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}

	if err := service.IngestTrivyReport(context.Background(), "cluster-a", payload); err != nil {
		t.Fatalf("ingest: %v", err)
	}

	if len(repo.saved) != 1 {
		t.Fatalf("expected saved report")
	}
	if repo.saved[0] != recent {
		t.Fatal("expected to reuse recent report")
	}
}
