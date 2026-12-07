package hub

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"pierward/internal/protocol"
	"pierward/internal/runtime"

	"gopkg.in/yaml.v3"
)

// MigrationPreflightReport summarizes compatibility checks before migrating or failing over a stack.
type MigrationPreflightReport struct {
	OK           bool     `json:"ok"`
	SourceAgent  string   `json:"source_agent"`
	TargetAgent  string   `json:"target_agent"`
	Errors       []string `json:"errors"`
	Warnings     []string `json:"warnings"`
	CheckedPorts []int    `json:"checked_ports,omitempty"`
}

// MigrationStepResult captures one phase of the 5-step migration / failover workflow.
type MigrationStepResult struct {
	Step    string `json:"step"`
	Status  string `json:"status"` // ok | skipped | failed
	Message string `json:"message,omitempty"`
}

func extractPublishedPorts(composeYAML string) []int {
	var parsed struct {
		Services map[string]struct {
			Ports []any `yaml:"ports"`
		} `yaml:"services"`
	}
	if err := yaml.Unmarshal([]byte(composeYAML), &parsed); err != nil {
		return nil
	}
	seen := make(map[int]bool)
	var out []int
	addPort := func(p int) {
		if p > 0 && !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	for _, svc := range parsed.Services {
		for _, item := range svc.Ports {
			switch v := item.(type) {
			case string:
				raw := strings.SplitN(v, "/", 2)[0]
				parts := strings.Split(raw, ":")
				var hostPart string
				switch len(parts) {
				case 2:
					hostPart = parts[0]
				case 3:
					hostPart = parts[1]
				}
				if p, err := strconv.Atoi(strings.TrimSpace(hostPart)); err == nil {
					addPort(p)
				}
			case map[string]any:
				if pub, ok := v["published"]; ok {
					if p, err := strconv.Atoi(fmt.Sprintf("%v", pub)); err == nil {
						addPort(p)
					}
				}
			}
		}
	}
	return out
}

func (s *Server) runMigrationPreflight(ctx context.Context, st StackRecord, srcAg, dstAg AgentRecord, requireSourceOnline bool) MigrationPreflightReport {
	report := MigrationPreflightReport{
		OK:          true,
		SourceAgent: srcAg.ID,
		TargetAgent: dstAg.ID,
		Errors:      []string{},
		Warnings:    []string{},
	}

	if srcAg.ID == dstAg.ID {
		report.Errors = append(report.Errors, "Quell- und Ziel-Agent sind identisch")
	}
	if _, ok := s.agents.GetConnected(dstAg.ID); !ok || dstAg.Status != "online" {
		report.Errors = append(report.Errors, fmt.Sprintf("Ziel-Agent %q (%s) ist nicht online", dstAg.Name, dstAg.ID))
	}
	if requireSourceOnline {
		if _, ok := s.agents.GetConnected(srcAg.ID); !ok || srcAg.Status != "online" {
			report.Errors = append(report.Errors, fmt.Sprintf("Quell-Agent %q (%s) ist offline (für Notfallwechsel bitte 1-Klick-Failover nutzen)", srcAg.Name, srcAg.ID))
		}
	}

	if srcAg.Arch != "" && dstAg.Arch != "" && !strings.EqualFold(srcAg.Arch, dstAg.Arch) {
		report.Warnings = append(report.Warnings, fmt.Sprintf("Architekturwechsel von %s auf %s (Multi-Arch-Images prüfen)", srcAg.Arch, dstAg.Arch))
	}
	if dstAg.RuntimeType == "podman" && dstAg.Rootless {
		report.Warnings = append(report.Warnings, "Ziel-Agent läuft unter Rootless Podman: Bind-Mount UID/GID-Berechtigungen und privilegierte Ports (<1024) prüfen")
	}

	reqPorts := extractPublishedPorts(st.ComposeYAML)
	report.CheckedPorts = reqPorts
	if len(reqPorts) > 0 && len(report.Errors) == 0 {
		var usedPorts []runtime.HostPortBinding
		pCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		err := s.agents.CallAgent(pCtx, dstAg.ID, protocol.TypeHostPorts, nil, &usedPorts)
		cancel()
		if err == nil {
			usedSet := make(map[int]bool, len(usedPorts))
			for _, u := range usedPorts {
				if u.HostPort > 0 {
					usedSet[u.HostPort] = true
				}
			}
			for _, p := range reqPorts {
				if usedSet[p] {
					report.Errors = append(report.Errors, fmt.Sprintf("Host-Port %d ist auf Ziel-Agent %q bereits belegt", p, dstAg.Name))
				}
			}
		}
	}

	checkedNets := make(map[string]bool)
	for _, alloc := range st.Allocations {
		if checkedNets[alloc.NetworkID] {
			continue
		}
		checkedNets[alloc.NetworkID] = true
		netRec, nErr := s.store.GetNetwork(ctx, alloc.NetworkID)
		if nErr != nil {
			report.Errors = append(report.Errors, fmt.Sprintf("Netzwerk %s nicht gefunden", alloc.NetworkID))
			continue
		}
		if (netRec.Driver == "macvlan" || netRec.Driver == "ipvlan") && dstAg.Rootless {
			report.Errors = append(report.Errors, fmt.Sprintf("Netzwerk %q (%s) erfordert Rootful Docker/Podman auf Ziel-Agent %q", netRec.Name, netRec.Driver, dstAg.Name))
		}
		if (netRec.Driver == "macvlan" || netRec.Driver == "ipvlan") && strings.TrimSpace(netRec.AgentBindings[dstAg.ID]) == "" {
			report.Errors = append(report.Errors, fmt.Sprintf("Interface-Binding für Netzwerk %q auf Ziel-Agent %q fehlt", netRec.Name, dstAg.Name))
		}
	}

	if len(report.Errors) > 0 {
		report.OK = false
	}
	return report
}

func (s *Server) ensureStackNetworksOnAgent(ctx context.Context, st StackRecord, targetAgentID string) error {
	ensuredNets := make(map[string]bool)
	for _, alloc := range st.Allocations {
		if ensuredNets[alloc.NetworkID] {
			continue
		}
		netRec, err := s.store.GetNetwork(ctx, alloc.NetworkID)
		if err != nil {
			return err
		}
		var netRes map[string]any
		if err := s.agents.CallAgent(ctx, targetAgentID, protocol.TypeNetworkEnsure, protocol.NetworkEnsurePayload{
			Name:            netRec.Name,
			Driver:          netRec.Driver,
			IPvLANMode:      netRec.IPvLANMode,
			Subnet:          netRec.Subnet,
			Gateway:         netRec.Gateway,
			IPRange:         netRec.IPRange,
			ParentInterface: netRec.AgentBindings[targetAgentID],
			VLANID:          netRec.VLANID,
			Internal:        netRec.Internal,
		}, &netRes); err != nil {
			return fmt.Errorf("ensure network %s on target agent: %w", netRec.Name, err)
		}
		ensuredNets[alloc.NetworkID] = true
	}
	return nil
}

func (s *Server) handleMigrateStack(w http.ResponseWriter, r *http.Request) {
	stackID := r.PathValue("id")
	var req struct {
		TargetAgentID  string `json:"target_agent_id"`
		DryRun         bool   `json:"dry_run"`
		TargetID       string `json:"target_id"`
		TargetPath     string `json:"target_path"`
		PostWebhookURL string `json:"post_webhook_url"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_JSON", err.Error(), nil)
		return
	}
	if strings.TrimSpace(req.TargetAgentID) == "" {
		writeError(w, http.StatusBadRequest, "INVALID_INPUT", "target_agent_id is required", nil)
		return
	}

	st, err := s.store.GetStack(r.Context(), stackID)
	if errors.Is(err, ErrNotFound) {
		writeError(w, http.StatusNotFound, "NOT_FOUND", "Stack not found", nil)
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "DB_ERROR", err.Error(), nil)
		return
	}
	srcAg, err := s.store.GetAgent(r.Context(), st.AgentID)
	if err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_SOURCE_AGENT", err.Error(), nil)
		return
	}
	dstAg, err := s.store.GetAgent(r.Context(), req.TargetAgentID)
	if err != nil {
		writeError(w, http.StatusNotFound, "TARGET_AGENT_NOT_FOUND", "Ziel-Agent nicht gefunden", nil)
		return
	}

	preflight := s.runMigrationPreflight(r.Context(), st, srcAg, dstAg, true)
	if req.DryRun {
		writeJSON(w, http.StatusOK, map[string]any{"dry_run": true, "preflight": preflight})
		return
	}
	if !preflight.OK {
		writeError(w, http.StatusConflict, "PREFLIGHT_FAILED", strings.Join(preflight.Errors, "; "), map[string]any{"preflight": preflight})
		return
	}

	if err := s.decryptStackEnv(&st); err != nil {
		writeError(w, http.StatusLocked, "AGE_KEY_LOCKED", err.Error(), nil)
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Minute)
	defer cancel()

	var steps []MigrationStepResult

	// Step 1: Stop stack on Source Agent A and take backup snapshot if configured
	var stopOut map[string]any
	if err := s.agents.CallAgent(ctx, srcAg.ID, protocol.TypeStackStop, protocol.StackStopPayload{StackName: st.Name, TimeoutSec: 20}, &stopOut); err != nil {
		writeError(w, http.StatusBadGateway, "SOURCE_STOP_FAILED", err.Error(), nil)
		return
	}

	pol, hasPol := s.findMigrationBackupPolicy(ctx, st.ID, req.TargetID)
	var snapshotID string
	var backupTarget BackupTargetRecord
	if hasPol && pol.TargetID != "" {
		tRec, tErr := s.store.GetBackupTarget(ctx, pol.TargetID)
		if tErr != nil {
			writeError(w, http.StatusBadRequest, "BACKUP_TARGET_ERROR", tErr.Error(), nil)
			return
		}
		backupTarget = tRec
		run, bErr := s.executeBackupPolicy(ctx, pol, "migration")
		if bErr != nil {
			// Restart source stack before aborting so service isn't left down
			var dummy runtime.DeployStackResult
			_ = s.agents.CallAgent(ctx, srcAg.ID, protocol.TypeStackDeploy, protocol.StackDeployPayload{
				StackName:    st.Name,
				ComposeYAML:  st.ComposeYAML,
				OverrideYAML: st.OverrideYAML,
				EnvContent:   st.EnvPlaintext,
			}, &dummy)
			writeError(w, http.StatusBadGateway, "MIGRATION_BACKUP_FAILED", bErr.Error(), nil)
			return
		}
		snapshotID = run.SnapshotID
		steps = append(steps, MigrationStepResult{Step: "stop_and_backup_source", Status: "ok", Message: "Snapshot " + snapshotID})
	} else {
		steps = append(steps, MigrationStepResult{Step: "stop_and_backup_source", Status: "ok", Message: "Stack auf Quell-Agent gestoppt (kein Backup-Target gewählt)"})
	}

	// Step 2: Reassign stack to Target Agent B, ensure networks, and deploy config
	if err := s.ensureStackNetworksOnAgent(ctx, st, dstAg.ID); err != nil {
		writeError(w, http.StatusBadGateway, "TARGET_NETWORK_FAILED", err.Error(), nil)
		return
	}
	if err := s.store.UpdateStackAgent(ctx, st.ID, dstAg.ID); err != nil {
		writeError(w, http.StatusInternalServerError, "DB_ERROR", err.Error(), nil)
		return
	}

	var deployRes runtime.DeployStackResult
	if err := s.agents.CallAgent(ctx, dstAg.ID, protocol.TypeStackDeploy, protocol.StackDeployPayload{
		StackName:    st.Name,
		ComposeYAML:  st.ComposeYAML,
		OverrideYAML: st.OverrideYAML,
		EnvContent:   st.EnvPlaintext,
	}, &deployRes); err != nil {
		_ = s.store.UpdateStackAgent(context.Background(), st.ID, srcAg.ID)
		writeError(w, http.StatusBadGateway, "TARGET_DEPLOY_FAILED", err.Error(), nil)
		return
	}
	steps = append(steps, MigrationStepResult{Step: "deploy_target_config", Status: "ok", Message: deployRes.Output})

	// Step 3: Restore backup snapshot onto Target Agent B (when snapshot created)
	if snapshotID != "" && backupTarget.ID != "" {
		protoTarget, err := s.buildProtocolTarget(backupTarget)
		if err != nil {
			_ = s.store.UpdateStackAgent(context.Background(), st.ID, srcAg.ID)
			writeError(w, http.StatusLocked, "AGE_KEY_LOCKED", err.Error(), nil)
			return
		}
		restorePath := strings.TrimSpace(req.TargetPath)
		if restorePath == "" {
			restorePath = "/data"
		}
		var restRes protocol.BackupRestoreResult
		if err := s.agents.CallAgent(ctx, dstAg.ID, protocol.TypeBackupRestore, protocol.BackupRestorePayload{
			Target:     protoTarget,
			SnapshotID: snapshotID,
			TargetPath: restorePath,
		}, &restRes); err != nil {
			_ = s.store.UpdateStackAgent(context.Background(), st.ID, srcAg.ID)
			writeError(w, http.StatusBadGateway, "TARGET_RESTORE_FAILED", err.Error(), nil)
			return
		}
		// Restart/re-apply compose on target after data restore
		_ = s.agents.CallAgent(ctx, dstAg.ID, protocol.TypeStackDeploy, protocol.StackDeployPayload{
			StackName:    st.Name,
			ComposeYAML:  st.ComposeYAML,
			OverrideYAML: st.OverrideYAML,
			EnvContent:   st.EnvPlaintext,
		}, &deployRes)
		steps = append(steps, MigrationStepResult{Step: "restore_target_data", Status: "ok", Message: "Restore nach " + restorePath})
	} else {
		steps = append(steps, MigrationStepResult{Step: "restore_target_data", Status: "skipped", Message: "Kein Restic-Snapshot erforderlich"})
	}

	// Step 4: Verify stack running state on Target Agent B
	var stacksOnTarget []runtime.StackSummary
	if err := s.agents.CallAgent(ctx, dstAg.ID, protocol.TypeStackList, nil, &stacksOnTarget); err == nil {
		found := false
		for _, item := range stacksOnTarget {
			if item.Name == st.Name && item.Status != "stopped" {
				found = true
				break
			}
		}
		if !found {
			_ = s.store.UpdateStackAgent(context.Background(), st.ID, srcAg.ID)
			writeError(w, http.StatusBadGateway, "TARGET_VERIFY_FAILED", "Stack läuft nach Migration auf Ziel-Agent nicht", nil)
			return
		}
	}
	nowStr := time.Now().UTC().Format(time.RFC3339)
	_ = s.store.UpdateStackDeploymentState(ctx, st.ID, "running", nowStr)
	steps = append(steps, MigrationStepResult{Step: "verify_target_health", Status: "ok", Message: "Stack auf Ziel-Agent aktiv"})

	// Step 5: Git commit + webhook + notification alert
	_, _ = s.syncAllToGitRepo(ctx, userFromContext(r).Username, fmt.Sprintf("migrate stack %s: %s -> %s", st.Name, srcAg.Name, dstAg.Name))
	s.sendMigrationWebhook(ctx, req.PostWebhookURL, map[string]any{
		"event":        "stack.migrated",
		"stack_id":     st.ID,
		"stack_name":   st.Name,
		"source_agent": srcAg.ID,
		"target_agent": dstAg.ID,
		"snapshot_id":  snapshotID,
		"completed_at": nowStr,
	})
	s.emitMigrationAlert(ctx, "info", "Stack erfolgreich migriert: "+st.Name,
		fmt.Sprintf("Stack %q von %s nach %s migriert (Snapshot: %s).", st.Name, srcAg.Name, dstAg.Name, snapshotID), st.Name, dstAg.ID)
	steps = append(steps, MigrationStepResult{Step: "post_migration_hooks", Status: "ok", Message: "Git & Notifications aktualisiert"})

	updated, _ := s.store.GetStack(ctx, st.ID)
	s.agents.Broadcast("stack.status", map[string]any{"stack_id": st.ID, "state": "running", "agent_id": dstAg.ID})
	s.store.RecordAudit(ctx, userFromContext(r).Username, "stack.migrate", st.Name, map[string]any{"from": srcAg.ID, "to": dstAg.ID, "snapshot": snapshotID})

	writeJSON(w, http.StatusOK, map[string]any{
		"stack":       updated,
		"preflight":   preflight,
		"snapshot_id": snapshotID,
		"steps":       steps,
	})
}

func (s *Server) handleFailoverStack(w http.ResponseWriter, r *http.Request) {
	stackID := r.PathValue("id")
	var req struct {
		TargetAgentID  string `json:"target_agent_id"`
		TargetID       string `json:"target_id"`
		SnapshotID     string `json:"snapshot_id"`
		TargetPath     string `json:"target_path"`
		PostWebhookURL string `json:"post_webhook_url"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_JSON", err.Error(), nil)
		return
	}
	if strings.TrimSpace(req.TargetAgentID) == "" {
		writeError(w, http.StatusBadRequest, "INVALID_INPUT", "target_agent_id is required", nil)
		return
	}

	st, err := s.store.GetStack(r.Context(), stackID)
	if errors.Is(err, ErrNotFound) {
		writeError(w, http.StatusNotFound, "NOT_FOUND", "Stack not found", nil)
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "DB_ERROR", err.Error(), nil)
		return
	}
	srcAg, _ := s.store.GetAgent(r.Context(), st.AgentID)
	dstAg, err := s.store.GetAgent(r.Context(), req.TargetAgentID)
	if err != nil {
		writeError(w, http.StatusNotFound, "TARGET_AGENT_NOT_FOUND", "Ziel-Agent nicht gefunden", nil)
		return
	}

	preflight := s.runMigrationPreflight(r.Context(), st, srcAg, dstAg, false)
	if !preflight.OK {
		writeError(w, http.StatusConflict, "PREFLIGHT_FAILED", strings.Join(preflight.Errors, "; "), map[string]any{"preflight": preflight})
		return
	}
	if err := s.decryptStackEnv(&st); err != nil {
		writeError(w, http.StatusLocked, "AGE_KEY_LOCKED", err.Error(), nil)
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Minute)
	defer cancel()

	// Resolve target & snapshot (explicit > latest successful BackupRun > latest snapshot via target agent)
	pol, hasPol := s.findMigrationBackupPolicy(ctx, st.ID, req.TargetID)
	resolvedTargetID := strings.TrimSpace(req.TargetID)
	if resolvedTargetID == "" && hasPol {
		resolvedTargetID = pol.TargetID
	}
	resolvedSnapID := strings.TrimSpace(req.SnapshotID)
	if (resolvedSnapID == "" || resolvedSnapID == "latest") && resolvedTargetID != "" {
		runs, _ := s.store.ListBackupRuns(ctx, st.ID, "success", 10)
		for _, run := range runs {
			if run.SnapshotID != "" {
				resolvedSnapID = run.SnapshotID
				break
			}
		}
	}

	if err := s.ensureStackNetworksOnAgent(ctx, st, dstAg.ID); err != nil {
		writeError(w, http.StatusBadGateway, "TARGET_NETWORK_FAILED", err.Error(), nil)
		return
	}
	if err := s.store.UpdateStackAgent(ctx, st.ID, dstAg.ID); err != nil {
		writeError(w, http.StatusInternalServerError, "DB_ERROR", err.Error(), nil)
		return
	}

	if resolvedTargetID != "" && resolvedSnapID != "" {
		tRec, tErr := s.store.GetBackupTarget(ctx, resolvedTargetID)
		if tErr == nil {
			protoTarget, pErr := s.buildProtocolTarget(tRec)
			if pErr != nil {
				_ = s.store.UpdateStackAgent(context.Background(), st.ID, srcAg.ID)
				writeError(w, http.StatusLocked, "AGE_KEY_LOCKED", pErr.Error(), nil)
				return
			}
			restorePath := strings.TrimSpace(req.TargetPath)
			if restorePath == "" {
				restorePath = "/data"
			}
			var restRes protocol.BackupRestoreResult
			if err := s.agents.CallAgent(ctx, dstAg.ID, protocol.TypeBackupRestore, protocol.BackupRestorePayload{
				Target:     protoTarget,
				SnapshotID: resolvedSnapID,
				TargetPath: restorePath,
			}, &restRes); err != nil {
				_ = s.store.UpdateStackAgent(context.Background(), st.ID, srcAg.ID)
				writeError(w, http.StatusBadGateway, "FAILOVER_RESTORE_FAILED", err.Error(), nil)
				return
			}
		}
	}

	var deployRes runtime.DeployStackResult
	if err := s.agents.CallAgent(ctx, dstAg.ID, protocol.TypeStackDeploy, protocol.StackDeployPayload{
		StackName:    st.Name,
		ComposeYAML:  st.ComposeYAML,
		OverrideYAML: st.OverrideYAML,
		EnvContent:   st.EnvPlaintext,
	}, &deployRes); err != nil {
		_ = s.store.UpdateStackAgent(context.Background(), st.ID, srcAg.ID)
		writeError(w, http.StatusBadGateway, "FAILOVER_DEPLOY_FAILED", err.Error(), nil)
		return
	}

	nowStr := time.Now().UTC().Format(time.RFC3339)
	_ = s.store.UpdateStackDeploymentState(ctx, st.ID, "running", nowStr)
	_, _ = s.syncAllToGitRepo(ctx, userFromContext(r).Username, fmt.Sprintf("failover stack %s -> %s", st.Name, dstAg.Name))
	s.sendMigrationWebhook(ctx, req.PostWebhookURL, map[string]any{
		"event":        "stack.failover",
		"stack_id":     st.ID,
		"stack_name":   st.Name,
		"source_agent": srcAg.ID,
		"target_agent": dstAg.ID,
		"snapshot_id":  resolvedSnapID,
		"completed_at": nowStr,
	})
	s.emitMigrationAlert(ctx, "warning", "1-Klick-Failover ausgeführt: "+st.Name,
		fmt.Sprintf("Stack %q nach Ausfall von %s auf %s übernommen (Snapshot: %s).", st.Name, srcAg.ID, dstAg.Name, resolvedSnapID), st.Name, dstAg.ID)

	updated, _ := s.store.GetStack(ctx, st.ID)
	s.agents.Broadcast("stack.status", map[string]any{"stack_id": st.ID, "state": "running", "agent_id": dstAg.ID})
	s.store.RecordAudit(ctx, userFromContext(r).Username, "stack.failover", st.Name, map[string]any{"from": srcAg.ID, "to": dstAg.ID, "snapshot": resolvedSnapID})

	writeJSON(w, http.StatusOK, map[string]any{
		"stack":       updated,
		"preflight":   preflight,
		"snapshot_id": resolvedSnapID,
		"result":      deployRes,
	})
}

