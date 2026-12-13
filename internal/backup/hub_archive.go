package backup

import (
	"archive/tar"
	"bytes"
	"context"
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

	"pierward/internal/protocol"
	"pierward/internal/runtime"

	"github.com/klauspost/compress/zstd"
)

// HubArchiveSummary describes the contents archived during a Hub-pull backup stream.
type HubArchiveSummary struct {
	FilesCount int64
	Paths      []string
	Volumes    []string
	Warnings   []string
}

// HubSnapshotMeta stores metadata alongside each Hub-pull .tar.zst archive.
type HubSnapshotMeta struct {
	SnapshotID string   `json:"snapshot_id"`
	StackName  string   `json:"stack_name"`
	AgentID    string   `json:"agent_id"`
	TargetID   string   `json:"target_id"`
	Trigger    string   `json:"trigger"`
	CreatedAt  string   `json:"created_at"`
	SizeBytes  int64    `json:"size_bytes"`
	SHA256     string   `json:"sha256"`
	FilesCount int64    `json:"files_count,omitempty"`
	Paths      []string `json:"paths,omitempty"`
	Volumes    []string `json:"volumes,omitempty"`
	Warnings   []string `json:"warnings,omitempty"`
}

type hubDumpEntry struct {
	ArchivePath string
	Data        []byte
}

