package agent

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"pierward/internal/logging"
	"pierward/internal/protocol"
	"pierward/internal/runtime"
)

const (
	defaultVolumeReadMaxBytes  = 2 * 1024 * 1024
	defaultVolumeChunkBytes    = 512 * 1024
	maxVolumeChunkBytes        = 1024 * 1024
	defaultVolumeTransferTTL   = 10 * time.Minute
	maxConcurrentVolumeXfers   = 8
)

type volumeDownloadSession struct {
	transferID   string
	lastActivity time.Time
	pr           *io.PipeReader
	pw           *io.PipeWriter
	file         *os.File
	cancel       context.CancelFunc
	doneCh       chan error

	mu         sync.Mutex
	nextSeq    uint64
	bytesTotal int64
}

type volumeUploadSession struct {
	transferID   string
	targetPath   string
	tempPath     string
	file         *os.File
	lastActivity time.Time
	volume       string
	relPath      string
	helperImage  string
	helper       runtime.VolumeExecHelper

	mu            sync.Mutex
	nextSeq       uint64
	bytesReceived int64
	closed        bool
}

type volumeFileManager struct {
	idleTimeout time.Duration

	mu        sync.Mutex
	downloads map[string]*volumeDownloadSession
	uploads   map[string]*volumeUploadSession
}

func newVolumeFileManager() *volumeFileManager {
	return &volumeFileManager{
		idleTimeout: defaultVolumeTransferTTL,
		downloads:   make(map[string]*volumeDownloadSession),
		uploads:     make(map[string]*volumeUploadSession),
	}
}

func (m *volumeFileManager) resolveVolumeRoot(ctx context.Context, adapter runtime.RuntimeAdapter, volumeName string) (mountpoint string, directOK bool, err error) {
	if adapter == nil {
		return "", false, errors.New("runtime adapter is nil")
	}
	volName := strings.TrimSpace(volumeName)
	if volName == "" {
		return "", false, errors.New("volume name is required")
	}
	vols, err := adapter.ListVolumes(ctx, "")
	if err != nil {
		return "", false, fmt.Errorf("list volumes: %w", err)
	}
	for _, v := range vols {
		if v.Name == volName {
			mp := strings.TrimSpace(v.Mountpoint)
			if mp != "" {
				if fi, sErr := os.Stat(mp); sErr == nil && fi.IsDir() {
					return mp, true, nil
				}
			}
			return mp, false, nil
		}
	}
	return "", false, fmt.Errorf("volume %q not found", volName)
}

func normalizeVolumeRelPath(rel string) (string, error) {
	trimmed := strings.TrimSpace(rel)
	trimmed = strings.ReplaceAll(trimmed, "\\", "/")
	trimmed = strings.TrimPrefix(trimmed, "/")
	if trimmed == "" || trimmed == "." {
		return "", nil
	}
	cleaned := filepath.ToSlash(filepath.Clean(trimmed))
	if cleaned == "." {
		return "", nil
	}
	if cleaned == ".." || strings.HasPrefix(cleaned, "../") || filepath.IsAbs(cleaned) {
		return "", fmt.Errorf("invalid volume path %q", rel)
	}
	return cleaned, nil
}

func safeVolumePath(root, relPath string) (absRoot, absTarget, normRel string, err error) {
	normRel, err = normalizeVolumeRelPath(relPath)
	if err != nil {
		return "", "", "", err
	}
	absRoot, err = filepath.Abs(filepath.Clean(root))
	if err != nil {
		return "", "", "", fmt.Errorf("resolve volume root: %w", err)
	}
	if realRoot, rErr := filepath.EvalSymlinks(absRoot); rErr == nil {
		absRoot = realRoot
	}
	if normRel == "" {
		return absRoot, absRoot, "", nil
	}
	candidate := filepath.Clean(filepath.Join(absRoot, filepath.FromSlash(normRel)))
	if !isWithinVolumeRoot(absRoot, candidate) {
		return "", "", "", fmt.Errorf("path %q escapes volume root", relPath)
	}
	// If the target or its parent already exists, verify symlinks do not escape absRoot.
	if resolved, rErr := filepath.EvalSymlinks(candidate); rErr == nil {
		if !isWithinVolumeRoot(absRoot, resolved) {
			return "", "", "", fmt.Errorf("symlink %q escapes volume root", relPath)
		}
	} else if parentResolved, pErr := filepath.EvalSymlinks(filepath.Dir(candidate)); pErr == nil {
		if !isWithinVolumeRoot(absRoot, parentResolved) {
			return "", "", "", fmt.Errorf("parent symlink for %q escapes volume root", relPath)
		}
	}
	return absRoot, candidate, normRel, nil
}