func (s *Server) findMigrationBackupPolicy(ctx context.Context, stackID, overrideTargetID string) (BackupPolicyRecord, bool) {
	allPolicies, _ := s.store.ListBackupPolicies(ctx)
	for _, pol := range allPolicies {
		if pol.StackID == stackID {
			if strings.TrimSpace(overrideTargetID) != "" {
				pol.TargetID = strings.TrimSpace(overrideTargetID)
			}
			return pol, true
		}
	}
	if strings.TrimSpace(overrideTargetID) != "" {
		return BackupPolicyRecord{
			StackID:  stackID,
			TargetID: strings.TrimSpace(overrideTargetID),
		}, true
	}
	return BackupPolicyRecord{}, false
}

func (s *Server) sendMigrationWebhook(ctx context.Context, webhookURL string, payload map[string]any) {
	url := strings.TrimSpace(webhookURL)
	if url == "" {
		return
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(raw))
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", "application/json")
	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		s.logger.Warn("post-migration webhook failed", "url", url, "error", err)
		return
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	_ = resp.Body.Close()
}

func (s *Server) emitMigrationAlert(ctx context.Context, severity, title, message, stackName, agentID string) {
	channels, err := s.store.ListNotificationChannels(ctx)
	if err != nil {
		return
	}
	ev := AlertEvent{
		Title:     title,
		Severity:  severity,
		Message:   message,
		StackName: stackName,
		AgentID:   agentID,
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
