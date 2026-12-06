package models

import "time"

// UptimeSample is one check of one app's address.
type UptimeSample struct {
	AppID        string
	TenantID     string
	CloudSpaceID string
	AppName      string
	Minute       time.Time
	Up           bool
}

// UptimeTotal is one app's checks on one UTC day.
type UptimeTotal struct {
	Day      time.Time
	AppID    string
	AppName  string
	Checks   int
	UpChecks int
}