func isWithinVolumeRoot(absRoot, candidate string) bool {
	if candidate == absRoot {
		return true
	}
	return strings.HasPrefix(candidate, absRoot+string(filepath.Separator))
}

func (m *volumeFileManager) ListFiles(ctx context.Context, adapter runtime.RuntimeAdapter, helperImage string, req protocol.VolumeFilesListPayload) (protocol.VolumeFilesListResult, error) {
	mountpoint, directOK, err := m.resolveVolumeRoot(ctx, adapter, req.Volume)
	if err != nil {
		return protocol.VolumeFilesListResult{}, err
	}
	if !directOK {
		helper, ok := adapter.(runtime.VolumeExecHelper)
		if !ok {
			return protocol.VolumeFilesListResult{}, fmt.Errorf("volume %q mountpoint %q is not directly accessible", req.Volume, mountpoint)
		}
		return listFilesViaHelper(ctx, helper, req.Volume, helperImage, req.Path)
	}

	_, targetDir, normRel, err := safeVolumePath(mountpoint, req.Path)
	if err != nil {
		return protocol.VolumeFilesListResult{}, err
	}
	dirEntries, err := os.ReadDir(targetDir)
	if err != nil {
		return protocol.VolumeFilesListResult{}, fmt.Errorf("read directory: %w", err)
	}

	entries := make([]protocol.VolumeFileEntry, 0, len(dirEntries))
	for _, de := range dirEntries {
		info, iErr := de.Info()
		if iErr != nil {
			continue
		}
		entryPath := de.Name()
		if normRel != "" {
			entryPath = normRel + "/" + de.Name()
		}
		isDir := de.IsDir()
		isSymlink := info.Mode()&os.ModeSymlink != 0
		if isSymlink {
			if st, sErr := os.Stat(filepath.Join(targetDir, de.Name())); sErr == nil {
				isDir = st.IsDir()
			}
		}
		entries = append(entries, protocol.VolumeFileEntry{
			Name:      de.Name(),
			Path:      entryPath,
			IsDir:     isDir,
			IsSymlink: isSymlink,
			Size:      info.Size(),
			Mode:      info.Mode().String(),
			ModTime:   info.ModTime().UTC().Format(time.RFC3339),
		})
	}
	sortVolumeEntries(entries)
	return protocol.VolumeFilesListResult{
		Volume:  req.Volume,
		Path:    normRel,
		Entries: entries,
	}, nil
}

func (m *volumeFileManager) ReadFile(ctx context.Context, adapter runtime.RuntimeAdapter, helperImage string, req protocol.VolumeFileReadPayload) (protocol.VolumeFileReadResult, error) {
	maxBytes := req.MaxBytes
	if maxBytes <= 0 || maxBytes > 10*1024*1024 {
		maxBytes = defaultVolumeReadMaxBytes
	}

	mountpoint, directOK, err := m.resolveVolumeRoot(ctx, adapter, req.Volume)
	if err != nil {
		return protocol.VolumeFileReadResult{}, err
	}
	if !directOK {
		helper, ok := adapter.(runtime.VolumeExecHelper)
		if !ok {
			return protocol.VolumeFileReadResult{}, fmt.Errorf("volume %q mountpoint %q is not directly accessible", req.Volume, mountpoint)
		}
		return readFileViaHelper(ctx, helper, req.Volume, helperImage, req.Path, maxBytes)
	}

	_, targetFile, normRel, err := safeVolumePath(mountpoint, req.Path)
	if err != nil {
		return protocol.VolumeFileReadResult{}, err
	}
	if normRel == "" {
		return protocol.VolumeFileReadResult{}, errors.New("file path is required")
	}
	info, err := os.Stat(targetFile)
	if err != nil {
		return protocol.VolumeFileReadResult{}, fmt.Errorf("stat file: %w", err)
	}
	if info.IsDir() {
		return protocol.VolumeFileReadResult{}, errors.New("path is a directory")
	}
	if info.Size() > int64(maxBytes) {
		return protocol.VolumeFileReadResult{}, fmt.Errorf("file size (%d bytes) exceeds editor limit (%d bytes); use download instead", info.Size(), maxBytes)
	}
	data, err := os.ReadFile(targetFile)
	if err != nil {
		return protocol.VolumeFileReadResult{}, fmt.Errorf("read file: %w", err)
	}
	return protocol.VolumeFileReadResult{
		Path:          normRel,
		ContentBase64: base64.StdEncoding.EncodeToString(data),
		Size:          int64(len(data)),
		IsBinary:      isBinaryData(data),
	}, nil
}

