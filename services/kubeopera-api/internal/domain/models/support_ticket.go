package models

import "time"

type SupportTicket struct {
	ID            string     `json:"id"`
	TicketID      string     `json:"ticket_id"`
	Title         string     `json:"title"`
	Description   string     `json:"description"`
	Category      string     `json:"category"`
	Priority      string     `json:"priority"`
	Status        string     `json:"status"`
	TenantID      string     `json:"tenant_id,omitempty"`
	AssignedTo    string     `json:"assigned_to,omitempty"`
	InternalNotes string     `json:"-"` // never sent to customers
	Escalated     bool       `json:"escalated"`
	CreatedAt     time.Time  `json:"created_at"`
	UpdatedAt     time.Time  `json:"updated_at"`
	ResolvedAt    *time.Time `json:"resolved_at,omitempty"`
}

type SupportMetrics struct {
	TotalOpen             int     `json:"total_open"`
	UrgentCount           int     `json:"urgent_count"`
	AvgFirstResponseHours float64 `json:"avg_first_response_hours"`
	ResolvedToday         int     `json:"resolved_today"`
}
