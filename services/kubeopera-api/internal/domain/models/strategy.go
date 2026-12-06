package models

type DeploymentStrategy struct {
	Type         StrategyType     `json:"type"`
	Config       StrategyConfig   `json:"config"`
	ActiveCanary *ActiveCanary    `json:"active_canary,omitempty"`
	BlueGreen    *BlueGreenStatus `json:"bluegreen,omitempty"`
}

type StrategyType string

const (
	StrategyRolling   StrategyType = "rolling"
	StrategyCanary    StrategyType = "canary"
	StrategyBlueGreen StrategyType = "bluegreen"
)

type StrategyConfig struct {
	Rolling   *RollingConfig   `json:"rolling,omitempty"`
	Canary    *CanaryConfig    `json:"canary,omitempty"`
	BlueGreen *BlueGreenConfig `json:"bluegreen,omitempty"`
}

type RollingConfig struct {
	MaxSurge       string `json:"max_surge"`
	MaxUnavailable string `json:"max_unavailable"`
}

type CanaryConfig struct {
	Stages      []CanaryStage    `json:"stages"`
	Analysis    AnalysisCriteria `json:"analysis"`
	AutoPromote bool             `json:"auto_promote"`
}

type CanaryStage struct {
	Weight   int    `json:"weight"`
	Duration string `json:"duration"`
}

type AnalysisCriteria struct {
	SuccessRate SuccessRateThreshold `json:"success_rate"`
	Latency     LatencyThreshold     `json:"latency"`
	ErrorRate   ErrorRateThreshold   `json:"error_rate"`
}

type SuccessRateThreshold struct {
	Min float64 `json:"min"`
}

type LatencyThreshold struct {
	Max int `json:"max"`
}

type ErrorRateThreshold struct {
	Max float64 `json:"max"`
}

type BlueGreenConfig struct {
	AutoSwitch      bool   `json:"auto_switch"`
	TestDuration    string `json:"test_duration"`
	RollbackWindow  string `json:"rollback_window"`
	RequireApproval bool   `json:"require_approval"`
}

type ActiveCanary struct {
	Active            bool              `json:"active"`
	Status            string            `json:"status"`
	CurrentStage      int               `json:"current_stage"`
	TotalStages       int               `json:"total_stages"`
	Progress          int               `json:"progress"`
	StableVersion     string            `json:"stable_version"`
	CanaryVersion     string            `json:"canary_version"`
	TrafficSplit      TrafficSplit      `json:"traffic_split"`
	MetricsComparison MetricsComparison `json:"metrics_comparison"`
	StageHistory      []StageStatus     `json:"stage_history"`
	TimeInStage       string            `json:"time_in_current_stage"`
	CanPromote        bool              `json:"can_promote"`
	CanAbort          bool              `json:"can_abort"`
}

type TrafficSplit struct {
	Stable int `json:"stable"`
	Canary int `json:"canary"`
}

type MetricsComparison struct {
	SuccessRate MetricComparison `json:"success_rate"`
	LatencyP95  MetricComparison `json:"latency_p95"`
	ErrorRate   MetricComparison `json:"error_rate"`
}

type MetricComparison struct {
	Stable    float64 `json:"stable"`
	Canary    float64 `json:"canary"`
	Threshold float64 `json:"threshold"`
	Passing   bool    `json:"passing"`
}

type StageStatus struct {
	Stage    int    `json:"stage"`
	Weight   int    `json:"weight"`
	Status   string `json:"status"`
	Duration string `json:"duration"`
	Result   string `json:"result"`
}

type BlueGreenStatus struct {
	BlueVersion       string                       `json:"blue_version"`
	GreenVersion      string                       `json:"green_version"`
	ActiveEnvironment string                       `json:"active_environment"`
	Environments      map[string]EnvironmentStatus `json:"environments"`
}

type EnvironmentStatus struct {
	Version  string `json:"version"`
	Replicas int    `json:"replicas"`
	Status   string `json:"status"`
	Traffic  int    `json:"traffic"`
}