func (m *volumeFileManager) WriteFile(ctx context.Context, adapter runtime.RuntimeAdapter, helperImage string, req protocol.VolumeFileWritePayload) (protocol.VolumeFileWriteResult, error) {
	raw, err := base64.StdEncoding.DecodeString(req.ContentBase64)
	if err != nil {
		return protocol.VolumeFileWriteResult{}, fmt.Errorf("decode content: %w", err)
	}

	mountpoint, directOK, err := m.resolveVolumeRoot(ctx, adapter, req.Volume)
	if err != nil {
		return protocol.VolumeFileWriteResult{}, err
	}
	if !directOK {
		helper, ok := adapter.(runtime.VolumeExecHelper)
		if !ok {
			return protocol.VolumeFileWriteResult{}, fmt.Errorf("volume %q mountpoint %q is not directly accessible", req.Volume, mountpoint)
		}
		return writeFileViaHelper(ctx, helper, req.Volume, helperImage, req.Path, raw, req.CreateDirs)
	}

	_, targetFile, normRel, err := safeVolumePath(mountpoint, req.Path)
	if err != nil {
		return protocol.VolumeFileWriteResult{}, err
	}
	if normRel == "" {
		return protocol.VolumeFileWriteResult{}, errors.New("file path is required")
	}
	parent := filepath.Dir(targetFile)
	if req.CreateDirs {
		if err := os.MkdirAll(parent, 0o755); err != nil {
			return protocol.VolumeFileWriteResult{}, fmt.Errorf("create parent directories: %w", err)
		}
	}

	tmp, err := os.CreateTemp(parent, ".pierward-edit-*")
	if err != nil {
		return protocol.VolumeFileWriteResult{}, fmt.Errorf("create temp file: %w", err)
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = tmp.Close()
			_ = os.Remove(tmpName)
		}
	}()

	if _, err := tmp.Write(raw); err != nil {
		return protocol.VolumeFileWriteResult{}, fmt.Errorf("write file: %w", err)
	}
	if err := tmp.Chmod(0o644); err != nil {
		return protocol.VolumeFileWriteResult{}, err
	}
	if err := tmp.Close(); err != nil {
		return protocol.VolumeFileWriteResult{}, err
	}
	if err := os.Rename(tmpName, targetFile); err != nil {
		return protocol.VolumeFileWriteResult{}, fmt.Errorf("save file: %w", err)
	}
	cleanup = false

	return protocol.VolumeFileWriteResult{
		Path: normRel,
		Size: int64(len(raw)),
	}, nil
}

func (m *volumeFileManager) Mkdir(ctx context.Context, adapter runtime.RuntimeAdapter, helperImage string, req protocol.VolumeFileMkdirPayload) (map[string]any, error) {
	mountpoint, directOK, err := m.resolveVolumeRoot(ctx, adapter, req.Volume)
	if err != nil {
		return nil, err
	}
	if !directOK {
		helper, ok := adapter.(runtime.VolumeExecHelper)
		if !ok {
			return nil, fmt.Errorf("volume %q mountpoint %q is not directly accessible", req.Volume, mountpoint)
		}
		normRel, nErr := normalizeVolumeRelPath(req.Path)
		if nErr != nil || normRel == "" {
			return nil, errors.New("directory path is required")
		}
		if _, err := helper.RunVolumeShell(ctx, req.Volume, helperImage, `mkdir -p "/volume/$1"`, nil, normRel); err != nil {
			return nil, err
		}
		return map[string]any{"path": normRel, "created": true}, nil
	}

	_, targetDir, normRel, err := safeVolumePath(mountpoint, req.Path)
	if err != nil {
		return nil, err
	}
	if normRel == "" {
		return nil, errors.New("directory path is required")
	}
	if err := os.MkdirAll(targetDir, 0o755); err != nil {
		return nil, fmt.Errorf("mkdir: %w", err)
	}
	return map[string]any{"path": normRel, "created": true}, nil
}

