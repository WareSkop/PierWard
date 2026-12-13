package backup

import (
	"archive/tar"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"pierward/internal/protocol"
	"pierward/internal/runtime"
)

// RestoreProgressFunc receives stage, human-readable message, and completion percentage (0..100).
type RestoreProgressFunc func(stage, message string, percent int)

func emitProgress(fn RestoreProgressFunc, stage, message string, percent int) {
	if fn != nil {
		fn(stage, message, percent)
	}
}

// clearDirectoryContents removes every child entry inside dir without removing dir itself.
// It refuses empty paths, "/", or top-level system directories as a safety guard.
func clearDirectoryContents(dir string) error {
	trimmed := strings.TrimSpace(dir)
	if trimmed == "" {
		return errors.New("refusing to clear empty directory path")
	}
	absDir, err := filepath.Abs(filepath.Clean(trimmed))
	if err != nil {
		return fmt.Errorf("resolve directory %q: %w", dir, err)
	}
	if absDir == "/" || absDir == filepath.VolumeName(absDir)+"\\" {
		return fmt.Errorf("refusing to clear root directory %q", absDir)
	}
	// Refuse shallow top-level system paths like /etc, /var, /usr, /home, /opt, /root, /bin, /sbin, /lib
	relFromRoot := strings.TrimPrefix(absDir, "/")
	if !strings.Contains(relFromRoot, "/") {
		return fmt.Errorf("refusing to clear top-level directory %q", absDir)
	}

	entries, err := os.ReadDir(absDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("read directory %q: %w", absDir, err)
	}
	for _, entry := range entries {
		child := filepath.Join(absDir, entry.Name())
		if err := os.RemoveAll(child); err != nil {
			return fmt.Errorf("remove %q: %w", child, err)
		}
	}
	return nil
}

// copyDirContents recursively copies files, directories, and symlinks from src into dst.
func copyDirContents(src, dst string) error {
	absSrc, err := filepath.Abs(filepath.Clean(src))
	if err != nil {
		return fmt.Errorf("resolve source %q: %w", src, err)
	}
	absDst, err := filepath.Abs(filepath.Clean(dst))
	if err != nil {
		return fmt.Errorf("resolve destination %q: %w", dst, err)
	}
	if err := os.MkdirAll(absDst, 0o755); err != nil {
		return fmt.Errorf("create destination %q: %w", absDst, err)
	}

	return filepath.WalkDir(absSrc, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(absSrc, path)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		target := filepath.Join(absDst, rel)
		info, err := os.Lstat(path)
		if err != nil {
			return err
		}

		switch {
		case info.Mode()&os.ModeSymlink != 0:
			linkTarget, err := os.Readlink(path)
			if err != nil {
				return err
			}
			_ = os.Remove(target)
			return os.Symlink(linkTarget, target)
		case info.IsDir():
			mode := info.Mode().Perm()
			if mode == 0 {
				mode = 0o755
			}
			return os.MkdirAll(target, mode)
		case info.Mode().IsRegular():
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			mode := info.Mode().Perm()
			if mode == 0 {
				mode = 0o644
			}
			in, err := os.Open(path)
			if err != nil {
				return err
			}
			out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
			if err != nil {
				_ = in.Close()
				return err
			}
			_, copyErr := io.Copy(out, in)
			inErr := in.Close()
			outErr := out.Close()
			if copyErr != nil {
				return copyErr
			}
			if inErr != nil {
				return inErr
			}
			return outErr
		default:
			return nil
		}
	})
}

