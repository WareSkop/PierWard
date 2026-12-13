package hub

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"pierward/internal/backup"
	"pierward/internal/protocol"

	"github.com/google/uuid"
)

const hubArchiveChunkBytes = 512 * 1024

func (s *Server) defaultHubBackupDir() string {
	dataDir := strings.TrimSpace(s.cfg.DataDir)
	if dataDir == "" {
		dataDir = "./data"
	}
	return filepath.Join(dataDir, "backups")
}

func (s *Server) resolveHubBackupDir(uri string) (string, error) {
	trimmed := strings.TrimSpace(uri)
	if trimmed == "" {
		trimmed = s.defaultHubBackupDir()
	}
	clean := filepath.Clean(trimmed)
	if strings.HasPrefix(clean, "..") {
		return "", fmt.Errorf("invalid hub backup directory %q: path traversal is not allowed", uri)
	}
	abs, err := filepath.Abs(clean)
	if err != nil {
		return "", fmt.Errorf("resolve hub backup directory %q: %w", uri, err)
	}
	return abs, nil
}

func (s *Server) testHubBackupTarget(tRec BackupTargetRecord) (protocol.BackupTestResult, error) {
	dir, err := s.resolveHubBackupDir(tRec.URI)
	if err != nil {
		return protocol.BackupTestResult{Message: err.Error()}, err
	}
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return protocol.BackupTestResult{Message: err.Error()}, fmt.Errorf("create hub backup directory: %w", err)
	}
	probe := filepath.Join(dir, ".pierward-write-test-"+uuid.NewString()[:8])
	if err := os.WriteFile(probe, []byte("ok"), 0o640); err != nil {
		return protocol.BackupTestResult{Message: err.Error()}, fmt.Errorf("write probe in hub backup directory: %w", err)
	}
	_ = os.Remove(probe)
	return protocol.BackupTestResult{
		OK:              true,
		RepoInitialized: true,
		MountVerified:   true,
		Message:         "Hub backup directory ready: " + dir,
	}, nil
}

