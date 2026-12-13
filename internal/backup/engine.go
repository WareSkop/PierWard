package backup

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"pierward/internal/protocol"
	"pierward/internal/runtime"
)

// Engine orchestrates mountpoint checks, DB dump hooks, cold stops, restic backups, and retention.
type Engine struct {
	Runner      *ResticRunner
	Adapter     runtime.RuntimeAdapter
	StacksDir   string
	HelperImage string
	Logger      *slog.Logger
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
func (e *Engine) RunStackBackup(ctx context.Context, req protocol.BackupRunPayload) (res protocol.BackupRunResult, retErr error) {
	started := time.Now()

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

	var outputs []string
	hookCtx := HookExecContext{
		StackName:  req.StackName,
		Trigger:    trigger,
		AgentID:    req.AgentID,
		EnvContent: req.EnvContent,
		Containers: containers,
	}
	if len(req.Hooks) > 0 {
		preOut, err := e.RunHooks(ctx, "pre_backup", hookCtx, req.Hooks)
		outputs = append(outputs, preOut...)
		if err != nil {
			res.DurationMs = time.Since(started).Milliseconds()
			return res, err
		}
		defer func() {
			if retErr == nil {
				return
			}
			errHookCtx := hookCtx
			errHookCtx.BackupFailed = true
			cleanupCtx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
			defer cancel()
			if _, postErr := e.RunHooks(cleanupCtx, "post_backup", errHookCtx, req.Hooks); postErr != nil {
				e.Logger.Warn("post_backup on-error hook failed", "stack", req.StackName, "error", postErr)
			}
		}()
	}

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
					if m.Name != "" {
						excludes = append(excludes, m.Name)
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

	// 6. Collect stack directory + container volume/bind mount paths (plus fallback named volumes)
	paths, fallbackVolumes := e.collectBackupTargets(req.StackName, inspects, excludes)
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
	}

	// 6b. Fallback for named volumes whose host paths are not directly readable by the Agent
	for _, volName := range fallbackVolumes {
		archiver, ok := e.Adapter.(runtime.VolumeArchiver)
		if !ok {
			res.Warnings = append(res.Warnings, fmt.Sprintf("Named Volume %q konnte nicht direkt gelesen werden und wird vom Adapter nicht archiviert", volName))
			continue
		}
		e.Logger.Info("archiving named volume via helper container", "stack", req.StackName, "volume", volName)
		rc, err := archiver.ArchiveVolume(ctx, volName, e.HelperImage)
		if err != nil {
			res.DurationMs = time.Since(started).Milliseconds()
			return res, fmt.Errorf("archive named volume %s: %w", volName, err)
		}
		volTags := append(append([]string{}, baseTags...), "volume:"+volName)
		stdinName := filepath.ToSlash(filepath.Join(req.StackName, "volumes", volName+".tar"))
		sum, err := e.Runner.BackupStdin(ctx, req.Target, rc, stdinName, volTags)
		_ = rc.Close()
		if err != nil {
			res.DurationMs = time.Since(started).Milliseconds()
			return res, fmt.Errorf("stream named volume %s into restic: %w", volName, err)
		}
		if sum.SnapshotID != "" {
			res.DumpSnapshotIDs = append(res.DumpSnapshotIDs, sum.SnapshotID)
			if res.SnapshotID == "" {
				res.SnapshotID = sum.SnapshotID
			}
		}
		res.BytesAdded += sum.BytesAdded
		res.FilesNew += sum.FilesNew
		if sum.RawOutput != "" {
			outputs = append(outputs, sum.RawOutput)
		}
	}

	if res.SnapshotID == "" && len(res.DumpSnapshotIDs) > 0 {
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

	// 8. Execute post_backup hooks (warnings only, snapshot already exists)
	if len(req.Hooks) > 0 {
		postOut, postErr := e.RunHooks(ctx, "post_backup", hookCtx, req.Hooks)
		outputs = append(outputs, postOut...)
		if postErr != nil {
			e.Logger.Warn("post_backup hook failed", "stack", req.StackName, "error", postErr)
			res.Warnings = append(res.Warnings, "post_backup hook warning: "+postErr.Error())
		}
	}

	res.Output = strings.Join(outputs, "\n")
	res.DurationMs = time.Since(started).Milliseconds()
	return res, nil
}

func (e *Engine) collectBackupTargets(stackName string, inspects map[string]runtime.ContainerInspect, excludes []string) (paths, fallbackVolumes []string) {
	exMap := make(map[string]bool, len(excludes))
	for _, ex := range excludes {
		trimmed := strings.TrimSpace(ex)
		if trimmed == "" {
			continue
		}
		exMap[trimmed] = true
		exMap[filepath.Clean(trimmed)] = true
	}

	seenPaths := make(map[string]bool)
	addPath := func(p string) bool {
		p = strings.TrimSpace(p)
		if p == "" {
			return false
		}
		clean := filepath.Clean(p)
		if exMap[clean] {
			return false
		}
		if seenPaths[clean] {
			return true
		}
		if _, err := os.Stat(clean); err == nil {
			seenPaths[clean] = true
			paths = append(paths, clean)
			return true
		}
		return false
	}

	if strings.TrimSpace(e.StacksDir) != "" {
		addPath(filepath.Join(e.StacksDir, stackName))
	}

	seenVols := make(map[string]bool)
	for _, ins := range inspects {
		for _, m := range ins.Mounts {
			if m.Type == "tmpfs" {
				continue
			}
			added := addPath(m.Source)
			if !added && m.Type == "volume" {
				volName := strings.TrimSpace(m.Name)
				if volName == "" || seenVols[volName] || exMap[volName] {
					continue
				}
				if src := strings.TrimSpace(m.Source); src != "" && exMap[filepath.Clean(src)] {
					continue
				}
				seenVols[volName] = true
				fallbackVolumes = append(fallbackVolumes, volName)
			}
		}
	}
	sort.Strings(fallbackVolumes)
	return paths, fallbackVolumes
}
