package services

import (
	"context"
	"encoding/json"
	"fmt"
	"log"

	"github.com/tantiliumlabs/cloudrunner/services/security-cron/internal/core/ports"
)

type SchedulerService struct {
	kubeBenchScanner   ports.KubeBenchScanner
	kubeAuditScanner   ports.KubeAuditScanner
	rbacScanner        ports.RBACScanner
	secretsScanner     ports.SecretsScanner
	networkScanner     ports.NetworkScanner
	trivyScanner       ports.TrivyScanner
	kyvernoScanner     ports.KyvernoScanner
	falcoScanner       ports.FalcoScanner
	supplyChainScanner ports.SupplyChainScanner
	collectorClient    ports.CollectorClient
}

func NewSchedulerService(
	kubeBenchScanner ports.KubeBenchScanner,
	kubeAuditScanner ports.KubeAuditScanner,
	rbacScanner ports.RBACScanner,
	secretsScanner ports.SecretsScanner,
	networkScanner ports.NetworkScanner,
	trivyScanner ports.TrivyScanner,
	kyvernoScanner ports.KyvernoScanner,
	falcoScanner ports.FalcoScanner,
	supplyChainScanner ports.SupplyChainScanner,
	collectorClient ports.CollectorClient,
) *SchedulerService {
	return &SchedulerService{
		kubeBenchScanner:   kubeBenchScanner,
		kubeAuditScanner:   kubeAuditScanner,
		rbacScanner:        rbacScanner,
		secretsScanner:     secretsScanner,
		networkScanner:     networkScanner,
		trivyScanner:       trivyScanner,
		kyvernoScanner:     kyvernoScanner,
		falcoScanner:       falcoScanner,
		supplyChainScanner: supplyChainScanner,
		collectorClient:    collectorClient,
	}
}

func (s *SchedulerService) RunTrivyScan(ctx context.Context, clusterID string) error {
	log.Printf("Starting Trivy scan for cluster: %s", clusterID)

	reports, err := s.trivyScanner.Scan(ctx)
	if err != nil {
		return fmt.Errorf("trivy scan failed: %w", err)
	}

	for _, report := range reports {
		reportJSON, err := json.Marshal(report)
		if err != nil {
			return fmt.Errorf("failed to marshal trivy report: %w", err)
		}
		if err := s.collectorClient.SendTrivyReport(ctx, clusterID, reportJSON); err != nil {
			return fmt.Errorf("failed to send trivy report: %w", err)
		}
	}

	log.Printf("Trivy scan completed for cluster: %s (%d reports)", clusterID, len(reports))
	return nil
}

func (s *SchedulerService) RunKyvernoScan(ctx context.Context, clusterID string) error {
	log.Printf("Starting Kyverno policy scan for cluster: %s", clusterID)

	reports, err := s.kyvernoScanner.Scan(ctx)
	if err != nil {
		return fmt.Errorf("kyverno scan failed: %w", err)
	}

	for _, report := range reports {
		reportJSON, err := json.Marshal(report)
		if err != nil {
			return fmt.Errorf("failed to marshal kyverno report: %w", err)
		}
		if err := s.collectorClient.SendKyvernoReport(ctx, clusterID, reportJSON); err != nil {
			return fmt.Errorf("failed to send kyverno report: %w", err)
		}
	}

	log.Printf("Kyverno scan completed for cluster: %s (%d namespace reports)", clusterID, len(reports))
	return nil
}

func (s *SchedulerService) RunFalcoScan(ctx context.Context, clusterID string) error {
	log.Printf("Starting Falco runtime event poll for cluster: %s", clusterID)

	events, err := s.falcoScanner.Scan(ctx)
	if err != nil {
		return fmt.Errorf("falco scan failed: %w", err)
	}

	for _, event := range events {
		eventJSON, err := json.Marshal(event)
		if err != nil {
			return fmt.Errorf("failed to marshal falco event: %w", err)
		}
		if err := s.collectorClient.SendFalcoEvent(ctx, clusterID, eventJSON); err != nil {
			return fmt.Errorf("failed to send falco event: %w", err)
		}
	}

	log.Printf("Falco poll completed for cluster: %s (%d events)", clusterID, len(events))
	return nil
}

