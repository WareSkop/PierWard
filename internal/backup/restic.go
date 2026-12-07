package backup

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"

	"pierward/internal/protocol"
)

var (
	ErrRepoLocked        = errors.New("BACKUP_REPO_LOCKED")
	ErrInvalidSnapshotID = errors.New("invalid snapshot id")
	snapshotIDRe         = regexp.MustCompile(`^([0-9a-fA-F]{6,64}|latest)$`)
	subsetRe             = regexp.MustCompile(`^(\d+%|\d+/\d+|\d+[kKmMgGtT]?)$`)
)

// ResticRunner executes restic CLI commands safely without shell interpolation or CLI password leaks.
type ResticRunner struct {
	Binary        string
	MountInfoPath string
	Timeout       time.Duration
}

// NewResticRunner creates a ResticRunner with safe defaults.
func NewResticRunner(binary string) *ResticRunner {
	if strings.TrimSpace(binary) == "" {
		binary = "restic"
	}
	return &ResticRunner{
		Binary:        binary,
		MountInfoPath: defaultMountInfoPath,
		Timeout:       30 * time.Minute,
	}
}

// BackupSummary represents parsed restic --json backup output.
type BackupSummary struct {
	SnapshotID string
	BytesAdded int64
	FilesNew   int64
	RawOutput  string
}

// Version returns the installed restic version string if available.
func (r *ResticRunner) Version(ctx context.Context) (string, error) {
	runCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(runCtx, r.Binary, "version")
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("restic version: %w", err)
	}
	return strings.TrimSpace(string(out)), nil
}

// EnsureRepo checks repository accessibility and runs `restic init` if the repository is uninitialized.
func (r *ResticRunner) EnsureRepo(ctx context.Context, target protocol.BackupTargetConfig) (initialized bool, err error) {
	if err := validateTargetConfig(target); err != nil {
		return false, err
	}
	if _, _, err := r.run(ctx, target, nil, "cat", "config"); err == nil {
		return true, nil
	} else if isLockError(err.Error()) {
		return true, fmt.Errorf("%w: %v", ErrRepoLocked, err)
	}

	if _, _, err := r.run(ctx, target, nil, "init"); err != nil {
		if isLockError(err.Error()) {
			return false, fmt.Errorf("%w: %v", ErrRepoLocked, err)
		}
		return false, fmt.Errorf("restic init: %w", err)
	}
	return true, nil
}

// TestTarget verifies mountpoint/marker (if applicable), restic availability, and repository initialization.
func (r *ResticRunner) TestTarget(ctx context.Context, target protocol.BackupTargetConfig) (protocol.BackupTestResult, error) {
	res := protocol.BackupTestResult{}
	if err := CheckMountpoint(target, r.MountInfoPath); err != nil {
		res.Message = err.Error()
		return res, err
	}
	res.MountVerified = true

	ver, err := r.Version(ctx)
	if err != nil {
		res.Message = err.Error()
		return res, err
	}
	res.ResticVersion = ver

	initOK, err := r.EnsureRepo(ctx, target)
	if err != nil {
		res.Message = err.Error()
		return res, err
	}
	res.RepoInitialized = initOK
	res.OK = true
	res.Message = "Backup target verified and repository ready"
	return res, nil
}

// BackupPaths runs `restic backup --json` over the provided local paths.
func (r *ResticRunner) BackupPaths(ctx context.Context, target protocol.BackupTargetConfig, paths, excludes, tags []string) (BackupSummary, error) {
	if len(paths) == 0 {
		return BackupSummary{}, errors.New("no backup paths provided")
	}
	args := []string{"backup", "--json"}
	for _, ex := range excludes {
		if strings.TrimSpace(ex) != "" {
			args = append(args, "--exclude", ex)
		}
	}
	for _, tg := range tags {
		if strings.TrimSpace(tg) != "" {
			args = append(args, "--tag", tg)
		}
	}
	args = append(args, paths...)

	stdout, stderr, err := r.run(ctx, target, nil, args...)
	combined := strings.TrimSpace(stdout + "\n" + stderr)
	if err != nil {
		if isLockError(combined) {
			return BackupSummary{RawOutput: combined}, fmt.Errorf("%w: %s", ErrRepoLocked, combined)
		}
		return BackupSummary{RawOutput: combined}, fmt.Errorf("restic backup: %w", err)
	}
	return parseResticSummary(stdout, combined), nil
}

