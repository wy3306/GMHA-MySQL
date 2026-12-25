package handler

import (
	"encoding/json"
	"net/http"
	"strings"

	"gmha/internal/app"
)

type UpgradeHandler struct{ service *app.UpgradeService }

func NewUpgradeHandler(service *app.UpgradeService) *UpgradeHandler {
	return &UpgradeHandler{service: service}
}

func (h *UpgradeHandler) HandleOverview(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	item, err := h.service.Overview(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, item)
}

func (h *UpgradeHandler) HandleJobs(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": h.service.List()})
}

func (h *UpgradeHandler) HandleJob(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	id := strings.TrimPrefix(r.URL.Path, "/api/v1/upgrades/")
	item, ok := h.service.Get(id)
	if !ok {
		writeError(w, http.StatusNotFound, http.ErrMissingFile)
		return
	}
	writeJSON(w, http.StatusOK, item)
}

func (h *UpgradeHandler) HandleAgent(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		PackageName string   `json:"package_name"`
		Targets     []string `json:"targets"`
		From        string   `json:"confirm_downgrade_from"`
		To          string   `json:"confirm_downgrade_to"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	item, err := h.service.StartAgentChange(req.PackageName, req.Targets, req.From, req.To)
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusAccepted, item)
}

func (h *UpgradeHandler) HandleAgentDefault(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		w.WriteHeader(405)
		return
	}
	var req struct {
		Arch string  `json:"arch"`
		Name *string `json:"package_name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Name == nil {
		writeError(w, 400, http.ErrMissingFile)
		return
	}
	if err := h.service.SetAgentDefault(req.Arch, *req.Name); err != nil {
		writeError(w, 400, err)
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (h *UpgradeHandler) HandleManager(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		PackageName string `json:"package_name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	item, err := h.service.StartManagerUpgrade(req.PackageName)
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusAccepted, item)
}

func (h *UpgradeHandler) HandleManagerRebuild(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		SourceDir    string `json:"source_dir"`
		Confirmation string `json:"confirmation"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	if strings.TrimSpace(req.Confirmation) != "REBUILD" {
		writeError(w, http.StatusBadRequest, http.ErrNotSupported)
		return
	}
	item, err := h.service.StartManagerRebuild(req.SourceDir)
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusAccepted, item)
}

func (h *UpgradeHandler) HandleAgentBuild(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	job, err := h.service.StartAgentBuild()
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusAccepted, job)
}

func (h *UpgradeHandler) HandleRelease(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		Action string `json:"action"`
		Server string `json:"server"`
		Name   string `json:"name"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
		writeError(w, 400, err)
		return
	}
	var item any
	var err error
	switch req.Action {
	case "configure":
		item, err = h.service.UpdateReleaseSource(r.Context(), &req.Server)
	case "check":
		item, err = h.service.UpdateReleaseSource(r.Context(), nil)
	case "download":
		item, err = h.service.DownloadRelease(r.Context(), req.Name)
	default:
		http.Error(w, "unknown release action", 400)
		return
	}
	if err != nil {
		writeError(w, 400, err)
		return
	}
	writeJSON(w, 200, item)
}
