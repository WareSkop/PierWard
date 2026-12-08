package hub

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"pierward/internal/protocol"
	"pierward/internal/runtime"
)

// UnmanagedContainer represents a container running on an agent that is not managed by any PierWard stack.
type UnmanagedContainer struct {
	runtime.ContainerInfo
	AgentID        string `json:"agent_id"`
	AgentName      string `json:"agent_name"`
	ComposeProject string `json:"compose_project,omitempty"`
	IsPierwardSelf bool   `json:"is_pierward_self"`
}

func normalizeProjectName(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	if s == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-' || c == '_' {
			b.WriteByte(c)
		}
	}
	return b.String()
}

func isPierwardManagedContainer(c runtime.ContainerInfo, managedStacks []StackRecord, stacksDir string) bool {
	for _, st := range managedStacks {
		if c.Stack != "" {
			if c.Stack == st.Name || strings.EqualFold(c.Stack, st.Name) {
				return true
			}
			if norm := normalizeProjectName(st.Name); norm != "" && normalizeProjectName(c.Stack) == norm {
				return true
			}
		}
		if c.WorkingDir != "" && stacksDir != "" {
			expectedDir := filepath.Clean(filepath.Join(stacksDir, st.Name))
			if filepath.Clean(c.WorkingDir) == expectedDir {
				return true
			}
		}
	}
	return false
}

func agentCapString(ag AgentRecord, key string) string {
	if ag.Capabilities == nil {
		return ""
	}
	v, _ := ag.Capabilities[key].(string)
	return v
}

func isSelfContainer(c runtime.ContainerInfo, ag AgentRecord) bool {
	if cid := agentCapString(ag, "container_id"); cid != "" && c.ID != "" {
		if strings.HasPrefix(c.ID, cid) || strings.HasPrefix(cid, c.ID) {
			return true
		}
	}
	lowerName := strings.ToLower(strings.TrimSpace(c.Name))
	if lowerName == "pierward-agent" || lowerName == "pierward-hub" || lowerName == "pierward-proxy" ||
		strings.HasPrefix(lowerName, "pierward-agent-") || strings.HasPrefix(lowerName, "pierward-agent_") ||
		strings.HasPrefix(lowerName, "pierward-proxy-") || strings.HasPrefix(lowerName, "pierward-proxy_") {
		return true
	}
	lowerImg := strings.ToLower(strings.TrimSpace(c.Image))
	imgBase := lowerImg
	if idx := strings.LastIndex(imgBase, "@"); idx >= 0 {
		imgBase = imgBase[:idx]
	}
	if idx := strings.LastIndex(imgBase, ":"); idx >= 0 {
		if !strings.Contains(imgBase[idx:], "/") {
			imgBase = imgBase[:idx]
		}
	}
	if idx := strings.LastIndex(imgBase, "/"); idx >= 0 {
		imgBase = imgBase[idx+1:]
	}
	return imgBase == "pierward-agent" || imgBase == "pierward-hub" || imgBase == "pierward-proxy"
}

func (s *Server) handleListUnmanagedContainers(w http.ResponseWriter, r *http.Request) {
	agents, err := s.store.ListAgents(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "DB_ERROR", err.Error(), nil)
		return
	}
	stacks, err := s.store.ListStacks(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "DB_ERROR", err.Error(), nil)
		return
	}

	stacksByAgent := make(map[string][]StackRecord)
	for _, st := range stacks {
		stacksByAgent[st.AgentID] = append(stacksByAgent[st.AgentID], st)
	}

	out := make([]UnmanagedContainer, 0)
	for _, ag := range agents {
		if _, online := s.agents.GetConnected(ag.ID); !online {
			continue
		}
		callCtx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		var cs []runtime.ContainerInfo
		err := s.agents.CallAgent(callCtx, ag.ID, protocol.TypeContainerList, protocol.ContainerListPayload{}, &cs)
		cancel()
		if err != nil {
			s.logger.Warn("failed to list containers for unmanaged scan", "agent", ag.Name, "error", err)
			continue
		}

		managed := stacksByAgent[ag.ID]
		stacksDir := agentCapString(ag, "stacks_dir")
		for _, c := range cs {
			if isPierwardManagedContainer(c, managed, stacksDir) {
				continue
			}
			out = append(out, UnmanagedContainer{
				ContainerInfo:  c,
				AgentID:        ag.ID,
				AgentName:      ag.Name,
				ComposeProject: c.Stack,
				IsPierwardSelf: isSelfContainer(c, ag),
			})
		}
	}

	sort.Slice(out, func(i, j int) bool {
		if out[i].AgentName != out[j].AgentName {
			return out[i].AgentName < out[j].AgentName
		}
		if out[i].ComposeProject != out[j].ComposeProject {
			return out[i].ComposeProject < out[j].ComposeProject
		}
		return out[i].Name < out[j].Name
	})

	writeJSON(w, http.StatusOK, map[string]any{"containers": out})
}