// extractTarToDir safely extracts an uncompressed tar file into dst, rejecting path traversal and unsafe symlinks.
func extractTarToDir(tarPath, dst string) error {
	absRoot, err := filepath.Abs(filepath.Clean(dst))
	if err != nil {
		return fmt.Errorf("resolve target %q: %w", dst, err)
	}
	if err := os.MkdirAll(absRoot, 0o755); err != nil {
		return fmt.Errorf("create target %q: %w", absRoot, err)
	}
	f, err := os.Open(tarPath)
	if err != nil {
		return fmt.Errorf("open tar %q: %w", tarPath, err)
	}
	defer f.Close()

	tr := tar.NewReader(f)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("read tar entry: %w", err)
		}
		destPath, err := safeArchiveDest(absRoot, hdr.Name)
		if err != nil {
			return err
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			mode := fs.FileMode(hdr.Mode) & fs.ModePerm
			if mode == 0 {
				mode = 0o755
			}
			if err := os.MkdirAll(destPath, mode); err != nil {
				return fmt.Errorf("create dir %s: %w", destPath, err)
			}
		case tar.TypeReg, tar.TypeRegA:
			if err := os.MkdirAll(filepath.Dir(destPath), 0o755); err != nil {
				return fmt.Errorf("create parent dir for %s: %w", destPath, err)
			}
			mode := fs.FileMode(hdr.Mode) & fs.ModePerm
			if mode == 0 {
				mode = 0o644
			}
			out, err := os.OpenFile(destPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
			if err != nil {
				return fmt.Errorf("open file %s: %w", destPath, err)
			}
			if _, copyErr := io.Copy(out, tr); copyErr != nil {
				_ = out.Close()
				return fmt.Errorf("write file %s: %w", destPath, copyErr)
			}
			if closeErr := out.Close(); closeErr != nil {
				return fmt.Errorf("close file %s: %w", destPath, closeErr)
			}
		case tar.TypeSymlink:
			if filepath.IsAbs(hdr.Linkname) {
				return fmt.Errorf("unsafe absolute symlink target %q in archive", hdr.Linkname)
			}
			resolvedLink := filepath.Clean(filepath.Join(filepath.Dir(destPath), hdr.Linkname))
			if !isWithinRoot(absRoot, resolvedLink) {
				return fmt.Errorf("unsafe symlink escape %q -> %q", hdr.Name, hdr.Linkname)
			}
			if err := os.MkdirAll(filepath.Dir(destPath), 0o755); err != nil {
				return err
			}
			_ = os.Remove(destPath)
			if err := os.Symlink(hdr.Linkname, destPath); err != nil {
				return fmt.Errorf("create symlink %s: %w", destPath, err)
			}
		case tar.TypeXHeader, tar.TypeXGlobalHeader, tar.TypeGNULongName, tar.TypeGNULongLink:
			continue
		}
	}
	return nil
}

func (e *Engine) stopStackContainers(ctx context.Context, stackName, composeYAML string, onProgress RestoreProgressFunc, pct int) (stopped []runtime.ContainerInfo, startOrder []runtime.ContainerInfo, err error) {
	if e.Adapter == nil {
		return nil, nil, nil
	}
	containers, err := e.Adapter.ListContainers(ctx, stackName)
	if err != nil {
		return nil, nil, fmt.Errorf("list containers for stack %q: %w", stackName, err)
	}
	if len(containers) == 0 {
		return nil, nil, nil
	}
	stopOrder, startOrder := ComputeColdBackupStopOrder(composeYAML, containers)
	for _, c := range stopOrder {
		if c.State != "running" {
			continue
		}
		emitProgress(onProgress, "stopping", fmt.Sprintf("Stopping container %s...", c.Name), pct)
		if err := e.Adapter.ContainerAction(ctx, c.ID, runtime.ActionStop); err != nil {
			return stopped, startOrder, fmt.Errorf("stop container %s: %w", c.Name, err)
		}
		stopped = append(stopped, c)
	}
	return stopped, startOrder, nil
}

func (e *Engine) restartStoppedContainers(ctx context.Context, stopped []runtime.ContainerInfo, startOrder []runtime.ContainerInfo, onProgress RestoreProgressFunc, pct int) (restarted []string, warnings []string) {
	if e.Adapter == nil || len(stopped) == 0 {
		return nil, nil
	}
	stoppedSet := make(map[string]bool, len(stopped))
	for _, sc := range stopped {
		stoppedSet[sc.ID] = true
	}
	for _, c := range startOrder {
		if !stoppedSet[c.ID] {
			continue
		}
		emitProgress(onProgress, "starting", fmt.Sprintf("Starting container %s...", c.Name), pct)
		if sErr := e.Adapter.ContainerAction(ctx, c.ID, runtime.ActionStart); sErr != nil {
			e.Logger.Error("failed to restart container after restore", "container", c.Name, "error", sErr)
			warnings = append(warnings, fmt.Sprintf("Failed to restart %s: %v", c.Name, sErr))
		} else {
			restarted = append(restarted, c.Name)
		}
	}
	return restarted, warnings
}

