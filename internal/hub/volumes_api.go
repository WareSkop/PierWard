package hub

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	"pierward/internal/protocol"
	"pierward/internal/runtime"

	"github.com/google/uuid"
)

func (s *Server) handleListAgentVolumes(w http.ResponseWriter, r *http.Request) {
	agentID := r.PathValue("id")
	stackFilter := strings.TrimSpace(r.URL.Query().Get("stack"))

	callCtx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()

	var vols []runtime.VolumeInfo
	if err := s.agents.CallAgent(callCtx, agentID, protocol.TypeVolumeList, protocol.VolumeListPayload{
		StackFilter: stackFilter,
	}, &vols); err != nil {
		writeError(w, http.StatusBadGateway, "VOLUME_LIST_FAILED", err.Error(), nil)
		return
	}
	if vols == nil {
		vols = []runtime.VolumeInfo{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"volumes": vols})
}

func (s *Server) handleCreateAgentVolume(w http.ResponseWriter, r *http.Request) {
	agentID := r.PathValue("id")
	var req protocol.VolumeCreatePayload
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_JSON", err.Error(), nil)
		return
	}
	req.Name = strings.TrimSpace(req.Name)
	req.Driver = strings.TrimSpace(req.Driver)
	if req.Name == "" {
		writeError(w, http.StatusBadRequest, "INVALID_INPUT", "volume name is required", nil)
		return
	}

	callCtx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()

	var vol runtime.VolumeInfo
	if err := s.agents.CallAgent(callCtx, agentID, protocol.TypeVolumeCreate, req, &vol); err != nil {
		writeError(w, http.StatusBadGateway, "VOLUME_CREATE_FAILED", err.Error(), nil)
		return
	}
	s.store.RecordAudit(r.Context(), userFromContext(r).Username, "volume.create", req.Name, map[string]any{"agent_id": agentID, "driver": vol.Driver})
	writeJSON(w, http.StatusCreated, map[string]any{"volume": vol})
}

func (s *Server) handleDeleteAgentVolume(w http.ResponseWriter, r *http.Request) {
	agentID := r.PathValue("id")
	name := strings.TrimSpace(r.PathValue("name"))
	if name == "" {
		writeError(w, http.StatusBadRequest, "INVALID_INPUT", "volume name is required", nil)
		return
	}
	force := r.URL.Query().Get("force") == "true"

	callCtx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()

	var res map[string]any
	if err := s.agents.CallAgent(callCtx, agentID, protocol.TypeVolumeRemove, protocol.VolumeRemovePayload{
		Name:  name,
		Force: force,
	}, &res); err != nil {
		writeError(w, http.StatusBadGateway, "VOLUME_DELETE_FAILED", err.Error(), nil)
		return
	}
	s.store.RecordAudit(r.Context(), userFromContext(r).Username, "volume.delete", name, map[string]any{"agent_id": agentID, "force": force})
	writeJSON(w, http.StatusOK, map[string]any{"deleted": true})
}

func (s *Server) handlePruneAgentVolumes(w http.ResponseWriter, r *http.Request) {
	agentID := r.PathValue("id")

	callCtx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()

	var res runtime.VolumePruneResult
	if err := s.agents.CallAgent(callCtx, agentID, protocol.TypeVolumePrune, nil, &res); err != nil {
		writeError(w, http.StatusBadGateway, "VOLUME_PRUNE_FAILED", err.Error(), nil)
		return
	}
	s.store.RecordAudit(r.Context(), userFromContext(r).Username, "volume.prune", agentID, map[string]any{
		"volumes_deleted": len(res.VolumesDeleted),
		"space_reclaimed": res.SpaceReclaimed,
	})
	writeJSON(w, http.StatusOK, map[string]any{"result": res})
}