func (m *volumeFileManager) Delete(ctx context.Context, adapter runtime.RuntimeAdapter, helperImage string, req protocol.VolumeFileDeletePayload) (map[string]any, error) {
	mountpoint, directOK, err := m.resolveVolumeRoot(ctx, adapter, req.Volume)
	if err != nil {
		return nil, err
	}
	if !directOK {
		helper, ok := adapter.(runtime.VolumeExecHelper)
		if !ok {
			return nil, fmt.Errorf("volume %q mountpoint %q is not directly accessible", req.Volume, mountpoint)
		}
		normRel, nErr := normalizeVolumeRelPath(req.Path)
		if nErr != nil || normRel == "" {
			return nil, errors.New("cannot delete volume root")
		}
		script := `rm -f "/volume/$1"`
		if req.Recursive {
			script = `rm -rf "/volume/$1"`
		}
		if _, err := helper.RunVolumeShell(ctx, req.Volume, helperImage, script, nil, normRel); err != nil {
			return nil, err
		}
		return map[string]any{"path": normRel, "deleted": true}, nil
	}

	absRoot, targetPath, normRel, err := safeVolumePath(mountpoint, req.Path)
	if err != nil {
		return nil, err
	}
	if normRel == "" || targetPath == absRoot {
		return nil, errors.New("cannot delete volume root")
	}
	if req.Recursive {
		if err := os.RemoveAll(targetPath); err != nil {
			return nil, fmt.Errorf("delete %q: %w", normRel, err)
		}
	} else {
		if err := os.Remove(targetPath); err != nil {
			return nil, fmt.Errorf("delete %q: %w", normRel, err)
		}
	}
	return map[string]any{"path": normRel, "deleted": true}, nil
}

func (m *volumeFileManager) StartDownload(rootCtx context.Context, adapter runtime.RuntimeAdapter, helperImage string, req protocol.VolumeDownloadStartPayload) (protocol.VolumeDownloadStartResult, error) {
	transferID := strings.TrimSpace(req.TransferID)
	if transferID == "" {
		return protocol.VolumeDownloadStartResult{}, errors.New("transfer_id is required")
	}
	mountpoint, directOK, err := m.resolveVolumeRoot(rootCtx, adapter, req.Volume)
	if err != nil {
		return protocol.VolumeDownloadStartResult{}, err
	}
	if !directOK {
		helper, ok := adapter.(runtime.VolumeExecHelper)
		if !ok {
			return protocol.VolumeDownloadStartResult{}, fmt.Errorf("volume %q mountpoint %q is not directly accessible for download", req.Volume, mountpoint)
		}
		return m.startDownloadViaHelper(rootCtx, helper, req.Volume, helperImage, transferID, req.Path)
	}

	_, targetPath, normRel, err := safeVolumePath(mountpoint, req.Path)
	if err != nil {
		return protocol.VolumeDownloadStartResult{}, err
	}
	info, err := os.Stat(targetPath)
	if err != nil {
		return protocol.VolumeDownloadStartResult{}, fmt.Errorf("stat target: %w", err)
	}

	m.evictIdle()
	m.mu.Lock()
	if len(m.downloads) >= maxConcurrentVolumeXfers {
		m.mu.Unlock()
		return protocol.VolumeDownloadStartResult{}, errors.New("too many concurrent volume downloads")
	}

	if !info.IsDir() {
		f, oErr := os.Open(targetPath)
		if oErr != nil {
			m.mu.Unlock()
			return protocol.VolumeDownloadStartResult{}, fmt.Errorf("open file: %w", oErr)
		}
		sess := &volumeDownloadSession{
			transferID:   transferID,
			lastActivity: time.Now(),
			file:         f,
		}
		m.downloads[transferID] = sess
		m.mu.Unlock()
		return protocol.VolumeDownloadStartResult{
			TransferID:  transferID,
			Filename:    filepath.Base(targetPath),
			ContentType: "application/octet-stream",
			IsArchive:   false,
		}, nil
	}

	pr, pw := io.Pipe()
	dlCtx, cancel := context.WithCancel(rootCtx)
	sess := &volumeDownloadSession{
		transferID:   transferID,
		lastActivity: time.Now(),
		pr:           pr,
		pw:           pw,
		cancel:       cancel,
		doneCh:       make(chan error, 1),
	}
	m.downloads[transferID] = sess
	m.mu.Unlock()

	archiveName := req.Volume
	if normRel != "" {
		archiveName = filepath.Base(targetPath)
	}

	logging.SafeGo(slog.Default(), "volume-download-"+transferID, func() {
		err := streamDirectoryAsTarGz(dlCtx, targetPath, pw)
		if err != nil {
			_ = pw.CloseWithError(err)
		} else {
			_ = pw.Close()
		}
		sess.doneCh <- err
	})

	return protocol.VolumeDownloadStartResult{
		TransferID:  transferID,
		Filename:    archiveName + ".tar.gz",
		ContentType: "application/gzip",
		IsArchive:   true,
	}, nil
}

