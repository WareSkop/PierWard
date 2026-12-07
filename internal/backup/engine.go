package backup

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"pierward/internal/protocol"
	"pierward/internal/runtime"
)

// Engine orchestrates mountpoint checks, DB dump hooks, cold stops, restic backups, and retention.
type Engine struct {
	Runner    *ResticRunner
	Adapter   runtime.RuntimeAdapter
	StacksDir string
	Logger    *slog.Logger
}

// NewEngine initializes a backup Engine with safe defaults.
func NewEngine(runner *ResticRunner, adapter runtime.RuntimeAdapter, stacksDir string, logger *slog.Logger) *Engine {
	if runner == nil {
		runner = NewResticRunner("")
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &Engine{
		Runner:    runner,
		Adapter:   adapter,
		StacksDir: stacksDir,
		Logger:    logger,
	}
}

// RunStackBackup executes a full consistent backup for a stack on the local Agent.
func (e *Engine) RunStackBackup(ctx context.Context, req protocol.BackupRunPayload) (protocol.BackupRunResult, error) {
	started := time.Now()
	res := protocol.BackupRunResult{}

	if strings.TrimSpace(req.StackName) == "" {
		return res, fmt.Errorf("stack_name is required")
	}

	// 1. Invariant #6: Mandatory mountpoint & marker check BEFORE touching containers or repo
	if err := CheckMountpoint(req.Target, e.Runner.MountInfoPath); err != nil {
		return res, err
	}

	// 2. Ensure repository is initialized
	if _, err := e.Runner.EnsureRepo(ctx, req.Target); err != nil {
		return res, err
	}

	trigger := req.Trigger
	if trigger == "" {
		trigger = "manual"
	}
	baseTags := []string{
		"pierward",
		"stack:" + req.StackName,
		"trigger:" + trigger,
	}
	if req.AgentID != "" {
		baseTags = append(baseTags, "agent:"+req.AgentID)
	}

	// 3. Container discovery & DB strategy resolution
	var containers []runtime.ContainerInfo
	inspects := make(map[string]runtime.ContainerInspect)
	if e.Adapter != nil {
		var err error
		containers, err = e.Adapter.ListContainers(ctx, req.StackName)
		if err != nil {
			return res, fmt.Errorf("list containers for stack %q: %w", req.StackName, err)
		}
		for _, c := range containers {
			if ins, iErr := e.Adapter.InspectContainer(ctx, c.ID); iErr == nil {
				inspects[c.ID] = ins
			}
		}
	}

	strategies := ResolveServiceStrategies(containers, inspects, req.Strategies)
	envMap := ParseEnvMap(req.EnvContent)
	excludes := append([]string{}, req.Excludes...)

	var dumpContainers []runtime.ContainerInfo
	var coldTargets []runtime.ContainerInfo
	containerBySvc := make(map[string]runtime.ContainerInfo)
	for _, c := range containers {
		svc := c.Service
		if svc == "" {
			svc = c.Name
		}
		containerBySvc[svc] = c
	}

	for svc, spec := range strategies {
		c, ok := containerBySvc[svc]
		if !ok {
			continue
		}
		switch spec.Strategy {
		case "dump":
			dumpContainers = append(dumpContainers, c)
		case "stop":
			coldTargets = append(coldTargets, c)
		}
	}

	// 4. Execute consistent uncompressed DB dumps -> stream straight into restic --stdin
	var outputs []string
	for _, c := range dumpContainers {
		svc := c.Service
		if svc == "" {
			svc = c.Name
		}
		spec := strategies[svc]
		cmdArgs, execEnv, stdinName, err := BuildDBDumpCommand(req.StackName, spec, envMap)
		if err != nil {
			return res, err
		}

		e.Logger.Info("running consistent database dump hook", "stack", req.StackName, "service", svc, "db_type", spec.DBType)
		execRes, err := e.Adapter.Exec(ctx, runtime.ExecRequest{
			ContainerID: c.ID,
			Cmd:         cmdArgs,
			Env:         execEnv,
		})
		if err != nil {
			return res, fmt.Errorf("db dump exec failed for %s: %w", svc, err)
		}
		if execRes.ExitCode != 0 {
			return res, fmt.Errorf("db dump exited with code %d for %s: %s", execRes.ExitCode, svc, strings.TrimSpace(execRes.Stderr))
		}

		dumpTags := append(append([]string{}, baseTags...), "db:"+svc)
		sum, err := e.Runner.BackupStdin(ctx, req.Target, strings.NewReader(execRes.Stdout), stdinName, dumpTags)
		if err != nil {
			return res, fmt.Errorf("stream db dump for %s into restic: %w", svc, err)
		}
		if sum.SnapshotID != "" {
			res.DumpSnapshotIDs = append(res.DumpSnapshotIDs, sum.SnapshotID)
		}
		res.BytesAdded += sum.BytesAdded
		res.FilesNew += sum.FilesNew

		if spec.ExcludeVolume {
			if ins, ok := inspects[c.ID]; ok {
				for _, m := range ins.Mounts {
					if m.Source != "" {
						excludes = append(excludes, m.Source)
					}
				}
			}
		}
	}

	// 5. Cold backup: stop dependent app containers before target DBs, always restart in defer
	if len(coldTargets) > 0 && e.Adapter != nil {
		stopOrder, startOrder := ComputeColdBackupStopOrder(req.ComposeYAML, containers)
		stopped := make([]runtime.ContainerInfo, 0, len(stopOrder))
		defer func() {
			// Restart in reverse order using a detached timeout context so containers always come back up
			restartCtx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			stoppedSet := make(map[string]bool, len(stopped))
			for _, sc := range stopped {
				stoppedSet[sc.ID] = true
			}
			for _, c := range startOrder {
				if !stoppedSet[c.ID] {
					continue
				}
				if sErr := e.Adapter.ContainerAction(restartCtx, c.ID, runtime.ActionStart); sErr != nil {
					e.Logger.Error("failed to restart container after cold backup", "container", c.Name, "error", sErr)
					res.Warnings = append(res.Warnings, fmt.Sprintf("Neustart von %s fehlgeschlagen: %v", c.Name, sErr))
				}
			}
		}()

		for _, c := range stopOrder {
			if c.State != "running" {
				continue
			}
			e.Logger.Info("stopping container for cold backup", "stack", req.StackName, "container", c.Name)
			if err := e.Adapter.ContainerAction(ctx, c.ID, runtime.ActionStop); err != nil {
				return res, fmt.Errorf("stop container %s for cold backup: %w", c.Name, err)
			}
			stopped = append(stopped, c)
		}
	}

	// 6. Collect stack directory + container volume/bind mount paths
	paths := e.collectBackupPaths(req.StackName, inspects, excludes)
	if len(paths) > 0 {
		sum, err := e.Runner.BackupPaths(ctx, req.Target, paths, excludes, baseTags)
		if err != nil {
			res.DurationMs = time.Since(started).Milliseconds()
			return res, err
		}
		res.SnapshotID = sum.SnapshotID
		res.BytesAdded += sum.BytesAdded
		res.FilesNew += sum.FilesNew
		if sum.RawOutput != "" {
			outputs = append(outputs, sum.RawOutput)
		}
	} else if len(res.DumpSnapshotIDs) > 0 {
		res.SnapshotID = res.DumpSnapshotIDs[len(res.DumpSnapshotIDs)-1]
	}

	// 7. Apply GFS retention if configured
	if req.Retention.KeepDaily > 0 || req.Retention.KeepWeekly > 0 || req.Retention.KeepMonthly > 0 {
		if fOut, fErr := e.Runner.ForgetPrune(ctx, req.Target, req.StackName, req.Retention); fErr != nil {
			res.Warnings = append(res.Warnings, "Retention/Prune-Hinweis: "+fErr.Error())
		} else if fOut != "" {
			outputs = append(outputs, fOut)
		}
	}

	res.Output = strings.Join(outputs, "\n")
	res.DurationMs = time.Since(started).Milliseconds()
	return res, nil
}

func (e *Engine) collectBackupPaths(stackName string, inspects map[string]runtime.ContainerInspect, excludes []string) []string {
	exMap := make(map[string]bool, len(excludes))
	for _, ex := range excludes {
		exMap[filepath.Clean(ex)] = true
	}

	seen := make(map[string]bool)
	var paths []string
	addPath := func(p string) {
		p = strings.TrimSpace(p)
		if p == "" {
			return
		}
		clean := filepath.Clean(p)
		if seen[clean] || exMap[clean] {
			return
		}
		if _, err := os.Stat(clean); err == nil {
			seen[clean] = true
			paths = append(paths, clean)
		}
	}

	if strings.TrimSpace(e.StacksDir) != "" {
		addPath(filepath.Join(e.StacksDir, stackName))
	}
	for _, ins := range inspects {
		for _, m := range ins.Mounts {
			if m.Type == "tmpfs" {
				continue
			}
			addPath(m.Source)
		}
	}
	return paths
}
