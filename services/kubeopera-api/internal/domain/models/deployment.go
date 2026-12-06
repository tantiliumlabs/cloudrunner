package models

import "time"

type Deployment struct {
	ID             string
	AppID          string
	Revision       int
	Version        string
	Status         DeploymentStatus
	Strategy       StrategyType
	DeployedAt     time.Time
	DeployedBy     string
	Duration       string
	Image          string
	Git            GitInfo
	Environment    string
	Cluster        string
	Namespace      string
	Tags           []string
	Notes          string
	IsCurrent      bool
	RollbackReason string
	Metrics        DeploymentMetrics
	Config         DeploymentConfig
}

type DeploymentStatus string

const (
	DeploymentStatusRunning     DeploymentStatus = "running"
	DeploymentStatusSuperseded  DeploymentStatus = "superseded"
	DeploymentStatusRolledBack  DeploymentStatus = "rolled_back"
	DeploymentStatusArchived    DeploymentStatus = "archived"
	DeploymentStatusFailed      DeploymentStatus = "failed"
	DeploymentStatusProgressing DeploymentStatus = "progressing"
)

type GitInfo struct {
	Commit  string
	Branch  string
	Message string
}

type DeploymentMetrics struct {
	SuccessRate  float64
	AvgLatency   int
	ErrorRate    float64
	RequestCount int64
}

type DeploymentConfig struct {
	CPU          ResourceSpec
	Memory       ResourceSpec
	EnvVarsCount int
	Replicas     int
	Autoscaling  AutoscalingInfo
}

type AutoscalingInfo struct {
	Min int
	Max int
}
