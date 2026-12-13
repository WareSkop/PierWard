package backup

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"pierward/internal/protocol"
	"pierward/internal/runtime"
)

const (
	defaultHookTimeoutSec = 300
	maxHookOutputBytes    = 64 * 1024
)

// HookExecContext provides runtime and stack metadata injected into backup/restore script hooks.
type HookExecContext struct {
	StackName         string
	StackDir          string
	Trigger           string
	AgentID           string
	EnvContent        string
	RestoreTargetPath string
	Containers        []runtime.ContainerInfo
	BackupFailed      bool
}

// RunHooks executes all hooks matching the given phase in order.
// For post_backup when hctx.BackupFailed is true, only hooks with RunOnError=true execute.
func (e *Engine) RunHooks(ctx context.Context, phase string, hctx HookExecContext, hooks []protocol.BackupHookSpec) ([]string, error) {
	if len(hooks) == 0 {
		return nil, nil
	}
	normPhase := strings.ToLower(strings.TrimSpace(phase))
	var selected []protocol.BackupHookSpec
	for _, h := range hooks {
		if !strings.EqualFold(strings.TrimSpace(h.Phase), normPhase) {
			continue
		}
		if normPhase == "post_backup" && hctx.BackupFailed && !h.RunOnError {
			continue
		}
		selected = append(selected, h)
	}
	if len(selected) == 0 {
		return nil, nil
	}

	runtimeName := e.detectRuntimeName(ctx)
	baseEnv := ParseEnvMap(hctx.EnvContent)
	stackDir := strings.TrimSpace(hctx.StackDir)
	if stackDir == "" && strings.TrimSpace(e.StacksDir) != "" && strings.TrimSpace(hctx.StackName) != "" {
		stackDir = filepath.Clean(filepath.Join(e.StacksDir, hctx.StackName))
	}

	var outputs []string
	for _, h := range selected {
		hookName := strings.TrimSpace(h.Name)
		if hookName == "" {
			hookName = normPhase
		}
		target := strings.ToLower(strings.TrimSpace(h.Target))
		if target == "" {
			target = "host"
		}
		if target != "host" && target != "container" {
			return outputs, fmt.Errorf("hook %q (%s): unsupported target %q", hookName, normPhase, h.Target)
		}

		matched, found := findHookContainer(hctx.Containers, h.Service)
		if target == "container" {
			if e.Adapter == nil {
				return outputs, fmt.Errorf("hook %q (%s): runtime adapter is unavailable for container execution", hookName, normPhase)
			}
			if strings.TrimSpace(h.Service) == "" {
				return outputs, fmt.Errorf("hook %q (%s): service/container name is required for container target", hookName, normPhase)
			}
			if !found {
				return outputs, fmt.Errorf("hook %q (%s): container for service %q not found", hookName, normPhase, h.Service)
			}
		}

		envSlice := buildHookEnvSlice(baseEnv, h.Params, hookName, normPhase, hctx, stackDir, runtimeName, h.Service, matched, found)
		shell := strings.TrimSpace(h.Shell)
		if shell == "" {
			shell = "/bin/sh"
		}
		timeoutSec := h.TimeoutSec
		if timeoutSec <= 0 {
			timeoutSec = defaultHookTimeoutSec
		}

		e.Logger.Info("running backup/restore script hook",
			"hook", hookName,
			"phase", normPhase,
			"target", target,
			"stack", hctx.StackName,
			"service", h.Service,
		)

		hookCtx, cancel := context.WithTimeout(ctx, time.Duration(timeoutSec)*time.Second)
		var out string
		var execErr error
		if target == "host" {
			out, execErr = runHostHook(hookCtx, shell, h.Script, stackDir, envSlice)
		} else {
			out, execErr = e.runContainerHook(hookCtx, matched.ID, shell, h.Script, envSlice)
		}
		cancel()

		trimmedOut := truncateHookOutput(out)
		if trimmedOut != "" {
			outputs = append(outputs, fmt.Sprintf("[hook:%s/%s] %s", normPhase, hookName, trimmedOut))
		}
		if execErr != nil {
			if trimmedOut != "" {
				return outputs, fmt.Errorf("hook %q (%s) failed: %w: %s", hookName, normPhase, execErr, trimmedOut)
			}
			return outputs, fmt.Errorf("hook %q (%s) failed: %w", hookName, normPhase, execErr)
		}
	}
	return outputs, nil
}

func (e *Engine) detectRuntimeName(ctx context.Context) string {
	if e.Adapter != nil {
		if info, err := e.Adapter.Info(ctx); err == nil && strings.TrimSpace(string(info.Kind)) != "" {
			return strings.ToLower(strings.TrimSpace(string(info.Kind)))
		}
	}
	return "docker"
}

func findHookContainer(containers []runtime.ContainerInfo, serviceOrName string) (runtime.ContainerInfo, bool) {
	needle := strings.TrimPrefix(strings.TrimSpace(serviceOrName), "/")
	if needle == "" {
		return runtime.ContainerInfo{}, false
	}
	for _, c := range containers {
		if strings.TrimSpace(c.Service) == needle {
			return c, true
		}
		if strings.TrimPrefix(strings.TrimSpace(c.Name), "/") == needle {
			return c, true
		}
	}
	return runtime.ContainerInfo{}, false
}

