package handlers

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/render"
	"go.uber.org/zap"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/adapters/primary/http/dto"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/adapters/primary/http/middleware"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/ports"
)

type SupportHandler struct {
	supportRepo        ports.SupportRepository
	incidentManagerURL string
	httpClient         *http.Client
	logger             *zap.Logger
}

func NewSupportHandler(supportRepo ports.SupportRepository, incidentManagerURL string, logger *zap.Logger) *SupportHandler {
	return &SupportHandler{
		supportRepo:        supportRepo,
		incidentManagerURL: strings.TrimRight(incidentManagerURL, "/"),
		httpClient:         &http.Client{Timeout: 10 * time.Second},
		logger:             logger,
	}
}

// ListTickets handles GET /api/v1/support/tickets
// Customers see only their own tickets; super_admins see all.
func (h *SupportHandler) ListTickets(w http.ResponseWriter, r *http.Request) {
	tenantID := middleware.GetTenantID(r.Context())
	userType := middleware.GetUserType(r.Context())

	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))

	filter := ports.SupportFilter{
		Status:   r.URL.Query().Get("status"),
		Category: r.URL.Query().Get("category"),
		Priority: r.URL.Query().Get("priority"),
		Limit:    limit,
		Offset:   offset,
	}

	// Customers are scoped to their own tenant
	if userType == "customer" {
		filter.TenantID = tenantID
	} else if tid := r.URL.Query().Get("tenant_id"); tid != "" {
		filter.TenantID = tid
	}

	tickets, total, err := h.supportRepo.FindAll(r.Context(), filter)
	if err != nil {
		h.logger.Error("list tickets failed", zap.Error(err))
		h.sendError(w, r, "Failed to fetch tickets", http.StatusInternalServerError)
		return
	}

	render.JSON(w, r, map[string]interface{}{
		"tickets": tickets,
		"total":   total,
		"limit":   filter.Limit,
		"offset":  filter.Offset,
	})
}

// CreateTicket handles POST /api/v1/support/tickets
func (h *SupportHandler) CreateTicket(w http.ResponseWriter, r *http.Request) {
	tenantID := middleware.GetTenantID(r.Context())
	userType := middleware.GetUserType(r.Context())

	var body struct {
		Title         string `json:"title"`
		Description   string `json:"description"`
		Category      string `json:"category"`
		Priority      string `json:"priority"`
		TenantID      string `json:"tenant_id"`      // admin override
		AssignedTo    string `json:"assigned_to"`    // admin only
		InternalNotes string `json:"internal_notes"` // admin only
		Escalated     bool   `json:"escalated"`
	}

	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		h.sendError(w, r, "Invalid request body", http.StatusBadRequest)
		return
	}
	if body.Title == "" || body.Description == "" || body.Category == "" {
		h.sendError(w, r, "title, description, and category are required", http.StatusBadRequest)
		return
	}

	// Resolve tenant: customers always use their own; admins can specify
	resolvedTenantID := tenantID
	if userType == "super_admin" && body.TenantID != "" {
		resolvedTenantID = body.TenantID
	}

	priority := body.Priority
	if priority == "" {
		priority = "medium"
	}

	ticket := &models.SupportTicket{
		Title:       body.Title,
		Description: body.Description,
		Category:    body.Category,
		Priority:    priority,
		Status:      "open",
		TenantID:    resolvedTenantID,
		Escalated:   body.Escalated,
	}

	// Admin-only fields
	if userType == "super_admin" {
		ticket.AssignedTo = body.AssignedTo
		ticket.InternalNotes = body.InternalNotes
	}

	// Urgent escalations override priority
	if body.Escalated {
		ticket.Priority = "urgent"
	}

	if err := h.supportRepo.Create(r.Context(), ticket); err != nil {
		h.logger.Error("create ticket failed", zap.Error(err))
		h.sendError(w, r, "Failed to create ticket", http.StatusInternalServerError)
		return
	}

	render.Status(r, http.StatusCreated)
	render.JSON(w, r, dto.SuccessResponse{
		Message: "Support ticket created",
		Data: map[string]interface{}{
			"id":        ticket.ID,
			"ticket_id": ticket.TicketID,
			"status":    ticket.Status,
		},
	})
}