func (s *Server) handleListVolumeFiles(w http.ResponseWriter, r *http.Request) {
	agentID := r.PathValue("id")
	volName := strings.TrimSpace(r.PathValue("name"))
	relPath := strings.TrimSpace(r.URL.Query().Get("path"))

	callCtx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()

	var res protocol.VolumeFilesListResult
	if err := s.agents.CallAgent(callCtx, agentID, protocol.TypeVolumeFilesList, protocol.VolumeFilesListPayload{
		Volume: volName,
		Path:   relPath,
	}, &res); err != nil {
		writeError(w, http.StatusBadGateway, "VOLUME_FILES_LIST_FAILED", err.Error(), nil)
		return
	}
	if res.Entries == nil {
		res.Entries = []protocol.VolumeFileEntry{}
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleReadVolumeFile(w http.ResponseWriter, r *http.Request) {
	agentID := r.PathValue("id")
	volName := strings.TrimSpace(r.PathValue("name"))
	relPath := strings.TrimSpace(r.URL.Query().Get("path"))
	if relPath == "" {
		writeError(w, http.StatusBadRequest, "INVALID_INPUT", "path is required", nil)
		return
	}

	callCtx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()

	var res protocol.VolumeFileReadResult
	if err := s.agents.CallAgent(callCtx, agentID, protocol.TypeVolumeFileRead, protocol.VolumeFileReadPayload{
		Volume: volName,
		Path:   relPath,
	}, &res); err != nil {
		writeError(w, http.StatusBadGateway, "VOLUME_FILE_READ_FAILED", err.Error(), nil)
		return
	}
	raw, _ := base64.StdEncoding.DecodeString(res.ContentBase64)
	content := ""
	if !res.IsBinary {
		content = string(raw)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"path":           res.Path,
		"size":           res.Size,
		"is_binary":      res.IsBinary,
		"content":        content,
		"content_base64": res.ContentBase64,
	})
}

func (s *Server) handleWriteVolumeFile(w http.ResponseWriter, r *http.Request) {
	agentID := r.PathValue("id")
	volName := strings.TrimSpace(r.PathValue("name"))
	var req struct {
		Path          string `json:"path"`
		Content       string `json:"content"`
		ContentBase64 string `json:"content_base64"`
		CreateDirs    bool   `json:"create_dirs"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_JSON", err.Error(), nil)
		return
	}
	req.Path = strings.TrimSpace(req.Path)
	if req.Path == "" {
		writeError(w, http.StatusBadRequest, "INVALID_INPUT", "path is required", nil)
		return
	}
	b64 := req.ContentBase64
	if b64 == "" {
		b64 = base64.StdEncoding.EncodeToString([]byte(req.Content))
	}

	callCtx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()

	var res protocol.VolumeFileWriteResult
	if err := s.agents.CallAgent(callCtx, agentID, protocol.TypeVolumeFileWrite, protocol.VolumeFileWritePayload{
		Volume:        volName,
		Path:          req.Path,
		ContentBase64: b64,
		CreateDirs:    req.CreateDirs,
	}, &res); err != nil {
		writeError(w, http.StatusBadGateway, "VOLUME_FILE_WRITE_FAILED", err.Error(), nil)
		return
	}
	s.store.RecordAudit(r.Context(), userFromContext(r).Username, "volume.file.write", volName+":"+res.Path, map[string]any{"agent_id": agentID, "size": res.Size})
	writeJSON(w, http.StatusOK, map[string]any{"file": res})
}

func (s *Server) handleMkdirVolumeFile(w http.ResponseWriter, r *http.Request) {
	agentID := r.PathValue("id")
	volName := strings.TrimSpace(r.PathValue("name"))
	var req struct {
		Path string `json:"path"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_JSON", err.Error(), nil)
		return
	}
	req.Path = strings.TrimSpace(req.Path)
	if req.Path == "" {
		writeError(w, http.StatusBadRequest, "INVALID_INPUT", "path is required", nil)
		return
	}

	callCtx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()

	var res map[string]any
	if err := s.agents.CallAgent(callCtx, agentID, protocol.TypeVolumeFileMkdir, protocol.VolumeFileMkdirPayload{
		Volume: volName,
		Path:   req.Path,
	}, &res); err != nil {
		writeError(w, http.StatusBadGateway, "VOLUME_MKDIR_FAILED", err.Error(), nil)
		return
	}
	s.store.RecordAudit(r.Context(), userFromContext(r).Username, "volume.file.mkdir", volName+":"+req.Path, map[string]any{"agent_id": agentID})
	writeJSON(w, http.StatusCreated, res)
}

func (s *Server) handleDeleteVolumeFile(w http.ResponseWriter, r *http.Request) {
	agentID := r.PathValue("id")
	volName := strings.TrimSpace(r.PathValue("name"))
	relPath := strings.TrimSpace(r.URL.Query().Get("path"))
	recursive := r.URL.Query().Get("recursive") == "true"
	if relPath == "" {
		writeError(w, http.StatusBadRequest, "INVALID_INPUT", "path is required", nil)
		return
	}

	callCtx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()

	var res map[string]any
	if err := s.agents.CallAgent(callCtx, agentID, protocol.TypeVolumeFileDelete, protocol.VolumeFileDeletePayload{
		Volume:    volName,
		Path:      relPath,
		Recursive: recursive,
	}, &res); err != nil {
		writeError(w, http.StatusBadGateway, "VOLUME_FILE_DELETE_FAILED", err.Error(), nil)
		return
	}
	s.store.RecordAudit(r.Context(), userFromContext(r).Username, "volume.file.delete", volName+":"+relPath, map[string]any{"agent_id": agentID, "recursive": recursive})
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleDownloadVolumePath(w http.ResponseWriter, r *http.Request) {
	agentID := r.PathValue("id")
	volName := strings.TrimSpace(r.PathValue("name"))
	relPath := strings.TrimSpace(r.URL.Query().Get("path"))

	callCtx, cancel := context.WithTimeout(r.Context(), 15*time.Minute)
	defer cancel()

	transferID := uuid.NewString()
	var startRes protocol.VolumeDownloadStartResult
	if err := s.agents.CallAgent(callCtx, agentID, protocol.TypeVolumeDownloadStart, protocol.VolumeDownloadStartPayload{
		TransferID: transferID,
		Volume:     volName,
		Path:       relPath,
	}, &startRes); err != nil {
		writeError(w, http.StatusBadGateway, "VOLUME_DOWNLOAD_FAILED", err.Error(), nil)
		return
	}

	abortDownload := func() {
		abCtx, abCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer abCancel()
		var ignored map[string]any
		_ = s.agents.CallAgent(abCtx, agentID, protocol.TypeVolumeDownloadAbort, protocol.VolumeDownloadAbortPayload{
			TransferID: transferID,
		}, &ignored)
	}

	filename := strings.ReplaceAll(filepath.Base(startRes.Filename), `"`, "_")
	if filename == "" || filename == "." {
		filename = "download"
	}
	ctype := startRes.ContentType
	if ctype == "" {
		ctype = "application/octet-stream"
	}
	w.Header().Set("Content-Type", ctype)
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))
	w.WriteHeader(http.StatusOK)

	for {
		var chunk protocol.VolumeDownloadChunkResult
		if err := s.agents.CallAgent(callCtx, agentID, protocol.TypeVolumeDownloadChunk, protocol.VolumeDownloadChunkPayload{
			TransferID: transferID,
			MaxBytes:   512 * 1024,
		}, &chunk); err != nil {
			abortDownload()
			return
		}
		if chunk.DataBase64 != "" {
			raw, dErr := base64.StdEncoding.DecodeString(chunk.DataBase64)
			if dErr != nil {
				abortDownload()
				return
			}
			if len(raw) > 0 {
				if _, wErr := w.Write(raw); wErr != nil {
					abortDownload()
					return
				}
				if fl, ok := w.(http.Flusher); ok {
					fl.Flush()
				}
			}
		}
		if chunk.EOF {
			break
		}
	}
}