func (s *Server) executeHubPullBackup(ctx context.Context, st StackRecord, tRec BackupTargetRecord, pol BackupPolicyRecord, hooks []protocol.BackupHookSpec, trigger string) (protocol.BackupRunResult, error) {
	started := time.Now()
	var res protocol.BackupRunResult

	baseDir, err := s.resolveHubBackupDir(tRec.URI)
	if err != nil {
		return res, err
	}
	stackDir := filepath.Join(baseDir, sanitizeHubSegment(st.AgentID), sanitizeHubSegment(st.Name))
	if err := os.MkdirAll(stackDir, 0o750); err != nil {
		return res, fmt.Errorf("create stack backup dir: %w", err)
	}

	snapshotID := time.Now().UTC().Format("20060102-150405") + "-" + uuid.NewString()[:8]
	transferID := uuid.NewString()
	partPath := filepath.Join(stackDir, snapshotID+".tar.zst.part")
	finalPath := filepath.Join(stackDir, snapshotID+".tar.zst")
	metaPath := filepath.Join(stackDir, snapshotID+".meta.json")

	var startRes protocol.BackupHubPullStartResult
	if err := s.agents.CallAgent(ctx, st.AgentID, protocol.TypeBackupHubPullStart, protocol.BackupHubPullStartPayload{
		TransferID:  transferID,
		StackName:   st.Name,
		AgentID:     st.AgentID,
		Trigger:     trigger,
		ComposeYAML: st.ComposeYAML,
		EnvContent:  st.EnvPlaintext,
		Strategies:  pol.StrategyOverrides,
		Hooks:       hooks,
		Excludes:    pol.Excludes,
	}, &startRes); err != nil {
		return res, err
	}

	abortRemote := func(reason string) {
		abCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		var ignored map[string]any
		_ = s.agents.CallAgent(abCtx, st.AgentID, protocol.TypeBackupHubPullAbort, protocol.BackupHubPullAbortPayload{
			TransferID: transferID,
			Reason:     reason,
		}, &ignored)
	}

	f, err := os.OpenFile(partPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o640)
	if err != nil {
		abortRemote(err.Error())
		return res, fmt.Errorf("create hub archive file: %w", err)
	}
	cleanupPart := true
	defer func() {
		if cleanupPart {
			_ = f.Close()
			_ = os.Remove(partPath)
		}
	}()

	hasher := sha256.New()
	var written int64
	var finalChunk protocol.BackupHubPullChunkResult

	for {
		var chunk protocol.BackupHubPullChunkResult
		if err := s.agents.CallAgent(ctx, st.AgentID, protocol.TypeBackupHubPullChunk, protocol.BackupHubPullChunkPayload{
			TransferID: transferID,
			MaxBytes:   hubArchiveChunkBytes,
		}, &chunk); err != nil {
			abortRemote(err.Error())
			return res, err
		}

		if chunk.DataBase64 != "" {
			raw, dErr := base64.StdEncoding.DecodeString(chunk.DataBase64)
			if dErr != nil {
				abortRemote(dErr.Error())
				return res, fmt.Errorf("decode hub backup chunk: %w", dErr)
			}
			if len(raw) > 0 {
				if _, wErr := f.Write(raw); wErr != nil {
					abortRemote(wErr.Error())
					return res, fmt.Errorf("write hub backup chunk: %w", wErr)
				}
				_, _ = hasher.Write(raw)
				written += int64(len(raw))
			}
		}
		if chunk.EOF {
			finalChunk = chunk
			break
		}
	}

	actualSHA := hex.EncodeToString(hasher.Sum(nil))
	if exp := strings.ToLower(strings.TrimSpace(finalChunk.SHA256)); exp != "" && actualSHA != exp {
		return res, fmt.Errorf("hub backup sha256 mismatch: got %s, expected %s", actualSHA, exp)
	}
	if err := f.Sync(); err != nil {
		return res, fmt.Errorf("sync hub backup file: %w", err)
	}
	if err := f.Close(); err != nil {
		return res, fmt.Errorf("close hub backup file: %w", err)
	}
	if err := os.Rename(partPath, finalPath); err != nil {
		return res, fmt.Errorf("finalize hub backup file: %w", err)
	}
	cleanupPart = false

	meta := backup.HubSnapshotMeta{
		SnapshotID: snapshotID,
		StackName:  st.Name,
		AgentID:    st.AgentID,
		TargetID:   tRec.ID,
		Trigger:    trigger,
		CreatedAt:  time.Now().UTC().Format(time.RFC3339),
		SizeBytes:  written,
		SHA256:     actualSHA,
		FilesCount: finalChunk.FilesCount,
		Paths:      finalChunk.Paths,
		Volumes:    finalChunk.Volumes,
		Warnings:   finalChunk.Warnings,
	}
	if metaBytes, mErr := json.MarshalIndent(meta, "", "  "); mErr != nil {
		return res, fmt.Errorf("encode hub backup metadata: %w", mErr)
	} else if err := os.WriteFile(metaPath, metaBytes, 0o640); err != nil {
		return res, fmt.Errorf("write hub backup metadata: %w", err)
	}

	var pruned int
	if pol.KeepDaily > 0 || pol.KeepWeekly > 0 || pol.KeepMonthly > 0 {
		if d, rErr := backup.ApplyHubRetention(stackDir, protocol.BackupRetentionPolicy{
			KeepDaily:   pol.KeepDaily,
			KeepWeekly:  pol.KeepWeekly,
			KeepMonthly: pol.KeepMonthly,
			Prune:       pol.Prune,
		}); rErr != nil {
			finalChunk.Warnings = append(finalChunk.Warnings, "Retention-Hinweis: "+rErr.Error())
		} else {
			pruned = d
		}
	}

	res = protocol.BackupRunResult{
		SnapshotID: snapshotID,
		BytesAdded: written,
		FilesNew:   finalChunk.FilesCount,
		DurationMs: time.Since(started).Milliseconds(),
		Output:     fmt.Sprintf("Saved %s (%d bytes, sha256:%s, pruned:%d)", finalPath, written, actualSHA, pruned),
		Warnings:   finalChunk.Warnings,
	}
	return res, nil
}

