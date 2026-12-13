package agent

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"log/slog"
	"os"
	"strings"
	"sync"
	"time"

	"pierward/internal/backup"
	"pierward/internal/logging"
	"pierward/internal/protocol"
)

const (
	defaultHubPullChunkBytes = 512 * 1024
	maxHubPullChunkBytes     = 1024 * 1024
	defaultBackupTransferTTL = 10 * time.Minute
	maxConcurrentTransfers   = 4
)

type pullOutcome struct {
	summary backup.HubArchiveSummary
	err     error
}

type hubPullSession struct {
	transferID   string
	lastActivity time.Time
	pr           *io.PipeReader
	pw           *io.PipeWriter
	cancel       context.CancelFunc
	doneCh       chan pullOutcome

	mu         sync.Mutex
	nextSeq    uint64
	bytesTotal int64
	hash       hash.Hash
	closed     bool
}

type hubRestoreSession struct {
	transferID     string
	snapshotID     string
	targetPath     string
	mode           string
	stackName      string
	composeYAML    string
	envContent     string
	hooks          []protocol.BackupHookSpec
	archivePaths   []string
	archiveVolumes []string
	stagingDir     string
	eng            *backup.Engine
	startedAt      time.Time
	lastActivity   time.Time
	pr             *io.PipeReader
	pw             *io.PipeWriter
	cancel         context.CancelFunc
	doneCh         chan error

	mu            sync.Mutex
	nextSeq       uint64
	bytesReceived int64
	hash          hash.Hash
	closed        bool
}

type backupTransferManager struct {
	idleTimeout   time.Duration
	maxConcurrent int

	mu       sync.Mutex
	pulls    map[string]*hubPullSession
	restores map[string]*hubRestoreSession
}

func newBackupTransferManager() *backupTransferManager {
	return &backupTransferManager{
		idleTimeout:   defaultBackupTransferTTL,
		maxConcurrent: maxConcurrentTransfers,
		pulls:         make(map[string]*hubPullSession),
		restores:      make(map[string]*hubRestoreSession),
	}
}

func (m *backupTransferManager) StartPull(rootCtx context.Context, eng *backup.Engine, req protocol.BackupHubPullStartPayload) (protocol.BackupHubPullStartResult, error) {
	transferID := strings.TrimSpace(req.TransferID)
	if transferID == "" {
		return protocol.BackupHubPullStartResult{}, errors.New("transfer_id is required")
	}
	if eng == nil {
		return protocol.BackupHubPullStartResult{}, errors.New("backup engine is nil")
	}

	m.evictIdle()

	m.mu.Lock()
	if _, exists := m.pulls[transferID]; exists {
		m.mu.Unlock()
		return protocol.BackupHubPullStartResult{}, fmt.Errorf("pull transfer %q already exists", transferID)
	}
	if len(m.pulls) >= m.maxConcurrent {
		m.mu.Unlock()
		return protocol.BackupHubPullStartResult{}, fmt.Errorf("too many concurrent hub backup pulls (max %d)", m.maxConcurrent)
	}

	pr, pw := io.Pipe()
	pullCtx, cancel := context.WithCancel(rootCtx)
	sess := &hubPullSession{
		transferID:   transferID,
		lastActivity: time.Now(),
		pr:           pr,
		pw:           pw,
		cancel:       cancel,
		doneCh:       make(chan pullOutcome, 1),
		hash:         sha256.New(),
	}
	m.pulls[transferID] = sess
	m.mu.Unlock()

	logging.SafeGo(slog.Default(), "agent-hub-backup-pull-"+transferID, func() {
		mw := io.MultiWriter(pw, sess.hash)
		sum, err := eng.StreamStackArchive(pullCtx, req, mw)
		if err != nil {
			_ = pw.CloseWithError(err)
		} else {
			_ = pw.Close()
		}
		sess.doneCh <- pullOutcome{summary: sum, err: err}
	})

	return protocol.BackupHubPullStartResult{
		TransferID: transferID,
		Started:    true,
	}, nil
}

