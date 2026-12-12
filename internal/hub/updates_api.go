package hub

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"pierward/internal/protocol"
	"pierward/internal/runtime"
	"pierward/internal/updater"

	"gopkg.in/yaml.v3"
)

func (s *Server) handleListUpdatePolicies(w http.ResponseWriter, r *http.Request) {
	list, err := s.store.ListUpdatePolicies(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "DB_ERROR", err.Error(), nil)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"policies": list})
}

func (s *Server) handlePutUpdatePolicy(w http.ResponseWriter, r *http.Request) {
	stackID := r.PathValue("stackId")
	st, err := s.store.GetStack(r.Context(), stackID)
	if errors.Is(err, ErrNotFound) {
		writeError(w, http.StatusNotFound, "NOT_FOUND", "Stack not found", nil)
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "DB_ERROR", err.Error(), nil)
		return
	}

	var req UpdatePolicyRecord
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_JSON", err.Error(), nil)
		return
	}
	req.StackID = st.ID
	if req.Mode == "" {
		req.Mode = "notify"
	}
	switch req.Mode {
	case "off", "notify", "auto":
	default:
		writeError(w, http.StatusBadRequest, "INVALID_MODE", "mode must be off, notify, or auto", nil)
		return
	}
	if req.ImageDelivery == "" {
		req.ImageDelivery = "agent_pull"
	}
	switch req.ImageDelivery {
	case "agent_pull", "hub_push":
	default:
		writeError(w, http.StatusBadRequest, "INVALID_IMAGE_DELIVERY", "image_delivery must be agent_pull or hub_push", nil)
		return
	}
	if strings.TrimSpace(req.ScheduleCron) != "" {
		if _, err := ParseCron(req.ScheduleCron); err != nil {
			writeError(w, http.StatusBadRequest, "INVALID_CRON", err.Error(), nil)
			return
		}
	}
	if req.TagStrategy == "" {
		req.TagStrategy = "same_tag"
	}
	switch req.TagStrategy {
	case "same_tag", "semver_patch", "semver_minor":
	default:
		writeError(w, http.StatusBadRequest, "INVALID_TAG_STRATEGY", "tag_strategy must be same_tag, semver_patch, or semver_minor", nil)
		return
	}

	saved, err := s.store.UpsertUpdatePolicy(r.Context(), req)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "DB_ERROR", err.Error(), nil)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"policy": saved})
}

func (s *Server) handleDeleteUpdatePolicy(w http.ResponseWriter, r *http.Request) {
	stackID := r.PathValue("stackId")
	if err := s.store.DeleteUpdatePolicy(r.Context(), stackID); err != nil {
		if errors.Is(err, ErrNotFound) {
			writeError(w, http.StatusNotFound, "NOT_FOUND", "Update policy not found", nil)
			return
		}
		writeError(w, http.StatusInternalServerError, "DB_ERROR", err.Error(), nil)
		return
	}
	s.store.RecordAudit(r.Context(), userFromContext(r).Username, "updates.policy.delete", stackID, nil)
	writeJSON(w, http.StatusOK, map[string]any{"deleted": true})
}

