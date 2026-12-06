package models

import "time"

// UsageSample is what one app reserved during one metering window: the sum
// of its running pods' CPU and memory requests times the window length.
// AppID "" is the vCluster's own pods, which belong to no app.
type UsageSample struct {
	CloudSpaceID   string
	TenantID       string
	HostNamespace  string
	AppID          string
	AppName        string
	PeriodStart    time.Time
	PeriodSecs     int
	CPUCoreSeconds float64
	MemGBSeconds   float64
	Pods           int
	// DiskGBSeconds is the disk the app has, and DiskSecs how long it had it.
	DiskGBSeconds float64
	DiskSecs      int
	// What the pods actually used, from metrics-server, when UsageMeasured.
	// Unmeasured windows are stored as unknown, not as zero.
	CPUUsedCoreSeconds float64
	MemUsedGBSeconds   float64
	UsageMeasured      bool
}

// UtilizationRow is one environment's or app's resources in one time bucket.
// Windows is how many metering windows of the bucket it appears in, and
// MeasuredWindows how many of those had actual usage recorded.
type UtilizationRow struct {
	Bucket             time.Time
	Key                string
	Label              string
	CPUCoreSeconds     float64
	MemGBSeconds       float64
	CPUUsedCoreSeconds float64
	MemUsedGBSeconds   float64
	Windows            int
	MeasuredWindows    int
	WindowSecs         int
}

// UsageTotal is one app's usage on one day (UTC).
type UsageTotal struct {
	AppID   string
	AppName string
	// AppDeleted says the app no longer exists; its spend still counts.
	AppDeleted     bool
	Day            time.Time
	CPUCoreSeconds float64
	MemGBSeconds   float64
	DiskGBSeconds  float64
	DiskSecs       int
}

// UsageCoverage says how much of a period was metered.
type UsageCoverage struct {
	// Windows is the number of distinct metering windows with samples.
	Windows    int
	WindowSecs int
	First      *time.Time
	Last       *time.Time
}
