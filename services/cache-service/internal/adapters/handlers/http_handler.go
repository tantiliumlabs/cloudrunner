package handlers

import (
	"encoding/json"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/tantiliumlabs/cloudrunner/services/cache-service/internal/adapters/http/httpmetrics"
	"github.com/tantiliumlabs/cloudrunner/services/cache-service/internal/core/services"
)

type HTTPHandler struct {
	cacheService *services.CacheService
}

func NewHTTPHandler(cacheService *services.CacheService) *HTTPHandler {
	return &HTTPHandler{cacheService: cacheService}
}

func (handler *HTTPHandler) RegisterRoutes(router chi.Router) {
	router.Use(middleware.RequestID)
	router.Use(clientIP)
	router.Use(middleware.Logger)
	router.Use(middleware.Recoverer)

	// Prometheus HTTP metrics (KUB-39). Registered at the top level, before
	// the apiKeyAuth-gated group below, so /metrics itself stays
	// unauthenticated for the Prometheus scraper.
	metrics := httpmetrics.New()
	router.Use(httpmetrics.Middleware(metrics))
	router.Handle("/metrics", httpmetrics.Handler())

	router.Get("/health", handler.health)

	router.Group(func(r chi.Router) {
		r.Use(apiKeyAuth)
		r.Get("/cache/{key}", handler.get)
		r.Post("/cache", handler.set)
		r.Delete("/cache/{key}", handler.delete)
		r.Head("/cache/{key}", handler.exists)
		r.Post("/cache/{key}/increment", handler.increment)
	})
}

type CacheSetRequest struct {
	Key        string `json:"key"`
	Value      string `json:"value"`
	TTLSeconds int64  `json:"ttl_seconds"`
}

type CacheGetResponse struct {
	Value string `json:"value"`
	Found bool   `json:"found"`
}

type ErrorResponse struct {
	Error string `json:"error"`
}

type CacheIncrementRequest struct {
	TTLSeconds int64 `json:"ttl_seconds"`
}

type CacheIncrementResponse struct {
	Count int64 `json:"count"`
}

// health godoc
// @Summary Health check
// @Description Returns service health status
// @Tags health
// @Produce json
// @Success 200 {object} map[string]string
// @Router /health [get]
func (handler *HTTPHandler) health(responseWriter http.ResponseWriter, request *http.Request) {
	handler.writeJSON(responseWriter, http.StatusOK, map[string]string{"status": "ok"})
}

// get godoc
// @Summary Get cached value
// @Description Retrieves a cached value by key
// @Tags cache
// @Produce json
// @Param key path string true "Cache key"
// @Success 200 {object} CacheGetResponse
// @Failure 400 {object} ErrorResponse
// @Failure 404 {object} CacheGetResponse
// @Failure 500 {object} ErrorResponse
// @Router /cache/{key} [get]
func (handler *HTTPHandler) get(responseWriter http.ResponseWriter, request *http.Request) {
	key := chi.URLParam(request, "key")
	if key == "" {
		handler.writeJSON(responseWriter, http.StatusBadRequest, ErrorResponse{Error: "key is required"})
		return
	}

	value, found, err := handler.cacheService.Get(request.Context(), key)
	if err != nil {
		handler.writeJSON(responseWriter, http.StatusInternalServerError, ErrorResponse{Error: err.Error()})
		return
	}

	statusCode := http.StatusOK
	if !found {
		statusCode = http.StatusNotFound
	}
	responseWriter.Header().Set("Content-Type", "application/json")
	responseWriter.WriteHeader(statusCode)
	_ = json.NewEncoder(responseWriter).Encode(CacheGetResponse{Value: value, Found: found})
}

