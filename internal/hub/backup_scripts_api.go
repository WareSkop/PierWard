package hub

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"pierward/internal/protocol"

	"gopkg.in/yaml.v3"
)

type scriptTemplateWriteRequest struct {
	Name        string           `json:"name"`
	Description string           `json:"description"`
	Category    string           `json:"category"`
	Target      string           `json:"target"`
	Shell       string           `json:"shell"`
	Script      string           `json:"script"`
	Params      []ScriptParamDef `json:"params"`
	TimeoutSec  int              `json:"timeout_sec"`
}

func validateScriptTemplateInput(req *scriptTemplateWriteRequest) error {
	req.Name = strings.TrimSpace(req.Name)
	req.Description = strings.TrimSpace(req.Description)
	req.Category = strings.ToLower(strings.TrimSpace(req.Category))
	req.Target = strings.ToLower(strings.TrimSpace(req.Target))
	req.Shell = strings.TrimSpace(req.Shell)
	if req.Name == "" {
		return errors.New("script template name is required")
	}
	if strings.TrimSpace(req.Script) == "" {
		return errors.New("script body is required")
	}
	if req.Target == "" {
		req.Target = "host"
	}
	if req.Target != "host" && req.Target != "container" {
		return fmt.Errorf("unsupported script target %q (must be 'host' or 'container')", req.Target)
	}
	if req.Category == "" {
		req.Category = "custom"
	}
	if req.Shell == "" {
		req.Shell = "/bin/sh"
	}
	if req.TimeoutSec <= 0 {
		req.TimeoutSec = 300
	}
	cleaned := make([]ScriptParamDef, 0, len(req.Params))
	for _, p := range req.Params {
		p.Name = strings.TrimSpace(p.Name)
		if p.Name == "" {
			continue
		}
		cleaned = append(cleaned, p)
	}
	req.Params = cleaned
	return nil
}

func (s *Server) handleListScriptTemplates(w http.ResponseWriter, r *http.Request) {
	list, err := s.store.ListScriptTemplates(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "DB_ERROR", err.Error(), nil)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"scripts": list})
}

func (s *Server) handleGetScriptTemplate(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	rec, err := s.store.GetScriptTemplate(r.Context(), id)
	if errors.Is(err, ErrNotFound) {
		writeError(w, http.StatusNotFound, "NOT_FOUND", "Script template not found", nil)
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "DB_ERROR", err.Error(), nil)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"script": rec})
}

func (s *Server) handleCreateScriptTemplate(w http.ResponseWriter, r *http.Request) {
	var req scriptTemplateWriteRequest
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_JSON", err.Error(), nil)
		return
	}
	if err := validateScriptTemplateInput(&req); err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_INPUT", err.Error(), nil)
		return
	}

	created, err := s.store.UpsertScriptTemplate(r.Context(), ScriptTemplateRecord{
		Name:        req.Name,
		Description: req.Description,
		Category:    req.Category,
		Target:      req.Target,
		Shell:       req.Shell,
		Script:      req.Script,
		Params:      req.Params,
		TimeoutSec:  req.TimeoutSec,
		IsBuiltin:   false,
	})
	if err != nil {
		writeError(w, http.StatusConflict, "SCRIPT_CREATE_FAILED", err.Error(), nil)
		return
	}
	actor := userFromContext(r).Username
	s.syncScriptTemplateToGit(r.Context(), actor, created)
	s.store.RecordAudit(r.Context(), actor, "backup.script.create", created.Name, nil)
	writeJSON(w, http.StatusCreated, map[string]any{"script": created})
}

func (s *Server) handleUpdateScriptTemplate(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	existing, err := s.store.GetScriptTemplate(r.Context(), id)
	if errors.Is(err, ErrNotFound) {
		writeError(w, http.StatusNotFound, "NOT_FOUND", "Script template not found", nil)
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "DB_ERROR", err.Error(), nil)
		return
	}

	var req scriptTemplateWriteRequest
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_JSON", err.Error(), nil)
		return
	}
	if err := validateScriptTemplateInput(&req); err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_INPUT", err.Error(), nil)
		return
	}

	oldName := existing.Name
	existing.Name = req.Name
	existing.Description = req.Description
	existing.Category = req.Category
	existing.Target = req.Target
	existing.Shell = req.Shell
	existing.Script = req.Script
	existing.Params = req.Params
	existing.TimeoutSec = req.TimeoutSec

	updated, err := s.store.UpsertScriptTemplate(r.Context(), existing)
	if err != nil {
		writeError(w, http.StatusConflict, "SCRIPT_UPDATE_FAILED", err.Error(), nil)
		return
	}
	actor := userFromContext(r).Username
	if oldName != updated.Name {
		s.deleteScriptTemplateFromGit(r.Context(), actor, oldName)
	}
	s.syncScriptTemplateToGit(r.Context(), actor, updated)
	s.store.RecordAudit(r.Context(), actor, "backup.script.update", updated.Name, nil)
	writeJSON(w, http.StatusOK, map[string]any{"script": updated})
}

