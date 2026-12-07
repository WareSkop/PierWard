package updater

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

const (
	ReadyMarkerFilename      = "agent-ready.json"
	SelfUpdateStatusFilename = "self-update-status.json"
)

// ReadyMarker is written by the running container Agent once agent.welcome succeeds.
type ReadyMarker struct {
	AgentVersion string `json:"agent_version"`
	ReadyAt      string `json:"ready_at"`
}

// SelfUpdateStatusRecord records the result of the most recent container self-update helper run.
type SelfUpdateStatusRecord struct {
	Status        string `json:"status"` // updated | rolled_back | failed
	TargetVersion string `json:"target_version,omitempty"`
	NewImage      string `json:"new_image,omitempty"`
	Message       string `json:"message,omitempty"`
	UpdatedAt     string `json:"updated_at"`
}

// WriteReadyMarker atomically records a readiness marker in dataDir so the Variante A helper can verify reconnect.
func WriteReadyMarker(dataDir, agentVersion string) error {
	if strings.TrimSpace(dataDir) == "" {
		return errors.New("dataDir is required")
	}
	if err := os.MkdirAll(dataDir, 0o750); err != nil {
		return err
	}
	payload, err := json.MarshalIndent(ReadyMarker{
		AgentVersion: agentVersion,
		ReadyAt:      time.Now().UTC().Format(time.RFC3339Nano),
	}, "", "  ")
	if err != nil {
		return err
	}
	target := filepath.Join(dataDir, ReadyMarkerFilename)
	tmp := target + ".tmp"
	if err := os.WriteFile(tmp, payload, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, target)
}

func writeSelfUpdateStatus(dataDir string, rec SelfUpdateStatusRecord) {
	if strings.TrimSpace(dataDir) == "" {
		return
	}
	_ = os.MkdirAll(dataDir, 0o750)
	if rec.UpdatedAt == "" {
		rec.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	}
	raw, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return
	}
	target := filepath.Join(dataDir, SelfUpdateStatusFilename)
	tmp := target + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err == nil {
		_ = os.Rename(tmp, target)
	}
}

// InspectedAgentContainer holds container settings preserved across Variante A container replacement.
type InspectedAgentContainer struct {
	ID            string            `json:"id"`
	Name          string            `json:"name"`
	Image         string            `json:"image"`
	Env           []string          `json:"env"`
	Binds         []string          `json:"binds"`
	NetworkMode   string            `json:"network_mode"`
	RestartPolicy string            `json:"restart_policy"`
	Labels        map[string]string `json:"labels"`
	User          string            `json:"user"`
	Running       bool              `json:"running"`
}

// ContainerOps abstracts runtime container lifecycle calls for the Variante A One-Shot-Helper.
type ContainerOps interface {
	InspectAgentContainer(ctx context.Context, target string) (InspectedAgentContainer, error)
	RenameContainer(ctx context.Context, idOrName, newName string) error
	StopContainer(ctx context.Context, idOrName string, timeoutSec int) error
	CreateAndStartReplacement(ctx context.Context, orig InspectedAgentContainer, newImage string) (string, error)
	StartContainer(ctx context.Context, idOrName string) error
	RemoveContainer(ctx context.Context, idOrName string, force bool) error
}

// CLIContainerOps drives docker or podman CLI inside the self-update-container helper.
type CLIContainerOps struct {
	Binary string // "docker" or "podman"
}

// DetectCLIContainerOps selects podman or docker CLI available in PATH.
func DetectCLIContainerOps() (*CLIContainerOps, error) {
	for _, bin := range []string{"docker", "podman"} {
		if _, err := exec.LookPath(bin); err == nil {
			return &CLIContainerOps{Binary: bin}, nil
		}
	}
	return nil, errors.New("neither docker nor podman CLI found in PATH")
}

