package hub

import (
	"context"
	"net/http"
	"strings"
	"time"

	"pierward/internal/protocol"
	"pierward/internal/runtime"
)

func (s *Server) handleListAgentVolumes(w http.ResponseWriter, r *http.Request) {
	agentID := r.PathValue("id")
	stackFilter := strings.TrimSpace(r.URL.Query().Get("stack"))

	callCtx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()

	var vols []runtime.VolumeInfo
	if err := s.agents.CallAgent(callCtx, agentID, protocol.TypeVolumeList, protocol.VolumeListPayload{
		StackFilter: stackFilter,
	}, &vols); err != nil {
		writeError(w, http.StatusBadGateway, "VOLUME_LIST_FAILED", err.Error(), nil)
		return
	}
	if vols == nil {
		vols = []runtime.VolumeInfo{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"volumes": vols})
}

func (s *Server) handleCreateAgentVolume(w http.ResponseWriter, r *http.Request) {
	agentID := r.PathValue("id")
	var req protocol.VolumeCreatePayload
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_JSON", err.Error(), nil)
		return
	}
	req.Name = strings.TrimSpace(req.Name)
	req.Driver = strings.TrimSpace(req.Driver)
	if req.Name == "" {
		writeError(w, http.StatusBadRequest, "INVALID_INPUT", "volume name is required", nil)
		return
	}

	callCtx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()

	var vol runtime.VolumeInfo
	if err := s.agents.CallAgent(callCtx, agentID, protocol.TypeVolumeCreate, req, &vol); err != nil {
		writeError(w, http.StatusBadGateway, "VOLUME_CREATE_FAILED", err.Error(), nil)
		return
	}
	s.store.RecordAudit(r.Context(), userFromContext(r).Username, "volume.create", req.Name, map[string]any{"agent_id": agentID, "driver": vol.Driver})
	writeJSON(w, http.StatusCreated, map[string]any{"volume": vol})
}

func (s *Server) handleDeleteAgentVolume(w http.ResponseWriter, r *http.Request) {
	agentID := r.PathValue("id")
	name := strings.TrimSpace(r.PathValue("name"))
	if name == "" {
		writeError(w, http.StatusBadRequest, "INVALID_INPUT", "volume name is required", nil)
		return
	}
	force := r.URL.Query().Get("force") == "true"

	callCtx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()

	var res map[string]any
	if err := s.agents.CallAgent(callCtx, agentID, protocol.TypeVolumeRemove, protocol.VolumeRemovePayload{
		Name:  name,
		Force: force,
	}, &res); err != nil {
		writeError(w, http.StatusBadGateway, "VOLUME_DELETE_FAILED", err.Error(), nil)
		return
	}
	s.store.RecordAudit(r.Context(), userFromContext(r).Username, "volume.delete", name, map[string]any{"agent_id": agentID, "force": force})
	writeJSON(w, http.StatusOK, map[string]any{"deleted": true})
}

func (s *Server) handlePruneAgentVolumes(w http.ResponseWriter, r *http.Request) {
	agentID := r.PathValue("id")

	callCtx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()

	var res runtime.VolumePruneResult
	if err := s.agents.CallAgent(callCtx, agentID, protocol.TypeVolumePrune, nil, &res); err != nil {
		writeError(w, http.StatusBadGateway, "VOLUME_PRUNE_FAILED", err.Error(), nil)
		return
	}
	s.store.RecordAudit(r.Context(), userFromContext(r).Username, "volume.prune", agentID, map[string]any{
		"volumes_deleted": len(res.VolumesDeleted),
		"space_reclaimed": res.SpaceReclaimed,
	})
	writeJSON(w, http.StatusOK, map[string]any{"result": res})
}