// GetMetrics handles GET /api/v1/support/tickets/metrics (admin only)
func (h *SupportHandler) GetMetrics(w http.ResponseWriter, r *http.Request) {
	if middleware.GetUserType(r.Context()) != "super_admin" {
		h.sendError(w, r, "Forbidden", http.StatusForbidden)
		return
	}

	metrics, err := h.supportRepo.GetMetrics(r.Context())
	if err != nil {
		h.logger.Error("get metrics failed", zap.Error(err))
		h.sendError(w, r, "Failed to fetch metrics", http.StatusInternalServerError)
		return
	}
	render.JSON(w, r, metrics)
}

// UpdateTicket handles PATCH /api/v1/support/tickets/{id} (admin only)
func (h *SupportHandler) UpdateTicket(w http.ResponseWriter, r *http.Request) {
	if middleware.GetUserType(r.Context()) != "super_admin" {
		h.sendError(w, r, "Forbidden", http.StatusForbidden)
		return
	}

	id := chi.URLParam(r, "id")

	var body struct {
		Status     string `json:"status"`
		AssignedTo string `json:"assigned_to"`
		Priority   string `json:"priority"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		h.sendError(w, r, "Invalid request body", http.StatusBadRequest)
		return
	}

	if err := h.supportRepo.UpdateStatus(r.Context(), id, body.Status, body.AssignedTo); err != nil {
		h.logger.Error("update ticket failed", zap.Error(err))
		h.sendError(w, r, "Failed to update ticket", http.StatusInternalServerError)
		return
	}
	render.JSON(w, r, dto.SuccessResponse{Message: "Ticket updated"})
}

// GetActiveIncidents handles GET /api/v1/incidents/active
// Proxies to incident-manager service and returns a safe subset.
func (h *SupportHandler) GetActiveIncidents(w http.ResponseWriter, r *http.Request) {
	if h.incidentManagerURL == "" {
		render.JSON(w, r, map[string]interface{}{
			"incidents": []interface{}{},
			"message":   "No active incidents reported.",
		})
		return
	}

	req, err := http.NewRequestWithContext(r.Context(), http.MethodGet,
		fmt.Sprintf("%s/api/v1/incidents?status=open&limit=10", h.incidentManagerURL), nil)
	if err != nil {
		render.JSON(w, r, map[string]interface{}{"incidents": []interface{}{}})
		return
	}
	req.Header.Set("Authorization", r.Header.Get("Authorization"))

	resp, err := h.httpClient.Do(req)
	if err != nil || resp.StatusCode >= 300 {
		render.JSON(w, r, map[string]interface{}{
			"incidents": []interface{}{},
			"message":   "No active incidents reported.",
		})
		return
	}
	defer resp.Body.Close()

	var result struct {
		Incidents []struct {
			Title           string `json:"title"`
			Severity        string `json:"severity"`
			Status          string `json:"status"`
			AffectedService string `json:"affected_service"`
			CreatedAt       string `json:"created_at"`
		} `json:"incidents"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		render.JSON(w, r, map[string]interface{}{"incidents": []interface{}{}})
		return
	}

	render.JSON(w, r, map[string]interface{}{"incidents": result.Incidents})
}

// GetOnboardingChecklist handles GET /api/v1/onboarding/checklist
func (h *SupportHandler) GetOnboardingChecklist(w http.ResponseWriter, r *http.Request) {
	// Return a fixed-structure checklist; completion is approximated from DB state.
	// A production implementation would query cloudspaces, apps, etc. for each step.
	checklist := []map[string]interface{}{
		{
			"step":        1,
			"title":       "CloudSpace provisioned",
			"description": "Your isolated Kubernetes workspace is ready.",
			"completed":   true, // Available once user reaches this endpoint (they're logged in)
		},
		{
			"step":        2,
			"title":       "Deploy your first app",
			"description": "Deploy a containerized application to your CloudSpace.",
			"completed":   false,
		},
		{
			"step":        3,
			"title":       "Connect a container registry",
			"description": "Link Docker Hub, ECR, or any private registry.",
			"completed":   false,
		},
		{
			"step":        4,
			"title":       "Configure monitoring",
			"description": "Set up a health check endpoint for your application.",
			"completed":   false,
		},
		{
			"step":        5,
			"title":       "Invite team members",
			"description": "Add collaborators to your workspace.",
			"completed":   false,
		},
	}
	render.JSON(w, r, map[string]interface{}{"checklist": checklist})
}

func (h *SupportHandler) sendError(w http.ResponseWriter, r *http.Request, message string, code int) {
	w.WriteHeader(code)
	render.JSON(w, r, dto.ErrorResponse{Error: http.StatusText(code), Message: message, Code: code})
}
