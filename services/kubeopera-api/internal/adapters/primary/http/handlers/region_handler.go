package handlers

import (
	"net/http"

	"github.com/go-chi/render"
	"go.uber.org/zap"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/ports"
)

// RegionHandler serves the regions a cloudspace can run in. Unlike
// ClusterHandler it is open to every signed-in user (tenants pick a region
// when they set up a cloudspace) and exposes only provider, region and
// availability -- never which clusters exist.
type RegionHandler struct {
	repo           ports.ClusterRepository
	fallbackRegion string
	logger         *zap.Logger
}

func NewRegionHandler(repo ports.ClusterRepository, fallbackRegion string, logger *zap.Logger) *RegionHandler {
	return &RegionHandler{repo: repo, fallbackRegion: fallbackRegion, logger: logger}
}

type regionsResponse struct {
	Regions           []models.Region   `json:"regions"`
	Providers         []models.Provider `json:"providers"`
	PreferredProvider string            `json:"preferred_provider"`
	PreferredRegion   string            `json:"preferred_region"`
}

// List godoc
// @Summary List regions
// @Description Regions a cloudspace can run in, for every provider. A region is available when the platform has a ready host cluster for that provider and region; others carry unavailable_reason=not_set_up.
// @Tags Regions
// @Security BearerAuth
// @Produce json
// @Param provider query string false "Filter by provider: aws, gcp or azure"
// @Success 200 {object} regionsResponse
// @Router /regions [get]
func (h *RegionHandler) List(w http.ResponseWriter, r *http.Request) {
	clusters, err := h.repo.FindAll(r.Context())
	if err != nil {
		h.logger.Error("list regions: listing clusters failed", zap.Error(err))
		render.Status(r, http.StatusInternalServerError)
		render.JSON(w, r, map[string]string{"error": "Failed to list regions"})
		return
	}
	regions := models.ResolveRegions(clusters, h.fallbackRegion, r.URL.Query().Get("provider"))
	provider, code := models.PreferredRegion(regions)
	render.JSON(w, r, regionsResponse{
		Regions: regions,
		// Counted over every provider, so a provider filter doesn't hide
		// which clouds are ready.
		Providers:         models.SummarizeProviders(models.ResolveRegions(clusters, h.fallbackRegion, "")),
		PreferredProvider: provider,
		PreferredRegion:   code,
	})
}