// set godoc
// @Summary Set cached value
// @Description Stores a value in cache with optional TTL
// @Tags cache
// @Accept json
// @Produce json
// @Param request body CacheSetRequest true "Cache set payload"
// @Success 201 {object} map[string]bool
// @Failure 400 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /cache [post]
func (handler *HTTPHandler) set(responseWriter http.ResponseWriter, request *http.Request) {
	var body CacheSetRequest
	if err := json.NewDecoder(request.Body).Decode(&body); err != nil {
		handler.writeJSON(responseWriter, http.StatusBadRequest, ErrorResponse{Error: "invalid request body"})
		return
	}

	if body.Key == "" {
		handler.writeJSON(responseWriter, http.StatusBadRequest, ErrorResponse{Error: "key is required"})
		return
	}

	if body.Value == "" {
		handler.writeJSON(responseWriter, http.StatusBadRequest, ErrorResponse{Error: "value is required"})
		return
	}

	itemTTL := time.Duration(body.TTLSeconds) * time.Second
	if err := handler.cacheService.Set(request.Context(), body.Key, body.Value, itemTTL); err != nil {
		handler.writeJSON(responseWriter, http.StatusInternalServerError, ErrorResponse{Error: err.Error()})
		return
	}

	handler.writeJSON(responseWriter, http.StatusCreated, map[string]bool{"success": true})
}

// delete godoc
// @Summary Delete cached value
// @Description Deletes a cached value by key
// @Tags cache
// @Produce json
// @Param key path string true "Cache key"
// @Success 200 {object} map[string]bool
// @Failure 400 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /cache/{key} [delete]
func (handler *HTTPHandler) delete(responseWriter http.ResponseWriter, request *http.Request) {
	key := chi.URLParam(request, "key")
	if key == "" {
		handler.writeJSON(responseWriter, http.StatusBadRequest, ErrorResponse{Error: "key is required"})
		return
	}

	if err := handler.cacheService.Delete(request.Context(), key); err != nil {
		handler.writeJSON(responseWriter, http.StatusInternalServerError, ErrorResponse{Error: err.Error()})
		return
	}

	handler.writeJSON(responseWriter, http.StatusOK, map[string]bool{"success": true})
}

// exists godoc
// @Summary Check if cache key exists
// @Description Returns 200 if key exists, otherwise 404
// @Tags cache
// @Param key path string true "Cache key"
// @Success 200
// @Failure 400
// @Failure 404
// @Failure 500
// @Router /cache/{key} [head]
func (handler *HTTPHandler) exists(responseWriter http.ResponseWriter, request *http.Request) {
	key := chi.URLParam(request, "key")
	if key == "" {
		responseWriter.WriteHeader(http.StatusBadRequest)
		return
	}

	exists, err := handler.cacheService.Exists(request.Context(), key)
	if err != nil {
		responseWriter.WriteHeader(http.StatusInternalServerError)
		return
	}

	if exists {
		responseWriter.WriteHeader(http.StatusOK)
		return
	}
	responseWriter.WriteHeader(http.StatusNotFound)
}

// increment godoc
// @Summary Atomically increment a counter
// @Description Increments key (creating it at 1 if absent) and returns the new count. Sets/refreshes the key's TTL on every call — a sliding window. For rate limiting / counters.
// @Tags cache
// @Accept json
// @Produce json
// @Param key path string true "Cache key"
// @Param request body CacheIncrementRequest false "Optional TTL in seconds"
// @Success 200 {object} CacheIncrementResponse
// @Failure 400 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /cache/{key}/increment [post]
func (handler *HTTPHandler) increment(responseWriter http.ResponseWriter, request *http.Request) {
	key := chi.URLParam(request, "key")
	if key == "" {
		handler.writeJSON(responseWriter, http.StatusBadRequest, ErrorResponse{Error: "key is required"})
		return
	}

	var body CacheIncrementRequest
	if request.ContentLength != 0 {
		if err := json.NewDecoder(request.Body).Decode(&body); err != nil {
			handler.writeJSON(responseWriter, http.StatusBadRequest, ErrorResponse{Error: "invalid request body"})
			return
		}
	}

	count, err := handler.cacheService.IncrementWithExpiry(request.Context(), key, time.Duration(body.TTLSeconds)*time.Second)
	if err != nil {
		handler.writeJSON(responseWriter, http.StatusInternalServerError, ErrorResponse{Error: err.Error()})
		return
	}

	handler.writeJSON(responseWriter, http.StatusOK, CacheIncrementResponse{Count: count})
}

func (handler *HTTPHandler) writeJSON(responseWriter http.ResponseWriter, statusCode int, payload any) {
	responseWriter.Header().Set("Content-Type", "application/json")
	responseWriter.WriteHeader(statusCode)
	_ = json.NewEncoder(responseWriter).Encode(payload)
}