// BackupStdin streams uncompressed data from stdin directly into restic without temp disk staging.
func (r *ResticRunner) BackupStdin(ctx context.Context, target protocol.BackupTargetConfig, stdin io.Reader, stdinFilename string, tags []string) (BackupSummary, error) {
	if strings.TrimSpace(stdinFilename) == "" {
		return BackupSummary{}, errors.New("stdin_filename is required")
	}
	args := []string{"backup", "--json", "--stdin", "--stdin-filename", stdinFilename}
	for _, tg := range tags {
		if strings.TrimSpace(tg) != "" {
			args = append(args, "--tag", tg)
		}
	}
	stdout, stderr, err := r.run(ctx, target, stdin, args...)
	combined := strings.TrimSpace(stdout + "\n" + stderr)
	if err != nil {
		if isLockError(combined) {
			return BackupSummary{RawOutput: combined}, fmt.Errorf("%w: %s", ErrRepoLocked, combined)
		}
		return BackupSummary{RawOutput: combined}, fmt.Errorf("restic backup --stdin: %w", err)
	}
	return parseResticSummary(stdout, combined), nil
}

// ListSnapshots queries restic snapshots, optionally filtered by stack tag.
func (r *ResticRunner) ListSnapshots(ctx context.Context, target protocol.BackupTargetConfig, stackName string) ([]protocol.BackupSnapshotInfo, error) {
	if err := CheckMountpoint(target, r.MountInfoPath); err != nil {
		return nil, err
	}
	if err := validateTargetConfig(target); err != nil {
		return nil, err
	}
	args := []string{"snapshots", "--json"}
	if strings.TrimSpace(stackName) != "" {
		args = append(args, "--tag", "stack:"+strings.TrimSpace(stackName))
	}
	stdout, _, err := r.run(ctx, target, nil, args...)
	if err != nil {
		return nil, fmt.Errorf("restic snapshots: %w", err)
	}
	var raw []protocol.BackupSnapshotInfo
	if strings.TrimSpace(stdout) == "" {
		return []protocol.BackupSnapshotInfo{}, nil
	}
	if err := json.Unmarshal([]byte(stdout), &raw); err != nil {
		return nil, fmt.Errorf("parse restic snapshots json: %w", err)
	}
	return raw, nil
}

// Restore restores snapshotID into targetPath (supporting optional includePaths).
func (r *ResticRunner) Restore(ctx context.Context, target protocol.BackupTargetConfig, snapshotID, targetPath string, includePaths []string) (string, error) {
	if err := CheckMountpoint(target, r.MountInfoPath); err != nil {
		return "", err
	}
	if err := validateTargetConfig(target); err != nil {
		return "", err
	}
	snapshotID = strings.TrimSpace(snapshotID)
	if !snapshotIDRe.MatchString(snapshotID) {
		return "", fmt.Errorf("%w: %q", ErrInvalidSnapshotID, snapshotID)
	}
	targetPath = strings.TrimSpace(targetPath)
	if targetPath == "" || strings.ContainsAny(targetPath, "\r\n\x00") {
		return "", errors.New("invalid restore target_path")
	}
	if err := os.MkdirAll(targetPath, 0o755); err != nil {
		return "", fmt.Errorf("create restore target dir: %w", err)
	}

	args := []string{"restore", snapshotID, "--target", targetPath}
	for _, inc := range includePaths {
		if strings.TrimSpace(inc) != "" {
			args = append(args, "--include", strings.TrimSpace(inc))
		}
	}
	stdout, stderr, err := r.run(ctx, target, nil, args...)
	out := strings.TrimSpace(stdout + "\n" + stderr)
	if err != nil {
		if isLockError(out) {
			return out, fmt.Errorf("%w: %s", ErrRepoLocked, out)
		}
		return out, fmt.Errorf("restic restore: %w", err)
	}
	return out, nil
}

// ForgetPrune enforces GFS retention rules (and optional --prune) for a stack.
func (r *ResticRunner) ForgetPrune(ctx context.Context, target protocol.BackupTargetConfig, stackName string, ret protocol.BackupRetentionPolicy) (string, error) {
	if err := CheckMountpoint(target, r.MountInfoPath); err != nil {
		return "", err
	}
	if err := validateTargetConfig(target); err != nil {
		return "", err
	}
	args := []string{"forget"}
	if strings.TrimSpace(stackName) != "" {
		args = append(args, "--tag", "stack:"+strings.TrimSpace(stackName))
	}
	if ret.KeepDaily > 0 {
		args = append(args, "--keep-daily", strconv.Itoa(ret.KeepDaily))
	}
	if ret.KeepWeekly > 0 {
		args = append(args, "--keep-weekly", strconv.Itoa(ret.KeepWeekly))
	}
	if ret.KeepMonthly > 0 {
		args = append(args, "--keep-monthly", strconv.Itoa(ret.KeepMonthly))
	}
	if ret.KeepDaily == 0 && ret.KeepWeekly == 0 && ret.KeepMonthly == 0 {
		args = append(args, "--keep-daily", "7")
	}
	if ret.Prune {
		args = append(args, "--prune")
	}
	stdout, stderr, err := r.run(ctx, target, nil, args...)
	out := strings.TrimSpace(stdout + "\n" + stderr)
	if err != nil {
		return out, fmt.Errorf("restic forget: %w", err)
	}
	return out, nil
}

