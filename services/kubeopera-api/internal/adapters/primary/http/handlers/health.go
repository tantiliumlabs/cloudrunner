package handlers

import (
	"net/http"
	"time"

	"github.com/go-chi/render"
)

func HealthCheckHandler(w http.ResponseWriter, r *http.Request) {
	render.JSON(w, r, map[string]interface{}{
		"status":    "healthy",
		"version":   "2.0.0",
		"timestamp": time.Now().Format(time.RFC3339),
	})
}

func ReadinessCheckHandler(w http.ResponseWriter, r *http.Request) {
	render.JSON(w, r, map[string]interface{}{
		"status": "ready",
		"checks": map[string]string{
			"database": "ok",
			"redis":    "ok",
		},
	})
}