type hubArchiveEntry struct {
	ArchivePath string
	MetaPath    string
	Meta        backup.HubSnapshotMeta
	ModTime     time.Time
}

func (s *Server) scanHubArchives(baseDir, stackFilter string) ([]hubArchiveEntry, error) {
	if _, err := os.Stat(baseDir); os.IsNotExist(err) {
		return nil, nil
	}
	var items []hubArchiveEntry
	err := filepath.WalkDir(baseDir, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() || !strings.HasSuffix(d.Name(), ".tar.zst") {
			return nil
		}
		id := strings.TrimSuffix(d.Name(), ".tar.zst")
		metaPath := filepath.Join(filepath.Dir(path), id+".meta.json")
		var meta backup.HubSnapshotMeta
		if raw, rErr := os.ReadFile(metaPath); rErr == nil {
			_ = json.Unmarshal(raw, &meta)
		}
		if meta.SnapshotID == "" {
			meta.SnapshotID = id
		}
		if meta.StackName == "" {
			meta.StackName = filepath.Base(filepath.Dir(path))
		}
		if meta.AgentID == "" {
			meta.AgentID = filepath.Base(filepath.Dir(filepath.Dir(path)))
		}
		info, iErr := d.Info()
		modTime := time.Now().UTC()
		if iErr == nil {
			modTime = info.ModTime().UTC()
			if meta.SizeBytes == 0 {
				meta.SizeBytes = info.Size()
			}
		}
		if meta.CreatedAt == "" {
			meta.CreatedAt = modTime.Format(time.RFC3339)
		}
		if stackFilter != "" && !strings.EqualFold(meta.StackName, stackFilter) {
			return nil
		}
		items = append(items, hubArchiveEntry{
			ArchivePath: path,
			MetaPath:    metaPath,
			Meta:        meta,
			ModTime:     modTime,
		})
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].Meta.CreatedAt != items[j].Meta.CreatedAt {
			return items[i].Meta.CreatedAt > items[j].Meta.CreatedAt
		}
		return items[i].Meta.SnapshotID > items[j].Meta.SnapshotID
	})
	return items, nil
}

func (s *Server) listHubBackupSnapshots(tRec BackupTargetRecord, stackName string) ([]protocol.BackupSnapshotInfo, error) {
	baseDir, err := s.resolveHubBackupDir(tRec.URI)
	if err != nil {
		return nil, err
	}
	entries, err := s.scanHubArchives(baseDir, stackName)
	if err != nil {
		return nil, err
	}
	out := make([]protocol.BackupSnapshotInfo, 0, len(entries))
	for _, ent := range entries {
		tags := []string{"pierward", "hub-archive"}
		if ent.Meta.StackName != "" {
			tags = append(tags, "stack:"+ent.Meta.StackName)
		}
		if ent.Meta.AgentID != "" {
			tags = append(tags, "agent:"+ent.Meta.AgentID)
		}
		out = append(out, protocol.BackupSnapshotInfo{
			ID:       ent.Meta.SnapshotID,
			ShortID:  ent.Meta.SnapshotID,
			Time:     ent.Meta.CreatedAt,
			Hostname: ent.Meta.AgentID,
			Tags:     tags,
			Paths:    ent.Meta.Paths,
		})
	}
	return out, nil
}