func (c *CLIContainerOps) run(ctx context.Context, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, c.Binary, args...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return string(out), fmt.Errorf("%s %s: %w (%s)", c.Binary, strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return strings.TrimSpace(string(out)), nil
}

func (c *CLIContainerOps) InspectAgentContainer(ctx context.Context, target string) (InspectedAgentContainer, error) {
	out, err := c.run(ctx, "inspect", target)
	if err != nil {
		return InspectedAgentContainer{}, err
	}
	var rawList []struct {
		ID    string `json:"Id"`
		Name  string `json:"Name"`
		State struct {
			Running bool `json:"Running"`
		} `json:"State"`
		Config struct {
			Image  string            `json:"Image"`
			Env    []string          `json:"Env"`
			Labels map[string]string `json:"Labels"`
			User   string            `json:"User"`
		} `json:"Config"`
		HostConfig struct {
			Binds         []string `json:"Binds"`
			NetworkMode   string   `json:"NetworkMode"`
			RestartPolicy struct {
				Name string `json:"Name"`
			} `json:"RestartPolicy"`
		} `json:"HostConfig"`
	}
	if err := json.Unmarshal([]byte(out), &rawList); err != nil || len(rawList) == 0 {
		return InspectedAgentContainer{}, fmt.Errorf("decode inspect json: %v", err)
	}
	item := rawList[0]
	return InspectedAgentContainer{
		ID:            item.ID,
		Name:          strings.TrimPrefix(item.Name, "/"),
		Image:         item.Config.Image,
		Env:           item.Config.Env,
		Binds:         item.HostConfig.Binds,
		NetworkMode:   item.HostConfig.NetworkMode,
		RestartPolicy: item.HostConfig.RestartPolicy.Name,
		Labels:        item.Config.Labels,
		User:          item.Config.User,
		Running:       item.State.Running,
	}, nil
}

func (c *CLIContainerOps) RenameContainer(ctx context.Context, idOrName, newName string) error {
	_, err := c.run(ctx, "rename", idOrName, newName)
	return err
}

func (c *CLIContainerOps) StopContainer(ctx context.Context, idOrName string, timeoutSec int) error {
	if timeoutSec <= 0 {
		timeoutSec = 10
	}
	_, err := c.run(ctx, "stop", "-t", fmt.Sprintf("%d", timeoutSec), idOrName)
	return err
}

func (c *CLIContainerOps) CreateAndStartReplacement(ctx context.Context, orig InspectedAgentContainer, newImage string) (string, error) {
	args := []string{"run", "-d"}
	if orig.Name != "" {
		args = append(args, "--name", orig.Name)
	}
	if orig.NetworkMode != "" {
		args = append(args, "--network", orig.NetworkMode)
	}
	if orig.RestartPolicy != "" && orig.RestartPolicy != "no" {
		args = append(args, "--restart", orig.RestartPolicy)
	}
	if orig.User != "" {
		args = append(args, "--user", orig.User)
	}
	for _, b := range orig.Binds {
		args = append(args, "-v", b)
	}
	for _, e := range orig.Env {
		args = append(args, "-e", e)
	}
	for k, v := range orig.Labels {
		args = append(args, "--label", k+"="+v)
	}
	args = append(args, newImage)
	return c.run(ctx, args...)
}

func (c *CLIContainerOps) StartContainer(ctx context.Context, idOrName string) error {
	_, err := c.run(ctx, "start", idOrName)
	return err
}

func (c *CLIContainerOps) RemoveContainer(ctx context.Context, idOrName string, force bool) error {
	args := []string{"rm"}
	if force {
		args = append(args, "-f")
	}
	args = append(args, idOrName)
	_, err := c.run(ctx, args...)
	return err
}

// ContainerSelfUpdateOptions configures the Variante A ephemeral one-shot container replacement.
type ContainerSelfUpdateOptions struct {
	TargetContainer string
	NewImage        string
	TargetVersion   string
	DataDir         string
	Timeout         time.Duration
	PollInterval    time.Duration
	Logger          *slog.Logger
}

// ContainerSelfUpdateResult describes the outcome of RunContainerSelfUpdate.
type ContainerSelfUpdateResult struct {
	OldContainerID string `json:"old_container_id"`
	NewContainerID string `json:"new_container_id,omitempty"`
	Status         string `json:"status"` // updated | rolled_back
	Message        string `json:"message"`
}

// RunContainerSelfUpdate performs Variante A: rename/stop old container, start new image with same config,
// wait for agent-ready.json, and automatically roll back to <name>-rollback on failure or timeout.
func RunContainerSelfUpdate(ctx context.Context, ops ContainerOps, opts ContainerSelfUpdateOptions) (ContainerSelfUpdateResult, error) {
	if ops == nil {
		return ContainerSelfUpdateResult{}, errors.New("ContainerOps is required")
	}
	if strings.TrimSpace(opts.TargetContainer) == "" || strings.TrimSpace(opts.NewImage) == "" {
		return ContainerSelfUpdateResult{}, errors.New("TargetContainer and NewImage are required")
	}
	if opts.Timeout <= 0 {
		opts.Timeout = 60 * time.Second
	}
	if opts.PollInterval <= 0 {
		opts.PollInterval = 500 * time.Millisecond
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}

	orig, err := ops.InspectAgentContainer(ctx, opts.TargetContainer)
	if err != nil {
		return ContainerSelfUpdateResult{}, fmt.Errorf("inspect target container: %w", err)
	}
	if orig.Name == "" {
		orig.Name = "pierward-agent"
	}

	rollbackName := orig.Name + "-rollback"
	_ = ops.RemoveContainer(ctx, rollbackName, true)

	startedAt := time.Now().UTC()
	if err := ops.RenameContainer(ctx, orig.ID, rollbackName); err != nil {
		return ContainerSelfUpdateResult{}, fmt.Errorf("rename old container to rollback: %w", err)
	}
	if err := ops.StopContainer(ctx, rollbackName, 15); err != nil {
		_ = ops.RenameContainer(ctx, rollbackName, orig.Name)
		return ContainerSelfUpdateResult{}, fmt.Errorf("stop old container: %w", err)
	}

	rollbackFn := func(newID, cause string) (ContainerSelfUpdateResult, error) {
		logger.Warn("container self-update failed, rolling back", "cause", cause, "rollback", rollbackName)
		if newID != "" {
			_ = ops.StopContainer(context.Background(), newID, 5)
			_ = ops.RemoveContainer(context.Background(), newID, true)
		}
		_ = ops.RenameContainer(context.Background(), rollbackName, orig.Name)
		_ = ops.StartContainer(context.Background(), orig.Name)
		writeSelfUpdateStatus(opts.DataDir, SelfUpdateStatusRecord{
			Status:        "rolled_back",
			TargetVersion: opts.TargetVersion,
			NewImage:      opts.NewImage,
			Message:       cause,
		})
		return ContainerSelfUpdateResult{
			OldContainerID: orig.ID,
			NewContainerID: newID,
			Status:         "rolled_back",
			Message:        cause,
		}, errors.New(cause)
	}

	newID, err := ops.CreateAndStartReplacement(ctx, orig, opts.NewImage)
	if err != nil {
		return rollbackFn("", fmt.Sprintf("start replacement container failed: %v", err))
	}

	deadline := time.Now().Add(opts.Timeout)
	readyPath := ""
	if strings.TrimSpace(opts.DataDir) != "" {
		readyPath = filepath.Join(opts.DataDir, ReadyMarkerFilename)
	}

	for {
		if time.Now().After(deadline) {
			return rollbackFn(newID, fmt.Sprintf("new container did not report ready within %s", opts.Timeout))
		}
		if ctx.Err() != nil {
			return rollbackFn(newID, fmt.Sprintf("self-update canceled: %v", ctx.Err()))
		}

		insp, iErr := ops.InspectAgentContainer(ctx, newID)
		if iErr == nil && insp.Running {
			if readyPath == "" {
				break
			}
			if markerReadyAfter(readyPath, startedAt.Add(-1*time.Second)) {
				break
			}
		}

		select {
		case <-ctx.Done():
			return rollbackFn(newID, fmt.Sprintf("self-update canceled: %v", ctx.Err()))
		case <-time.After(opts.PollInterval):
		}
	}

	_ = ops.RemoveContainer(context.Background(), rollbackName, true)
	msg := fmt.Sprintf("replaced container %s with image %s", orig.Name, opts.NewImage)
	writeSelfUpdateStatus(opts.DataDir, SelfUpdateStatusRecord{
		Status:        "updated",
		TargetVersion: opts.TargetVersion,
		NewImage:      opts.NewImage,
		Message:       msg,
	})
	return ContainerSelfUpdateResult{
		OldContainerID: orig.ID,
		NewContainerID: newID,
		Status:         "updated",
		Message:        msg,
	}, nil
}

func markerReadyAfter(path string, threshold time.Time) bool {
	raw, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	var m ReadyMarker
	if err := json.Unmarshal(raw, &m); err != nil {
		return false
	}
	ts, err := time.Parse(time.RFC3339Nano, m.ReadyAt)
	if err != nil {
		ts, err = time.Parse(time.RFC3339, m.ReadyAt)
		if err != nil {
			return false
		}
	}
	return !ts.UTC().Before(threshold)
}

// ApplyBinarySelfUpdate downloads a static binary, validates SHA256, backs up current binary as .prev, and atomically replaces exePath.
func ApplyBinarySelfUpdate(ctx context.Context, exePath, downloadURL, expectedSHA256 string) error {
	return ApplyBinarySelfUpdateWithHeaders(ctx, exePath, downloadURL, expectedSHA256, nil)
}

// ApplyBinarySelfUpdateWithHeaders downloads a static binary with optional HTTP headers, validates SHA256, and atomically replaces exePath.
func ApplyBinarySelfUpdateWithHeaders(ctx context.Context, exePath, downloadURL, expectedSHA256 string, headers http.Header) error {
	if strings.TrimSpace(exePath) == "" || strings.TrimSpace(downloadURL) == "" {
		return errors.New("exePath and downloadURL are required")
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, downloadURL, nil)
	if err != nil {
		return err
	}
	for k, vals := range headers {
		for _, v := range vals {
			req.Header.Add(k, v)
		}
	}
	client := &http.Client{Timeout: 5 * time.Minute}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("download binary update: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("download returned HTTP %d", resp.StatusCode)
	}

	return applyBinaryFromReader(exePath, resp.Body, expectedSHA256)
}

// ApplyBinarySelfUpdateFromFile verifies a local staged binary file and atomically replaces exePath.
func ApplyBinarySelfUpdateFromFile(exePath, sourceFile, expectedSHA256 string) error {
	if strings.TrimSpace(exePath) == "" || strings.TrimSpace(sourceFile) == "" {
		return errors.New("exePath and sourceFile are required")
	}
	f, err := os.Open(sourceFile)
	if err != nil {
		return fmt.Errorf("open cached binary: %w", err)
	}
	defer func() { _ = f.Close() }()
	return applyBinaryFromReader(exePath, f, expectedSHA256)
}

func applyBinaryFromReader(exePath string, r io.Reader, expectedSHA256 string) error {
	tmpPath := exePath + ".new"
	outFile, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		if errors.Is(err, os.ErrPermission) {
			return fmt.Errorf("create staged binary %s: %w (the binary directory %s must be writable by the service user for binary self-update)", tmpPath, err, filepath.Dir(exePath))
		}
		return fmt.Errorf("create staged binary: %w", err)
	}

	hasher := sha256.New()
	if _, err := io.Copy(io.MultiWriter(outFile, hasher), r); err != nil {
		_ = outFile.Close()
		_ = os.Remove(tmpPath)
		return fmt.Errorf("stream binary download: %w", err)
	}
	if err := outFile.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}

	actualSum := hex.EncodeToString(hasher.Sum(nil))
	if want := strings.TrimSpace(expectedSHA256); want != "" && !strings.EqualFold(actualSum, want) {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("sha256 mismatch: got %s want %s", actualSum, want)
	}

	prevPath := exePath + ".prev"
	if err := os.Remove(prevPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		// On Windows a previous .prev file may still be locked if a restart happened rapidly.
		prevPath = fmt.Sprintf("%s.prev.%d", exePath, time.Now().UnixNano())
	}
	if _, err := os.Stat(exePath); err == nil {
		if err := os.Rename(exePath, prevPath); err != nil {
			_ = os.Remove(tmpPath)
			if errors.Is(err, os.ErrPermission) {
				return fmt.Errorf("backup running binary to .prev: %w (directory %s must be writable by the service user)", err, filepath.Dir(exePath))
			}
			return fmt.Errorf("backup running binary to .prev: %w", err)
		}
	}
	if err := os.Rename(tmpPath, exePath); err != nil {
		_ = os.Rename(prevPath, exePath)
		_ = os.Remove(tmpPath)
		return fmt.Errorf("activate new binary: %w", err)
	}
	return nil
}