func (s *Server) handleCheckUpdates(w http.ResponseWriter, r *http.Request) {
	var req struct {
		StackID string `json:"stack_id"`
	}
	_ = decodeJSON(r, &req)

	var targetStacks []StackRecord
	if strings.TrimSpace(req.StackID) != "" {
		st, err := s.store.GetStack(r.Context(), req.StackID)
		if errors.Is(err, ErrNotFound) {
			writeError(w, http.StatusNotFound, "NOT_FOUND", "Stack not found", nil)
			return
		}
		if err != nil {
			writeError(w, http.StatusInternalServerError, "DB_ERROR", err.Error(), nil)
			return
		}
		targetStacks = append(targetStacks, st)
	} else {
		all, err := s.store.ListStacks(r.Context())
		if err != nil {
			writeError(w, http.StatusInternalServerError, "DB_ERROR", err.Error(), nil)
			return
		}
		targetStacks = all
	}

	results := make([]protocol.UpdateCheckResult, 0, len(targetStacks))
	for _, st := range targetStacks {
		pol, pErr := s.store.GetUpdatePolicy(r.Context(), st.ID)
		if pErr != nil {
			pol = UpdatePolicyRecord{
				StackID:               st.ID,
				Mode:                  "notify",
				TagStrategy:           "same_tag",
				PreUpdateBackup:       true,
				HealthcheckTimeoutSec: 120,
				AutoRollback:          true,
			}
		}
		if req.StackID == "" && pol.Mode == "off" {
			continue
		}
		res, cErr := s.checkUpdatesForStack(r.Context(), st, pol)
		if cErr != nil {
			if req.StackID != "" {
				writeError(w, http.StatusBadGateway, "UPDATE_CHECK_FAILED", cErr.Error(), nil)
				return
			}
			s.logger.Warn("update check failed for stack", "stack", st.Name, "error", cErr)
			continue
		}
		results = append(results, res)
	}

	writeJSON(w, http.StatusOK, map[string]any{"results": results})
}

func (s *Server) checkUpdatesForStack(ctx context.Context, st StackRecord, pol UpdatePolicyRecord) (protocol.UpdateCheckResult, error) {
	callCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()

	var (
		res protocol.UpdateCheckResult
		err error
	)
	if pol.ImageDelivery == "hub_push" {
		res, err = s.checkUpdatesFromHub(callCtx, st, pol)
	} else {
		err = s.agents.CallAgent(callCtx, st.AgentID, protocol.TypeUpdateCheck, protocol.UpdateCheckPayload{
			StackName:       st.Name,
			ComposeYAML:     st.ComposeYAML,
			ExcludeServices: pol.ExcludeServices,
			TagStrategy:     pol.TagStrategy,
			AllowPrerelease: pol.AllowPrerelease,
			Credentials:     s.loadRegistryCredentials(ctx),
		}, &res)
	}
	if err != nil {
		return res, err
	}
	_ = s.store.UpdateUpdatePolicyLastCheck(ctx, st.ID, time.Now().UTC().Format(time.RFC3339))

	var availableServices []string
	for _, svc := range res.Services {
		if svc.UpdateAvailable {
			availableServices = append(availableServices, svc.ServiceName)
			_, _ = s.store.RecordUpdateEvent(ctx, UpdateEventRecord{
				StackID:     st.ID,
				StackName:   st.Name,
				ServiceName: svc.ServiceName,
				ImageRef:    svc.ImageRef,
				OldDigest:   svc.LocalDigest,
				NewDigest:   svc.RemoteDigest,
				Status:      "available",
			})
		}
	}

	if len(availableServices) > 0 {
		s.agents.Broadcast("updates.available", map[string]any{
			"stack_id":   st.ID,
			"stack_name": st.Name,
			"services":   availableServices,
		})
		if pol.Mode == "auto" {
			_, _ = s.applyUpdatesForStack(ctx, st, pol, availableServices)
		} else if pol.Mode == "notify" {
			s.emitUpdateAlert(ctx, "info", fmt.Sprintf("Image updates available for %s", st.Name),
				fmt.Sprintf("New digests available for stack %q: %s", st.Name, strings.Join(availableServices, ", ")),
				st)
		}
	}

	return res, nil
}

