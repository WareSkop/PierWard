package hub

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"pierward/internal/logging"
	"pierward/internal/protocol"
	"pierward/internal/runtime"
	"pierward/internal/updater"

	"github.com/google/uuid"
	"github.com/klauspost/compress/zstd"
)

const (
	defaultMaxImageUploadBytes int64 = 10 * 1024 * 1024 * 1024 // 10 GiB
	defaultImageChunkSize            = 256 * 1024               // 256 KiB
)

var errPayloadTooLarge = errors.New("image archive exceeds maximum allowed upload size")

func (s *Server) registryClient() *updater.RegistryClient {
	if s.cfg.RegistryClient != nil {
		return s.cfg.RegistryClient
	}
	return updater.NewRegistryClient()
}

func (s *Server) maxImageUploadBytes() int64 {
	if s.cfg.MaxImageUploadBytes > 0 {
		return s.cfg.MaxImageUploadBytes
	}
	return defaultMaxImageUploadBytes
}

// --- OCI Registry CRUD ---

type registryWriteRequest struct {
	Name            string `json:"name"`
	RegistryHost    string `json:"registry_host"`
	Username        string `json:"username"`
	Secret          string `json:"secret"`
	PlainHTTP       bool   `json:"plain_http"`
	InsecureSkipTLS bool   `json:"insecure_skip_tls"`
}

func normalizeRegistryHost(host string) string {
	h := strings.TrimSpace(host)
	h = strings.TrimPrefix(h, "https://")
	h = strings.TrimPrefix(h, "http://")
	h = strings.TrimRight(h, "/")
	if idx := strings.IndexByte(h, '/'); idx >= 0 {
		h = h[:idx]
	}
	return h
}

func (s *Server) handleListRegistries(w http.ResponseWriter, r *http.Request) {
	list, err := s.store.ListRegistries(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "DB_ERROR", err.Error(), nil)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"registries": list})
}

func (s *Server) handleCreateRegistry(w http.ResponseWriter, r *http.Request) {
	var req registryWriteRequest
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_JSON", err.Error(), nil)
		return
	}
	req.Name = strings.TrimSpace(req.Name)
	req.RegistryHost = normalizeRegistryHost(req.RegistryHost)
	req.Username = strings.TrimSpace(req.Username)
	if req.Name == "" || req.RegistryHost == "" {
		writeError(w, http.StatusBadRequest, "INVALID_INPUT", "name and registry_host are required", nil)
		return
	}

	var blob string
	if strings.TrimSpace(req.Secret) != "" {
		if s.keys == nil || !s.keys.Status().HasPublicKey {
			writeError(w, http.StatusLocked, "AGE_KEY_REQUIRED", "kein age-Public-Key konfiguriert (bitte zuerst unter Git & Secrets einen age-Schlüssel erzeugen)", nil)
			return
		}
		enc, err := s.keys.Encrypt(req.Secret)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "SECRET_ENCRYPT_FAILED", err.Error(), nil)
			return
		}
		blob = enc
	}

	rec, err := s.store.UpsertRegistry(r.Context(), RegistryRecord{
		Name:            req.Name,
		RegistryHost:    req.RegistryHost,
		Username:        req.Username,
		SecretAgeBlob:   blob,
		PlainHTTP:       req.PlainHTTP,
		InsecureSkipTLS: req.InsecureSkipTLS,
	})
	if err != nil {
		writeError(w, http.StatusConflict, "REGISTRY_SAVE_FAILED", err.Error(), nil)
		return
	}
	s.store.RecordAudit(r.Context(), userFromContext(r).Username, "registry.create", rec.Name, map[string]any{"host": rec.RegistryHost})
	writeJSON(w, http.StatusCreated, map[string]any{"registry": rec})
}