func (m *backupTransferManager) ReadPullChunk(ctx context.Context, req protocol.BackupHubPullChunkPayload) (protocol.BackupHubPullChunkResult, error) {
	transferID := strings.TrimSpace(req.TransferID)
	if transferID == "" {
		return protocol.BackupHubPullChunkResult{}, errors.New("transfer_id is required")
	}

	m.mu.Lock()
	sess := m.pulls[transferID]
	m.mu.Unlock()
	if sess == nil {
		return protocol.BackupHubPullChunkResult{}, fmt.Errorf("pull transfer %q not found", transferID)
	}

	maxBytes := req.MaxBytes
	if maxBytes <= 0 {
		maxBytes = defaultHubPullChunkBytes
	}
	if maxBytes > maxHubPullChunkBytes {
		maxBytes = maxHubPullChunkBytes
	}

	buf := make([]byte, maxBytes)
	n, readErr := readAtMost(sess.pr, buf)

	sess.mu.Lock()
	sess.lastActivity = time.Now()
	seq := sess.nextSeq
	sess.nextSeq++
	sess.bytesTotal += int64(n)
	bytesTotal := sess.bytesTotal
	sess.mu.Unlock()

	var encoded string
	if n > 0 {
		encoded = base64.StdEncoding.EncodeToString(buf[:n])
	}

	if readErr == nil {
		return protocol.BackupHubPullChunkResult{
			TransferID: transferID,
			Seq:        seq,
			DataBase64: encoded,
			EOF:        false,
		}, nil
	}

	m.mu.Lock()
	delete(m.pulls, transferID)
	m.mu.Unlock()
	sess.cancel()
	_ = sess.pr.Close()

	if !errors.Is(readErr, io.EOF) {
		return protocol.BackupHubPullChunkResult{}, readErr
	}

	var outcome pullOutcome
	select {
	case outcome = <-sess.doneCh:
	case <-ctx.Done():
		return protocol.BackupHubPullChunkResult{}, ctx.Err()
	}
	if outcome.err != nil {
		return protocol.BackupHubPullChunkResult{}, outcome.err
	}

	return protocol.BackupHubPullChunkResult{
		TransferID: transferID,
		Seq:        seq,
		DataBase64: encoded,
		EOF:        true,
		SHA256:     hex.EncodeToString(sess.hash.Sum(nil)),
		BytesTotal: bytesTotal,
		FilesCount: outcome.summary.FilesCount,
		Paths:      outcome.summary.Paths,
		Volumes:    outcome.summary.Volumes,
		Warnings:   outcome.summary.Warnings,
	}, nil
}

func (m *backupTransferManager) AbortPull(req protocol.BackupHubPullAbortPayload) (map[string]any, error) {
	transferID := strings.TrimSpace(req.TransferID)
	if transferID == "" {
		return map[string]any{"aborted": false}, nil
	}
	m.mu.Lock()
	sess := m.pulls[transferID]
	delete(m.pulls, transferID)
	m.mu.Unlock()
	if sess != nil {
		sess.cancel()
		_ = sess.pr.Close()
		_ = sess.pw.Close()
	}
	return map[string]any{"aborted": sess != nil}, nil
}

func (m *backupTransferManager) StartRestore(rootCtx context.Context, eng *backup.Engine, req protocol.BackupHubRestoreStartPayload) (map[string]any, error) {
	transferID := strings.TrimSpace(req.TransferID)
	if transferID == "" {
		return nil, errors.New("transfer_id is required")
	}
	mode := strings.ToLower(strings.TrimSpace(req.Mode))
	if mode == "" {
		mode = "folder"
	}
	if mode != "folder" && mode != "container" {
		return nil, fmt.Errorf("unsupported restore mode %q", req.Mode)
	}

	extractPath := strings.TrimSpace(req.TargetPath)
	var stagingDir string
	if mode == "container" {
		if strings.TrimSpace(req.StackName) == "" {
			return nil, errors.New("stack_name is required for container restore")
		}
		if eng == nil {
			return nil, errors.New("backup engine is nil")
		}
		tmpDir, err := os.MkdirTemp("", "pierward-hub-restore-*")
		if err != nil {
			return nil, fmt.Errorf("create restore staging dir: %w", err)
		}
		stagingDir = tmpDir
		extractPath = tmpDir
	} else if extractPath == "" {
		return nil, errors.New("target_path is required")
	}

	m.evictIdle()

	m.mu.Lock()
	if _, exists := m.restores[transferID]; exists {
		m.mu.Unlock()
		if stagingDir != "" {
			_ = os.RemoveAll(stagingDir)
		}
		return nil, fmt.Errorf("restore transfer %q already exists", transferID)
	}
	if len(m.restores) >= m.maxConcurrent {
		m.mu.Unlock()
		if stagingDir != "" {
			_ = os.RemoveAll(stagingDir)
		}
		return nil, fmt.Errorf("too many concurrent hub backup restores (max %d)", m.maxConcurrent)
	}

	pr, pw := io.Pipe()
	restoreCtx, cancel := context.WithCancel(rootCtx)
	now := time.Now()
	sess := &hubRestoreSession{
		transferID:     transferID,
		snapshotID:     req.SnapshotID,
		targetPath:     extractPath,
		mode:           mode,
		stackName:      strings.TrimSpace(req.StackName),
		composeYAML:    req.ComposeYAML,
		envContent:     req.EnvContent,
		hooks:          append([]protocol.BackupHookSpec(nil), req.Hooks...),
		archivePaths:   append([]string(nil), req.ArchivePaths...),
		archiveVolumes: append([]string(nil), req.ArchiveVolumes...),
		stagingDir:     stagingDir,
		eng:            eng,
		startedAt:      now,
		lastActivity:   now,
		pr:             pr,
		pw:             pw,
		cancel:         cancel,
		doneCh:         make(chan error, 1),
		hash:           sha256.New(),
	}
	m.restores[transferID] = sess
	m.mu.Unlock()

	logging.SafeGo(slog.Default(), "agent-hub-backup-restore-"+transferID, func() {
		defer pr.Close()
		err := backup.ExtractStackArchive(restoreCtx, pr, extractPath)
		if err != nil {
			_ = pr.CloseWithError(err)
		}
		sess.doneCh <- err
	})

	return map[string]any{"transfer_id": transferID, "started": true}, nil
}