func (s *Server) restoreHubBackup(
	ctx context.Context,
	tRec BackupTargetRecord,
	agentID, snapshotID, targetPath, mode, stackName, composeYAML, envContent string,
	hooks []protocol.BackupHookSpec,
	onProgress func(protocol.BackupRestoreProgressPayload),
) (protocol.BackupRestoreResult, error) {
	var res protocol.BackupRestoreResult
	emitProgress := func(stage, message string, percent int, current, total int64) {
		if onProgress != nil {
			onProgress(protocol.BackupRestoreProgressPayload{
				Stage:     stage,
				Message:   message,
				Percent:   percent,
				Current:   current,
				Total:     total,
				Timestamp: time.Now().UTC(),
			})
		}
	}

	mode = strings.ToLower(strings.TrimSpace(mode))
	if mode == "" {
		mode = "folder"
	}

	baseDir, err := s.resolveHubBackupDir(tRec.URI)
	if err != nil {
		return res, err
	}
	entries, err := s.scanHubArchives(baseDir, stackName)
	if err != nil {
		return res, err
	}
	if len(entries) == 0 {
		return res, errors.New("no hub backup snapshots found")
	}

	var selected *hubArchiveEntry
	if strings.EqualFold(strings.TrimSpace(snapshotID), "latest") {
		selected = &entries[0]
	} else {
		for i := range entries {
			if entries[i].Meta.SnapshotID == snapshotID {
				selected = &entries[i]
				break
			}
		}
	}
	if selected == nil {
		return res, fmt.Errorf("hub backup snapshot %q not found", snapshotID)
	}

	f, err := os.Open(selected.ArchivePath)
	if err != nil {
		return res, fmt.Errorf("open hub archive: %w", err)
	}
	defer f.Close()

	var archiveSize int64
	if fi, sErr := f.Stat(); sErr == nil {
		archiveSize = fi.Size()
	}

	effectiveStackName := strings.TrimSpace(stackName)
	if effectiveStackName == "" {
		effectiveStackName = selected.Meta.StackName
	}

	emitProgress("transferring", fmt.Sprintf("Streaming snapshot %s to agent...", selected.Meta.SnapshotID), 5, 0, archiveSize)

	transferID := uuid.NewString()
	var startAck map[string]any
	if err := s.agents.CallAgent(ctx, agentID, protocol.TypeBackupHubRestoreStart, protocol.BackupHubRestoreStartPayload{
		TransferID:     transferID,
		SnapshotID:     selected.Meta.SnapshotID,
		TargetPath:     targetPath,
		Mode:           mode,
		StackName:      effectiveStackName,
		ComposeYAML:    composeYAML,
		EnvContent:     envContent,
		Hooks:          hooks,
		ArchivePaths:   selected.Meta.Paths,
		ArchiveVolumes: selected.Meta.Volumes,
	}, &startAck); err != nil {
		return res, err
	}

	abortRemote := func(reason string) {
		abCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		var ignored map[string]any
		_ = s.agents.CallAgent(abCtx, agentID, protocol.TypeBackupHubRestoreAbort, protocol.BackupHubRestoreAbortPayload{
			TransferID: transferID,
			Reason:     reason,
		}, &ignored)
	}

	buf := make([]byte, hubArchiveChunkBytes)
	hasher := sha256.New()
	var seq uint64
	var totalBytes int64
	lastReportedPct := -1

	maxTransferPct := 90
	if mode == "container" {
		maxTransferPct = 55
	}

	for {
		n, rErr := f.Read(buf)
		if n > 0 {
			_, _ = hasher.Write(buf[:n])
			totalBytes += int64(n)
			var chunkAck map[string]any
			if err := s.agents.CallAgent(ctx, agentID, protocol.TypeBackupHubRestoreChunk, protocol.BackupHubRestoreChunkPayload{
				TransferID: transferID,
				Seq:        seq,
				DataBase64: base64.StdEncoding.EncodeToString(buf[:n]),
			}, &chunkAck); err != nil {
				abortRemote(err.Error())
				return res, err
			}
			seq++
			if archiveSize > 0 {
				pct := 5 + int((totalBytes*int64(maxTransferPct-5))/archiveSize)
				if pct > maxTransferPct {
					pct = maxTransferPct
				}
				if pct >= lastReportedPct+5 || totalBytes == archiveSize {
					lastReportedPct = pct
					emitProgress("transferring", fmt.Sprintf("Transferring archive (%d / %d bytes)...", totalBytes, archiveSize), pct, totalBytes, archiveSize)
				}
			}
		}
		if errors.Is(rErr, io.EOF) {
			break
		}
		if rErr != nil {
			abortRemote(rErr.Error())
			return res, fmt.Errorf("read hub archive: %w", rErr)
		}
	}

	if mode == "folder" {
		emitProgress("extracting", "Verifying checksum and extracting archive...", 95, totalBytes, archiveSize)
	} else {
		emitProgress("verifying", "Verifying archive checksum on agent...", 58, totalBytes, archiveSize)
	}

	sha := hex.EncodeToString(hasher.Sum(nil))
	if err := s.agents.CallAgentWithRestoreProgress(ctx, agentID, protocol.TypeBackupHubRestoreFinish, protocol.BackupHubRestoreFinishPayload{
		TransferID:     transferID,
		ExpectedSHA256: sha,
		TotalBytes:     totalBytes,
	}, &res, onProgress); err != nil {
		return res, err
	}
	if mode == "folder" {
		emitProgress("completed", fmt.Sprintf("Snapshot %s restored to %s.", res.SnapshotID, res.TargetPath), 100, totalBytes, archiveSize)
	}
	return res, nil
}