func (s *Server) handleUpdateRegistry(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	existing, err := s.store.GetRegistry(r.Context(), id)
	if errors.Is(err, ErrNotFound) {
		writeError(w, http.StatusNotFound, "NOT_FOUND", "Registry not found", nil)
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "DB_ERROR", err.Error(), nil)
		return
	}

	var req registryWriteRequest
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_JSON", err.Error(), nil)
		return
	}
	if strings.TrimSpace(req.Name) != "" {
		existing.Name = strings.TrimSpace(req.Name)
	}
	if host := normalizeRegistryHost(req.RegistryHost); host != "" {
		existing.RegistryHost = host
	}
	existing.Username = strings.TrimSpace(req.Username)
	existing.PlainHTTP = req.PlainHTTP
	existing.InsecureSkipTLS = req.InsecureSkipTLS

	if strings.TrimSpace(req.Secret) != "" {
		if s.keys == nil || !s.keys.Status().HasPublicKey {
			writeError(w, http.StatusLocked, "AGE_KEY_REQUIRED", "kein age-Public-Key konfiguriert", nil)
			return
		}
		enc, err := s.keys.Encrypt(req.Secret)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "SECRET_ENCRYPT_FAILED", err.Error(), nil)
			return
		}
		existing.SecretAgeBlob = enc
	}

	saved, err := s.store.UpsertRegistry(r.Context(), existing)
	if err != nil {
		writeError(w, http.StatusConflict, "REGISTRY_SAVE_FAILED", err.Error(), nil)
		return
	}
	s.store.RecordAudit(r.Context(), userFromContext(r).Username, "registry.update", saved.Name, map[string]any{"host": saved.RegistryHost})
	writeJSON(w, http.StatusOK, map[string]any{"registry": saved})
}

func (s *Server) handleDeleteRegistry(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	err := s.store.DeleteRegistry(r.Context(), id)
	if errors.Is(err, ErrNotFound) {
		writeError(w, http.StatusNotFound, "NOT_FOUND", "Registry not found", nil)
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "DB_ERROR", err.Error(), nil)
		return
	}
	s.store.RecordAudit(r.Context(), userFromContext(r).Username, "registry.delete", id, nil)
	writeJSON(w, http.StatusOK, map[string]any{"deleted": true})
}

func (s *Server) handleTestRegistry(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	rec, err := s.store.GetRegistry(r.Context(), id)
	if errors.Is(err, ErrNotFound) {
		writeError(w, http.StatusNotFound, "NOT_FOUND", "Registry not found", nil)
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "DB_ERROR", err.Error(), nil)
		return
	}

	creds, err := s.registryRecordToCreds(rec)
	if err != nil {
		writeError(w, http.StatusLocked, "AGE_KEY_LOCKED", err.Error(), nil)
		return
	}

	testCtx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	if err := s.registryClient().Ping(testCtx, rec.RegistryHost, &creds); err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "message": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "message": "Registry erreichbar und Authentifizierung erfolgreich"})
}

func (s *Server) registryRecordToCreds(rec RegistryRecord) (protocol.RegistryCredentials, error) {
	creds := protocol.RegistryCredentials{
		Registry:        rec.RegistryHost,
		Username:        rec.Username,
		PlainHTTP:       rec.PlainHTTP,
		InsecureSkipTLS: rec.InsecureSkipTLS,
	}
	if rec.SecretAgeBlob == "" {
		return creds, nil
	}
	if s.keys == nil || !s.keys.Status().HasPrivateKey {
		return creds, errors.New("age private key is locked or not configured")
	}
	secret, err := s.keys.Decrypt(rec.SecretAgeBlob)
	if err != nil {
		return creds, fmt.Errorf("decrypt registry secret for %q: %w", rec.Name, err)
	}
	if rec.Username != "" {
		creds.Password = secret
	} else {
		creds.Token = secret
	}
	return creds, nil
}

func (s *Server) loadRegistryCredentials(ctx context.Context) []protocol.RegistryCredentials {
	recs, err := s.store.ListRegistries(ctx)
	if err != nil || len(recs) == 0 {
		return nil
	}
	out := make([]protocol.RegistryCredentials, 0, len(recs))
	for _, rec := range recs {
		creds, dErr := s.registryRecordToCreds(rec)
		if dErr != nil {
			s.logger.Warn("unable to decrypt registry secret", "registry", rec.Name, "error", dErr)
			continue
		}
		out = append(out, creds)
	}
	return out
}