func (s *Server) handleApplyUpdates(w http.ResponseWriter, r *http.Request) {
	var req struct {
		StackID  string   `json:"stack_id"`
		Services []string `json:"services"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_JSON", err.Error(), nil)
		return
	}
	if strings.TrimSpace(req.StackID) == "" {
		writeError(w, http.StatusBadRequest, "INVALID_INPUT", "stack_id is required", nil)
		return
	}

	st, err := s.store.GetStack(r.Context(), req.StackID)
	if errors.Is(err, ErrNotFound) {
		writeError(w, http.StatusNotFound, "NOT_FOUND", "Stack not found", nil)
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "DB_ERROR", err.Error(), nil)
		return
	}
	_ = s.decryptStackEnv(&st)

	pol, pErr := s.store.GetUpdatePolicy(r.Context(), st.ID)
	if pErr != nil {
		pol = UpdatePolicyRecord{
			StackID:               st.ID,
			Mode:                  "notify",
			PreUpdateBackup:       true,
			HealthcheckTimeoutSec: 120,
			AutoRollback:          true,
		}
	}

	res, applyErr := s.applyUpdatesForStack(r.Context(), st, pol, req.Services)
	if applyErr != nil {
		writeError(w, http.StatusBadGateway, "UPDATE_APPLY_FAILED", applyErr.Error(), nil)
		return
	}
	s.store.RecordAudit(r.Context(), userFromContext(r).Username, "updates.apply", st.Name, map[string]any{"outcomes": res.Outcomes})
	writeJSON(w, http.StatusOK, map[string]any{"result": res})
}

func (s *Server) applyUpdatesForStack(ctx context.Context, st StackRecord, pol UpdatePolicyRecord, services []string) (protocol.UpdateApplyResult, error) {
	// Optional pre-update backup using configured backup policy for this stack
	preBackupSnapshotID := ""
	if pol.PreUpdateBackup {
		policies, err := s.store.ListBackupPolicies(ctx)
		if err == nil {
			for _, bp := range policies {
				if bp.StackID == st.ID && bp.Enabled {
					run, bErr := s.executeBackupPolicy(ctx, bp, "pre_update")
					if bErr != nil {
						return protocol.UpdateApplyResult{}, fmt.Errorf("pre-update backup failed: %w", bErr)
					}
					preBackupSnapshotID = run.SnapshotID
					break
				}
			}
		}
	}

	var res protocol.UpdateApplyResult
	skipPull := pol.ImageDelivery == "hub_push"
	creds := s.loadRegistryCredentials(ctx)
	if skipPull {
		targetRefs, tErr := s.resolveHubPushTargetImages(ctx, st, pol, services)
		if tErr != nil {
			s.emitUpdateAlert(ctx, "critical", fmt.Sprintf("Update fehlgeschlagen: %s", st.Name),
				fmt.Sprintf("Image discovery for Hub push failed: %v", tErr), st)
			return res, tErr
		}
		pushed := make(map[string]bool)
		pushCtx, pushCancel := context.WithTimeout(ctx, 30*time.Minute)
		defer pushCancel()
		for _, imgRef := range targetRefs {
			if imgRef == "" || pushed[imgRef] {
				continue
			}
			if _, _, pErr := s.pushRegistryImageToAgent(pushCtx, st.AgentID, imgRef); pErr != nil {
				s.emitUpdateAlert(ctx, "critical", fmt.Sprintf("Hub-Image-Push fehlgeschlagen: %s", st.Name),
					fmt.Sprintf("Push of %q for stack %q failed: %v", imgRef, st.Name, pErr), st)
				return res, fmt.Errorf("hub push %s: %w", imgRef, pErr)
			}
			pushed[imgRef] = true
		}
	}

	callCtx, cancel := context.WithTimeout(ctx, 15*time.Minute)
	defer cancel()

	if err := s.agents.CallAgent(callCtx, st.AgentID, protocol.TypeUpdateApply, protocol.UpdateApplyPayload{
		StackName:             st.Name,
		ComposeYAML:           st.ComposeYAML,
		OverrideYAML:          st.OverrideYAML,
		EnvContent:            st.EnvPlaintext,
		Services:              services,
		ExcludeServices:       pol.ExcludeServices,
		HealthcheckTimeoutSec: pol.HealthcheckTimeoutSec,
		AutoRollback:          pol.AutoRollback,
		SkipPull:              skipPull,
		Credentials:           creds,
	}, &res); err != nil {
		s.emitUpdateAlert(ctx, "critical", fmt.Sprintf("Update fehlgeschlagen: %s", st.Name),
			fmt.Sprintf("Update for stack %q failed: %v", st.Name, err), st)
		return res, err
	}

	var rollbackMsgs []string
	for _, o := range res.Outcomes {
		if o.Status == "skipped" || o.Status == "up_to_date" {
			continue
		}
		msg := o.Message
		if preBackupSnapshotID != "" && (o.Status == "rolled_back" || o.Status == "failed") {
			msg = strings.TrimSpace(msg + " (Pre-Update Snapshot: " + preBackupSnapshotID + ")")
		}
		_, _ = s.store.RecordUpdateEvent(ctx, UpdateEventRecord{
			StackID:     st.ID,
			StackName:   st.Name,
			ServiceName: o.ServiceName,
			ImageRef:    o.ImageRef,
			OldDigest:   o.OldDigest,
			NewDigest:   o.NewDigest,
			Status:      o.Status,
			Message:     msg,
		})
		if o.Status == "rolled_back" || o.Status == "failed" {
			rollbackMsgs = append(rollbackMsgs, fmt.Sprintf("%s -> %s: %s", o.ServiceName, o.Status, msg))
		}
	}

	if len(rollbackMsgs) > 0 {
		s.emitUpdateAlert(ctx, "critical", fmt.Sprintf("Update rollback triggered: %s", st.Name),
			strings.Join(rollbackMsgs, "; "), st)
	}
	s.agents.Broadcast("updates.applied", map[string]any{"stack_id": st.ID, "outcomes": res.Outcomes})
	return res, nil
}

func (s *Server) emitUpdateAlert(ctx context.Context, severity, title, message string, st StackRecord) {
	channels, err := s.store.ListNotificationChannels(ctx)
	if err != nil {
		return
	}
	ev := AlertEvent{
		Title:     title,
		Severity:  severity,
		Message:   message,
		StackName: st.Name,
		AgentID:   st.AgentID,
	}
	for _, ch := range channels {
		if !ch.Enabled {
			continue
		}
		secret := ""
		if ch.CredentialsAgeBlob != "" && s.keys != nil && s.keys.Status().HasPrivateKey {
			secret, _ = s.keys.Decrypt(ch.CredentialsAgeBlob)
		}
		_ = SendAlert(ctx, ch, secret, ev)
	}
}

func (s *Server) handleListUpdateHistory(w http.ResponseWriter, r *http.Request) {
	stackID := strings.TrimSpace(r.URL.Query().Get("stack_id"))
	events, err := s.store.ListUpdateEvents(r.Context(), stackID, 100)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "DB_ERROR", err.Error(), nil)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"events": events})
}

func (s *Server) checkUpdatesFromHub(ctx context.Context, st StackRecord, pol UpdatePolicyRecord) (protocol.UpdateCheckResult, error) {
	res := protocol.UpdateCheckResult{
		StackName: st.Name,
		CheckedAt: time.Now().UTC().Format(time.RFC3339),
	}
	ag, err := s.store.GetAgent(ctx, st.AgentID)
	if err != nil {
		return res, err
	}
	var containers []runtime.ContainerInfo
	if err := s.agents.CallAgent(ctx, st.AgentID, protocol.TypeContainerList, protocol.ContainerListPayload{StackName: st.Name}, &containers); err != nil {
		return res, fmt.Errorf("list containers on agent: %w", err)
	}

	excluded := make(map[string]bool, len(pol.ExcludeServices))
	for _, ex := range pol.ExcludeServices {
		if t := strings.TrimSpace(ex); t != "" {
			excluded[t] = true
		}
	}
	creds := s.loadRegistryCredentials(ctx)
	client := s.registryClient()

	for _, c := range containers {
		svc := c.Service
		if strings.TrimSpace(svc) == "" {
			svc = c.Name
		}
		cand := protocol.ServiceUpdateCandidate{
			ServiceName: svc,
			ContainerID: c.ID,
			ImageRef:    c.Image,
		}
		if excluded[svc] {
			cand.Skipped = true
			cand.SkipReason = "excluded_service"
			res.Services = append(res.Services, cand)
			continue
		}

		var ins runtime.ContainerInspect
		if iErr := s.agents.CallAgent(ctx, st.AgentID, protocol.TypeContainerInspect, protocol.ContainerInspectPayload{ContainerID: c.ID}, &ins); iErr != nil {
			cand.Error = iErr.Error()
			res.Services = append(res.Services, cand)
			continue
		}
		if ins.Image != "" {
			cand.ImageRef = ins.Image
		}
		cand.LocalDigest = extractFirstDigest(ins.RepoDigests)

		parsed, pErr := updater.ParseImageRef(cand.ImageRef)
		if pErr != nil {
			cand.Error = pErr.Error()
			res.Services = append(res.Services, cand)
			continue
		}
		if parsed.Digest != "" && parsed.Tag == "" {
			cand.Skipped = true
			cand.SkipReason = "pinned_digest"
			cand.LocalDigest = parsed.Digest
			cand.RemoteDigest = parsed.Digest
			res.Services = append(res.Services, cand)
			continue
		}

		regCreds := findRegistryCreds(parsed.Registry, creds)
		targetRef := parsed
		if pol.TagStrategy != "" && pol.TagStrategy != "same_tag" && parsed.Tag != "" {
			if tags, tErr := client.ListTags(ctx, parsed, regCreds); tErr == nil {
				nextTag := updater.SelectNextTag(parsed.Tag, tags, pol.TagStrategy, pol.AllowPrerelease)
				if nextTag != "" && nextTag != parsed.Tag {
					targetRef.Tag = nextTag
					cand.TargetImageRef = parsed.WithTag(nextTag)
				}
			}
		}

		info, rErr := client.ResolveManifestInfo(ctx, targetRef, ag.OS, ag.Arch, regCreds)
		if rErr != nil {
			cand.Error = rErr.Error()
			res.Services = append(res.Services, cand)
			continue
		}
		cand.RemoteDigest = info.ManifestDigest
		if cand.TargetImageRef == "" {
			cand.TargetImageRef = cand.ImageRef
		}

		switch {
		case cand.TargetImageRef != cand.ImageRef:
			cand.UpdateAvailable = true
		case cand.LocalDigest != "":
			cand.UpdateAvailable = cand.LocalDigest != info.ManifestDigest
		case ins.ImageID != "":
			cand.UpdateAvailable = !strings.EqualFold(ins.ImageID, info.ConfigDigest)
			cand.LocalDigest = ins.ImageID
		default:
			cand.UpdateAvailable = true
		}
		res.Services = append(res.Services, cand)
	}
	return res, nil
}

func (s *Server) resolveHubPushTargetImages(ctx context.Context, st StackRecord, pol UpdatePolicyRecord, services []string) ([]string, error) {
	targetSet := make(map[string]bool, len(services))
	for _, svc := range services {
		if t := strings.TrimSpace(svc); t != "" {
			targetSet[t] = true
		}
	}
	excluded := make(map[string]bool, len(pol.ExcludeServices))
	for _, ex := range pol.ExcludeServices {
		if t := strings.TrimSpace(ex); t != "" {
			excluded[t] = true
		}
	}

	var containers []runtime.ContainerInfo
	callCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	_ = s.agents.CallAgent(callCtx, st.AgentID, protocol.TypeContainerList, protocol.ContainerListPayload{StackName: st.Name}, &containers)

	var refs []string
	if len(containers) > 0 {
		for _, c := range containers {
			svc := c.Service
			if strings.TrimSpace(svc) == "" {
				svc = c.Name
			}
			if excluded[svc] {
				continue
			}
			if len(targetSet) > 0 && !targetSet[svc] {
				continue
			}
			if strings.TrimSpace(c.Image) != "" {
				refs = append(refs, c.Image)
			}
		}
	}
	if len(refs) == 0 {
		var doc struct {
			Services map[string]struct {
				Image string `yaml:"image"`
			} `yaml:"services"`
		}
		if err := yaml.Unmarshal([]byte(st.ComposeYAML), &doc); err == nil {
			for svc, cfg := range doc.Services {
				if excluded[svc] {
					continue
				}
				if len(targetSet) > 0 && !targetSet[svc] {
					continue
				}
				if strings.TrimSpace(cfg.Image) != "" {
					refs = append(refs, strings.TrimSpace(cfg.Image))
				}
			}
		}
	}
	return refs, nil
}