func (e *Engine) restoreNamedVolumeFromTar(ctx context.Context, volName, tarPath string) error {
	if e.Adapter == nil {
		return fmt.Errorf("runtime adapter is nil, cannot restore volume %q", volName)
	}

	var mountpoint string
	found := false
	if vols, err := e.Adapter.ListVolumes(ctx, ""); err == nil {
		for _, v := range vols {
			if v.Name == volName {
				found = true
				mountpoint = strings.TrimSpace(v.Mountpoint)
				break
			}
		}
	}
	if !found {
		if mgr, ok := e.Adapter.(runtime.VolumeManager); ok {
			created, err := mgr.CreateVolume(ctx, runtime.VolumeCreateSpec{Name: volName})
			if err != nil {
				return fmt.Errorf("create volume %q: %w", volName, err)
			}
			mountpoint = strings.TrimSpace(created.Mountpoint)
		}
	}

	if mountpoint != "" {
		if fi, err := os.Stat(mountpoint); err == nil && fi.IsDir() {
			if err := clearDirectoryContents(mountpoint); err != nil {
				return fmt.Errorf("clear volume %q mountpoint: %w", volName, err)
			}
			if err := extractTarToDir(tarPath, mountpoint); err != nil {
				return fmt.Errorf("extract tar into volume %q: %w", volName, err)
			}
			return nil
		}
	}

	if helper, ok := e.Adapter.(runtime.VolumeExecHelper); ok {
		f, err := os.Open(tarPath)
		if err != nil {
			return fmt.Errorf("open volume archive %q: %w", tarPath, err)
		}
		defer f.Close()
		_, err = helper.RunVolumeShell(
			ctx,
			volName,
			e.HelperImage,
			"find /volume -mindepth 1 -maxdepth 1 -exec rm -rf -- {} + && tar -xf - -C /volume",
			f,
		)
		if err != nil {
			return fmt.Errorf("restore volume %q via helper container: %w", volName, err)
		}
		return nil
	}

	return fmt.Errorf("volume %q mountpoint is not directly accessible and runtime adapter does not support VolumeExecHelper", volName)
}