func (m *volumeFileManager) startDownloadViaHelper(rootCtx context.Context, helper runtime.VolumeExecHelper, volume, helperImage, transferID, relPath string) (protocol.VolumeDownloadStartResult, error) {
	normRel, err := normalizeVolumeRelPath(relPath)
	if err != nil {
		return protocol.VolumeDownloadStartResult{}, err
	}

	isDir := normRel == ""
	if normRel != "" {
		out, err := helper.RunVolumeShell(rootCtx, volume, helperImage, `if [ -d "/volume/$1" ]; then echo dir; elif [ -f "/volume/$1" ]; then echo file; else exit 1; fi`, nil, normRel)
		if err != nil {
			return protocol.VolumeDownloadStartResult{}, fmt.Errorf("inspect volume path %q: %w", normRel, err)
		}
		isDir = strings.TrimSpace(string(out)) == "dir"
	}

	m.evictIdle()
	m.mu.Lock()
	if len(m.downloads) >= maxConcurrentVolumeXfers {
		m.mu.Unlock()
		return protocol.VolumeDownloadStartResult{}, errors.New("too many concurrent volume downloads")
	}

	pr, pw := io.Pipe()
	dlCtx, cancel := context.WithCancel(rootCtx)
	sess := &volumeDownloadSession{
		transferID:   transferID,
		lastActivity: time.Now(),
		pr:           pr,
		pw:           pw,
		cancel:       cancel,
		doneCh:       make(chan error, 1),
	}
	m.downloads[transferID] = sess
	m.mu.Unlock()

	logging.SafeGo(slog.Default(), "volume-helper-download-"+transferID, func() {
		var data []byte
		var runErr error
		if isDir {
			script := `dir="/volume"; [ -n "$1" ] && dir="/volume/$1"; tar -czf - -C "$dir" .`
			data, runErr = helper.RunVolumeShell(dlCtx, volume, helperImage, script, nil, normRel)
		} else {
			data, runErr = helper.RunVolumeShell(dlCtx, volume, helperImage, `cat "/volume/$1"`, nil, normRel)
		}
		if runErr == nil {
			_, runErr = pw.Write(data)
		}
		if runErr != nil {
			_ = pw.CloseWithError(runErr)
		} else {
			_ = pw.Close()
		}
		sess.doneCh <- runErr
	})

	if isDir {
		archiveName := volume
		if normRel != "" {
			archiveName = filepath.Base(normRel)
		}
		return protocol.VolumeDownloadStartResult{
			TransferID:  transferID,
			Filename:    archiveName + ".tar.gz",
			ContentType: "application/gzip",
			IsArchive:   true,
		}, nil
	}
	return protocol.VolumeDownloadStartResult{
		TransferID:  transferID,
		Filename:    filepath.Base(normRel),
		ContentType: "application/octet-stream",
		IsArchive:   false,
	}, nil
}

func (m *volumeFileManager) ReadDownloadChunk(ctx context.Context, req protocol.VolumeDownloadChunkPayload) (protocol.VolumeDownloadChunkResult, error) {
	transferID := strings.TrimSpace(req.TransferID)
	m.mu.Lock()
	sess := m.downloads[transferID]
	m.mu.Unlock()
	if sess == nil {
		return protocol.VolumeDownloadChunkResult{}, fmt.Errorf("download transfer %q not found", transferID)
	}

	maxBytes := req.MaxBytes
	if maxBytes <= 0 {
		maxBytes = defaultVolumeChunkBytes
	}
	if maxBytes > maxVolumeChunkBytes {
		maxBytes = maxVolumeChunkBytes
	}

	var rdr io.Reader = sess.pr
	if sess.file != nil {
		rdr = sess.file
	}
	buf := make([]byte, maxBytes)
	n, readErr := readAtMost(rdr, buf)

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
		return protocol.VolumeDownloadChunkResult{
			TransferID: transferID,
			Seq:        seq,
			DataBase64: encoded,
			EOF:        false,
		}, nil
	}

	m.mu.Lock()
	delete(m.downloads, transferID)
	m.mu.Unlock()

	if sess.file != nil {
		_ = sess.file.Close()
	}
	if sess.cancel != nil {
		sess.cancel()
	}
	if sess.pr != nil {
		_ = sess.pr.Close()
	}
	if !errors.Is(readErr, io.EOF) {
		return protocol.VolumeDownloadChunkResult{}, readErr
	}
	if sess.doneCh != nil {
		select {
		case dErr := <-sess.doneCh:
			if dErr != nil {
				return protocol.VolumeDownloadChunkResult{}, dErr
			}
		case <-ctx.Done():
			return protocol.VolumeDownloadChunkResult{}, ctx.Err()
		}
	}

	return protocol.VolumeDownloadChunkResult{
		TransferID: transferID,
		Seq:        seq,
		DataBase64: encoded,
		EOF:        true,
		BytesTotal: bytesTotal,
	}, nil
}