func canonicalRegistryHost(host string) string {
	h := strings.ToLower(strings.TrimSpace(host))
	if h == "docker.io" || h == "index.docker.io" {
		return "registry-1.docker.io"
	}
	return h
}

func findRegistryCreds(registryHost string, list []protocol.RegistryCredentials) *protocol.RegistryCredentials {
	want := canonicalRegistryHost(registryHost)
	for i := range list {
		if canonicalRegistryHost(list[i].Registry) == want {
			return &list[i]
		}
	}
	return nil
}

// --- Agent Image Management & Chunked Streaming ---

func (s *Server) requireOnlineRuntimeAgent(ctx context.Context, agentID string) (AgentRecord, error) {
	ag, err := s.store.GetAgent(ctx, agentID)
	if err != nil {
		return ag, err
	}
	if strings.EqualFold(ag.RuntimeType, "proxy") {
		return ag, errors.New("proxy-agents do not host container images")
	}
	if _, ok := s.agents.GetConnected(agentID); !ok {
		return ag, fmt.Errorf("agent %q is offline", agentID)
	}
	return ag, nil
}

func (s *Server) handleListAgentImages(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if _, err := s.requireOnlineRuntimeAgent(r.Context(), id); err != nil {
		if errors.Is(err, ErrNotFound) {
			writeError(w, http.StatusNotFound, "NOT_FOUND", "Agent not found", nil)
			return
		}
		writeError(w, http.StatusBadRequest, "AGENT_UNAVAILABLE", err.Error(), nil)
		return
	}

	callCtx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	var images []runtime.ImageInfo
	if err := s.agents.CallAgent(callCtx, id, protocol.TypeImageList, protocol.ImageListPayload{}, &images); err != nil {
		writeError(w, http.StatusBadGateway, "IMAGE_LIST_FAILED", err.Error(), nil)
		return
	}
	if images == nil {
		images = []runtime.ImageInfo{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"images": images})
}

type agentImageUpdateItem struct {
	ImageID            string `json:"image_id"`
	RepoTag            string `json:"repo_tag"`
	Size               int64  `json:"size"`
	LocalDigest        string `json:"local_digest,omitempty"`
	RemoteDigest       string `json:"remote_digest,omitempty"`
	RemoteConfigDigest string `json:"remote_config_digest,omitempty"`
	UpdateAvailable    bool   `json:"update_available"`
	Error              string `json:"error,omitempty"`
}

func (s *Server) handleCheckAgentImageUpdates(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	ag, err := s.requireOnlineRuntimeAgent(r.Context(), id)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			writeError(w, http.StatusNotFound, "NOT_FOUND", "Agent not found", nil)
			return
		}
		writeError(w, http.StatusBadRequest, "AGENT_UNAVAILABLE", err.Error(), nil)
		return
	}

	callCtx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	var images []runtime.ImageInfo
	if err := s.agents.CallAgent(callCtx, id, protocol.TypeImageList, protocol.ImageListPayload{}, &images); err != nil {
		writeError(w, http.StatusBadGateway, "IMAGE_LIST_FAILED", err.Error(), nil)
		return
	}

	creds := s.loadRegistryCredentials(r.Context())
	client := s.registryClient()
	items := make([]agentImageUpdateItem, 0)

	for _, img := range images {
		for _, tag := range img.RepoTags {
			if tag == "" || tag == "<none>:<none>" {
				continue
			}
			item := agentImageUpdateItem{
				ImageID:     img.ID,
				RepoTag:     tag,
				Size:        img.Size,
				LocalDigest: extractFirstDigest(img.RepoDigests),
			}
			parsed, pErr := updater.ParseImageRef(tag)
			if pErr != nil {
				item.Error = pErr.Error()
				items = append(items, item)
				continue
			}
			regCreds := findRegistryCreds(parsed.Registry, creds)
			info, rErr := client.ResolveManifestInfo(r.Context(), parsed, ag.OS, ag.Arch, regCreds)
			if rErr != nil {
				item.Error = rErr.Error()
				items = append(items, item)
				continue
			}
			item.RemoteDigest = info.ManifestDigest
			item.RemoteConfigDigest = info.ConfigDigest

			upToDate := false
			for _, rd := range img.RepoDigests {
				if strings.HasSuffix(rd, "@"+info.ManifestDigest) || strings.EqualFold(rd, info.ManifestDigest) {
					upToDate = true
					break
				}
			}
			if !upToDate && img.ID != "" && info.ConfigDigest != "" && strings.EqualFold(img.ID, info.ConfigDigest) {
				upToDate = true
			}
			item.UpdateAvailable = !upToDate
			if item.LocalDigest == "" {
				item.LocalDigest = img.ID
			}
			items = append(items, item)
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"agent_id":   id,
		"checked_at": time.Now().UTC().Format(time.RFC3339),
		"images":     items,
	})
}

