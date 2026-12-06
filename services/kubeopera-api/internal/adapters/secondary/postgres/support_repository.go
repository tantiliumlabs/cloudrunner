package postgres

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/ports"
)

type SupportRepository struct {
	db *sql.DB
}

func NewSupportRepository(db *sql.DB) *SupportRepository {
	return &SupportRepository{db: db}
}

func (r *SupportRepository) Create(ctx context.Context, ticket *models.SupportTicket) error {
	ticket.ID = uuid.New().String()
	ticket.CreatedAt = time.Now()
	ticket.UpdatedAt = time.Now()

	query := `
		INSERT INTO support_tickets
			(id, ticket_id, title, description, category, priority, status,
			 tenant_id, assigned_to, internal_notes, escalated, created_at, updated_at)
		VALUES
			($1,
			 'TKT-' || upper(substr(md5($1), 1, 8)),
			 $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)
		RETURNING ticket_id
	`
	return r.db.QueryRowContext(ctx, query,
		ticket.ID, ticket.Title, ticket.Description,
		ticket.Category, ticket.Priority, ticket.Status,
		ticket.TenantID, ticket.AssignedTo, ticket.InternalNotes,
		ticket.Escalated, ticket.CreatedAt, ticket.UpdatedAt,
	).Scan(&ticket.TicketID)
}

func (r *SupportRepository) FindAll(ctx context.Context, filter ports.SupportFilter) ([]*models.SupportTicket, int, error) {
	if filter.Limit <= 0 {
		filter.Limit = 20
	}

	args := []interface{}{}
	conditions := []string{}
	argIdx := 1

	if filter.TenantID != "" {
		conditions = append(conditions, fmt.Sprintf("tenant_id = $%d", argIdx))
		args = append(args, filter.TenantID)
		argIdx++
	}
	if filter.Status != "" {
		conditions = append(conditions, fmt.Sprintf("status = $%d", argIdx))
		args = append(args, filter.Status)
		argIdx++
	}
	if filter.Category != "" {
		conditions = append(conditions, fmt.Sprintf("category = $%d", argIdx))
		args = append(args, filter.Category)
		argIdx++
	}
	if filter.Priority != "" {
		conditions = append(conditions, fmt.Sprintf("priority = $%d", argIdx))
		args = append(args, filter.Priority)
		argIdx++
	}

	where := ""
	if len(conditions) > 0 {
		where = "WHERE " + strings.Join(conditions, " AND ")
	}

	countQuery := fmt.Sprintf("SELECT COUNT(*) FROM support_tickets %s", where)
	var total int
	if err := r.db.QueryRowContext(ctx, countQuery, args...).Scan(&total); err != nil {
		return nil, 0, err
	}

	args = append(args, filter.Limit, filter.Offset)
	listQuery := fmt.Sprintf(`
		SELECT id, ticket_id, title, description, category, priority, status,
		       COALESCE(tenant_id, ''), COALESCE(assigned_to, ''),
		       escalated, created_at, updated_at, resolved_at
		FROM support_tickets
		%s
		ORDER BY
		  CASE priority WHEN 'urgent' THEN 1 WHEN 'high' THEN 2 WHEN 'medium' THEN 3 ELSE 4 END,
		  created_at DESC
		LIMIT $%d OFFSET $%d
	`, where, argIdx, argIdx+1)

	rows, err := r.db.QueryContext(ctx, listQuery, args...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	var tickets []*models.SupportTicket
	for rows.Next() {
		t := &models.SupportTicket{}
		if err := rows.Scan(
			&t.ID, &t.TicketID, &t.Title, &t.Description,
			&t.Category, &t.Priority, &t.Status,
			&t.TenantID, &t.AssignedTo,
			&t.Escalated, &t.CreatedAt, &t.UpdatedAt, &t.ResolvedAt,
		); err != nil {
			return nil, 0, err
		}
		tickets = append(tickets, t)
	}
	return tickets, total, rows.Err()
}

func (r *SupportRepository) FindByID(ctx context.Context, id string) (*models.SupportTicket, error) {
	query := `
		SELECT id, ticket_id, title, description, category, priority, status,
		       COALESCE(tenant_id, ''), COALESCE(assigned_to, ''),
		       escalated, created_at, updated_at, resolved_at
		FROM support_tickets
		WHERE id = $1 OR ticket_id = $1
	`
	t := &models.SupportTicket{}
	err := r.db.QueryRowContext(ctx, query, id).Scan(
		&t.ID, &t.TicketID, &t.Title, &t.Description,
		&t.Category, &t.Priority, &t.Status,
		&t.TenantID, &t.AssignedTo,
		&t.Escalated, &t.CreatedAt, &t.UpdatedAt, &t.ResolvedAt,
	)
	if err == sql.ErrNoRows {
		return nil, fmt.Errorf("ticket not found")
	}
	return t, err
}

func (r *SupportRepository) UpdateStatus(ctx context.Context, id, status, assignedTo string) error {
	now := time.Now()
	var resolvedAt interface{} = nil
	if status == "resolved" {
		resolvedAt = now
	}
	_, err := r.db.ExecContext(ctx, `
		UPDATE support_tickets
		SET status = $1,
		    assigned_to = CASE WHEN $2 = '' THEN assigned_to ELSE $2 END,
		    resolved_at = CASE WHEN $3::text IS NOT NULL THEN $3::timestamptz ELSE resolved_at END,
		    updated_at = $4
		WHERE id = $5
	`, status, assignedTo, resolvedAt, now, id)
	return err
}

func (r *SupportRepository) GetMetrics(ctx context.Context) (*models.SupportMetrics, error) {
	query := `
		SELECT
		  COUNT(*) FILTER (WHERE status NOT IN ('resolved','closed'))                  AS total_open,
		  COUNT(*) FILTER (WHERE priority = 'urgent' AND status = 'open')              AS urgent_count,
		  COALESCE(ROUND(AVG(
		    EXTRACT(EPOCH FROM (updated_at - created_at)) / 3600
		  ) FILTER (WHERE status IN ('resolved','closed')), 1), 0)                     AS avg_first_response_hours,
		  COUNT(*) FILTER (WHERE status = 'resolved'
		                   AND DATE(resolved_at) = CURRENT_DATE)                       AS resolved_today
		FROM support_tickets
	`
	m := &models.SupportMetrics{}
	err := r.db.QueryRowContext(ctx, query).Scan(
		&m.TotalOpen, &m.UrgentCount, &m.AvgFirstResponseHours, &m.ResolvedToday,
	)
	return m, err
}