// StreamStackArchive streams a consistent .tar.zst archive of the stack directory,
// mounted host paths, DB dumps, and fallback named volumes to w.
func (e *Engine) StreamStackArchive(ctx context.Context, req protocol.BackupHubPullStartPayload, w io.Writer) (summary HubArchiveSummary, retErr error) {
	stackName := strings.TrimSpace(req.StackName)
	if stackName == "" {
		return summary, fmt.Errorf("stack_name is required")
	}

	var containers []runtime.ContainerInfo
	inspects := make(map[string]runtime.ContainerInspect)
	if e.Adapter != nil {
		var err error
		containers, err = e.Adapter.ListContainers(ctx, stackName)
		if err != nil {
			return summary, fmt.Errorf("list containers for stack %q: %w", stackName, err)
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

	hookCtx := HookExecContext{
		StackName:  stackName,
		Trigger:    req.Trigger,
		AgentID:    req.AgentID,
		EnvContent: req.EnvContent,
		Containers: containers,
	}
	if len(req.Hooks) > 0 {
		if _, err := e.RunHooks(ctx, "pre_backup", hookCtx, req.Hooks); err != nil {
			return summary, err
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
				e.Logger.Warn("post_backup on-error hook failed for hub archive", "stack", stackName, "error", postErr)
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

	var dumps []hubDumpEntry
	for _, c := range dumpContainers {
		svc := c.Service
		if svc == "" {
			svc = c.Name
		}
		spec := strategies[svc]
		cmdArgs, execEnv, stdinName, err := BuildDBDumpCommand(stackName, spec, envMap)
		if err != nil {
			return summary, err
		}
		e.Logger.Info("running consistent database dump hook for hub archive", "stack", stackName, "service", svc, "db_type", spec.DBType)
		execRes, err := e.Adapter.Exec(ctx, runtime.ExecRequest{
			ContainerID: c.ID,
			Cmd:         cmdArgs,
			Env:         execEnv,
		})
		if err != nil {
			return summary, fmt.Errorf("db dump exec failed for %s: %w", svc, err)
		}
		if execRes.ExitCode != 0 {
			return summary, fmt.Errorf("db dump exited with code %d for %s: %s", execRes.ExitCode, svc, strings.TrimSpace(execRes.Stderr))
		}
		dumps = append(dumps, hubDumpEntry{
			ArchivePath: filepath.ToSlash(filepath.Join("dumps", sanitizeArchiveSegment(svc), filepath.Base(stdinName))),
			Data:        []byte(execRes.Stdout),
		})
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

	if len(coldTargets) > 0 && e.Adapter != nil {
		stopOrder, startOrder := ComputeColdBackupStopOrder(req.ComposeYAML, containers)
		stopped := make([]runtime.ContainerInfo, 0, len(stopOrder))
		defer func() {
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
					e.Logger.Error("failed to restart container after hub cold backup", "container", c.Name, "error", sErr)
					summary.Warnings = append(summary.Warnings, fmt.Sprintf("Neustart von %s fehlgeschlagen: %v", c.Name, sErr))
				}
			}
		}()

		for _, c := range stopOrder {
			if c.State != "running" {
				continue
			}
			e.Logger.Info("stopping container for hub cold backup", "stack", stackName, "container", c.Name)
			if err := e.Adapter.ContainerAction(ctx, c.ID, runtime.ActionStop); err != nil {
				return summary, fmt.Errorf("stop container %s for cold backup: %w", c.Name, err)
			}
			stopped = append(stopped, c)
		}
	}

	paths, fallbackVolumes := e.collectBackupTargets(stackName, inspects, excludes)
	summary.Paths = append(summary.Paths, paths...)
	summary.Volumes = append(summary.Volumes, fallbackVolumes...)

	zw, err := zstd.NewWriter(w)
	if err != nil {
		return summary, fmt.Errorf("create zstd writer: %w", err)
	}
	tw := tar.NewWriter(zw)

	exSet := buildExcludeSet(excludes)
	expectedStackDir := ""
	if strings.TrimSpace(e.StacksDir) != "" {
		expectedStackDir = filepath.Clean(filepath.Join(e.StacksDir, stackName))
	}

	mountIdx := 0
	for _, p := range paths {
		if ctx.Err() != nil {
			_ = tw.Close()
			_ = zw.Close()
			return summary, ctx.Err()
		}
		prefix := "stack"
		if expectedStackDir == "" || filepath.Clean(p) != expectedStackDir {
			mountIdx++
			base := sanitizeArchiveSegment(filepath.Base(p))
			if base == "" {
				base = "mount"
			}
			prefix = fmt.Sprintf("mounts/%02d-%s", mountIdx, base)
		}
		n, err := writePathToTar(ctx, tw, p, prefix, exSet)
		if err != nil {
			_ = tw.Close()
			_ = zw.Close()
			return summary, fmt.Errorf("archive path %s: %w", p, err)
		}
		summary.FilesCount += n
	}

	now := time.Now().UTC()
	for _, d := range dumps {
		if err := writeBytesToTar(tw, d.ArchivePath, d.Data, now); err != nil {
			_ = tw.Close()
			_ = zw.Close()
			return summary, fmt.Errorf("archive dump %s: %w", d.ArchivePath, err)
		}
		summary.FilesCount++
	}

	for _, volName := range fallbackVolumes {
		archiver, ok := e.Adapter.(runtime.VolumeArchiver)
		if !ok {
			summary.Warnings = append(summary.Warnings, fmt.Sprintf("Named Volume %q konnte nicht direkt gelesen werden und wird vom Adapter nicht archiviert", volName))
			continue
		}
		e.Logger.Info("archiving named volume into hub archive", "stack", stackName, "volume", volName)
		rc, err := archiver.ArchiveVolume(ctx, volName, e.HelperImage)
		if err != nil {
			_ = tw.Close()
			_ = zw.Close()
			return summary, fmt.Errorf("archive named volume %s: %w", volName, err)
		}
		if err := writeReaderViaTempFileToTar(tw, filepath.ToSlash(filepath.Join("volumes", sanitizeArchiveSegment(volName)+".tar")), rc, now); err != nil {
			_ = rc.Close()
			_ = tw.Close()
			_ = zw.Close()
			return summary, fmt.Errorf("write named volume %s to archive: %w", volName, err)
		}
		_ = rc.Close()
		summary.FilesCount++
	}

	if err := tw.Close(); err != nil {
		_ = zw.Close()
		return summary, fmt.Errorf("close tar writer: %w", err)
	}
	if err := zw.Close(); err != nil {
		return summary, fmt.Errorf("close zstd writer: %w", err)
	}

	if len(req.Hooks) > 0 {
		if _, postErr := e.RunHooks(ctx, "post_backup", hookCtx, req.Hooks); postErr != nil {
			e.Logger.Warn("post_backup hook failed for hub archive", "stack", stackName, "error", postErr)
			summary.Warnings = append(summary.Warnings, "post_backup hook warning: "+postErr.Error())
		}
	}
	return summary, nil
}

// ExtractStackArchive safely extracts a .tar.zst archive stream into targetPath,
// rejecting any path traversal or symlink escape attempts.
func ExtractStackArchive(ctx context.Context, r io.Reader, targetPath string) error {
	targetPath = strings.TrimSpace(targetPath)
	if targetPath == "" {
		return errors.New("target_path is required")
	}
	absRoot, err := filepath.Abs(filepath.Clean(targetPath))
	if err != nil {
		return fmt.Errorf("resolve target_path: %w", err)
	}
	if err := os.MkdirAll(absRoot, 0o755); err != nil {
		return fmt.Errorf("create target_path: %w", err)
	}

	zr, err := zstd.NewReader(r)
	if err != nil {
		return fmt.Errorf("open zstd stream: %w", err)
	}
	defer zr.Close()

	tr := tar.NewReader(zr)
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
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
			f, err := os.OpenFile(destPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
			if err != nil {
				return fmt.Errorf("open file %s: %w", destPath, err)
			}
			if _, copyErr := io.Copy(f, tr); copyErr != nil {
				_ = f.Close()
				return fmt.Errorf("write file %s: %w", destPath, copyErr)
			}
			if closeErr := f.Close(); closeErr != nil {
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

// ApplyHubRetention enforces GFS retention (KeepDaily, KeepWeekly, KeepMonthly) on Hub .tar.zst archives in dir.
func ApplyHubRetention(dir string, retention protocol.BackupRetentionPolicy) (int, error) {
	if retention.KeepDaily <= 0 && retention.KeepWeekly <= 0 && retention.KeepMonthly <= 0 {
		return 0, nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, nil
		}
		return 0, err
	}

	type snapItem struct {
		id        string
		archive   string
		meta      string
		createdAt time.Time
	}
	var snaps []snapItem
	for _, ent := range entries {
		if ent.IsDir() || !strings.HasSuffix(ent.Name(), ".tar.zst") {
			continue
		}
		id := strings.TrimSuffix(ent.Name(), ".tar.zst")
		archPath := filepath.Join(dir, ent.Name())
		metaPath := filepath.Join(dir, id+".meta.json")
		created := time.Time{}
		if raw, rErr := os.ReadFile(metaPath); rErr == nil {
			var meta HubSnapshotMeta
			if json.Unmarshal(raw, &meta) == nil && meta.CreatedAt != "" {
				if parsed, pErr := time.Parse(time.RFC3339, meta.CreatedAt); pErr == nil {
					created = parsed.UTC()
				}
			}
		}
		if created.IsZero() {
			if info, iErr := ent.Info(); iErr == nil {
				created = info.ModTime().UTC()
			} else {
				created = time.Now().UTC()
			}
		}
		snaps = append(snaps, snapItem{
			id:        id,
			archive:   archPath,
			meta:      metaPath,
			createdAt: created,
		})
	}
	if len(snaps) <= 1 {
		return 0, nil
	}

	sort.Slice(snaps, func(i, j int) bool {
		if snaps[i].createdAt.Equal(snaps[j].createdAt) {
			return snaps[i].id > snaps[j].id
		}
		return snaps[i].createdAt.After(snaps[j].createdAt)
	})

	keep := make(map[string]bool)
	// Always keep the newest snapshot when any retention rule is active.
	keep[snaps[0].id] = true

	seenDays := make(map[string]bool)
	seenWeeks := make(map[string]bool)
	seenMonths := make(map[string]bool)

	for _, s := range snaps {
		dayKey := s.createdAt.Format("2006-01-02")
		if retention.KeepDaily > 0 && !seenDays[dayKey] && len(seenDays) < retention.KeepDaily {
			seenDays[dayKey] = true
			keep[s.id] = true
		}
		yr, wk := s.createdAt.ISOWeek()
		weekKey := fmt.Sprintf("%04d-W%02d", yr, wk)
		if retention.KeepWeekly > 0 && !seenWeeks[weekKey] && len(seenWeeks) < retention.KeepWeekly {
			seenWeeks[weekKey] = true
			keep[s.id] = true
		}
		monthKey := s.createdAt.Format("2006-01")
		if retention.KeepMonthly > 0 && !seenMonths[monthKey] && len(seenMonths) < retention.KeepMonthly {
			seenMonths[monthKey] = true
			keep[s.id] = true
		}
	}

	deleted := 0
	for _, s := range snaps {
		if keep[s.id] {
			continue
		}
		if err := os.Remove(s.archive); err == nil {
			deleted++
		}
		_ = os.Remove(s.meta)
	}
	return deleted, nil
}

func buildExcludeSet(excludes []string) map[string]bool {
	out := make(map[string]bool, len(excludes))
	for _, ex := range excludes {
		trimmed := strings.TrimSpace(ex)
		if trimmed == "" {
			continue
		}
		out[trimmed] = true
		out[filepath.Clean(trimmed)] = true
	}
	return out
}

func writePathToTar(ctx context.Context, tw *tar.Writer, rootPath, archivePrefix string, exSet map[string]bool) (int64, error) {
	cleanRoot := filepath.Clean(rootPath)
	info, err := os.Lstat(cleanRoot)
	if err != nil {
		return 0, err
	}
	var count int64
	if !info.IsDir() {
		if err := writeSingleEntryToTar(tw, cleanRoot, archivePrefix, info); err != nil {
			return 0, err
		}
		return 1, nil
	}

	err = filepath.WalkDir(cleanRoot, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if path != cleanRoot && (exSet[path] || exSet[filepath.Base(path)]) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		rel, err := filepath.Rel(cleanRoot, path)
		if err != nil {
			return err
		}
		tarName := archivePrefix
		if rel != "." {
			tarName = filepath.ToSlash(filepath.Join(archivePrefix, rel))
		}
		fi, err := os.Lstat(path)
		if err != nil {
			return err
		}
		if err := writeSingleEntryToTar(tw, path, tarName, fi); err != nil {
			return err
		}
		if !fi.IsDir() {
			count++
		}
		return nil
	})
	return count, err
}

func writeSingleEntryToTar(tw *tar.Writer, srcPath, tarName string, fi fs.FileInfo) error {
	linkTarget := ""
	if fi.Mode()&os.ModeSymlink != 0 {
		lt, err := os.Readlink(srcPath)
		if err != nil {
			return err
		}
		linkTarget = lt
	}
	hdr, err := tar.FileInfoHeader(fi, linkTarget)
	if err != nil {
		return err
	}
	hdr.Name = filepath.ToSlash(tarName)
	if fi.IsDir() && !strings.HasSuffix(hdr.Name, "/") {
		hdr.Name += "/"
	}
	if err := tw.WriteHeader(hdr); err != nil {
		return err
	}
	if fi.Mode().IsRegular() {
		f, err := os.Open(srcPath)
		if err != nil {
			return err
		}
		_, copyErr := io.Copy(tw, f)
		closeErr := f.Close()
		if copyErr != nil {
			return copyErr
		}
		if closeErr != nil {
			return closeErr
		}
	}
	return nil
}

func writeBytesToTar(tw *tar.Writer, tarName string, data []byte, modTime time.Time) error {
	hdr := &tar.Header{
		Name:    filepath.ToSlash(tarName),
		Mode:    0o640,
		Size:    int64(len(data)),
		ModTime: modTime,
	}
	if err := tw.WriteHeader(hdr); err != nil {
		return err
	}
	_, err := io.Copy(tw, bytes.NewReader(data))
	return err
}

func writeReaderViaTempFileToTar(tw *tar.Writer, tarName string, r io.Reader, modTime time.Time) error {
	tmp, err := os.CreateTemp("", "pierward-vol-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer func() {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
	}()

	size, err := io.Copy(tmp, r)
	if err != nil {
		return err
	}
	if _, err := tmp.Seek(0, io.SeekStart); err != nil {
		return err
	}
	hdr := &tar.Header{
		Name:    filepath.ToSlash(tarName),
		Mode:    0o640,
		Size:    size,
		ModTime: modTime,
	}
	if err := tw.WriteHeader(hdr); err != nil {
		return err
	}
	_, err = io.Copy(tw, tmp)
	return err
}

func safeArchiveDest(absRoot, entryName string) (string, error) {
	cleaned := filepath.Clean(filepath.FromSlash(strings.TrimSpace(entryName)))
	if cleaned == "." || cleaned == "" {
		return absRoot, nil
	}
	if filepath.IsAbs(cleaned) || strings.HasPrefix(cleaned, "..") {
		return "", fmt.Errorf("unsafe archive path %q", entryName)
	}
	dest := filepath.Clean(filepath.Join(absRoot, cleaned))
	if !isWithinRoot(absRoot, dest) {
		return "", fmt.Errorf("archive path escapes target root: %q", entryName)
	}
	return dest, nil
}

func isWithinRoot(absRoot, candidate string) bool {
	if candidate == absRoot {
		return true
	}
	return strings.HasPrefix(candidate, absRoot+string(filepath.Separator))
}

func sanitizeArchiveSegment(raw string) string {
	var b strings.Builder
	for _, r := range strings.TrimSpace(raw) {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_', r == '.':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	return strings.Trim(b.String(), ".")
}