func extractFirstDigest(repoDigests []string) string {
	for _, rd := range repoDigests {
		if idx := strings.IndexByte(rd, '@'); idx >= 0 {
			return strings.TrimSpace(rd[idx+1:])
		}
		if strings.HasPrefix(rd, "sha256:") {
			return strings.TrimSpace(rd)
		}
	}
	return ""
}

func (s *Server) handlePushAgentImage(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if _, err := s.requireOnlineRuntimeAgent(r.Context(), id); err != nil {
		if errors.Is(err, ErrNotFound) {
			writeError(w, http.StatusNotFound, "NOT_FOUND", "Agent not found", nil)
			return
		}
		writeError(w, http.StatusBadRequest, "AGENT_UNAVAILABLE", err.Error(), nil)
		return
	}

	var req struct {
		ImageRef  string   `json:"image_ref"`
		ImageRefs []string `json:"image_refs"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_JSON", err.Error(), nil)
		return
	}
	var refs []string
	if t := strings.TrimSpace(req.ImageRef); t != "" {
		refs = append(refs, t)
	}
	for _, ref := range req.ImageRefs {
		if t := strings.TrimSpace(ref); t != "" {
			refs = append(refs, t)
		}
	}
	if len(refs) == 0 {
		writeError(w, http.StatusBadRequest, "INVALID_INPUT", "image_ref or image_refs is required", nil)
		return
	}

	pushCtx, cancel := context.WithTimeout(r.Context(), 30*time.Minute)
	defer cancel()

	results := make([]protocol.ImageUploadResult, 0, len(refs))
	for _, ref := range refs {
		res, _, err := s.pushRegistryImageToAgent(pushCtx, id, ref)
		if err != nil {
			writeError(w, http.StatusBadGateway, "IMAGE_PUSH_FAILED", fmt.Sprintf("push %s: %v", ref, err), nil)
			return
		}
		results = append(results, res)
	}

	s.store.RecordAudit(r.Context(), userFromContext(r).Username, "image.push", id, map[string]any{"image_refs": refs})
	resp := map[string]any{"results": results}
	if len(results) == 1 {
		resp["result"] = results[0]
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleLoadAgentImage(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if _, err := s.requireOnlineRuntimeAgent(r.Context(), id); err != nil {
		if errors.Is(err, ErrNotFound) {
			writeError(w, http.StatusNotFound, "NOT_FOUND", "Agent not found", nil)
			return
		}
		writeError(w, http.StatusBadRequest, "AGENT_UNAVAILABLE", err.Error(), nil)
		return
	}

	var (
		src      io.Reader
		filename string
	)
	ct := strings.ToLower(r.Header.Get("Content-Type"))
	if strings.HasPrefix(ct, "multipart/form-data") {
		mr, err := r.MultipartReader()
		if err != nil {
			writeError(w, http.StatusBadRequest, "INVALID_MULTIPART", err.Error(), nil)
			return
		}
		for {
			part, pErr := mr.NextPart()
			if errors.Is(pErr, io.EOF) {
				break
			}
			if pErr != nil {
				writeError(w, http.StatusBadRequest, "INVALID_MULTIPART", pErr.Error(), nil)
				return
			}
			if part.FormName() == "file" || part.FileName() != "" {
				filename = part.FileName()
				src = part
				defer part.Close()
				break
			}
			_ = part.Close()
		}
		if src == nil {
			writeError(w, http.StatusBadRequest, "MISSING_FILE", "multipart field 'file' is required", nil)
			return
		}
	} else {
		filename = strings.TrimSpace(r.URL.Query().Get("filename"))
		if filename == "" {
			filename = "image.tar"
		}
		src = r.Body
	}

	maxBytes := s.maxImageUploadBytes()
	bounded := &limitExceededReader{r: src, remaining: maxBytes}

	uploadCtx, cancel := context.WithTimeout(r.Context(), 30*time.Minute)
	defer cancel()

	res, err := s.streamImageReaderToAgent(uploadCtx, id, filename, r.ContentLength, bounded)
	if err != nil {
		if errors.Is(err, errPayloadTooLarge) {
			writeError(w, http.StatusRequestEntityTooLarge, "PAYLOAD_TOO_LARGE", err.Error(), nil)
			return
		}
		writeError(w, http.StatusBadGateway, "IMAGE_LOAD_FAILED", err.Error(), nil)
		return
	}

	s.store.RecordAudit(r.Context(), userFromContext(r).Username, "image.load", id, map[string]any{
		"filename":      filename,
		"loaded_images": res.LoadedImages,
		"bytes":         res.BytesTransferred,
	})
	writeJSON(w, http.StatusOK, map[string]any{"result": res})
}

func (s *Server) handleRemoveAgentImage(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	imageID := strings.TrimSpace(r.PathValue("imageId"))
	if imageID == "" {
		writeError(w, http.StatusBadRequest, "INVALID_INPUT", "imageId is required", nil)
		return
	}
	if _, err := s.requireOnlineRuntimeAgent(r.Context(), id); err != nil {
		if errors.Is(err, ErrNotFound) {
			writeError(w, http.StatusNotFound, "NOT_FOUND", "Agent not found", nil)
			return
		}
		writeError(w, http.StatusBadRequest, "AGENT_UNAVAILABLE", err.Error(), nil)
		return
	}
	force := r.URL.Query().Get("force") == "true" || r.URL.Query().Get("force") == "1"

	callCtx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	var res map[string]any
	if err := s.agents.CallAgent(callCtx, id, protocol.TypeImageRemove, protocol.ImageRemovePayload{
		ImageID: imageID,
		Force:   force,
	}, &res); err != nil {
		writeError(w, http.StatusBadGateway, "IMAGE_REMOVE_FAILED", err.Error(), nil)
		return
	}
	s.store.RecordAudit(r.Context(), userFromContext(r).Username, "image.remove", id, map[string]any{"image_id": imageID, "force": force})
	writeJSON(w, http.StatusOK, map[string]any{"removed": true})
}

func (s *Server) pushRegistryImageToAgent(ctx context.Context, agentID, imageRef string) (protocol.ImageUploadResult, updater.ManifestInfo, error) {
	ag, err := s.requireOnlineRuntimeAgent(ctx, agentID)
	if err != nil {
		return protocol.ImageUploadResult{}, updater.ManifestInfo{}, err
	}
	parsed, err := updater.ParseImageRef(imageRef)
	if err != nil {
		return protocol.ImageUploadResult{}, updater.ManifestInfo{}, err
	}
	creds := s.loadRegistryCredentials(ctx)
	regCreds := findRegistryCreds(parsed.Registry, creds)
	client := s.registryClient()

	pr, pw := io.Pipe()
	pullCtx, cancelPull := context.WithCancel(ctx)
	defer cancelPull()

	type pullOutcome struct {
		info updater.ManifestInfo
		err  error
	}
	pullCh := make(chan pullOutcome, 1)

	logging.SafeGo(s.logger, "hub-registry-pull-"+agentID, func() {
		info, pErr := client.PullImageTar(pullCtx, parsed, ag.OS, ag.Arch, regCreds, pw)
		if pErr != nil {
			_ = pw.CloseWithError(pErr)
		} else {
			_ = pw.Close()
		}
		pullCh <- pullOutcome{info: info, err: pErr}
	})

	uploadRes, upErr := s.streamImageReaderToAgent(ctx, agentID, parsed.DisplayTag()+".tar", 0, pr)
	_ = pr.Close()
	if upErr != nil {
		cancelPull()
		<-pullCh
		return protocol.ImageUploadResult{}, updater.ManifestInfo{}, upErr
	}

	pOut := <-pullCh
	if pOut.err != nil {
		return protocol.ImageUploadResult{}, updater.ManifestInfo{}, pOut.err
	}
	return uploadRes, pOut.info, nil
}

func (s *Server) streamImageReaderToAgent(ctx context.Context, agentID, filename string, totalBytes int64, r io.Reader) (protocol.ImageUploadResult, error) {
	if _, err := s.requireOnlineRuntimeAgent(ctx, agentID); err != nil {
		return protocol.ImageUploadResult{}, err
	}
	if r == nil {
		return protocol.ImageUploadResult{}, errors.New("image stream reader is nil")
	}

	br := bufio.NewReaderSize(r, 64*1024)
	magic, peekErr := br.Peek(4)
	if peekErr != nil && !errors.Is(peekErr, io.EOF) && !errors.Is(peekErr, bufio.ErrBufferFull) {
		return protocol.ImageUploadResult{}, fmt.Errorf("read image stream header: %w", peekErr)
	}
	if len(magic) == 0 {
		return protocol.ImageUploadResult{}, errors.New("image archive is empty")
	}

	archiveFormat, alreadyCompressed := detectArchiveFormat(magic, filename)
	uploadID := uuid.NewString()

	startCtx, startCancel := context.WithTimeout(ctx, 30*time.Second)
	var startAck map[string]any
	err := s.agents.CallAgent(startCtx, agentID, protocol.TypeImageUploadStart, protocol.ImageUploadStartPayload{
		UploadID:      uploadID,
		Filename:      filename,
		TotalBytes:    totalBytes,
		ChunkSize:     defaultImageChunkSize,
		ArchiveFormat: archiveFormat,
	}, &startAck)
	startCancel()
	if err != nil {
		return protocol.ImageUploadResult{}, fmt.Errorf("start image upload on agent: %w", err)
	}

	finished := false
	defer func() {
		if finished {
			return
		}
		abCtx, abCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer abCancel()
		var abRes map[string]any
		_ = s.agents.CallAgent(abCtx, agentID, protocol.TypeImageUploadAbort, protocol.ImageUploadAbortPayload{
			UploadID: uploadID,
			Reason:   "hub upload cancelled or failed",
		}, &abRes)
	}()

	var zEnc *zstd.Encoder
	if !alreadyCompressed {
		enc, zErr := zstd.NewWriter(nil, zstd.WithEncoderLevel(zstd.SpeedFastest))
		if zErr == nil {
			zEnc = enc
			defer zEnc.Close()
		}
	}

	buf := make([]byte, defaultImageChunkSize)
	rawHash := sha256.New()
	var (
		seq          uint64
		bytesSent    int64
		lastProgress = time.Now()
	)

	s.agents.Broadcast("image.upload.progress", map[string]any{
		"upload_id":   uploadID,
		"agent_id":    agentID,
		"filename":    filename,
		"bytes_sent":  0,
		"total_bytes": totalBytes,
		"phase":       "streaming",
	})

	for {
		n, rErr := readChunkFull(br, buf)
		if n > 0 {
			chunkRaw := buf[:n]
			_, _ = rawHash.Write(chunkRaw)
			bytesSent += int64(n)

			wireData := chunkRaw
			compressed := false
			if zEnc != nil {
				packed := zEnc.EncodeAll(chunkRaw, nil)
				if len(packed) < len(chunkRaw) {
					wireData = packed
					compressed = true
				}
			}

			cSum := sha256.Sum256(wireData)
			cCtx, cCancel := context.WithTimeout(ctx, 60*time.Second)
			var ack protocol.ImageUploadAck
			cErr := s.agents.CallAgent(cCtx, agentID, protocol.TypeImageUploadChunk, protocol.ImageUploadChunkPayload{
				UploadID:   uploadID,
				Seq:        seq,
				Data:       wireData,
				SHA256:     hex.EncodeToString(cSum[:]),
				Compressed: compressed,
			}, &ack)
			cCancel()
			if cErr != nil {
				return protocol.ImageUploadResult{}, fmt.Errorf("send chunk %d: %w", seq, cErr)
			}
			seq++

			if time.Since(lastProgress) >= 500*time.Millisecond {
				lastProgress = time.Now()
				s.agents.Broadcast("image.upload.progress", map[string]any{
					"upload_id":   uploadID,
					"agent_id":    agentID,
					"filename":    filename,
					"bytes_sent":  bytesSent,
					"total_bytes": totalBytes,
					"phase":       "streaming",
				})
			}
		}
		if errors.Is(rErr, io.EOF) {
			break
		}
		if rErr != nil {
			return protocol.ImageUploadResult{}, fmt.Errorf("read image archive: %w", rErr)
		}
	}

	rawSumHex := hex.EncodeToString(rawHash.Sum(nil))
	finCtx, finCancel := context.WithTimeout(ctx, 10*time.Minute)
	defer finCancel()
	var res protocol.ImageUploadResult
	if err := s.agents.CallAgent(finCtx, agentID, protocol.TypeImageUploadFinish, protocol.ImageUploadFinishPayload{
		UploadID:       uploadID,
		TotalChunks:    seq,
		ExpectedSHA256: rawSumHex,
	}, &res); err != nil {
		return protocol.ImageUploadResult{}, fmt.Errorf("finalize image load on agent: %w", err)
	}
	finished = true

	s.agents.Broadcast("image.upload.progress", map[string]any{
		"upload_id":     uploadID,
		"agent_id":      agentID,
		"filename":      filename,
		"bytes_sent":    bytesSent,
		"total_bytes":   totalBytes,
		"phase":         "done",
		"loaded_images": res.LoadedImages,
	})
	return res, nil
}

func readChunkFull(r io.Reader, buf []byte) (int, error) {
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

func detectArchiveFormat(magic []byte, filename string) (format string, alreadyCompressed bool) {
	if len(magic) >= 2 && magic[0] == 0x1f && magic[1] == 0x8b {
		return "gzip", true
	}
	if len(magic) >= 4 && magic[0] == 0x28 && magic[1] == 0xb5 && magic[2] == 0x2f && magic[3] == 0xfd {
		return "zstd", true
	}
	if len(magic) >= 4 && magic[0] == 0xfd && magic[1] == 0x37 && magic[2] == 0x7a && magic[3] == 0x58 {
		return "xz", true
	}
	if len(magic) >= 3 && magic[0] == 0x42 && magic[1] == 0x5a && magic[2] == 0x68 {
		return "bzip2", true
	}
	lower := strings.ToLower(filename)
	switch {
	case strings.HasSuffix(lower, ".tar.gz"), strings.HasSuffix(lower, ".tgz"):
		return "gzip", true
	case strings.HasSuffix(lower, ".tar.zst"), strings.HasSuffix(lower, ".tzst"):
		return "zstd", true
	default:
		return "tar", false
	}
}

type limitExceededReader struct {
	r         io.Reader
	remaining int64
}

func (l *limitExceededReader) Read(p []byte) (int, error) {
	if l.remaining <= 0 {
		var probe [1]byte
		n, err := l.r.Read(probe[:])
		if n > 0 {
			return 0, errPayloadTooLarge
		}
		if err != nil {
			return 0, err
		}
		return 0, io.EOF
	}
	if int64(len(p)) > l.remaining {
		p = p[:l.remaining]
	}
	n, err := l.r.Read(p)
	l.remaining -= int64(n)
	return n, err
}