func (m *backupTransferManager) WriteRestoreChunk(req protocol.BackupHubRestoreChunkPayload) (map[string]any, error) {
	transferID := strings.TrimSpace(req.TransferID)
	if transferID == "" {
		return nil, errors.New("transfer_id is required")
	}

	m.mu.Lock()
	sess := m.restores[transferID]
	m.mu.Unlock()
	if sess == nil {
		return nil, fmt.Errorf("restore transfer %q not found", transferID)
	}

	raw, err := base64.StdEncoding.DecodeString(req.DataBase64)
	if err != nil {
		return nil, fmt.Errorf("decode chunk: %w", err)
	}

	sess.mu.Lock()
	if sess.closed {
		sess.mu.Unlock()
		return nil, errors.New("restore transfer already closed")
	}
	if req.Seq != sess.nextSeq {
		expected := sess.nextSeq
		sess.mu.Unlock()
		return nil, fmt.Errorf("unexpected chunk seq %d (expected %d)", req.Seq, expected)
	}
	sess.nextSeq++
	sess.lastActivity = time.Now()
	sess.mu.Unlock()

	if len(raw) > 0 {
		if _, wErr := sess.pw.Write(raw); wErr != nil {
			return nil, fmt.Errorf("write restore pipe: %w", wErr)
		}
		_, _ = sess.hash.Write(raw)
		sess.mu.Lock()
		sess.bytesReceived += int64(len(raw))
		sess.mu.Unlock()
	}

	return map[string]any{"seq": req.Seq, "accepted": true}, nil
}

