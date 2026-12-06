package ports

import "context"

// CloudSpaceBudget is a cloudspace's monthly cap and who to tell about it.
type CloudSpaceBudget struct {
	CloudSpaceID string `json:"cloud_space_id"`
	Name         string `json:"name"`
	TenantID     string `json:"tenant_id"`
	Region       string `json:"region"`
	CapCents     int64  `json:"cap_cents"`
	Currency     string `json:"currency"`
	AlertPcts    []int  `json:"alert_pcts"`
	Recipient    string `json:"recipient"`
}

// BudgetSource lists every cloudspace with a budget cap.
type BudgetSource interface {
	ListBudgets(ctx context.Context) ([]CloudSpaceBudget, error)
}

// BudgetAlertKey identifies one budget email.
type BudgetAlertKey struct {
	CloudSpaceID string
	Month        string
	Kind         string
	Pct          int
	CapCents     int64
}

// BudgetAlertLog remembers which budget emails went out.
type BudgetAlertLog interface {
	// Mark records the alert and reports whether this call was the first.
	Mark(ctx context.Context, key BudgetAlertKey) (bool, error)
	// Unmark forgets it, so a failed send is tried again.
	Unmark(ctx context.Context, key BudgetAlertKey) error
}

// EmailSender sends one plain-text email.
type EmailSender interface {
	SendEmail(ctx context.Context, to, subject, body, kind string) error
}
