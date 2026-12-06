package ports

import (
	"context"

	"github.com/tantiliumlabs/cloudrunner/services/security-api/internal/core/domain"
)

// ScannerControlRepository stores the scanner schedule and manual override.
type ScannerControlRepository interface {
	// GetScannerControl returns the stored control, or the default schedule
	// when none is stored.
	GetScannerControl(ctx context.Context) (*domain.ScannerControl, error)
	SaveScannerControl(ctx context.Context, c *domain.ScannerControl) error
}

// ScannerRuntime starts and stops the scanner workloads on the cluster.
type ScannerRuntime interface {
	// Apply runs or pauses every scanner. It is idempotent and only changes
	// workloads that differ.
	Apply(ctx context.Context, run bool) error
	// States reports each scanner workload.
	States(ctx context.Context) []domain.ScannerState
}