func (s *SchedulerService) RunKubeBenchScan(ctx context.Context, clusterID string) error {
	log.Printf("Starting kube-bench scan for cluster: %s", clusterID)

	report, err := s.kubeBenchScanner.Scan(ctx)
	if err != nil {
		return fmt.Errorf("kube-bench scan failed: %w", err)
	}

	reportJSON, err := json.Marshal(report)
	if err != nil {
		return fmt.Errorf("failed to marshal kube-bench report: %w", err)
	}

	if err := s.collectorClient.SendKubeBenchReport(ctx, clusterID, reportJSON); err != nil {
		return fmt.Errorf("failed to send kube-bench report: %w", err)
	}

	log.Printf("Kube-bench scan completed for cluster: %s", clusterID)
	return nil
}

func (s *SchedulerService) RunKubeAuditScan(ctx context.Context, clusterID string) error {
	log.Printf("Starting kube-audit scan for cluster: %s", clusterID)

	report, err := s.kubeAuditScanner.Scan(ctx)
	if err != nil {
		return fmt.Errorf("kube-audit scan failed: %w", err)
	}

	reportJSON, err := json.Marshal(report)
	if err != nil {
		return fmt.Errorf("failed to marshal kube-audit report: %w", err)
	}

	if err := s.collectorClient.SendGenericReport(ctx, clusterID, "kubeaudit", reportJSON); err != nil {
		return fmt.Errorf("failed to send kube-audit report: %w", err)
	}

	log.Printf("Kube-audit scan completed for cluster: %s", clusterID)
	return nil
}

// ForwardTrivyReport forwards a Trivy report payload to the security-collector.
// This is used when Trivy Operator (or an external integration) posts the report into security-cron.
func (s *SchedulerService) ForwardTrivyReport(ctx context.Context, clusterID string, payload []byte) error {
	if err := s.collectorClient.SendTrivyReport(ctx, clusterID, payload); err != nil {
		return fmt.Errorf("failed to send trivy report: %w", err)
	}
	return nil
}

// ForwardKyvernoReport forwards a Kyverno/Gatekeeper policy report payload to the security-collector.
func (s *SchedulerService) ForwardKyvernoReport(ctx context.Context, clusterID string, payload []byte) error {
	if err := s.collectorClient.SendKyvernoReport(ctx, clusterID, payload); err != nil {
		return fmt.Errorf("failed to send kyverno report: %w", err)
	}
	return nil
}

// ForwardFalcoEvent forwards a Falco runtime event payload to the security-collector.
func (s *SchedulerService) ForwardFalcoEvent(ctx context.Context, clusterID string, payload []byte) error {
	if err := s.collectorClient.SendFalcoEvent(ctx, clusterID, payload); err != nil {
		return fmt.Errorf("failed to send falco event: %w", err)
	}
	return nil
}

func (s *SchedulerService) RunRBACScan(ctx context.Context, clusterID string) error {
	log.Printf("Starting RBAC scan for cluster: %s", clusterID)

	report, err := s.rbacScanner.Scan(ctx)
	if err != nil {
		return fmt.Errorf("RBAC scan failed: %w", err)
	}

	reportJSON, err := json.Marshal(report)
	if err != nil {
		return fmt.Errorf("failed to marshal RBAC report: %w", err)
	}

	if err := s.collectorClient.SendGenericReport(ctx, clusterID, "rbac", reportJSON); err != nil {
		return fmt.Errorf("failed to send RBAC report: %w", err)
	}

	log.Printf("RBAC scan completed for cluster: %s", clusterID)
	return nil
}