func buildHookEnvSlice(
	baseEnv map[string]string,
	params map[string]string,
	hookName, phase string,
	hctx HookExecContext,
	stackDir, runtimeName, service string,
	matched runtime.ContainerInfo,
	found bool,
) []string {
	merged := make(map[string]string, len(baseEnv)+len(params)+12)
	for k, v := range baseEnv {
		if strings.TrimSpace(k) != "" {
			merged[k] = v
		}
	}
	for k, v := range params {
		key := strings.TrimSpace(k)
		if key != "" {
			merged[key] = v
		}
	}

	svcName := strings.TrimSpace(service)
	containerName := ""
	containerID := ""
	if found {
		if svcName == "" {
			svcName = strings.TrimSpace(matched.Service)
		}
		containerName = strings.TrimPrefix(strings.TrimSpace(matched.Name), "/")
		containerID = strings.TrimSpace(matched.ID)
	}

	merged["PIERWARD_HOOK_PHASE"] = phase
	merged["PIERWARD_HOOK_NAME"] = hookName
	merged["PIERWARD_STACK_NAME"] = strings.TrimSpace(hctx.StackName)
	merged["PIERWARD_STACK_DIR"] = stackDir
	merged["PIERWARD_AGENT_ID"] = strings.TrimSpace(hctx.AgentID)
	merged["PIERWARD_TRIGGER"] = strings.TrimSpace(hctx.Trigger)
	merged["PIERWARD_RUNTIME"] = runtimeName
	merged["PIERWARD_SERVICE_NAME"] = svcName
	merged["PIERWARD_CONTAINER_NAME"] = containerName
	merged["PIERWARD_CONTAINER_ID"] = containerID
	if strings.TrimSpace(hctx.RestoreTargetPath) != "" {
		merged["PIERWARD_RESTORE_TARGET_PATH"] = strings.TrimSpace(hctx.RestoreTargetPath)
	}

	keys := make([]string, 0, len(merged))
	for k := range merged {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	out := make([]string, 0, len(keys))
	for _, k := range keys {
		out = append(out, k+"="+merged[k])
	}
	return out
}

func runHostHook(ctx context.Context, shell, script, stackDir string, envSlice []string) (string, error) {
	if strings.TrimSpace(script) == "" {
		return "", errors.New("script body is empty")
	}
	f, err := os.CreateTemp("", "pierward-hook-*.sh")
	if err != nil {
		return "", fmt.Errorf("create temp hook script: %w", err)
	}
	tmpPath := f.Name()
	defer os.Remove(tmpPath)

	if _, err := f.WriteString(script); err != nil {
		_ = f.Close()
		return "", fmt.Errorf("write temp hook script: %w", err)
	}
	if err := f.Chmod(0o700); err != nil {
		_ = f.Close()
		return "", fmt.Errorf("chmod temp hook script: %w", err)
	}
	if err := f.Close(); err != nil {
		return "", fmt.Errorf("close temp hook script: %w", err)
	}

	cmd := exec.CommandContext(ctx, shell, tmpPath)
	cmd.Env = append(os.Environ(), envSlice...)
	if stackDir != "" {
		if fi, statErr := os.Stat(stackDir); statErr == nil && fi.IsDir() {
			cmd.Dir = stackDir
		}
	}

	var buf bytes.Buffer
	cmd.Stdout = &buf
	cmd.Stderr = &buf
	err = cmd.Run()
	if err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return buf.String(), fmt.Errorf("script timed out: %w", err)
		}
		return buf.String(), err
	}
	return buf.String(), nil
}

func (e *Engine) runContainerHook(ctx context.Context, containerID, shell, script string, envSlice []string) (string, error) {
	if strings.TrimSpace(script) == "" {
		return "", errors.New("script body is empty")
	}
	res, err := e.Adapter.Exec(ctx, runtime.ExecRequest{
		ContainerID: containerID,
		Cmd:         []string{shell, "-c", script},
		Env:         envSlice,
	})
	combined := strings.TrimSpace(strings.TrimSpace(res.Stdout) + "\n" + strings.TrimSpace(res.Stderr))
	if err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return combined, fmt.Errorf("container exec timed out: %w", err)
		}
		return combined, err
	}
	if res.ExitCode != 0 {
		return combined, fmt.Errorf("exited with code %d", res.ExitCode)
	}
	return combined, nil
}

func truncateHookOutput(s string) string {
	trimmed := strings.TrimSpace(s)
	if len(trimmed) <= maxHookOutputBytes {
		return trimmed
	}
	return trimmed[:maxHookOutputBytes] + "\n... (truncated)"
}

func hasHooksForPhase(hooks []protocol.BackupHookSpec, phase string) bool {
	for _, h := range hooks {
		if strings.EqualFold(strings.TrimSpace(h.Phase), phase) {
			return true
		}
	}
	return false
}
