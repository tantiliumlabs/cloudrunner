package domain

import (
	"errors"
	"time"

	"github.com/uptrace/bun"
)

// ApprovalStatus is where a proposed change stands.
type ApprovalStatus string

const (
	ApprovalPending   ApprovalStatus = "pending"
	ApprovalExecuting ApprovalStatus = "executing"
	ApprovalExecuted  ApprovalStatus = "executed"
	ApprovalFailed    ApprovalStatus = "failed"
	ApprovalRejected  ApprovalStatus = "rejected"
	ApprovalExpired   ApprovalStatus = "expired"
)

// Approval is a change an agent proposed, bound to the exact payload a person
// reviews: approving executes that payload and nothing else.
type Approval struct {
	bun.BaseModel `bun:"table:agents.approvals"`

	ID           string         `bun:"id,pk" json:"id"`
	RunID        string         `bun:"run_id" json:"run_id"`
	AgentType    string         `bun:"agent_type" json:"agent_type"`
	TenantID     string         `bun:"tenant_id" json:"tenant_id,omitempty"`
	Trigger      string         `bun:"trigger" json:"trigger"`
	Tool         string         `bun:"tool" json:"tool"`
	Payload      string         `bun:"payload" json:"payload"`           // canonical JSON
	PayloadHash  string         `bun:"payload_hash" json:"payload_hash"` // sha256 of Payload, hex
	Plan         string         `bun:"plan" json:"plan"`                 // dry-run preview of the change
	Rule         string         `bun:"rule" json:"rule,omitempty"`       // policy rule that asked for approval
	Reason       string         `bun:"reason" json:"reason"`
	Status       ApprovalStatus `bun:"status" json:"status"`
	Result       string         `bun:"result" json:"result,omitempty"`
	DecidedBy    string         `bun:"decided_by" json:"decided_by,omitempty"`
	DecisionNote string         `bun:"decision_note" json:"decision_note,omitempty"`
	CreatedAt    time.Time      `bun:"created_at" json:"created_at"`
	ExpiresAt    time.Time      `bun:"expires_at" json:"expires_at"`
	DecidedAt    *time.Time     `bun:"decided_at,nullzero" json:"decided_at,omitempty"`
}

var (
	// ErrApprovalNotPending: someone already decided, or it expired.
	ErrApprovalNotPending = errors.New("approval is not pending")
	// ErrApprovalHashMismatch: the payload the approver reviewed is not the
	// one stored, so nothing runs.
	ErrApprovalHashMismatch = errors.New("payload hash does not match the proposed payload")
	// ErrApprovalNotFound covers both missing and not-yours.
	ErrApprovalNotFound = errors.New("approval not found")
)

// Approver is the person deciding on an approval.
type Approver struct {
	ID       string
	Customer bool
	TenantID string // set for a customer
}

// ErrDeniedByPolicy: the policy in force now forbids the change, even
// though it was proposed under an older one.
var ErrDeniedByPolicy = errors.New("the current policy denies this change")