func (s *Server) maintainHubBackupTarget(tRec BackupTargetRecord, action, stackName string, retention protocol.BackupRetentionPolicy) (protocol.BackupMaintenanceResult, error) {
	started := time.Now()
	baseDir, err := s.resolveHubBackupDir(tRec.URI)
	if err != nil {
		return protocol.BackupMaintenanceResult{}, err
	}

	switch strings.ToLower(strings.TrimSpace(action)) {
	case "unlock":
		return protocol.BackupMaintenanceResult{
			Action:     "unlock",
			Output:     "Hub archive targets do not use repository locks.",
			DurationMs: time.Since(started).Milliseconds(),
		}, nil
	case "check":
		entries, err := s.scanHubArchives(baseDir, stackName)
		if err != nil {
			return protocol.BackupMaintenanceResult{}, err
		}
		verified := 0
		for _, ent := range entries {
			if ent.Meta.SHA256 == "" {
				continue
			}
			actual, hErr := fileSHA256(ent.ArchivePath)
			if hErr != nil {
				return protocol.BackupMaintenanceResult{}, fmt.Errorf("verify %s: %w", ent.Meta.SnapshotID, hErr)
			}
			if !strings.EqualFold(actual, ent.Meta.SHA256) {
				return protocol.BackupMaintenanceResult{}, fmt.Errorf("checksum mismatch for %s: got %s, expected %s", ent.Meta.SnapshotID, actual, ent.Meta.SHA256)
			}
			verified++
		}
		return protocol.BackupMaintenanceResult{
			Action:     "check",
			Output:     fmt.Sprintf("Verified %d/%d Hub archive(s) in %s.", verified, len(entries), baseDir),
			DurationMs: time.Since(started).Milliseconds(),
		}, nil
	case "forget":
		entries, err := s.scanHubArchives(baseDir, stackName)
		if err != nil {
			return protocol.BackupMaintenanceResult{}, err
		}
		dirs := make(map[string]bool)
		for _, ent := range entries {
			dirs[filepath.Dir(ent.ArchivePath)] = true
		}
		totalDeleted := 0
		for dir := range dirs {
			d, rErr := backup.ApplyHubRetention(dir, retention)
			if rErr != nil {
				return protocol.BackupMaintenanceResult{}, rErr
			}
			totalDeleted += d
		}
		return protocol.BackupMaintenanceResult{
			Action:     "forget",
			Output:     fmt.Sprintf("Removed %d expired Hub archive(s).", totalDeleted),
			DurationMs: time.Since(started).Milliseconds(),
		}, nil
	default:
		return protocol.BackupMaintenanceResult{}, fmt.Errorf("unsupported maintenance action %q", action)
	}
}

func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func sanitizeHubSegment(raw string) string {
	var b strings.Builder
	for _, r := range strings.TrimSpace(raw) {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_', r == '.':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	out := strings.Trim(b.String(), ".")
	if out == "" {
		return "default"
	}
	return out
}
