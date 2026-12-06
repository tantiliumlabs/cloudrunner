package services

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/security-collector/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/services/security-collector/internal/core/ports"
)

type CollectorService struct {
	// mu serialises ingest operations: each Ingest* method performs a
	// read-modify-write on the posture report, so concurrent calls must not race.
	mu         sync.Mutex
	repository ports.SecurityPostureRepository
	publisher  ports.PostureSnapshotPublisher
	weights    map[string]float64
}

func NewCollectorService(repo ports.SecurityPostureRepository) *CollectorService {
	return &CollectorService{
		repository: repo,
		publisher:  nil,
		weights:    loadScoreWeights(),
	}
}

func NewCollectorServiceWithPublisher(repo ports.SecurityPostureRepository, publisher ports.PostureSnapshotPublisher) *CollectorService {
	return &CollectorService{
		repository: repo,
		publisher:  publisher,
		weights:    loadScoreWeights(),
	}
}

func (s *CollectorService) GetLatestPostureReport(ctx context.Context, clusterID string) (*domain.SecurityPostureReport, error) {
	return s.repository.GetLatestPostureReport(ctx, clusterID)
}

func (s *CollectorService) GetPostureTrend(ctx context.Context, clusterID string, startTime, endTime time.Time) ([]domain.ScoreTrendPoint, error) {
	return s.repository.GetPostureScoreTrend(ctx, clusterID, startTime, endTime)
}