func (s *Server) handleDeleteScriptTemplate(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	existing, err := s.store.GetScriptTemplate(r.Context(), id)
	if errors.Is(err, ErrNotFound) {
		writeError(w, http.StatusNotFound, "NOT_FOUND", "Script template not found", nil)
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "DB_ERROR", err.Error(), nil)
		return
	}

	policies, err := s.store.ListBackupPolicies(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "DB_ERROR", err.Error(), nil)
		return
	}
	for _, pol := range policies {
		for _, h := range pol.Hooks {
			if h.TemplateID == id {
				writeError(w, http.StatusConflict, "SCRIPT_IN_USE", fmt.Sprintf("Script template %q is still referenced by backup policy for stack %q", existing.Name, pol.StackName), nil)
				return
			}
		}
	}

	if err := s.store.DeleteScriptTemplate(r.Context(), id); err != nil {
		if errors.Is(err, ErrNotFound) {
			writeError(w, http.StatusNotFound, "NOT_FOUND", "Script template not found", nil)
			return
		}
		writeError(w, http.StatusInternalServerError, "DB_ERROR", err.Error(), nil)
		return
	}
	actor := userFromContext(r).Username
	s.deleteScriptTemplateFromGit(r.Context(), actor, existing.Name)
	s.store.RecordAudit(r.Context(), actor, "backup.script.delete", existing.Name, nil)
	writeJSON(w, http.StatusOK, map[string]any{"deleted": true})
}

func (s *Server) handleSeedScriptTemplates(w http.ResponseWriter, r *http.Request) {
	inserted, err := s.store.SeedBuiltinScriptTemplates(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "DB_ERROR", err.Error(), nil)
		return
	}
	list, err := s.store.ListScriptTemplates(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "DB_ERROR", err.Error(), nil)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"inserted": inserted, "scripts": list})
}

func sanitizeScriptGitFilename(name string) string {
	s := strings.ToLower(strings.TrimSpace(name))
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		} else if r == ' ' || r == '/' || r == '.' {
			b.WriteByte('-')
		}
	}
	res := strings.Trim(b.String(), "-")
	if res == "" {
		return "script"
	}
	return res
}

func (s *Server) syncScriptTemplateToGit(ctx context.Context, actor string, rec ScriptTemplateRecord) {
	if s.git == nil {
		return
	}
	if err := s.git.Init(ctx); err != nil {
		return
	}
	dir := filepath.Join(s.git.Config().RepoDir, "backup-scripts")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return
	}
	rawYAML, err := yaml.Marshal(rec)
	if err != nil {
		return
	}
	file := filepath.Join(dir, sanitizeScriptGitFilename(rec.Name)+".yaml")
	if err := os.WriteFile(file, rawYAML, 0o644); err != nil {
		return
	}
	_, err = s.git.CommitAll(ctx, fmt.Sprintf("backup-script(%s): update [by %s]", rec.Name, actor))
	s.persistGitStatus(ctx, err)
}

func (s *Server) deleteScriptTemplateFromGit(ctx context.Context, actor, name string) {
	if s.git == nil {
		return
	}
	if err := s.git.Init(ctx); err != nil {
		return
	}
	file := filepath.Join(s.git.Config().RepoDir, "backup-scripts", sanitizeScriptGitFilename(name)+".yaml")
	if err := os.Remove(file); err != nil {
		return
	}
	_, err := s.git.CommitAll(ctx, fmt.Sprintf("backup-script(%s): delete [by %s]", name, actor))
	s.persistGitStatus(ctx, err)
}

func (s *Server) resolvePolicyHooks(ctx context.Context, bindings []BackupHookBinding) ([]protocol.BackupHookSpec, error) {
	if len(bindings) == 0 {
		return nil, nil
	}
	out := make([]protocol.BackupHookSpec, 0, len(bindings))
	for _, b := range bindings {
		if !b.Enabled {
			continue
		}
		tmpl, err := s.store.GetScriptTemplate(ctx, b.TemplateID)
		if err != nil {
			return nil, fmt.Errorf("resolve hook template %q: %w", b.TemplateID, err)
		}
		phase := strings.ToLower(strings.TrimSpace(b.Phase))
		switch phase {
		case "pre_backup", "post_backup", "pre_restore", "post_restore":
		default:
			return nil, fmt.Errorf("unsupported hook phase %q for script %q", b.Phase, tmpl.Name)
		}
		params := make(map[string]string, len(tmpl.Params)+len(b.Params))
		for _, p := range tmpl.Params {
			if strings.TrimSpace(p.Name) != "" && p.DefaultValue != "" {
				params[strings.TrimSpace(p.Name)] = p.DefaultValue
			}
		}
		for k, v := range b.Params {
			if strings.TrimSpace(k) != "" {
				params[strings.TrimSpace(k)] = v
			}
		}
		timeoutSec := b.TimeoutSec
		if timeoutSec <= 0 {
			timeoutSec = tmpl.TimeoutSec
		}
		if timeoutSec <= 0 {
			timeoutSec = 300
		}
		shell := strings.TrimSpace(tmpl.Shell)
		if shell == "" {
			shell = "/bin/sh"
		}
		out = append(out, protocol.BackupHookSpec{
			ID:         b.ID,
			Name:       tmpl.Name,
			Phase:      phase,
			Target:     tmpl.Target,
			Service:    strings.TrimSpace(b.Service),
			Shell:      shell,
			Script:     tmpl.Script,
			Params:     params,
			TimeoutSec: timeoutSec,
			RunOnError: b.RunOnError,
		})
	}
	return out, nil
}