// CleanupOldBinary removes leftover .prev backup binaries after startup (especially on Windows).
func CleanupOldBinary(exePath string) {
	if strings.TrimSpace(exePath) == "" {
		var err error
		exePath, err = os.Executable()
		if err != nil || exePath == "" {
			return
		}
	}
	_ = os.Remove(exePath + ".prev")
	if matches, err := filepath.Glob(exePath + ".prev.*"); err == nil {
		for _, m := range matches {
			_ = os.Remove(m)
		}
	}
}

// ResolveUpdateURL resolves relative update asset paths against an HTTP or WebSocket base URL.
func ResolveUpdateURL(baseWSOrHTTPURL, targetURL string) string {
	target := strings.TrimSpace(targetURL)
	if target == "" {
		return ""
	}
	lower := strings.ToLower(target)
	if strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") {
		return target
	}
	if !strings.HasPrefix(target, "/") {
		return target
	}
	base := strings.TrimSpace(baseWSOrHTTPURL)
	if base == "" {
		return target
	}
	u, err := url.Parse(base)
	if err != nil || u.Host == "" {
		return target
	}
	scheme := strings.ToLower(u.Scheme)
	switch scheme {
	case "wss":
		scheme = "https"
	case "ws":
		scheme = "http"
	case "":
		scheme = "https"
	}
	return fmt.Sprintf("%s://%s%s", scheme, u.Host, target)
}

// RollbackBinarySelfUpdate restores <exePath>.prev back onto <exePath>.
func RollbackBinarySelfUpdate(exePath string) error {
	prevPath := exePath + ".prev"
	if _, err := os.Stat(prevPath); err != nil {
		return fmt.Errorf("rollback backup %s not found: %w", prevPath, err)
	}
	return os.Rename(prevPath, exePath)
}