func (m *volumeFileManager) AbortDownload(req protocol.VolumeDownloadAbortPayload) (map[string]any, error) {
	m.mu.Lock()
	sess := m.downloads[req.TransferID]
	delete(m.downloads, req.TransferID)
	m.mu.Unlock()
	if sess != nil {
		if sess.file != nil {
			_ = sess.file.Close()
		}
		if sess.cancel != nil {
			sess.cancel()
		}
		if sess.pr != nil {
			_ = sess.pr.Close()
		}
		if sess.pw != nil {
			_ = sess.pw.Close()
		}
	}
	return map[string]any{"aborted": sess != nil}, nil
}

func (m *volumeFileManager) StartUpload(ctx context.Context, adapter runtime.RuntimeAdapter, helperImage string, req protocol.VolumeUploadStartPayload) (map[string]any, error) {
	transferID := strings.TrimSpace(req.TransferID)
	if transferID == "" {
		return nil, errors.New("transfer_id is required")
	}
	mountpoint, directOK, err := m.resolveVolumeRoot(ctx, adapter, req.Volume)
	if err != nil {
		return nil, err
	}
	if !directOK {
		helper, ok := adapter.(runtime.VolumeExecHelper)
		if !ok {
			return nil, fmt.Errorf("volume %q mountpoint %q is not directly accessible for upload", req.Volume, mountpoint)
		}
		normRel, nErr := normalizeVolumeRelPath(req.Path)
		if nErr != nil || normRel == "" {
			return nil, errors.New("upload file path is required")
		}
		m.evictIdle()
		m.mu.Lock()
		if len(m.uploads) >= maxConcurrentVolumeXfers {
			m.mu.Unlock()
			return nil, errors.New("too many concurrent volume uploads")
		}
		tmp, tErr := os.CreateTemp("", "pierward-vol-up-*")
		if tErr != nil {
			m.mu.Unlock()
			return nil, fmt.Errorf("create temp upload file: %w", tErr)
		}
		m.uploads[transferID] = &volumeUploadSession{
			transferID:   transferID,
			tempPath:     tmp.Name(),
			file:         tmp,
			lastActivity: time.Now(),
			volume:       req.Volume,
			relPath:      normRel,
			helperImage:  helperImage,
			helper:       helper,
		}
		m.mu.Unlock()
		return map[string]any{"transfer_id": transferID, "started": true}, nil
	}
	_, targetPath, normRel, err := safeVolumePath(mountpoint, req.Path)
	if err != nil {
		return nil, err
	}
	if normRel == "" {
		return nil, errors.New("upload file path is required")
	}
	parent := filepath.Dir(targetPath)
	if req.CreateDirs {
		if err := os.MkdirAll(parent, 0o755); err != nil {
			return nil, fmt.Errorf("create upload directories: %w", err)
		}
	}

	m.evictIdle()
	m.mu.Lock()
	if len(m.uploads) >= maxConcurrentVolumeXfers {
		m.mu.Unlock()
		return nil, errors.New("too many concurrent volume uploads")
	}
	tmp, err := os.CreateTemp(parent, ".pierward-upload-*")
	if err != nil {
		m.mu.Unlock()
		return nil, fmt.Errorf("create temp upload file: %w", err)
	}
	sess := &volumeUploadSession{
		transferID:   transferID,
		targetPath:   targetPath,
		tempPath:     tmp.Name(),
		file:         tmp,
		lastActivity: time.Now(),
	}
	m.uploads[transferID] = sess
	m.mu.Unlock()

	return map[string]any{"transfer_id": transferID, "started": true}, nil
}

func (m *volumeFileManager) WriteUploadChunk(req protocol.VolumeUploadChunkPayload) (map[string]any, error) {
	m.mu.Lock()
	sess := m.uploads[req.TransferID]
	m.mu.Unlock()
	if sess == nil {
		return nil, fmt.Errorf("upload transfer %q not found", req.TransferID)
	}
	raw, err := base64.StdEncoding.DecodeString(req.DataBase64)
	if err != nil {
		return nil, fmt.Errorf("decode upload chunk: %w", err)
	}

	sess.mu.Lock()
	defer sess.mu.Unlock()
	if sess.closed {
		return nil, errors.New("upload transfer already closed")
	}
	if req.Seq != sess.nextSeq {
		return nil, fmt.Errorf("unexpected upload seq %d (expected %d)", req.Seq, sess.nextSeq)
	}
	sess.nextSeq++
	sess.lastActivity = time.Now()
	if len(raw) > 0 {
		if _, wErr := sess.file.Write(raw); wErr != nil {
			return nil, fmt.Errorf("write upload chunk: %w", wErr)
		}
		sess.bytesReceived += int64(len(raw))
	}
	return map[string]any{"seq": req.Seq, "accepted": true}, nil
}