func (m *backupTransferManager) FinishRestore(ctx context.Context, req protocol.BackupHubRestoreFinishPayload, onProgress backup.RestoreProgressFunc) (protocol.BackupRestoreResult, error) {
	transferID := strings.TrimSpace(req.TransferID)
	if transferID == "" {
		return protocol.BackupRestoreResult{}, errors.New("transfer_id is required")
	}

	m.mu.Lock()
	sess := m.restores[transferID]
	delete(m.restores, transferID)
	m.mu.Unlock()
	if sess == nil {
		return protocol.BackupRestoreResult{}, fmt.Errorf("restore transfer %q not found", transferID)
	}
	if sess.stagingDir != "" {
		defer os.RemoveAll(sess.stagingDir)
	}

	sess.mu.Lock()
	alreadyClosed := sess.closed
	sess.closed = true
	bytesReceived := sess.bytesReceived
	sess.mu.Unlock()

	if !alreadyClosed {
		_ = sess.pw.Close()
	}

	if req.TotalBytes > 0 && bytesReceived != req.TotalBytes {
		sess.cancel()
		return protocol.BackupRestoreResult{}, fmt.Errorf("restore size mismatch: received %d, expected %d", bytesReceived, req.TotalBytes)
	}
	actualSHA := hex.EncodeToString(sess.hash.Sum(nil))
	if exp := strings.ToLower(strings.TrimSpace(req.ExpectedSHA256)); exp != "" && actualSHA != exp {
		sess.cancel()
		return protocol.BackupRestoreResult{}, fmt.Errorf("restore sha256 mismatch: got %s, expected %s", actualSHA, exp)
	}

	var extractErr error
	select {
	case extractErr = <-sess.doneCh:
	case <-ctx.Done():
		sess.cancel()
		return protocol.BackupRestoreResult{}, ctx.Err()
	}
	if extractErr != nil {
		return protocol.BackupRestoreResult{}, extractErr
	}

	if sess.mode == "container" {
		res, err := sess.eng.RestoreHubArchiveToStack(
			ctx,
			sess.stagingDir,
			sess.stackName,
			sess.composeYAML,
			sess.envContent,
			sess.hooks,
			sess.archivePaths,
			sess.archiveVolumes,
			onProgress,
		)
		if err != nil {
			return res, err
		}
		res.SnapshotID = sess.snapshotID
		res.Output = fmt.Sprintf("Extracted %d bytes (sha256:%s) and restored stack %s", bytesReceived, actualSHA, sess.stackName)
		res.DurationMs = time.Since(sess.startedAt).Milliseconds()
		return res, nil
	}

	if sess.eng != nil && len(sess.hooks) > 0 {
		hctx := backup.HookExecContext{
			StackName:         sess.stackName,
			EnvContent:        sess.envContent,
			RestoreTargetPath: sess.targetPath,
		}
		if _, err := sess.eng.RunHooks(ctx, "pre_restore", hctx, sess.hooks); err != nil {
			return protocol.BackupRestoreResult{}, err
		}
		if _, err := sess.eng.RunHooks(ctx, "post_restore", hctx, sess.hooks); err != nil {
			return protocol.BackupRestoreResult{}, err
		}
	}

	return protocol.BackupRestoreResult{
		SnapshotID: sess.snapshotID,
		TargetPath: sess.targetPath,
		Mode:       "folder",
		Restored:   true,
		Output:     fmt.Sprintf("Extracted %d bytes (sha256:%s)", bytesReceived, actualSHA),
		DurationMs: time.Since(sess.startedAt).Milliseconds(),
	}, nil
}

func (m *backupTransferManager) AbortRestore(req protocol.BackupHubRestoreAbortPayload) (map[string]any, error) {
	transferID := strings.TrimSpace(req.TransferID)
	if transferID == "" {
		return map[string]any{"aborted": false}, nil
	}
	m.mu.Lock()
	sess := m.restores[transferID]
	delete(m.restores, transferID)
	m.mu.Unlock()
	if sess != nil {
		sess.cancel()
		_ = sess.pw.Close()
		_ = sess.pr.Close()
		if sess.stagingDir != "" {
			_ = os.RemoveAll(sess.stagingDir)
		}
	}
	return map[string]any{"aborted": sess != nil}, nil
}

func (m *backupTransferManager) evictIdle() {
	now := time.Now()
	m.mu.Lock()
	var expiredPulls []*hubPullSession
	for id, s := range m.pulls {
		s.mu.Lock()
		idle := now.Sub(s.lastActivity) > m.idleTimeout
		s.mu.Unlock()
		if idle {
			expiredPulls = append(expiredPulls, s)
			delete(m.pulls, id)
		}
	}
	var expiredRestores []*hubRestoreSession
	for id, s := range m.restores {
		s.mu.Lock()
		idle := now.Sub(s.lastActivity) > m.idleTimeout
		s.mu.Unlock()
		if idle {
			expiredRestores = append(expiredRestores, s)
			delete(m.restores, id)
		}
	}
	m.mu.Unlock()

	for _, s := range expiredPulls {
		s.cancel()
		_ = s.pr.Close()
		_ = s.pw.Close()
	}
	for _, s := range expiredRestores {
		s.cancel()
		_ = s.pw.Close()
		_ = s.pr.Close()
		if s.stagingDir != "" {
			_ = os.RemoveAll(s.stagingDir)
		}
	}
}

func readAtMost(r io.Reader, buf []byte) (int, error) {
	total := 0
	for total < len(buf) {
		n, err := r.Read(buf[total:])
		total += n
		if err != nil {
			return total, err
		}
	}
	return total, nil
}