// IngestTrivyReport processes Trivy vulnerability scan results
func (s *CollectorService) IngestTrivyReport(ctx context.Context, clusterID string, reportJSON []byte) error {
	var trivyReport domain.TrivyReport
	if err := json.Unmarshal(reportJSON, &trivyReport); err != nil {
		return fmt.Errorf("failed to unmarshal trivy report: %w", err)
	}
	if err := validateTrivyReport(&trivyReport); err != nil {
		return fmt.Errorf("invalid trivy report: %w", err)
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	report, err := s.getOrCreatePostureReport(ctx, clusterID)
	if err != nil {
		return err
	}

	s.mapTrivyToVulnerabilities(report, &trivyReport)
	s.finalizeReport(report)

	if err := s.repository.SavePostureReport(ctx, report); err != nil {
		return err
	}
	return s.publishSnapshot(ctx, report)
}

// IngestKyvernoReport processes Kyverno policy compliance results
func (s *CollectorService) IngestKyvernoReport(ctx context.Context, clusterID string, reportJSON []byte) error {
	var kyvernoReport domain.KyvernoReport
	if err := json.Unmarshal(reportJSON, &kyvernoReport); err != nil {
		return fmt.Errorf("failed to unmarshal kyverno report: %w", err)
	}
	if err := validateKyvernoReport(&kyvernoReport); err != nil {
		return fmt.Errorf("invalid kyverno report: %w", err)
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	report, err := s.getOrCreatePostureReport(ctx, clusterID)
	if err != nil {
		return err
	}

	s.mapKyvernoToCompliance(report, &kyvernoReport)
	s.finalizeReport(report)

	if err := s.repository.SavePostureReport(ctx, report); err != nil {
		return err
	}
	return s.publishSnapshot(ctx, report)
}

// IngestFalcoEvent processes Falco runtime security events
func (s *CollectorService) IngestFalcoEvent(ctx context.Context, clusterID string, eventJSON []byte) error {
	var falcoEvent domain.FalcoEvent
	if err := json.Unmarshal(eventJSON, &falcoEvent); err != nil {
		return fmt.Errorf("failed to unmarshal falco event: %w", err)
	}
	if err := validateFalcoEvent(&falcoEvent); err != nil {
		return fmt.Errorf("invalid falco event: %w", err)
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	report, err := s.getOrCreatePostureReport(ctx, clusterID)
	if err != nil {
		return err
	}

	s.mapFalcoToRuntimeThreats(report, &falcoEvent)
	s.finalizeReport(report)

	if err := s.repository.SavePostureReport(ctx, report); err != nil {
		return err
	}
	return s.publishSnapshot(ctx, report)
}

// IngestKubeBenchReport processes CIS benchmark results
func (s *CollectorService) IngestKubeBenchReport(ctx context.Context, clusterID string, reportJSON []byte) error {
	var kubeBenchReport domain.KubeBenchReport
	if err := json.Unmarshal(reportJSON, &kubeBenchReport); err != nil {
		return fmt.Errorf("failed to unmarshal kube-bench report: %w", err)
	}
	if err := validateKubeBenchReport(&kubeBenchReport); err != nil {
		return fmt.Errorf("invalid kube-bench report: %w", err)
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	report, err := s.getOrCreatePostureReport(ctx, clusterID)
	if err != nil {
		return err
	}

	s.mapKubeBenchToConfigDrift(report, &kubeBenchReport)
	s.finalizeReport(report)

	if err := s.repository.SavePostureReport(ctx, report); err != nil {
		return err
	}
	return s.publishSnapshot(ctx, report)
}

// IngestGenericReport processes generic security data
func (s *CollectorService) IngestGenericReport(ctx context.Context, clusterID, reportType string, reportJSON []byte) error {
	if err := validateGenericReport(reportType, reportJSON); err != nil {
		return fmt.Errorf("invalid %s report: %w", reportType, err)
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	report, err := s.getOrCreatePostureReport(ctx, clusterID)
	if err != nil {
		return err
	}

	switch reportType {
	case "rbac":
		if err := s.mapGenericToRBAC(report, reportJSON); err != nil {
			return fmt.Errorf("failed to map rbac data: %w", err)
		}
	case "kubeaudit":
		if err := s.mapGenericToKubeAudit(report, reportJSON); err != nil {
			return fmt.Errorf("failed to map kubeaudit data: %w", err)
		}
	case "network":
		if err := s.mapGenericToNetwork(report, reportJSON); err != nil {
			return fmt.Errorf("failed to map network data: %w", err)
		}
	case "secrets":
		if err := s.mapGenericToSecrets(report, reportJSON); err != nil {
			return fmt.Errorf("failed to map secrets data: %w", err)
		}
	case "supply-chain":
		if err := s.mapGenericToSupplyChain(report, reportJSON); err != nil {
			return fmt.Errorf("failed to map supply-chain data: %w", err)
		}
	default:
		return fmt.Errorf("unknown report type: %s", reportType)
	}

	s.finalizeReport(report)
	if err := s.repository.SavePostureReport(ctx, report); err != nil {
		return err
	}
	return s.publishSnapshot(ctx, report)
}

func (s *CollectorService) publishSnapshot(ctx context.Context, report *domain.SecurityPostureReport) error {
	if s.publisher == nil {
		return nil
	}
	return s.publisher.PublishPostureSnapshot(ctx, report)
}

// Helper methods for mapping source data to posture model

func (s *CollectorService) mapTrivyToVulnerabilities(report *domain.SecurityPostureReport, trivy *domain.TrivyReport) {
	imageVulnMap := make(map[string]*domain.AffectedImage)
	namespaceVulnMap := make(map[string]*domain.NamespaceVulns)

	// Preserve per-finding detail (previously only severity-bucket counts
	// survived) so the frontend can show a real "CVE-2024-XXXX in package X,
	// fix available in Y" list instead of just "3 critical". Deduped by
	// identity so repeated ingestions of the same scan don't duplicate;
	// capped at 200 (same bounding idea as RuntimeThreats.RecentAlerts's
	// cap of 50) to bound growth on the JSONB-blob-per-snapshot model.
	findingKey := func(f domain.VulnerabilityFinding) string {
		return f.VulnerabilityID + "|" + f.ImageName + "|" + f.Namespace + "|" + f.Workload
	}
	findingMap := make(map[string]domain.VulnerabilityFinding, len(report.Vulnerabilities.TopFindings))
	for _, f := range report.Vulnerabilities.TopFindings {
		findingMap[findingKey(f)] = f
	}
	trivySeverityRank := map[string]int{"CRITICAL": 4, "HIGH": 3, "MEDIUM": 2, "LOW": 1}

	// Seed maps with existing aggregates so repeated ingestions within the same
	// snapshot window produce correct totals.
	for i := range report.Vulnerabilities.TopAffectedImages {
		img := &report.Vulnerabilities.TopAffectedImages[i]
		if img.ImageName == "" {
			continue
		}
		clone := *img
		imageVulnMap[img.ImageName] = &clone
	}
	for i := range report.Vulnerabilities.TopAffectedNamespaces {
		ns := &report.Vulnerabilities.TopAffectedNamespaces[i]
		if ns.Namespace == "" {
			continue
		}
		clone := *ns
		namespaceVulnMap[ns.Namespace] = &clone
	}

	for _, vuln := range trivy.Vulnerabilities {
		sev := strings.ToUpper(strings.TrimSpace(vuln.Severity))
		switch sev {
		case "CRITICAL":
			report.Vulnerabilities.CriticalCount++
		case "HIGH":
			report.Vulnerabilities.HighCount++
		case "MEDIUM":
			report.Vulnerabilities.MediumCount++
		case "LOW":
			report.Vulnerabilities.LowCount++
		}

		if trivy.Namespace != "" {
			ns := namespaceVulnMap[trivy.Namespace]
			if ns == nil {
				ns = &domain.NamespaceVulns{Namespace: trivy.Namespace}
				namespaceVulnMap[trivy.Namespace] = ns
			}
			if sev == "CRITICAL" {
				ns.CriticalCount++
			} else if sev == "HIGH" {
				ns.HighCount++
			}
		}

		img := imageVulnMap[trivy.ArtifactName]
		if img == nil {
			img = &domain.AffectedImage{ImageName: trivy.ArtifactName}
			imageVulnMap[trivy.ArtifactName] = img
		}
		if sev == "CRITICAL" {
			img.CriticalCount++
		} else if sev == "HIGH" {
			img.HighCount++
		}

		f := domain.VulnerabilityFinding{
			VulnerabilityID:  vuln.VulnerabilityID,
			Severity:         sev,
			PkgName:          vuln.PkgName,
			InstalledVersion: vuln.InstalledVersion,
			FixedVersion:     vuln.FixedVersion,
			ImageName:        trivy.ArtifactName,
			Namespace:        trivy.Namespace,
			Workload:         trivy.Workload,
			WorkloadKind:     trivy.WorkloadKind,
		}
		findingMap[findingKey(f)] = f
	}

	findings := make([]domain.VulnerabilityFinding, 0, len(findingMap))
	for _, f := range findingMap {
		findings = append(findings, f)
	}
	sort.Slice(findings, func(i, j int) bool {
		si, sj := trivySeverityRank[findings[i].Severity], trivySeverityRank[findings[j].Severity]
		if si != sj {
			return si > sj
		}
		return findings[i].VulnerabilityID < findings[j].VulnerabilityID
	})
	if len(findings) > 200 {
		findings = findings[:200]
	}
	report.Vulnerabilities.TopFindings = findings

	topImages := make([]domain.AffectedImage, 0, len(imageVulnMap))
	for _, img := range imageVulnMap {
		topImages = append(topImages, *img)
	}
	sort.Slice(topImages, func(i, j int) bool {
		totalI := topImages[i].CriticalCount + topImages[i].HighCount
		totalJ := topImages[j].CriticalCount + topImages[j].HighCount
		if totalI != totalJ {
			return totalI > totalJ
		}
		return topImages[i].ImageName < topImages[j].ImageName
	})
	report.Vulnerabilities.TopAffectedImages = topImages

	// Map: vulnerabilities.topAffectedNamespaces by namespace + critical/high totals
	if len(namespaceVulnMap) > 0 {
		out := make([]domain.NamespaceVulns, 0, len(namespaceVulnMap))
		for _, ns := range namespaceVulnMap {
			out = append(out, *ns)
		}
		sort.Slice(out, func(i, j int) bool {
			totalI := out[i].CriticalCount + out[i].HighCount
			totalJ := out[j].CriticalCount + out[j].HighCount
			if totalI != totalJ {
				return totalI > totalJ
			}
			return out[i].Namespace < out[j].Namespace
		})
		report.Vulnerabilities.TopAffectedNamespaces = out
	}
}

func (s *CollectorService) mapKyvernoToCompliance(report *domain.SecurityPostureReport, kyverno *domain.KyvernoReport) {
	report.Compliance.TotalWorkloads++

	policyFailureMap := make(map[string]*domain.PolicyFailure)
	hasFailed := false
	severityRank := map[string]int{"critical": 4, "high": 3, "medium": 2, "low": 1}

	for _, result := range kyverno.Results {
		if strings.EqualFold(strings.TrimSpace(result.Result), "fail") {
			hasFailed = true
			key := result.Policy + "|" + kyverno.Namespace
			if pf, exists := policyFailureMap[key]; exists {
				pf.FailureCount++
				// Keep the highest severity (and its message) seen for this
				// policy/namespace group.
				if severityRank[strings.ToLower(result.Severity)] > severityRank[strings.ToLower(pf.Severity)] {
					pf.Severity = result.Severity
					pf.Message = result.Message
				}
			} else {
				policyFailureMap[key] = &domain.PolicyFailure{
					PolicyName:   result.Policy,
					FailureCount: 1,
					Severity:     result.Severity,
					Namespace:    kyverno.Namespace,
					Message:      result.Message,
				}
			}
		}
	}

	if hasFailed {
		report.Compliance.FailingWorkloads++
	} else {
		report.Compliance.PassingWorkloads++
	}

	if report.Compliance.TotalWorkloads > 0 {
		report.Compliance.CompliancePercent = float64(report.Compliance.PassingWorkloads) /
			float64(report.Compliance.TotalWorkloads) * 100
	}

	// Map: compliance.topFailures group by policy/namespace, merged across ingestions.
	merged := make(map[string]*domain.PolicyFailure)
	for i := range report.Compliance.TopFailingPolicies {
		pf := &report.Compliance.TopFailingPolicies[i]
		merged[pf.PolicyName+"|"+pf.Namespace] = pf
	}
	for _, pf := range policyFailureMap {
		key := pf.PolicyName + "|" + pf.Namespace
		if existing := merged[key]; existing != nil {
			existing.FailureCount += pf.FailureCount
			if severityRank[strings.ToLower(pf.Severity)] > severityRank[strings.ToLower(existing.Severity)] {
				existing.Severity = pf.Severity
				existing.Message = pf.Message
			}
		} else {
			clone := *pf
			report.Compliance.TopFailingPolicies = append(report.Compliance.TopFailingPolicies, clone)
			merged[key] = &report.Compliance.TopFailingPolicies[len(report.Compliance.TopFailingPolicies)-1]
		}
	}

	sort.Slice(report.Compliance.TopFailingPolicies, func(i, j int) bool {
		if report.Compliance.TopFailingPolicies[i].FailureCount != report.Compliance.TopFailingPolicies[j].FailureCount {
			return report.Compliance.TopFailingPolicies[i].FailureCount > report.Compliance.TopFailingPolicies[j].FailureCount
		}
		// If counts tie, show higher severity first.
		si := severityRank[strings.ToLower(report.Compliance.TopFailingPolicies[i].Severity)]
		sj := severityRank[strings.ToLower(report.Compliance.TopFailingPolicies[j].Severity)]
		if si != sj {
			return si > sj
		}
		return report.Compliance.TopFailingPolicies[i].PolicyName < report.Compliance.TopFailingPolicies[j].PolicyName
	})
}

func (s *CollectorService) mapFalcoToRuntimeThreats(report *domain.SecurityPostureReport, falco *domain.FalcoEvent) {
	now := time.Now().UTC()
	alert := domain.RuntimeAlert{
		Rule:      falco.Rule,
		Priority:  falco.Priority,
		Timestamp: falco.Time,
		Namespace: falco.OutputFields["k8s.ns.name"],
		PodName:   falco.OutputFields["k8s.pod.name"],
		Output:    falco.Output,
		Tags:      falco.Tags,
	}

	// Map: runtime.recentAlerts last N (N=50, newest first)
	report.RuntimeThreats.RecentAlerts = append(report.RuntimeThreats.RecentAlerts, alert)
	sort.Slice(report.RuntimeThreats.RecentAlerts, func(i, j int) bool {
		return report.RuntimeThreats.RecentAlerts[i].Timestamp.After(report.RuntimeThreats.RecentAlerts[j].Timestamp)
	})
	if len(report.RuntimeThreats.RecentAlerts) > 50 {
		report.RuntimeThreats.RecentAlerts = report.RuntimeThreats.RecentAlerts[:50]
	}

	// Map: runtime.alerts24h count windowed (derived from timestamps)
	alerts24h := 0
	for _, a := range report.RuntimeThreats.RecentAlerts {
		if now.Sub(a.Timestamp) < 24*time.Hour {
			alerts24h++
		}
	}
	report.RuntimeThreats.Alerts24h = alerts24h

	// Map: runtime.mitreTactics if tags exist (recomputed from recent alerts to avoid double counting)
	mitre := make(map[string]int)
	for _, a := range report.RuntimeThreats.RecentAlerts {
		for _, tag := range a.Tags {
			if strings.HasPrefix(tag, "mitre_") && len(tag) > 6 {
				mitre[tag[6:]]++
				continue
			}
			if strings.HasPrefix(tag, "MITRE_ATT&CK_") || strings.HasPrefix(tag, "MITRE_ATT&CK") {
				mitre[tag]++
				continue
			}
		}
	}
	report.RuntimeThreats.MITRETactics = mitre
}

func (s *CollectorService) mapKubeBenchToConfigDrift(report *domain.SecurityPostureReport, kubeBench *domain.KubeBenchReport) {
	totalChecks := 0
	passedChecks := 0
	failedChecks := 0
	var topFailures []domain.CISCheck

	for _, controlGroup := range kubeBench.Controls {
		for _, check := range controlGroup.Results {
			totalChecks++
			if check.Status == "PASS" {
				passedChecks++
			} else if check.Status == "FAIL" {
				failedChecks++
				topFailures = append(topFailures, domain.CISCheck{
					CheckID:     check.TestNumber,
					Description: check.TestDesc,
					Status:      check.Status,
					Severity:    check.Severity,
					Remediation: check.Remediation,
				})
			}
		}
	}

	report.ConfigurationDrift.TotalChecks = totalChecks
	report.ConfigurationDrift.PassedChecks = passedChecks
	report.ConfigurationDrift.FailedChecks = failedChecks

	if totalChecks > 0 {
		report.ConfigurationDrift.CISScore = float64(passedChecks) / float64(totalChecks) * 100
	}

	sort.Slice(topFailures, func(i, j int) bool {
		severityOrder := map[string]int{"CRITICAL": 4, "HIGH": 3, "MEDIUM": 2, "LOW": 1}
		return severityOrder[topFailures[i].Severity] > severityOrder[topFailures[j].Severity]
	})
	if len(topFailures) > 10 {
		topFailures = topFailures[:10]
	}
	report.ConfigurationDrift.TopFailingChecks = topFailures
}

// mapGenericToRBAC maps security-cron's RBACReport shape (privileged_roles,
// risky_bindings, stale_service_accounts) into the posture report. Each scan
// is a full current-state snapshot, not an incremental delta, so this
// replaces RBACRisks outright rather than accumulating like the
// vulnerability/compliance mappers above.
func (s *CollectorService) mapGenericToRBAC(report *domain.SecurityPostureReport, data []byte) error {
	var payload struct {
		PrivilegedRoles []struct {
			Name        string   `json:"name"`
			Namespace   string   `json:"namespace"`
			Permissions []string `json:"permissions"`
			RiskLevel   string   `json:"risk_level"`
		} `json:"privileged_roles"`
		RiskyBindings []struct {
			Name        string   `json:"name"`
			Namespace   string   `json:"namespace"`
			RoleName    string   `json:"role_name"`
			Subjects    []string `json:"subjects"`
			RiskScore   float64  `json:"risk_score"`
			RiskReasons []string `json:"risk_reasons"`
		} `json:"risky_bindings"`
		StaleServiceAccounts []struct {
			Name string `json:"name"`
		} `json:"stale_service_accounts"`
	}
	if err := json.Unmarshal(data, &payload); err != nil {
		return fmt.Errorf("failed to parse rbac payload: %w", err)
	}

	riskyBindings := make([]domain.RiskyBinding, 0, len(payload.RiskyBindings))
	for _, b := range payload.RiskyBindings {
		riskyBindings = append(riskyBindings, domain.RiskyBinding{
			Name:        b.Name,
			Namespace:   b.Namespace,
			RoleName:    b.RoleName,
			Subjects:    b.Subjects,
			RiskScore:   b.RiskScore,
			RiskReasons: b.RiskReasons,
		})
	}
	sort.Slice(riskyBindings, func(i, j int) bool { return riskyBindings[i].RiskScore > riskyBindings[j].RiskScore })
	if len(riskyBindings) > 10 {
		riskyBindings = riskyBindings[:10]
	}

	topPrivileged := make([]domain.PrivilegedRole, 0, len(payload.PrivilegedRoles))
	for _, r := range payload.PrivilegedRoles {
		topPrivileged = append(topPrivileged, domain.PrivilegedRole{
			Name:        r.Name,
			Namespace:   r.Namespace,
			Permissions: r.Permissions,
			RiskLevel:   r.RiskLevel,
		})
	}
	if len(topPrivileged) > 10 {
		topPrivileged = topPrivileged[:10]
	}

	report.RBACRisks = domain.RBACRiskSummary{
		PrivilegedRoleCount:  len(payload.PrivilegedRoles),
		StaleServiceAccounts: len(payload.StaleServiceAccounts),
		RiskyBindings:        riskyBindings,
		TopPrivilegedRoles:   topPrivileged,
	}
	return nil
}

func (s *CollectorService) mapGenericToKubeAudit(_ *domain.SecurityPostureReport, data []byte) error {
	var auditData map[string]interface{}
	if err := json.Unmarshal(data, &auditData); err != nil {
		return fmt.Errorf("failed to parse kubeaudit payload: %w", err)
	}
	return nil
}

// mapGenericToNetwork maps security-cron's NetworkReport. That scanner only
// checks NetworkPolicy presence, not live traffic, so BlockedConnections24h/
// AllowedConnections24h/TopBlockedFlows (which need a CNI/flow-log source
// this cluster doesn't have) are deliberately left at their zero default
// rather than fabricated -- only NamespacesWithoutPolicies is real data here.
func (s *CollectorService) mapGenericToNetwork(report *domain.SecurityPostureReport, data []byte) error {
	var payload struct {
		NamespacesWithoutPolicies []string `json:"namespaces_without_policies"`
	}
	if err := json.Unmarshal(data, &payload); err != nil {
		return fmt.Errorf("failed to parse network payload: %w", err)
	}
	report.NetworkSecurity.NamespacesWithoutPolicies = payload.NamespacesWithoutPolicies
	return nil
}

// mapGenericToSecrets maps security-cron's SecretsReport (full current-state
// snapshot, so this replaces SecretsHygiene outright, matching mapGenericToRBAC).
func (s *CollectorService) mapGenericToSecrets(report *domain.SecurityPostureReport, data []byte) error {
	var payload struct {
		UnmanagedSecrets []struct {
			Name string `json:"name"`
		} `json:"unmanaged_secrets"`
		StaleSecrets []struct {
			Name        string    `json:"name"`
			Namespace   string    `json:"namespace"`
			CreatedAt   time.Time `json:"created_at"`
			LastRotated time.Time `json:"last_rotated"`
			AgeDays     int       `json:"age_days"`
			IsManaged   bool      `json:"is_managed"`
			IsUsed      bool      `json:"is_used"`
		} `json:"stale_secrets"`
		SecretsExpiringSoon []struct {
			Name string `json:"name"`
		} `json:"secrets_expiring_soon"`
		AverageRotationAgeDays float64 `json:"average_rotation_age_days"`
	}
	if err := json.Unmarshal(data, &payload); err != nil {
		return fmt.Errorf("failed to parse secrets payload: %w", err)
	}

	topStale := make([]domain.SecretInfo, 0, len(payload.StaleSecrets))
	for _, sec := range payload.StaleSecrets {
		topStale = append(topStale, domain.SecretInfo{
			Name:        sec.Name,
			Namespace:   sec.Namespace,
			CreatedAt:   sec.CreatedAt,
			LastRotated: sec.LastRotated,
			AgeDays:     sec.AgeDays,
			IsManaged:   sec.IsManaged,
			IsUsed:      sec.IsUsed,
		})
	}
	sort.Slice(topStale, func(i, j int) bool { return topStale[i].AgeDays > topStale[j].AgeDays })
	if len(topStale) > 10 {
		topStale = topStale[:10]
	}

	report.SecretsHygiene = domain.SecretsHygieneSummary{
		UnmanagedSecrets:    len(payload.UnmanagedSecrets),
		SecretsExpiringSoon: len(payload.SecretsExpiringSoon),
		StaleSecrets:        len(payload.StaleSecrets),
		AverageRotationAge:  payload.AverageRotationAgeDays,
		TopStaleSecrets:     topStale,
	}
	return nil
}

// mapGenericToSupplyChain maps security-cron's SupplyChainReport (full
// current-state snapshot, so this replaces SupplyChain outright, matching
// mapGenericToRBAC/mapGenericToSecrets). ProvenanceStatus is deliberately
// left at its zero value -- SLSA provenance-attestation verification is a
// further, more specialized check than plain signature verification and
// isn't implemented by the scanner; leaving it zeroed rather than
// conflating it with SignedImagesPercent keeps the two honestly separate.
func (s *CollectorService) mapGenericToSupplyChain(report *domain.SecurityPostureReport, data []byte) error {
	var payload struct {
		TotalImages            int      `json:"total_images"`
		SigningCheckConfigured bool     `json:"signing_check_configured"`
		SignedImagesPercent    float64  `json:"signed_images_percent"`
		UnsignedImages         []string `json:"unsigned_images"`
		SBOMCoveragePercent    float64  `json:"sbom_coverage_percent"`
		ImagesWithoutSBOM      []string `json:"images_without_sbom"`
	}
	if err := json.Unmarshal(data, &payload); err != nil {
		return fmt.Errorf("failed to parse supply-chain payload: %w", err)
	}

	report.SupplyChain = domain.SupplyChainSummary{
		TotalImages:            payload.TotalImages,
		SigningCheckConfigured: payload.SigningCheckConfigured,
		SignedImagesPercent:    payload.SignedImagesPercent,
		SBOMCoveragePercent:    payload.SBOMCoveragePercent,
		UnsignedImages:         payload.UnsignedImages,
		ImagesWithoutSBOM:      payload.ImagesWithoutSBOM,
		ProvenanceStatus:       report.SupplyChain.ProvenanceStatus, // preserved, never populated (see comment above)
	}
	return nil
}

// finalizeReport runs the cross-cutting recomputations that depend on
// whichever sections are currently populated in the report, after every
// single-source ingest (each Ingest* method only updates its own section
// via a read-modify-write, so these can't live inside any one mapXxx
// function).
func (s *CollectorService) finalizeReport(report *domain.SecurityPostureReport) {
	s.calculateOverallScore(report)
	s.recomputeWorkloadRiskHeatmap(report)
}

func (s *CollectorService) calculateOverallScore(report *domain.SecurityPostureReport) {
	weights := s.weights

	score := 0.0

	vulnScore := 100.0
	if report.Vulnerabilities.CriticalCount > 0 {
		vulnScore -= float64(report.Vulnerabilities.CriticalCount) * 10
	}
	if report.Vulnerabilities.HighCount > 0 {
		vulnScore -= float64(report.Vulnerabilities.HighCount) * 5
	}
	if vulnScore < 0 {
		vulnScore = 0
	}
	score += vulnScore * weights["vulnerabilities"]

	score += report.Compliance.CompliancePercent * weights["compliance"]

	runtimeScore := 100.0
	if report.RuntimeThreats.Alerts24h > 0 {
		runtimeScore -= float64(report.RuntimeThreats.Alerts24h) * 2
	}
	if runtimeScore < 0 {
		runtimeScore = 0
	}
	score += runtimeScore * weights["runtime"]

	score += report.ConfigurationDrift.CISScore * weights["config"]

	if score > 100 {
		score = 100
	}

	report.OverallScore = score
}

// recomputeWorkloadRiskHeatmap rebuilds WorkloadRiskHeatmap from whatever's
// currently in the report. Vulnerability findings are the only genuinely
// per-workload-granular signal available (see TrivyReport.Workload) --
// RBAC risk and missing-network-policy are namespace-level at best, so they
// contribute an ExposureScore applied uniformly to every workload in an
// affected namespace rather than pretending to be workload-specific.
// Capped at 50, sorted by risk, same bounding approach as the other
// Top*-named fields in this domain model.
func (s *CollectorService) recomputeWorkloadRiskHeatmap(report *domain.SecurityPostureReport) {
	type workloadKey struct{ namespace, workload, kind string }
	agg := make(map[workloadKey]*domain.WorkloadRisk)

	for _, f := range report.Vulnerabilities.TopFindings {
		if f.Namespace == "" || f.Workload == "" {
			continue // can't attribute to a specific workload
		}
		k := workloadKey{f.Namespace, f.Workload, f.WorkloadKind}
		wr := agg[k]
		if wr == nil {
			wr = &domain.WorkloadRisk{Namespace: f.Namespace, WorkloadName: f.Workload, WorkloadType: f.WorkloadKind}
			agg[k] = wr
		}
		switch f.Severity {
		case "CRITICAL":
			wr.VulnerabilityScore += 10
		case "HIGH":
			wr.VulnerabilityScore += 5
		case "MEDIUM":
			wr.VulnerabilityScore += 1
		}
	}

	if len(agg) == 0 {
		report.WorkloadRiskHeatmap = []domain.WorkloadRisk{}
		return
	}

	namespacesWithoutPolicy := make(map[string]bool, len(report.NetworkSecurity.NamespacesWithoutPolicies))
	for _, ns := range report.NetworkSecurity.NamespacesWithoutPolicies {
		namespacesWithoutPolicy[ns] = true
	}
	namespacesWithRiskyRBAC := make(map[string]bool)
	for _, b := range report.RBACRisks.RiskyBindings {
		if b.Namespace != "" {
			namespacesWithRiskyRBAC[b.Namespace] = true
		}
	}

	heatmap := make([]domain.WorkloadRisk, 0, len(agg))
	for _, wr := range agg {
		if wr.VulnerabilityScore > 100 {
			wr.VulnerabilityScore = 100
		}

		exposure := 0.0
		if namespacesWithoutPolicy[wr.Namespace] {
			exposure += 40
		}
		if namespacesWithRiskyRBAC[wr.Namespace] {
			exposure += 40
		}
		wr.ExposureScore = exposure

		wr.OverallRiskScore = wr.VulnerabilityScore*0.6 + wr.ExposureScore*0.4
		switch {
		case wr.OverallRiskScore >= 70:
			wr.RiskLevel = "critical"
		case wr.OverallRiskScore >= 40:
			wr.RiskLevel = "high"
		case wr.OverallRiskScore >= 15:
			wr.RiskLevel = "medium"
		default:
			wr.RiskLevel = "low"
		}
		heatmap = append(heatmap, *wr)
	}

	sort.Slice(heatmap, func(i, j int) bool {
		if heatmap[i].OverallRiskScore != heatmap[j].OverallRiskScore {
			return heatmap[i].OverallRiskScore > heatmap[j].OverallRiskScore
		}
		if heatmap[i].Namespace != heatmap[j].Namespace {
			return heatmap[i].Namespace < heatmap[j].Namespace
		}
		return heatmap[i].WorkloadName < heatmap[j].WorkloadName
	})
	if len(heatmap) > 50 {
		heatmap = heatmap[:50]
	}
	report.WorkloadRiskHeatmap = heatmap
}

func validateTrivyReport(report *domain.TrivyReport) error {
	if report == nil {
		return fmt.Errorf("report is nil")
	}
	if strings.TrimSpace(report.ArtifactName) == "" {
		return fmt.Errorf("artifact_name is required")
	}
	if report.Vulnerabilities == nil {
		return fmt.Errorf("vulnerabilities list is required")
	}
	for i, vuln := range report.Vulnerabilities {
		severity := strings.ToUpper(strings.TrimSpace(vuln.Severity))
		switch severity {
		// UNKNOWN and NEGLIGIBLE are real Trivy severity classifications
		// (a live cluster had 90 genuine UNKNOWN vulnerabilities out of
		// ~5900) -- mapTrivyToVulnerabilities' severity switch already has
		// no default case, so these are silently excluded from the score
		// counters rather than counted. Rejecting the whole report over one
		// of these (KUB-102) discarded every valid CRITICAL/HIGH/MEDIUM/LOW
		// entry in the same artifact report too.
		case "CRITICAL", "HIGH", "MEDIUM", "LOW", "UNKNOWN", "NEGLIGIBLE":
			// ok
		default:
			return fmt.Errorf("vulnerabilities[%d].severity is invalid", i)
		}
	}
	return nil
}

func validateKyvernoReport(report *domain.KyvernoReport) error {
	if report == nil {
		return fmt.Errorf("report is nil")
	}
	if strings.TrimSpace(report.Namespace) == "" {
		return fmt.Errorf("namespace is required")
	}
	if len(report.Results) == 0 {
		return fmt.Errorf("results are required")
	}
	for i, res := range report.Results {
		if strings.TrimSpace(res.Policy) == "" {
			return fmt.Errorf("results[%d].policy is required", i)
		}
		result := strings.ToLower(strings.TrimSpace(res.Result))
		switch result {
		case "pass", "fail", "warn":
			// ok
		default:
			return fmt.Errorf("results[%d].result is invalid", i)
		}
		if res.Severity != "" {
			severity := strings.ToUpper(strings.TrimSpace(res.Severity))
			switch severity {
			case "CRITICAL", "HIGH", "MEDIUM", "LOW":
				// ok
			default:
				return fmt.Errorf("results[%d].severity is invalid", i)
			}
		}
	}
	return nil
}

func validateFalcoEvent(event *domain.FalcoEvent) error {
	if event == nil {
		return fmt.Errorf("event is nil")
	}
	if strings.TrimSpace(event.Rule) == "" {
		return fmt.Errorf("rule is required")
	}
	if strings.TrimSpace(event.Priority) == "" {
		return fmt.Errorf("priority is required")
	}
	if event.Time.IsZero() {
		return fmt.Errorf("time is required")
	}
	return nil
}

func validateKubeBenchReport(report *domain.KubeBenchReport) error {
	if report == nil {
		return fmt.Errorf("report is nil")
	}
	if len(report.Controls) == 0 {
		return fmt.Errorf("controls are required")
	}
	for i, control := range report.Controls {
		if strings.TrimSpace(control.ID) == "" {
			return fmt.Errorf("controls[%d].id is required", i)
		}
		if len(control.Results) == 0 {
			return fmt.Errorf("controls[%d].results are required", i)
		}
		for j, check := range control.Results {
			if strings.TrimSpace(check.Status) == "" {
				return fmt.Errorf("controls[%d].results[%d].status is required", i, j)
			}
			status := strings.ToUpper(strings.TrimSpace(check.Status))
			switch status {
			case "PASS", "FAIL", "WARN", "INFO":
				// ok
			default:
				return fmt.Errorf("controls[%d].results[%d].status is invalid", i, j)
			}
			if check.Severity != "" {
				severity := strings.ToUpper(strings.TrimSpace(check.Severity))
				switch severity {
				case "CRITICAL", "HIGH", "MEDIUM", "LOW":
					// ok
				default:
					return fmt.Errorf("controls[%d].results[%d].severity is invalid", i, j)
				}
			}
		}
	}
	return nil
}

func validateGenericReport(reportType string, reportJSON []byte) error {
	var payload map[string]interface{}
	if err := json.Unmarshal(reportJSON, &payload); err != nil {
		return fmt.Errorf("invalid json object")
	}
	if len(payload) == 0 {
		return fmt.Errorf("payload is empty")
	}
	if rawType, ok := payload["type"]; ok {
		if typeStr, ok := rawType.(string); ok {
			if strings.TrimSpace(typeStr) != "" && !strings.EqualFold(typeStr, reportType) {
				return fmt.Errorf("type does not match report type")
			}
		}
	}

	_, hasFindings := payload["findings"].(map[string]interface{})
	_, hasSummary := payload["summary"].(map[string]interface{})
	_, hasMetadata := payload["metadata"].(map[string]interface{})
	genericEnvelope := hasFindings || hasSummary || hasMetadata

	// security-cron's real scanners send their own domain-specific shape, not
	// the findings/summary/metadata envelope above -- that envelope stays
	// valid for any other caller that does use it, but each known report
	// type also accepts the field names its actual producer sends. Every
	// rbac/network/secrets ingest was rejected outright before this (KUB-98)
	// since no real scanner has ever emitted that envelope.
	switch strings.ToLower(strings.TrimSpace(reportType)) {
	case "kubeaudit":
		if _, ok := payload["results"]; !ok {
			if _, ok := payload["issues"]; !ok && !genericEnvelope {
				return fmt.Errorf("kubeaudit payload missing results, issues, or findings")
			}
		}
	case "rbac":
		if !hasAnyKey(payload, "privileged_roles", "risky_bindings", "stale_service_accounts") && !genericEnvelope {
			return fmt.Errorf("rbac payload missing privileged_roles, risky_bindings, stale_service_accounts, or findings/summary")
		}
	case "network":
		if !hasAnyKey(payload, "namespaces_without_policies", "network_policies") && !genericEnvelope {
			return fmt.Errorf("network payload missing namespaces_without_policies, network_policies, or findings/summary")
		}
	case "secrets":
		if !hasAnyKey(payload, "unmanaged_secrets", "stale_secrets", "secrets_expiring_soon") && !genericEnvelope {
			return fmt.Errorf("secrets payload missing unmanaged_secrets, stale_secrets, secrets_expiring_soon, or findings/summary")
		}
	case "supply-chain":
		if !hasAnyKey(payload, "total_images", "signed_images_percent", "sbom_coverage_percent", "unsigned_images", "images_without_sbom") && !genericEnvelope {
			return fmt.Errorf("supply-chain payload missing total_images, signed_images_percent, sbom_coverage_percent, or findings/summary")
		}
	default:
		return fmt.Errorf("unknown report type: %s", reportType)
	}

	return nil
}

func hasAnyKey(payload map[string]interface{}, keys ...string) bool {
	for _, k := range keys {
		if _, ok := payload[k]; ok {
			return true
		}
	}
	return false
}

func loadScoreWeights() map[string]float64 {
	weights := map[string]float64{
		"vulnerabilities": 0.25,
		"compliance":      0.20,
		"runtime":         0.15,
		"rbac":            0.10,
		"network":         0.10,
		"config":          0.10,
		"secrets":         0.05,
		"supply_chain":    0.05,
	}

	if raw := strings.TrimSpace(os.Getenv("SECURITY_SCORING_WEIGHTS_JSON")); raw != "" {
		var parsed map[string]float64
		if err := json.Unmarshal([]byte(raw), &parsed); err == nil {
			weights = mergeWeights(weights, parsed)
		}
	}

	weights = mergeWeights(weights, map[string]float64{
		"vulnerabilities": envFloat("SECURITY_WEIGHT_VULNERABILITIES", weights["vulnerabilities"]),
		"compliance":      envFloat("SECURITY_WEIGHT_COMPLIANCE", weights["compliance"]),
		"runtime":         envFloat("SECURITY_WEIGHT_RUNTIME", weights["runtime"]),
		"rbac":            envFloat("SECURITY_WEIGHT_RBAC", weights["rbac"]),
		"network":         envFloat("SECURITY_WEIGHT_NETWORK", weights["network"]),
		"config":          envFloat("SECURITY_WEIGHT_CONFIG", weights["config"]),
		"secrets":         envFloat("SECURITY_WEIGHT_SECRETS", weights["secrets"]),
		"supply_chain":    envFloat("SECURITY_WEIGHT_SUPPLY_CHAIN", weights["supply_chain"]),
	})

	return normalizeWeights(weights)
}

func envFloat(key string, fallback float64) float64 {
	value := strings.TrimSpace(os.Getenv(key))
	if value == "" {
		return fallback
	}
	parsed, err := strconv.ParseFloat(value, 64)
	if err != nil {
		return fallback
	}
	return parsed
}

func mergeWeights(base, overrides map[string]float64) map[string]float64 {
	merged := make(map[string]float64, len(base))
	for key, value := range base {
		merged[key] = value
	}
	for key, value := range overrides {
		if value > 0 {
			merged[key] = value
		}
	}
	return merged
}

func normalizeWeights(weights map[string]float64) map[string]float64 {
	var total float64
	for _, value := range weights {
		total += value
	}
	if total == 0 {
		return weights
	}

	for key, value := range weights {
		weights[key] = value / total
	}
	return weights
}

func (s *CollectorService) getOrCreatePostureReport(ctx context.Context, clusterID string) (*domain.SecurityPostureReport, error) {
	report, err := s.repository.GetLatestPostureReport(ctx, clusterID)
	if err == nil && time.Since(report.Timestamp) < time.Hour {
		return report, nil
	}

	return &domain.SecurityPostureReport{
		ID:        fmt.Sprintf("%s-%d", clusterID, time.Now().Unix()),
		ClusterID: clusterID,
		Timestamp: time.Now(),
		RuntimeThreats: domain.RuntimeThreatsSummary{
			MITRETactics: make(map[string]int),
		},
	}, nil
}