// Check verifies repository integrity (with optional --read-data-subset).
func (r *ResticRunner) Check(ctx context.Context, target protocol.BackupTargetConfig, readDataSubset string) (string, error) {
	if err := CheckMountpoint(target, r.MountInfoPath); err != nil {
		return "", err
	}
	if err := validateTargetConfig(target); err != nil {
		return "", err
	}
	args := []string{"check"}
	if sub := strings.TrimSpace(readDataSubset); sub != "" {
		if !subsetRe.MatchString(sub) {
			return "", fmt.Errorf("invalid read_data_subset %q", sub)
		}
		args = append(args, "--read-data-subset="+sub)
	}
	stdout, stderr, err := r.run(ctx, target, nil, args...)
	out := strings.TrimSpace(stdout + "\n" + stderr)
	if err != nil {
		return out, fmt.Errorf("restic check: %w", err)
	}
	return out, nil
}

// Unlock removes stale locks from a repository (explicit admin action only).
func (r *ResticRunner) Unlock(ctx context.Context, target protocol.BackupTargetConfig) (string, error) {
	if err := CheckMountpoint(target, r.MountInfoPath); err != nil {
		return "", err
	}
	if err := validateTargetConfig(target); err != nil {
		return "", err
	}
	stdout, stderr, err := r.run(ctx, target, nil, "unlock")
	out := strings.TrimSpace(stdout + "\n" + stderr)
	if err != nil {
		return out, fmt.Errorf("restic unlock: %w", err)
	}
	return out, nil
}

func validateTargetConfig(target protocol.BackupTargetConfig) error {
	if strings.TrimSpace(target.URI) == "" {
		return errors.New("backup target uri is empty")
	}
	if strings.ContainsAny(target.URI, "\r\n\x00") {
		return errors.New("backup target uri contains invalid characters")
	}
	if strings.TrimSpace(target.ResticPassword) == "" {
		return errors.New("restic_password is required")
	}
	return nil
}

func buildRepoURI(target protocol.BackupTargetConfig) string {
	uri := strings.TrimSpace(target.URI)
	if target.Type == "rest" && (target.RESTUsername != "" || target.RESTPassword != "") {
		raw := strings.TrimPrefix(uri, "rest:")
		if u, err := url.Parse(raw); err == nil && u.User == nil {
			u.User = url.UserPassword(target.RESTUsername, target.RESTPassword)
			return "rest:" + u.String()
		}
	}
	return uri
}

func (r *ResticRunner) run(ctx context.Context, target protocol.BackupTargetConfig, stdin io.Reader, args ...string) (string, string, error) {
	timeout := r.Timeout
	if timeout <= 0 {
		timeout = 30 * time.Minute
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	fullArgs := make([]string, 0, len(args)+2)
	if target.Type == "sftp" && strings.TrimSpace(target.SFTPKey) != "" {
		tmpKey, err := os.CreateTemp("", "pierward-sftp-*")
		if err != nil {
			return "", "", fmt.Errorf("create temp sftp key: %w", err)
		}
		keyPath := tmpKey.Name()
		defer os.Remove(keyPath)
		_ = tmpKey.Chmod(0o600)
		_, _ = tmpKey.WriteString(strings.TrimRight(target.SFTPKey, "\r\n") + "\n")
		_ = tmpKey.Close()
		fullArgs = append(fullArgs, "-o", fmt.Sprintf("sftp.command=ssh -i %s -o IdentitiesOnly=yes -o StrictHostKeyChecking=accept-new", keyPath))
	}
	fullArgs = append(fullArgs, args...)

	cmd := exec.CommandContext(runCtx, r.Binary, fullArgs...)
	cmd.Env = append(os.Environ(),
		"RESTIC_REPOSITORY="+buildRepoURI(target),
		"RESTIC_PASSWORD="+target.ResticPassword,
	)
	if stdin != nil {
		cmd.Stdin = stdin
	}

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = strings.TrimSpace(stdout.String())
		}
		if msg == "" {
			msg = err.Error()
		}
		return stdout.String(), stderr.String(), fmt.Errorf("%s: %w", msg, err)
	}
	return stdout.String(), stderr.String(), nil
}

func parseResticSummary(stdout, combined string) BackupSummary {
	sum := BackupSummary{RawOutput: combined}
	for _, line := range strings.Split(stdout, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || !strings.HasPrefix(line, "{") {
			continue
		}
		var msg struct {
			MessageType string `json:"message_type"`
			SnapshotID  string `json:"snapshot_id"`
			DataAdded   int64  `json:"data_added"`
			FilesNew    int64  `json:"files_new"`
		}
		if err := json.Unmarshal([]byte(line), &msg); err == nil && msg.MessageType == "summary" {
			sum.SnapshotID = msg.SnapshotID
			sum.BytesAdded = msg.DataAdded
			sum.FilesNew = msg.FilesNew
		}
	}
	return sum
}

func isLockError(msg string) bool {
	lower := strings.ToLower(msg)
	return strings.Contains(lower, "repository is already locked") || strings.Contains(lower, "unable to create lock in backend")
}