// RestoreHubArchiveToStack restores an extracted Hub-pull archive in stagingDir back into the stack's
// directory, bind mounts, and named volumes, stopping containers first and restarting them afterwards.
func (e *Engine) RestoreHubArchiveToStack(
	ctx context.Context,
	stagingDir, stackName, composeYAML, envContent string,
	hooks []protocol.BackupHookSpec,
	archivePaths, archiveVolumes []string,
	onProgress RestoreProgressFunc,
) (protocol.BackupRestoreResult, error) {
	started := time.Now()
	var res protocol.BackupRestoreResult
	res.Mode = "container"

	stackName = strings.TrimSpace(stackName)
	if stackName == "" {
		return res, errors.New("stack_name is required for container restore")
	}

	emitProgress(onProgress, "stopping", fmt.Sprintf("Stopping containers for stack %s...", stackName), 60)
	stopped, startOrder, err := e.stopStackContainers(ctx, stackName, composeYAML, onProgress, 63)
	if err != nil {
		return res, err
	}

	var preContainers []runtime.ContainerInfo
	if e.Adapter != nil {
		preContainers, _ = e.Adapter.ListContainers(ctx, stackName)
	}
	if hasHooksForPhase(hooks, "pre_restore") {
		emitProgress(onProgress, "pre_restore", "Running pre-restore hooks...", 66)
		if _, err := e.RunHooks(ctx, "pre_restore", HookExecContext{
			StackName:  stackName,
			EnvContent: envContent,
			Containers: preContainers,
		}, hooks); err != nil {
			return res, err
		}
	}

	expectedStackDir := ""
	if strings.TrimSpace(e.StacksDir) != "" {
		expectedStackDir = filepath.Clean(filepath.Join(e.StacksDir, stackName))
	}

	// 1. Restore stack directory
	stagedStackDir := filepath.Join(stagingDir, "stack")
	if fi, sErr := os.Stat(stagedStackDir); sErr == nil && fi.IsDir() {
		if expectedStackDir == "" {
			res.Warnings = append(res.Warnings, "StacksDir is not configured on agent; skipped stack directory restore.")
		} else {
			emitProgress(onProgress, "restoring_stack", fmt.Sprintf("Restoring stack files to %s...", expectedStackDir), 70)
			if err := os.MkdirAll(expectedStackDir, 0o755); err != nil {
				return res, fmt.Errorf("create stack dir %q: %w", expectedStackDir, err)
			}
			if err := clearDirectoryContents(expectedStackDir); err != nil {
				return res, fmt.Errorf("clear stack dir %q: %w", expectedStackDir, err)
			}
			if err := copyDirContents(stagedStackDir, expectedStackDir); err != nil {
				return res, fmt.Errorf("restore stack dir %q: %w", expectedStackDir, err)
			}
			res.RestoredPaths = append(res.RestoredPaths, expectedStackDir)
		}
	}

	// 2. Restore bind mounts / additional host paths using the same mountIdx mapping as StreamStackArchive
	mountIdx := 0
	for _, origPath := range archivePaths {
		cleanOrig := filepath.Clean(origPath)
		if expectedStackDir != "" && cleanOrig == expectedStackDir {
			continue
		}
		mountIdx++
		base := sanitizeArchiveSegment(filepath.Base(cleanOrig))
		if base == "" {
			base = "mount"
		}
		stagedMount := filepath.Join(stagingDir, "mounts", fmt.Sprintf("%02d-%s", mountIdx, base))
		if fi, sErr := os.Stat(stagedMount); sErr != nil || !fi.IsDir() {
			continue
		}
		emitProgress(onProgress, "restoring_mounts", fmt.Sprintf("Restoring mount path %s...", cleanOrig), 78)
		if err := os.MkdirAll(cleanOrig, 0o755); err != nil {
			return res, fmt.Errorf("create mount dir %q: %w", cleanOrig, err)
		}
		if err := clearDirectoryContents(cleanOrig); err != nil {
			return res, fmt.Errorf("clear mount dir %q: %w", cleanOrig, err)
		}
		if err := copyDirContents(stagedMount, cleanOrig); err != nil {
			return res, fmt.Errorf("restore mount dir %q: %w", cleanOrig, err)
		}
		res.RestoredPaths = append(res.RestoredPaths, cleanOrig)
	}

	// 3. Restore named volumes
	volMap := make(map[string]string, len(archiveVolumes))
	for _, v := range archiveVolumes {
		volMap[sanitizeArchiveSegment(v)+".tar"] = v
	}
	stagedVolumesDir := filepath.Join(stagingDir, "volumes")
	if entries, rErr := os.ReadDir(stagedVolumesDir); rErr == nil {
		sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
		totalVols := len(entries)
		for idx, ent := range entries {
			if ent.IsDir() || !strings.HasSuffix(ent.Name(), ".tar") {
				continue
			}
			volName := volMap[ent.Name()]
			if volName == "" {
				volName = strings.TrimSuffix(ent.Name(), ".tar")
			}
			pct := 82
			if totalVols > 0 {
				pct = 82 + ((idx+1)*10)/totalVols
			}
			emitProgress(onProgress, "restoring_volumes", fmt.Sprintf("Restoring volume %s...", volName), pct)
			if err := e.restoreNamedVolumeFromTar(ctx, volName, filepath.Join(stagedVolumesDir, ent.Name())); err != nil {
				return res, err
			}
			res.RestoredVolumes = append(res.RestoredVolumes, volName)
		}
	}

	// 4. Preserve any DB dumps for reference
	stagedDumpsDir := filepath.Join(stagingDir, "dumps")
	if fi, sErr := os.Stat(stagedDumpsDir); sErr == nil && fi.IsDir() && expectedStackDir != "" {
		dumpsTarget := filepath.Join(expectedStackDir, ".pierward-restored-dumps")
		if err := copyDirContents(stagedDumpsDir, dumpsTarget); err == nil {
			res.Warnings = append(res.Warnings, fmt.Sprintf("Database dumps were staged at %s for manual import if needed.", dumpsTarget))
		}
	}

	// 5. Restart stopped containers
	if len(stopped) > 0 {
		emitProgress(onProgress, "starting", "Restarting stack containers...", 94)
		restarted, w := e.restartStoppedContainers(ctx, stopped, startOrder, onProgress, 96)
		res.RestartedContainers = restarted
		res.Warnings = append(res.Warnings, w...)
	}

	if hasHooksForPhase(hooks, "post_restore") {
		emitProgress(onProgress, "post_restore", "Running post-restore hooks...", 98)
		var postContainers []runtime.ContainerInfo
		if e.Adapter != nil {
			postContainers, _ = e.Adapter.ListContainers(ctx, stackName)
		}
		if _, err := e.RunHooks(ctx, "post_restore", HookExecContext{
			StackName:  stackName,
			EnvContent: envContent,
			Containers: postContainers,
		}, hooks); err != nil {
			if len(stopped) > 0 && e.Adapter != nil {
				stopCtx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
				if _, _, stopErr := e.stopStackContainers(stopCtx, stackName, composeYAML, nil, 99); stopErr != nil {
					res.Warnings = append(res.Warnings, fmt.Sprintf("Failed to stop containers after post-restore hook error: %v", stopErr))
				}
				cancel()
			}
			res.RestartedContainers = nil
			return res, err
		}
	}

	if expectedStackDir != "" {
		res.TargetPath = expectedStackDir
	} else if len(res.RestoredPaths) > 0 {
		res.TargetPath = res.RestoredPaths[0]
	} else {
		res.TargetPath = stackName
	}
	res.Restored = true
	res.DurationMs = time.Since(started).Milliseconds()
	emitProgress(onProgress, "completed", fmt.Sprintf("Restore completed (%d path(s), %d volume(s)).", len(res.RestoredPaths), len(res.RestoredVolumes)), 100)
	return res, nil
}

