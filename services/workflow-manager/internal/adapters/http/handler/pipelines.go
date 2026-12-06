package handler

import (
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/tantiliumlabs/cloudrunner/services/workflow-manager/internal/core/services"
)

// pipelineHandler serves one pipeline service's routes (data or ML
// pipelines): its Pipelines shadows Deps.Pipelines.
type pipelineHandler struct {
	*handler
	Pipelines *services.DataPipelineService
}

func (h *pipelineHandler) routes(r chi.Router) {
	r.Get("/", h.listPipelines)
	r.Post("/", h.createPipeline)
	r.Post("/validate", h.validatePipeline)
	r.Route("/{id}", func(r chi.Router) {
		r.Get("/", h.getPipeline)
		r.Put("/", h.updatePipeline)
		r.Delete("/", h.deletePipeline)
		r.Get("/versions", h.listVersions)
		r.Post("/rollback", h.rollback)
		r.Post("/run", h.runPipeline)
		r.Post("/sync", h.syncPipeline)
		r.Get("/triggers/{trigger}/webhook", h.webhookInfo)
		r.Post("/schedule/pause", h.pauseSchedule)
		r.Post("/schedule/resume", h.resumeSchedule)
	})
}

func (h *pipelineHandler) listPipelines(w http.ResponseWriter, r *http.Request) {
	list, err := h.Pipelines.List(r.Context(), scopeOf(r))
	if err != nil {
		h.writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{"pipelines": list})
}

func (h *pipelineHandler) createPipeline(w http.ResponseWriter, r *http.Request) {
	var in services.PipelineInput
	if err := decode(r, &in); err != nil {
		h.writeError(w, err)
		return
	}
	p, err := h.Pipelines.Create(r.Context(), scopeOf(r), in)
	if err != nil {
		h.writeError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, p)
}

func (h *pipelineHandler) validatePipeline(w http.ResponseWriter, r *http.Request) {
	var in services.PipelineInput
	if err := decode(r, &in); err != nil {
		h.writeError(w, err)
		return
	}
	res, err := h.Pipelines.Validate(r.Context(), scopeOf(r), in)
	if err != nil {
		h.writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (h *pipelineHandler) getPipeline(w http.ResponseWriter, r *http.Request) {
	p, err := h.Pipelines.Get(r.Context(), scopeOf(r), chi.URLParam(r, "id"))
	if err != nil {
		h.writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, p)
}

func (h *pipelineHandler) updatePipeline(w http.ResponseWriter, r *http.Request) {
	var in services.PipelineInput
	if err := decode(r, &in); err != nil {
		h.writeError(w, err)
		return
	}
	p, err := h.Pipelines.Update(r.Context(), scopeOf(r), chi.URLParam(r, "id"), in)
	if err != nil {
		h.writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, p)
}

func (h *pipelineHandler) deletePipeline(w http.ResponseWriter, r *http.Request) {
	if err := h.Pipelines.Delete(r.Context(), scopeOf(r), chi.URLParam(r, "id")); err != nil {
		h.writeError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *pipelineHandler) listVersions(w http.ResponseWriter, r *http.Request) {
	list, err := h.Pipelines.Versions(r.Context(), scopeOf(r), chi.URLParam(r, "id"))
	if err != nil {
		h.writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{"versions": list})
}

func (h *pipelineHandler) rollback(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Version int `json:"version"`
	}
	if err := decode(r, &body); err != nil {
		h.writeError(w, err)
		return
	}
	p, err := h.Pipelines.Rollback(r.Context(), scopeOf(r), chi.URLParam(r, "id"), body.Version)
	if err != nil {
		h.writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, p)
}

func (h *pipelineHandler) runPipeline(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Parameters map[string]string `json:"parameters"`
	}
	if err := decode(r, &body); err != nil {
		h.writeError(w, err)
		return
	}
	res, err := h.Pipelines.Run(r.Context(), scopeOf(r), h.Registry.HostID(), chi.URLParam(r, "id"), body.Parameters)
	if err != nil {
		h.writeError(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, res)
}

func (h *pipelineHandler) pauseSchedule(w http.ResponseWriter, r *http.Request) {
	h.setPaused(w, r, true)
}

func (h *pipelineHandler) resumeSchedule(w http.ResponseWriter, r *http.Request) {
	h.setPaused(w, r, false)
}

func (h *pipelineHandler) setPaused(w http.ResponseWriter, r *http.Request, paused bool) {
	p, err := h.Pipelines.SetSchedulePaused(r.Context(), scopeOf(r), chi.URLParam(r, "id"), paused)
	if err != nil {
		h.writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, p)
}

func (h *pipelineHandler) listSecrets(w http.ResponseWriter, r *http.Request) {
	list, err := h.Pipelines.ListSecrets(r.Context(), scopeOf(r))
	if err != nil {
		h.writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{"secrets": list})
}

func (h *pipelineHandler) putSecret(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Data map[string]string `json:"data"`
	}
	if err := decode(r, &body); err != nil {
		h.writeError(w, err)
		return
	}
	s, err := h.Pipelines.PutSecret(r.Context(), scopeOf(r), chi.URLParam(r, "name"), body.Data)
	if err != nil {
		h.writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, s)
}

func (h *pipelineHandler) deleteSecret(w http.ResponseWriter, r *http.Request) {
	if err := h.Pipelines.DeleteSecret(r.Context(), scopeOf(r), chi.URLParam(r, "name")); err != nil {
		h.writeError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *pipelineHandler) syncPipeline(w http.ResponseWriter, r *http.Request) {
	p, err := h.Pipelines.SyncNow(r.Context(), scopeOf(r), chi.URLParam(r, "id"))
	if err != nil {
		h.writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, p)
}

func (h *pipelineHandler) webhookInfo(w http.ResponseWriter, r *http.Request) {
	info, err := h.Pipelines.WebhookInfo(r.Context(), scopeOf(r), chi.URLParam(r, "id"), chi.URLParam(r, "trigger"))
	if err != nil {
		h.writeError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, info)
}