func (s *Server) handleUploadVolumeFiles(w http.ResponseWriter, r *http.Request) {
	agentID := r.PathValue("id")
	volName := strings.TrimSpace(r.PathValue("name"))

	if err := r.ParseMultipartForm(64 << 20); err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_MULTIPART", err.Error(), nil)
		return
	}
	baseDir := strings.Trim(strings.ReplaceAll(strings.TrimSpace(r.FormValue("dir")), "\\", "/"), "/")
	files := r.MultipartForm.File["files"]
	if len(files) == 0 {
		writeError(w, http.StatusBadRequest, "INVALID_INPUT", "at least one file is required", nil)
		return
	}
	relPaths := r.MultipartForm.Value["relative_paths"]

	callCtx, cancel := context.WithTimeout(r.Context(), 30*time.Minute)
	defer cancel()

	var uploaded []protocol.VolumeFileWriteResult
	for idx, fh := range files {
		rel := fh.Filename
		if idx < len(relPaths) && strings.TrimSpace(relPaths[idx]) != "" {
			rel = relPaths[idx]
		}
		rel = strings.Trim(strings.ReplaceAll(strings.TrimSpace(rel), "\\", "/"), "/")
		if rel == "" {
			continue
		}
		targetPath := rel
		if baseDir != "" {
			targetPath = baseDir + "/" + rel
		}

		f, err := fh.Open()
		if err != nil {
			writeError(w, http.StatusBadRequest, "FILE_OPEN_FAILED", err.Error(), nil)
			return
		}

		transferID := uuid.NewString()
		var startAck map[string]any
		if err := s.agents.CallAgent(callCtx, agentID, protocol.TypeVolumeUploadStart, protocol.VolumeUploadStartPayload{
			TransferID: transferID,
			Volume:     volName,
			Path:       targetPath,
			CreateDirs: true,
		}, &startAck); err != nil {
			_ = f.Close()
			writeError(w, http.StatusBadGateway, "VOLUME_UPLOAD_START_FAILED", err.Error(), nil)
			return
		}

		abortUpload := func() {
			abCtx, abCancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer abCancel()
			var ignored map[string]any
			_ = s.agents.CallAgent(abCtx, agentID, protocol.TypeVolumeUploadAbort, protocol.VolumeUploadAbortPayload{
				TransferID: transferID,
			}, &ignored)
		}

		buf := make([]byte, 512*1024)
		var seq uint64
		for {
			n, rErr := f.Read(buf)
			if n > 0 {
				var chunkAck map[string]any
				if err := s.agents.CallAgent(callCtx, agentID, protocol.TypeVolumeUploadChunk, protocol.VolumeUploadChunkPayload{
					TransferID: transferID,
					Seq:        seq,
					DataBase64: base64.StdEncoding.EncodeToString(buf[:n]),
				}, &chunkAck); err != nil {
					_ = f.Close()
					abortUpload()
					writeError(w, http.StatusBadGateway, "VOLUME_UPLOAD_CHUNK_FAILED", err.Error(), nil)
					return
				}
				seq++
			}
			if errors.Is(rErr, io.EOF) {
				break
			}
			if rErr != nil {
				_ = f.Close()
				abortUpload()
				writeError(w, http.StatusBadRequest, "FILE_READ_FAILED", rErr.Error(), nil)
				return
			}
		}
		_ = f.Close()

		var finRes protocol.VolumeFileWriteResult
		if err := s.agents.CallAgent(callCtx, agentID, protocol.TypeVolumeUploadFinish, protocol.VolumeUploadFinishPayload{
			TransferID: transferID,
		}, &finRes); err != nil {
			writeError(w, http.StatusBadGateway, "VOLUME_UPLOAD_FINISH_FAILED", err.Error(), nil)
			return
		}
		uploaded = append(uploaded, protocol.VolumeFileWriteResult{
			Path: targetPath,
			Size: finRes.Size,
		})
	}

	s.store.RecordAudit(r.Context(), userFromContext(r).Username, "volume.file.upload", volName, map[string]any{"agent_id": agentID, "count": len(uploaded)})
	writeJSON(w, http.StatusOK, map[string]any{"uploaded": uploaded})
}
