package scanner

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"

	"github.com/tantiliumlabs/cloudrunner/services/security-cron/internal/core/domain"
)

type KubeAuditScanner struct{}

func NewKubeAuditScanner() *KubeAuditScanner {
	return &KubeAuditScanner{}
}

func (s *KubeAuditScanner) Scan(ctx context.Context) (*domain.KubeAuditReport, error) {
	cmd := exec.CommandContext(ctx, "kubeaudit", "all", "-j")
	output, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("kubeaudit execution failed: %w", err)
	}

	var report domain.KubeAuditReport
	if err := json.Unmarshal(output, &report); err != nil {
		return nil, fmt.Errorf("failed to parse kubeaudit output: %w", err)
	}

	return &report, nil
}