func (m *volumeFileManager) FinishUpload(ctx context.Context, req protocol.VolumeUploadFinishPayload) (protocol.VolumeFileWriteResult, error) {
	m.mu.Lock()
	sess := m.uploads[req.TransferID]
	delete(m.uploads, req.TransferID)
	m.mu.Unlock()
	if sess == nil {
		return protocol.VolumeFileWriteResult{}, fmt.Errorf("upload transfer %q not found", req.TransferID)
	}

	sess.mu.Lock()
	sess.closed = true
	bytesReceived := sess.bytesReceived
	sess.mu.Unlock()

	if sess.helper != nil {
		defer func() {
			_ = sess.file.Close()
			_ = os.Remove(sess.tempPath)
		}()
		if _, err := sess.file.Seek(0, io.SeekStart); err != nil {
			return protocol.VolumeFileWriteResult{}, err
		}
		if _, err := sess.helper.RunVolumeShell(ctx, sess.volume, sess.helperImage, `mkdir -p "$(dirname "/volume/$1")" && cat > "/volume/$1"`, sess.file, sess.relPath); err != nil {
			return protocol.VolumeFileWriteResult{}, err
		}
		return protocol.VolumeFileWriteResult{
			Path: sess.relPath,
			Size: bytesReceived,
		}, nil
	}

	_ = sess.file.Chmod(0o644)
	if err := sess.file.Close(); err != nil {
		_ = os.Remove(sess.tempPath)
		return protocol.VolumeFileWriteResult{}, err
	}
	if err := os.Rename(sess.tempPath, sess.targetPath); err != nil {
		_ = os.Remove(sess.tempPath)
		return protocol.VolumeFileWriteResult{}, fmt.Errorf("finalize upload: %w", err)
	}
	return protocol.VolumeFileWriteResult{
		Path: sess.targetPath,
		Size: bytesReceived,
	}, nil
}

func (m *volumeFileManager) AbortUpload(req protocol.VolumeUploadAbortPayload) (map[string]any, error) {
	m.mu.Lock()
	sess := m.uploads[req.TransferID]
	delete(m.uploads, req.TransferID)
	m.mu.Unlock()
	if sess != nil {
		sess.mu.Lock()
		sess.closed = true
		sess.mu.Unlock()
		_ = sess.file.Close()
		_ = os.Remove(sess.tempPath)
	}
	return map[string]any{"aborted": sess != nil}, nil
}

func (m *volumeFileManager) evictIdle() {
	now := time.Now()
	m.mu.Lock()
	var expDL []*volumeDownloadSession
	for id, s := range m.downloads {
		s.mu.Lock()
		idle := now.Sub(s.lastActivity) > m.idleTimeout
		s.mu.Unlock()
		if idle {
			expDL = append(expDL, s)
			delete(m.downloads, id)
		}
	}
	var expUL []*volumeUploadSession
	for id, s := range m.uploads {
		s.mu.Lock()
		idle := now.Sub(s.lastActivity) > m.idleTimeout
		s.mu.Unlock()
		if idle {
			expUL = append(expUL, s)
			delete(m.uploads, id)
		}
	}
	m.mu.Unlock()

	for _, s := range expDL {
		if s.file != nil {
			_ = s.file.Close()
		}
		if s.cancel != nil {
			s.cancel()
		}
		if s.pr != nil {
			_ = s.pr.Close()
		}
		if s.pw != nil {
			_ = s.pw.Close()
		}
	}
	for _, s := range expUL {
		_ = s.file.Close()
		_ = os.Remove(s.tempPath)
	}
}

func streamDirectoryAsTarGz(ctx context.Context, rootDir string, w io.Writer) error {
	gw := gzip.NewWriter(w)
	tw := tar.NewWriter(gw)
	cleanRoot := filepath.Clean(rootDir)

	err := filepath.WalkDir(cleanRoot, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		rel, err := filepath.Rel(cleanRoot, path)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		fi, err := os.Lstat(path)
		if err != nil {
			return err
		}
		linkTarget := ""
		if fi.Mode()&os.ModeSymlink != 0 {
			linkTarget, _ = os.Readlink(path)
		}
		hdr, err := tar.FileInfoHeader(fi, linkTarget)
		if err != nil {
			return err
		}
		hdr.Name = filepath.ToSlash(rel)
		if fi.IsDir() && !strings.HasSuffix(hdr.Name, "/") {
			hdr.Name += "/"
		}
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		if fi.Mode().IsRegular() {
			f, err := os.Open(path)
			if err != nil {
				return err
			}
			_, cErr := io.Copy(tw, f)
			_ = f.Close()
			if cErr != nil {
				return cErr
			}
		}
		return nil
	})
	if err != nil {
		_ = tw.Close()
		_ = gw.Close()
		return err
	}
	if err := tw.Close(); err != nil {
		_ = gw.Close()
		return err
	}
	return gw.Close()
}