// RestoreResticToStack restores a Restic snapshot into a temporary staging directory,
// stops the stack's containers, wipes and replaces stack & volume files, and restarts containers.
func (e *Engine) RestoreResticToStack(ctx context.Context, req protocol.BackupRestorePayload, onProgress RestoreProgressFunc) (protocol.BackupRestoreResult, error) {
	started := time.Now()
	var res protocol.BackupRestoreResult
	res.SnapshotID = req.SnapshotID
	res.Mode = "container"

	stackName := strings.TrimSpace(req.StackName)
	if stackName == "" {
		return res, errors.New("stack_name is required for container restore")
	}

	stagingDir, err := os.MkdirTemp("", "pierward-restic-restore-*")
	if err != nil {
		return res, fmt.Errorf("create restore staging dir: %w", err)
	}
	defer os.RemoveAll(stagingDir)

	emitProgress(onProgress, "downloading", fmt.Sprintf("Restoring Restic snapshot %s to staging...", req.SnapshotID), 20)
	out, err := e.Runner.Restore(ctx, req.Target, req.SnapshotID, stagingDir, req.IncludePaths)
	if err != nil {
		return res, err
	}
	res.Output = out

	emitProgress(onProgress, "stopping", fmt.Sprintf("Stopping containers for stack %s...", stackName), 55)
	stopped, startOrder, err := e.stopStackContainers(ctx, stackName, req.ComposeYAML, onProgress, 60)
	if err != nil {
		return res, err
	}

	var preContainers []runtime.ContainerInfo
	if e.Adapter != nil {
		preContainers, _ = e.Adapter.ListContainers(ctx, stackName)
	}
	if hasHooksForPhase(req.Hooks, "pre_restore") {
		emitProgress(onProgress, "pre_restore", "Running pre-restore hooks...", 63)
		if _, err := e.RunHooks(ctx, "pre_restore", HookExecContext{
			StackName:  stackName,
			EnvContent: req.EnvContent,
			Containers: preContainers,
		}, req.Hooks); err != nil {
			return res, err
		}
	}

	// Restore stack directory if present in Restic snapshot
	if strings.TrimSpace(e.StacksDir) != "" {
		expectedStackDir := filepath.Clean(filepath.Join(e.StacksDir, stackName))
		stagedStackDir := filepath.Join(stagingDir, strings.TrimPrefix(expectedStackDir, "/"))
		if fi, sErr := os.Stat(stagedStackDir); sErr == nil && fi.IsDir() {
			emitProgress(onProgress, "restoring_stack", fmt.Sprintf("Restoring stack files to %s...", expectedStackDir), 70)
			if err := os.MkdirAll(expectedStackDir, 0o755); err != nil {
				return res, fmt.Errorf("create stack dir %q: %w", expectedStackDir, err)
			}
			if err := clearDirectoryContents(expectedStackDir); err != nil {
				return res, fmt.Errorf("clear stack dir %q: %w", expectedStackDir, err)
			}
			if err := copyDirContents(stagedStackDir, expectedStackDir); err != nil {
				return res, fmt.Errorf("restore stack dir %q: %w", expectedStackDir, err)
			}
			res.RestoredPaths = append(res.RestoredPaths, expectedStackDir)
			res.TargetPath = expectedStackDir
		}
	}

	// Restore container bind mounts and named volumes if present in snapshot
	if e.Adapter != nil {
		containers, _ := e.Adapter.ListContainers(ctx, stackName)
		seenSources := make(map[string]bool)
		for _, c := range containers {
			ins, iErr := e.Adapter.InspectContainer(ctx, c.ID)
			if iErr != nil {
				continue
			}
			for _, m := range ins.Mounts {
				if m.Type == "tmpfs" || strings.TrimSpace(m.Source) == "" {
					continue
				}
				cleanSrc := filepath.Clean(m.Source)
				if seenSources[cleanSrc] {
					continue
				}
				seenSources[cleanSrc] = true
				stagedPath := filepath.Join(stagingDir, strings.TrimPrefix(cleanSrc, "/"))
				if fi, sErr := os.Stat(stagedPath); sErr == nil && fi.IsDir() {
					emitProgress(onProgress, "restoring_mounts", fmt.Sprintf("Restoring %s...", cleanSrc), 80)
					if err := os.MkdirAll(cleanSrc, 0o755); err != nil {
						return res, fmt.Errorf("create mount dir %q: %w", cleanSrc, err)
					}
					if err := clearDirectoryContents(cleanSrc); err != nil {
						return res, fmt.Errorf("clear mount dir %q: %w", cleanSrc, err)
					}
					if err := copyDirContents(stagedPath, cleanSrc); err != nil {
						return res, fmt.Errorf("restore mount dir %q: %w", cleanSrc, err)
					}
					if m.Type == "volume" && m.Name != "" {
						res.RestoredVolumes = append(res.RestoredVolumes, m.Name)
					} else {
						res.RestoredPaths = append(res.RestoredPaths, cleanSrc)
					}
				}
			}
		}
	}

	// Fallback named volumes stored as <stackName>/volumes/<vol>.tar
	volTarDir := filepath.Join(stagingDir, stackName, "volumes")
	if entries, rErr := os.ReadDir(volTarDir); rErr == nil {
		for _, ent := range entries {
			if ent.IsDir() || !strings.HasSuffix(ent.Name(), ".tar") {
				continue
			}
			volName := strings.TrimSuffix(ent.Name(), ".tar")
			emitProgress(onProgress, "restoring_volumes", fmt.Sprintf("Restoring volume %s...", volName), 88)
			if err := e.restoreNamedVolumeFromTar(ctx, volName, filepath.Join(volTarDir, ent.Name())); err != nil {
				return res, err
			}
			res.RestoredVolumes = append(res.RestoredVolumes, volName)
		}
	}

	if len(stopped) > 0 {
		emitProgress(onProgress, "starting", "Restarting stack containers...", 94)
		restarted, w := e.restartStoppedContainers(ctx, stopped, startOrder, onProgress, 96)
		res.RestartedContainers = restarted
		res.Warnings = append(res.Warnings, w...)
	}

	if hasHooksForPhase(req.Hooks, "post_restore") {
		emitProgress(onProgress, "post_restore", "Running post-restore hooks...", 98)
		var postContainers []runtime.ContainerInfo
		if e.Adapter != nil {
			postContainers, _ = e.Adapter.ListContainers(ctx, stackName)
		}
		if _, err := e.RunHooks(ctx, "post_restore", HookExecContext{
			StackName:  stackName,
			EnvContent: req.EnvContent,
			Containers: postContainers,
		}, req.Hooks); err != nil {
			if len(stopped) > 0 && e.Adapter != nil {
				stopCtx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
				if _, _, stopErr := e.stopStackContainers(stopCtx, stackName, req.ComposeYAML, nil, 99); stopErr != nil {
					res.Warnings = append(res.Warnings, fmt.Sprintf("Failed to stop containers after post-restore hook error: %v", stopErr))
				}
				cancel()
			}
			res.RestartedContainers = nil
			return res, err
		}
	}

	if res.TargetPath == "" {
		if len(res.RestoredPaths) > 0 {
			res.TargetPath = res.RestoredPaths[0]
		} else {
			res.TargetPath = stackName
		}
	}
	res.Restored = true
	res.DurationMs = time.Since(started).Milliseconds()
	emitProgress(onProgress, "completed", fmt.Sprintf("Restore completed (%d path(s), %d volume(s)).", len(res.RestoredPaths), len(res.RestoredVolumes)), 100)
	return res, nil
}
