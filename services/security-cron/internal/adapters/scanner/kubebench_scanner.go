package scanner

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"

	"github.com/tantiliumlabs/cloudrunner/services/security-cron/internal/core/domain"
)

type KubeBenchScanner struct{}

func NewKubeBenchScanner() *KubeBenchScanner {
	return &KubeBenchScanner{}
}

func (s *KubeBenchScanner) Scan(ctx context.Context) (*domain.KubeBenchReport, error) {
	cmd := exec.CommandContext(ctx, "kube-bench", "run", "--json")
	output, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("kube-bench execution failed: %w", err)
	}

	var report domain.KubeBenchReport
	if err := json.Unmarshal(output, &report); err != nil {
		return nil, fmt.Errorf("failed to parse kube-bench output: %w", err)
	}

	return &report, nil
}