func sortVolumeEntries(entries []protocol.VolumeFileEntry) {
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].IsDir != entries[j].IsDir {
			return entries[i].IsDir
		}
		return strings.ToLower(entries[i].Name) < strings.ToLower(entries[j].Name)
	})
}

func isBinaryData(data []byte) bool {
	if len(data) == 0 {
		return false
	}
	sample := data
	if len(sample) > 8192 {
		sample = sample[:8192]
	}
	if bytes.IndexByte(sample, 0) >= 0 {
		return true
	}
	return !utf8.Valid(sample)
}

func listFilesViaHelper(ctx context.Context, helper runtime.VolumeExecHelper, volume, helperImage, relPath string) (protocol.VolumeFilesListResult, error) {
	normRel, err := normalizeVolumeRelPath(relPath)
	if err != nil {
		return protocol.VolumeFilesListResult{}, err
	}
	script := `dir="/volume"; [ -n "$1" ] && dir="/volume/$1"; ls -la --full-time "$dir" 2>/dev/null || ls -la "$dir"`
	out, err := helper.RunVolumeShell(ctx, volume, helperImage, script, nil, normRel)
	if err != nil {
		return protocol.VolumeFilesListResult{}, err
	}
	var entries []protocol.VolumeFileEntry
	for _, line := range strings.Split(string(out), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 9 || fields[0] == "total" {
			continue
		}
		name := strings.Join(fields[8:], " ")
		if name == "." || name == ".." {
			continue
		}
		if idx := strings.Index(name, " -> "); idx > 0 {
			name = name[:idx]
		}
		size, _ := strconv.ParseInt(fields[4], 10, 64)
		entryPath := name
		if normRel != "" {
			entryPath = normRel + "/" + name
		}
		entries = append(entries, protocol.VolumeFileEntry{
			Name:      name,
			Path:      entryPath,
			IsDir:     strings.HasPrefix(fields[0], "d"),
			IsSymlink: strings.HasPrefix(fields[0], "l"),
			Size:      size,
			Mode:      fields[0],
			ModTime:   fields[5] + " " + fields[6],
		})
	}
	sortVolumeEntries(entries)
	return protocol.VolumeFilesListResult{Volume: volume, Path: normRel, Entries: entries}, nil
}

func readFileViaHelper(ctx context.Context, helper runtime.VolumeExecHelper, volume, helperImage, relPath string, maxBytes int) (protocol.VolumeFileReadResult, error) {
	normRel, err := normalizeVolumeRelPath(relPath)
	if err != nil || normRel == "" {
		return protocol.VolumeFileReadResult{}, errors.New("file path is required")
	}
	script := fmt.Sprintf(`head -c %d "/volume/$1"`, maxBytes)
	out, err := helper.RunVolumeShell(ctx, volume, helperImage, script, nil, normRel)
	if err != nil {
		return protocol.VolumeFileReadResult{}, err
	}
	return protocol.VolumeFileReadResult{
		Path:          normRel,
		ContentBase64: base64.StdEncoding.EncodeToString(out),
		Size:          int64(len(out)),
		IsBinary:      isBinaryData(out),
	}, nil
}

func writeFileViaHelper(ctx context.Context, helper runtime.VolumeExecHelper, volume, helperImage, relPath string, data []byte, createDirs bool) (protocol.VolumeFileWriteResult, error) {
	normRel, err := normalizeVolumeRelPath(relPath)
	if err != nil || normRel == "" {
		return protocol.VolumeFileWriteResult{}, errors.New("file path is required")
	}
	script := `cat > "/volume/$1"`
	if createDirs {
		script = `mkdir -p "$(dirname "/volume/$1")" && cat > "/volume/$1"`
	}
	if _, err := helper.RunVolumeShell(ctx, volume, helperImage, script, bytes.NewReader(data), normRel); err != nil {
		return protocol.VolumeFileWriteResult{}, err
	}
	return protocol.VolumeFileWriteResult{Path: normRel, Size: int64(len(data))}, nil
}