type adoptPreviewRequest struct {
	ContainerIDs []string `json:"container_ids"`
	StackName    string   `json:"stack_name,omitempty"`
}

func (s *Server) handleAdoptPreview(w http.ResponseWriter, r *http.Request) {
	agentID := r.PathValue("id")
	if _, err := s.store.GetAgent(r.Context(), agentID); errors.Is(err, ErrNotFound) {
		writeError(w, http.StatusNotFound, "NOT_FOUND", "Agent not found", nil)
		return
	} else if err != nil {
		writeError(w, http.StatusInternalServerError, "DB_ERROR", err.Error(), nil)
		return
	}
	if _, ok := s.agents.GetConnected(agentID); !ok {
		writeError(w, http.StatusBadGateway, "AGENT_OFFLINE", "Agent is not connected", nil)
		return
	}

	var req adoptPreviewRequest
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_JSON", err.Error(), nil)
		return
	}
	if len(req.ContainerIDs) == 0 {
		writeError(w, http.StatusBadRequest, "INVALID_INPUT", "container_ids is required", nil)
		return
	}

	callCtx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()

	inspects := make([]runtime.ContainerInspect, 0, len(req.ContainerIDs))
	for _, cid := range req.ContainerIDs {
		cid = strings.TrimSpace(cid)
		if cid == "" {
			continue
		}
		var ins runtime.ContainerInspect
		if err := s.agents.CallAgent(callCtx, agentID, protocol.TypeContainerInspect, protocol.ContainerInspectPayload{ContainerID: cid}, &ins); err != nil {
			writeError(w, http.StatusBadGateway, "AGENT_RPC_FAILED", fmt.Sprintf("Inspect container %q failed: %v", cid, err), nil)
			return
		}
		inspects = append(inspects, ins)
	}
	if len(inspects) == 0 {
		writeError(w, http.StatusBadRequest, "INVALID_INPUT", "No valid container_ids provided", nil)
		return
	}

	var existingNets []runtime.NetworkInfo
	_ = s.agents.CallAgent(callCtx, agentID, protocol.TypeNetworkList, nil, &existingNets)

	preview := runtime.BuildAdoptPreview(req.StackName, inspects, existingNets)
	writeJSON(w, http.StatusOK, map[string]any{"preview": preview})
}

type adoptApplyRequest struct {
	StackName    string   `json:"stack_name"`
	ContainerIDs []string `json:"container_ids"`
	ComposeYAML  string   `json:"compose_yaml"`
	EnvPlaintext string   `json:"env_plaintext"`
	StopOld      bool     `json:"stop_old"`
	RemoveOld    bool     `json:"remove_old"`
	Deploy       bool     `json:"deploy"`
}

