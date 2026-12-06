package handlers

import (
	"encoding/json"
	"errors"
	"log"
	"net/http"

	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/application/auth"
)

// BootstrapHandler backs the internal, API-key-gated
// /internal/bootstrap/super-admin endpoint -- see auth.Service.
// BootstrapSuperAdmin's own doc comment for why this replaces migration
// 011_seed_super_admin.sql's hardcoded upsert (Phase 16, Tier 4).
type BootstrapHandler struct {
	authService *auth.Service
}

func NewBootstrapHandler(authService *auth.Service) *BootstrapHandler {
	return &BootstrapHandler{authService: authService}
}

type bootstrapSuperAdminRequestBody struct {
	Email    string `json:"email"`
	Username string `json:"username"`
	Password string `json:"password"`
}

// BootstrapSuperAdmin godoc
// @Summary Idempotently create or update the platform Super Admin account
// @Description Internal, trusted-caller-only (X-Api-Key). Called by the
// @Description umbrella Helm chart's post-install hook Job -- never a
// @Description public or session-authenticated route.
// @Tags Internal
// @Accept json
// @Produce json
// @Param body body bootstrapSuperAdminRequestBody true "Super admin identity"
// @Success 200 {object} object{id=string,email=string,username=string}
// @Router /internal/bootstrap/super-admin [post]
func (handler *BootstrapHandler) BootstrapSuperAdmin(w http.ResponseWriter, r *http.Request) {
	var body bootstrapSuperAdminRequestBody
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		respondError(w, http.StatusBadRequest, "invalid request body")
		return
	}

	userDTO, err := handler.authService.BootstrapSuperAdmin(r.Context(), auth.BootstrapSuperAdminRequest{
		Email:    body.Email,
		Username: body.Username,
		Password: body.Password,
	})
	if err != nil {
		if errors.Is(err, auth.ErrRoleAssignmentFailed) {
			log.Printf("bootstrap super-admin: role assignment failed: %v", err)
			respondError(w, http.StatusInternalServerError, "failed to assign Super Admin role")
			return
		}
		log.Printf("bootstrap super-admin failed: %v", err)
		respondError(w, http.StatusBadRequest, err.Error())
		return
	}

	respondJSON(w, http.StatusOK, userDTO)
}
