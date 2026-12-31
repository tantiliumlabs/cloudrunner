package ports

import "github.com/tantiliumlabs/cloudrunner/services/cicd-gateway/internal/core/domain"

// RunNotice is a platform run that has just changed status.
type RunNotice struct {
	Pipeline *domain.Pipeline
	Run      *domain.PipelineRun
	// Previous is the status the run moved from.
	Previous domain.RunStatus
}

// RunNotifier tells people about run status changes. NotifyRun must not
// block: a slow or broken channel can't hold up a build report.
type RunNotifier interface {
	NotifyRun(n RunNotice)
}