func (s *Server) handleAdoptApply(w http.ResponseWriter, r *http.Request) {
	agentID := r.PathValue("id")
	ag, err := s.store.GetAgent(r.Context(), agentID)
	if errors.Is(err, ErrNotFound) {
		writeError(w, http.StatusNotFound, "NOT_FOUND", "Agent not found", nil)
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "DB_ERROR", err.Error(), nil)
		return
	}
	if _, ok := s.agents.GetConnected(agentID); !ok {
		writeError(w, http.StatusBadGateway, "AGENT_OFFLINE", "Agent is not connected", nil)
		return
	}

	var req adoptApplyRequest
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_JSON", err.Error(), nil)
		return
	}
	req.StackName = strings.TrimSpace(req.StackName)
	if req.StackName == "" || strings.Contains(req.StackName, "/") || strings.Contains(req.StackName, "..") || strings.TrimSpace(req.ComposeYAML) == "" {
		writeError(w, http.StatusBadRequest, "INVALID_INPUT", "valid stack_name and compose_yaml are required", nil)
		return
	}

	// Ensure stack name does not already exist in PierWard.
	existingStacks, err := s.store.ListStacks(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "DB_ERROR", err.Error(), nil)
		return
	}
	for _, existing := range existingStacks {
		if strings.EqualFold(existing.Name, req.StackName) {
			writeError(w, http.StatusConflict, "STACK_EXISTS", fmt.Sprintf("Stack %q already exists", req.StackName), nil)
			return
		}
	}

	type oldContainerState struct {
		id         string
		origName   string
		backupName string
		wasRunning bool
		renamed    bool
		stopped    bool
	}
	oldStates := make([]oldContainerState, 0, len(req.ContainerIDs))

	inspectCtx, cancelInspect := context.WithTimeout(r.Context(), 20*time.Second)
	for _, cid := range req.ContainerIDs {
		cid = strings.TrimSpace(cid)
		if cid == "" {
			continue
		}
		var ins runtime.ContainerInspect
		if err := s.agents.CallAgent(inspectCtx, agentID, protocol.TypeContainerInspect, protocol.ContainerInspectPayload{ContainerID: cid}, &ins); err != nil {
			cancelInspect()
			writeError(w, http.StatusBadGateway, "AGENT_RPC_FAILED", fmt.Sprintf("Inspect container %q failed: %v", cid, err), nil)
			return
		}
		if req.StopOld && isSelfContainer(runtime.ContainerInfo{ID: ins.ID, Name: ins.Name}, ag) {
			cancelInspect()
			writeError(w, http.StatusBadRequest, "CANNOT_STOP_SELF", "PierWard's own container cannot be stopped or adopted while running.", nil)
			return
		}
		oldStates = append(oldStates, oldContainerState{
			id:         ins.ID,
			origName:   ins.Name,
			wasRunning: ins.State == "running",
		})
	}
	cancelInspect()

	warnings := runtime.LintCompose(req.ComposeYAML)
	envPlain, envAge, encErr := s.encryptStackEnv(req.EnvPlaintext)
	if encErr != nil {
		writeError(w, http.StatusInternalServerError, "SECRET_ENCRYPT_FAILED", encErr.Error(), nil)
		return
	}

	st, err := s.store.UpsertStack(r.Context(), StackRecord{
		Name:                req.StackName,
		AgentID:             agentID,
		State:               "draft",
		ComposeYAML:         req.ComposeYAML,
		EnvPlaintext:        envPlain,
		EnvAgeBlob:          envAge,
		PortabilityWarnings: warnings,
	})
	if err != nil {
		writeError(w, http.StatusConflict, "STACK_CREATE_FAILED", err.Error(), nil)
		return
	}

	cutoverCtx, cancelCutover := context.WithTimeout(r.Context(), 3*time.Minute)
	defer cancelCutover()

	rollbackOld := func() {
		rbCtx, cancelRb := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancelRb()
		for i := len(oldStates) - 1; i >= 0; i-- {
			os := oldStates[i]
			if os.renamed {
				var res map[string]any
				_ = s.agents.CallAgent(rbCtx, agentID, protocol.TypeContainerRename, protocol.ContainerRenamePayload{
					ContainerID: os.id,
					NewName:     os.origName,
				}, &res)
			}
			if os.stopped && os.wasRunning {
				var res map[string]any
				_ = s.agents.CallAgent(rbCtx, agentID, protocol.TypeContainerAction, protocol.ContainerActionPayload{
					ContainerID: os.id,
					Action:      "start",
				}, &res)
			}
		}
		_ = s.store.DeleteStack(context.Background(), st.ID)
	}

	ts := time.Now().Unix()
	backupNames := make([]string, 0, len(oldStates))
	if req.StopOld {
		for i := range oldStates {
			if oldStates[i].wasRunning {
				var res map[string]any
				if err := s.agents.CallAgent(cutoverCtx, agentID, protocol.TypeContainerAction, protocol.ContainerActionPayload{
					ContainerID: oldStates[i].id,
					Action:      "stop",
				}, &res); err != nil {
					rollbackOld()
					writeError(w, http.StatusBadGateway, "CUTOVER_STOP_FAILED", fmt.Sprintf("Failed to stop old container %q: %v", oldStates[i].origName, err), map[string]any{"rolled_back": true})
					return
				}
				oldStates[i].stopped = true
			}
			backupName := fmt.Sprintf("%s-pierward-backup-%d", oldStates[i].origName, ts)
			var renameRes map[string]any
			if err := s.agents.CallAgent(cutoverCtx, agentID, protocol.TypeContainerRename, protocol.ContainerRenamePayload{
				ContainerID: oldStates[i].id,
				NewName:     backupName,
			}, &renameRes); err != nil {
				rollbackOld()
				writeError(w, http.StatusBadGateway, "CUTOVER_RENAME_FAILED", fmt.Sprintf("Failed to rename old container %q: %v", oldStates[i].origName, err), map[string]any{"rolled_back": true})
				return
			}
			oldStates[i].backupName = backupName
			oldStates[i].renamed = true
			backupNames = append(backupNames, backupName)
		}
	}

	if req.Deploy {
		var deployRes runtime.DeployStackResult
		if err := s.agents.CallAgent(cutoverCtx, agentID, protocol.TypeStackDeploy, protocol.StackDeployPayload{
			StackName:    st.Name,
			ComposeYAML:  st.ComposeYAML,
			OverrideYAML: st.OverrideYAML,
			EnvContent:   req.EnvPlaintext,
		}, &deployRes); err != nil {
			rollbackOld()
			writeError(w, http.StatusBadGateway, "ADOPT_DEPLOY_FAILED", fmt.Sprintf("Deploy failed (rolled back to old container): %v", err), map[string]any{"rolled_back": true})
			return
		}
		now := time.Now().UTC().Format(time.RFC3339)
		_ = s.store.UpdateStackDeploymentState(r.Context(), st.ID, "running", now)
	}

	removedOld := false
	if req.StopOld && req.RemoveOld && len(oldStates) > 0 {
		allRemoved := true
		for _, os := range oldStates {
			var rmRes map[string]any
			if err := s.agents.CallAgent(cutoverCtx, agentID, protocol.TypeContainerRemove, protocol.ContainerRemovePayload{
				ContainerID: os.id,
				Force:       true,
			}, &rmRes); err != nil {
				allRemoved = false
				s.logger.Warn("failed to remove backup container after adopt", "container", os.backupName, "error", err)
			}
		}
		removedOld = allRemoved
	}

	st, _ = s.store.GetStack(r.Context(), st.ID)
	actor := userFromContext(r).Username
	s.syncStackToGit(r.Context(), actor, "adopt", &st)
	_ = s.decryptStackEnv(&st)
	s.store.RecordAudit(r.Context(), actor, "stack.adopt", st.Name, map[string]any{
		"agent_id":      agentID,
		"container_ids": req.ContainerIDs,
		"stop_old":      req.StopOld,
		"remove_old":    req.RemoveOld,
		"deploy":        req.Deploy,
	})
	s.agents.Broadcast("stack.adopted", map[string]any{"stack_id": st.ID, "stack_name": st.Name, "agent_id": agentID})

	writeJSON(w, http.StatusCreated, map[string]any{
		"stack": st,
		"cutover": map[string]any{
			"stopped_old":  req.StopOld,
			"removed_old":  removedOld,
			"backup_names": backupNames,
		},
	})
}