func (s *SchedulerService) RunSecretsHygieneScan(ctx context.Context, clusterID string) error {
	log.Printf("Starting secrets hygiene scan for cluster: %s", clusterID)

	report, err := s.secretsScanner.Scan(ctx)
	if err != nil {
		return fmt.Errorf("secrets hygiene scan failed: %w", err)
	}

	reportJSON, err := json.Marshal(report)
	if err != nil {
		return fmt.Errorf("failed to marshal secrets report: %w", err)
	}

	if err := s.collectorClient.SendGenericReport(ctx, clusterID, "secrets", reportJSON); err != nil {
		return fmt.Errorf("failed to send secrets report: %w", err)
	}

	log.Printf("Secrets hygiene scan completed for cluster: %s", clusterID)
	return nil
}

func (s *SchedulerService) RunNetworkPolicyScan(ctx context.Context, clusterID string) error {
	log.Printf("Starting network policy scan for cluster: %s", clusterID)

	report, err := s.networkScanner.Scan(ctx)
	if err != nil {
		return fmt.Errorf("network policy scan failed: %w", err)
	}

	reportJSON, err := json.Marshal(report)
	if err != nil {
		return fmt.Errorf("failed to marshal network report: %w", err)
	}

	if err := s.collectorClient.SendGenericReport(ctx, clusterID, "network", reportJSON); err != nil {
		return fmt.Errorf("failed to send network report: %w", err)
	}

	log.Printf("Network policy scan completed for cluster: %s", clusterID)
	return nil
}

func (s *SchedulerService) RunSupplyChainScan(ctx context.Context, clusterID string) error {
	log.Printf("Starting supply-chain scan for cluster: %s", clusterID)

	report, err := s.supplyChainScanner.Scan(ctx)
	if err != nil {
		return fmt.Errorf("supply-chain scan failed: %w", err)
	}

	reportJSON, err := json.Marshal(report)
	if err != nil {
		return fmt.Errorf("failed to marshal supply-chain report: %w", err)
	}

	if err := s.collectorClient.SendGenericReport(ctx, clusterID, "supply-chain", reportJSON); err != nil {
		return fmt.Errorf("failed to send supply-chain report: %w", err)
	}

	log.Printf("Supply-chain scan completed for cluster: %s (%d images, signing checked: %v)", clusterID, report.TotalImages, report.SigningCheckConfigured)
	return nil
}

func (s *SchedulerService) RunAllScans(ctx context.Context, clusterID string) error {
	log.Printf("Starting all scans for cluster: %s", clusterID)

	scanErrors := []error{}

	if err := s.RunKubeBenchScan(ctx, clusterID); err != nil {
		log.Printf("Kube-bench scan error: %v", err)
		scanErrors = append(scanErrors, err)
	}

	if err := s.RunKubeAuditScan(ctx, clusterID); err != nil {
		log.Printf("Kube-audit scan error: %v", err)
		scanErrors = append(scanErrors, err)
	}

	if err := s.RunRBACScan(ctx, clusterID); err != nil {
		log.Printf("RBAC scan error: %v", err)
		scanErrors = append(scanErrors, err)
	}

	if err := s.RunSecretsHygieneScan(ctx, clusterID); err != nil {
		log.Printf("Secrets scan error: %v", err)
		scanErrors = append(scanErrors, err)
	}

	if err := s.RunNetworkPolicyScan(ctx, clusterID); err != nil {
		log.Printf("Network scan error: %v", err)
		scanErrors = append(scanErrors, err)
	}

	if err := s.RunTrivyScan(ctx, clusterID); err != nil {
		log.Printf("Trivy scan error: %v", err)
		scanErrors = append(scanErrors, err)
	}

	if err := s.RunKyvernoScan(ctx, clusterID); err != nil {
		log.Printf("Kyverno scan error: %v", err)
		scanErrors = append(scanErrors, err)
	}

	if err := s.RunFalcoScan(ctx, clusterID); err != nil {
		log.Printf("Falco scan error: %v", err)
		scanErrors = append(scanErrors, err)
	}

	if err := s.RunSupplyChainScan(ctx, clusterID); err != nil {
		log.Printf("Supply-chain scan error: %v", err)
		scanErrors = append(scanErrors, err)
	}

	if len(scanErrors) > 0 {
		return fmt.Errorf("completed with %d errors", len(scanErrors))
	}

	log.Printf("All scans completed successfully for cluster: %s", clusterID)
	return nil
}
