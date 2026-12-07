package agent

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"log/slog"
	"strings"
	"sync"
	"time"

	"pierward/internal/logging"
	"pierward/internal/protocol"
	"pierward/internal/runtime"

	"github.com/klauspost/compress/zstd"
)

const (
	defaultMaxConcurrentUploads = 2
	defaultUploadIdleTimeout    = 5 * time.Minute
)

type loadOutcome struct {
	res runtime.ImageLoadResult
	err error
}

type imageUploadSession struct {
	uploadID     string
	startedAt    time.Time
	lastActivity time.Time
	pw           *io.PipeWriter
	cancel       context.CancelFunc
	doneCh       chan loadOutcome

	mu            sync.Mutex
	nextSeq       uint64
	bytesReceived int64
	hash          hash.Hash
	closed        bool
}

type imageUploadManager struct {
	adapter       runtime.RuntimeAdapter
	maxConcurrent int
	idleTimeout   time.Duration

	mu       sync.Mutex
	sessions map[string]*imageUploadSession
}

func newImageUploadManager(adapter runtime.RuntimeAdapter) *imageUploadManager {
	return &imageUploadManager{
		adapter:       adapter,
		maxConcurrent: defaultMaxConcurrentUploads,
		idleTimeout:   defaultUploadIdleTimeout,
		sessions:      make(map[string]*imageUploadSession),
	}
}

func (m *imageUploadManager) Start(rootCtx context.Context, req protocol.ImageUploadStartPayload) (map[string]any, error) {
	if m.adapter == nil {
		return nil, errors.New("runtime adapter is nil")
	}
	uploadID := strings.TrimSpace(req.UploadID)
	if uploadID == "" {
		return nil, errors.New("upload_id is required")
	}

	m.evictIdle()

	m.mu.Lock()
	if _, exists := m.sessions[uploadID]; exists {
		m.mu.Unlock()
		return nil, fmt.Errorf("upload session %q already exists", uploadID)
	}
	if len(m.sessions) >= m.maxConcurrent {
		m.mu.Unlock()
		return nil, fmt.Errorf("too many concurrent image uploads (max %d)", m.maxConcurrent)
	}

	pr, pw := io.Pipe()
	uploadCtx, cancel := context.WithCancel(rootCtx)
	now := time.Now()
	sess := &imageUploadSession{
		uploadID:     uploadID,
		startedAt:    now,
		lastActivity: now,
		pw:           pw,
		cancel:       cancel,
		doneCh:       make(chan loadOutcome, 1),
		hash:         sha256.New(),
	}
	m.sessions[uploadID] = sess
	m.mu.Unlock()

	logging.SafeGo(slog.Default(), "agent-image-load-"+uploadID, func() {
		defer pr.Close()
		reader, zDec, rErr := wrapArchiveStreamReader(pr, req.ArchiveFormat)
		if rErr != nil {
			_ = pr.CloseWithError(rErr)
			sess.doneCh <- loadOutcome{err: rErr}
			return
		}
		if zDec != nil {
			defer zDec.Close()
		}
		res, err := m.adapter.LoadImage(uploadCtx, reader)
		if err != nil {
			_ = pr.CloseWithError(err)
		}
		sess.doneCh <- loadOutcome{res: res, err: err}
	})

	return map[string]any{
		"upload_id": uploadID,
		"accepted":  true,
	}, nil
}

// wrapArchiveStreamReader peeks the stream header and transparently decompresses zstd-compressed tar archives
// because older Docker/Podman engines do not natively accept zstd in POST /images/load.
func wrapArchiveStreamReader(pr io.Reader, hint string) (io.Reader, *zstd.Decoder, error) {
	br := bufio.NewReaderSize(pr, 64*1024)
	magic, err := br.Peek(4)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, bufio.ErrBufferFull) {
		return nil, nil, fmt.Errorf("peek archive stream: %w", err)
	}
	isZstd := strings.EqualFold(strings.TrimSpace(hint), "zstd") ||
		(len(magic) >= 4 && magic[0] == 0x28 && magic[1] == 0xb5 && magic[2] == 0x2f && magic[3] == 0xfd)
	if isZstd {
		dec, dErr := zstd.NewReader(br)
		if dErr != nil {
			return nil, nil, fmt.Errorf("init zstd archive decoder: %w", dErr)
		}
		return dec, dec, nil
	}
	return br, nil, nil
}

func (m *imageUploadManager) WriteChunk(ctx context.Context, req protocol.ImageUploadChunkPayload) (protocol.ImageUploadAck, error) {
	uploadID := strings.TrimSpace(req.UploadID)
	sess, ok := m.getSession(uploadID)
	if !ok {
		return protocol.ImageUploadAck{}, fmt.Errorf("upload session %q not found", uploadID)
	}

	if req.SHA256 != "" {
		sum := sha256.Sum256(req.Data)
		got := hex.EncodeToString(sum[:])
		if !strings.EqualFold(got, strings.TrimSpace(req.SHA256)) {
			m.Abort(uploadID, "chunk sha256 mismatch")
			return protocol.ImageUploadAck{}, fmt.Errorf("chunk %d sha256 mismatch", req.Seq)
		}
	}

	payload := req.Data
	if req.Compressed {
		dec, err := zstd.NewReader(nil)
		if err != nil {
			m.Abort(uploadID, "zstd init failed")
			return protocol.ImageUploadAck{}, err
		}
		unpacked, uErr := dec.DecodeAll(req.Data, nil)
		dec.Close()
		if uErr != nil {
			m.Abort(uploadID, "zstd decode failed")
			return protocol.ImageUploadAck{}, fmt.Errorf("decompress chunk %d: %w", req.Seq, uErr)
		}
		payload = unpacked
	}

	sess.mu.Lock()
	defer sess.mu.Unlock()

	if sess.closed {
		return protocol.ImageUploadAck{}, fmt.Errorf("upload session %q is closed", uploadID)
	}
	if req.Seq != sess.nextSeq {
		return protocol.ImageUploadAck{}, fmt.Errorf("out-of-order chunk seq %d (expected %d)", req.Seq, sess.nextSeq)
	}

	// Check if the underlying engine LoadImage already failed before writing more data
	select {
	case out := <-sess.doneCh:
		sess.doneCh <- out
		if out.err != nil {
			return protocol.ImageUploadAck{}, out.err
		}
		return protocol.ImageUploadAck{}, errors.New("image load finished unexpectedly")
	case <-ctx.Done():
		return protocol.ImageUploadAck{}, ctx.Err()
	default:
	}

	if len(payload) > 0 {
		if _, err := sess.pw.Write(payload); err != nil {
			select {
			case out := <-sess.doneCh:
				sess.doneCh <- out
				if out.err != nil {
					return protocol.ImageUploadAck{}, out.err
				}
			default:
			}
			return protocol.ImageUploadAck{}, fmt.Errorf("write image chunk %d to engine: %w", req.Seq, err)
		}
		_, _ = sess.hash.Write(payload)
		sess.bytesReceived += int64(len(payload))
	}

	sess.nextSeq++
	sess.lastActivity = time.Now()

	return protocol.ImageUploadAck{
		UploadID:      uploadID,
		Seq:           req.Seq,
		BytesReceived: sess.bytesReceived,
	}, nil
}

func (m *imageUploadManager) Finish(ctx context.Context, req protocol.ImageUploadFinishPayload) (protocol.ImageUploadResult, error) {
	uploadID := strings.TrimSpace(req.UploadID)
	sess, ok := m.takeSession(uploadID)
	if !ok {
		return protocol.ImageUploadResult{}, fmt.Errorf("upload session %q not found", uploadID)
	}

	sess.mu.Lock()
	if sess.closed {
		sess.mu.Unlock()
		return protocol.ImageUploadResult{}, fmt.Errorf("upload session %q already closed", uploadID)
	}
	sess.closed = true
	gotSeq := sess.nextSeq
	bytesTotal := sess.bytesReceived
	sumHex := hex.EncodeToString(sess.hash.Sum(nil))
	if gotSeq != req.TotalChunks {
		_ = sess.pw.CloseWithError(fmt.Errorf("chunk count mismatch: got %d, want %d", gotSeq, req.TotalChunks))
		sess.cancel()
		sess.mu.Unlock()
		return protocol.ImageUploadResult{}, fmt.Errorf("chunk count mismatch: got %d, want %d", gotSeq, req.TotalChunks)
	}
	if req.ExpectedSHA256 != "" && !strings.EqualFold(sumHex, strings.TrimSpace(req.ExpectedSHA256)) {
		_ = sess.pw.CloseWithError(errors.New("overall sha256 mismatch"))
		sess.cancel()
		sess.mu.Unlock()
		return protocol.ImageUploadResult{}, fmt.Errorf("overall sha256 mismatch: got %s, want %s", sumHex, req.ExpectedSHA256)
	}
	_ = sess.pw.Close()
	sess.mu.Unlock()

	defer sess.cancel()

	select {
	case out := <-sess.doneCh:
		if out.err != nil {
			return protocol.ImageUploadResult{}, out.err
		}
		return protocol.ImageUploadResult{
			UploadID:         uploadID,
			LoadedImages:     out.res.LoadedImages,
			Output:           out.res.Output,
			BytesTransferred: bytesTotal,
			SHA256:           sumHex,
			DurationMs:       time.Since(sess.startedAt).Milliseconds(),
		}, nil
	case <-ctx.Done():
		return protocol.ImageUploadResult{}, ctx.Err()
	}
}

func (m *imageUploadManager) Abort(uploadID, reason string) error {
	uploadID = strings.TrimSpace(uploadID)
	if uploadID == "" {
		return nil
	}
	sess, ok := m.takeSession(uploadID)
	if !ok {
		return nil
	}
	if reason == "" {
		reason = "aborted"
	}
	sess.mu.Lock()
	if !sess.closed {
		sess.closed = true
		_ = sess.pw.CloseWithError(errors.New(reason))
	}
	sess.mu.Unlock()
	sess.cancel()
	return nil
}

func (m *imageUploadManager) AbortAll() {
	m.mu.Lock()
	all := make([]*imageUploadSession, 0, len(m.sessions))
	for id, s := range m.sessions {
		all = append(all, s)
		delete(m.sessions, id)
	}
	m.mu.Unlock()

	for _, s := range all {
		s.mu.Lock()
		if !s.closed {
			s.closed = true
			_ = s.pw.CloseWithError(errors.New("agent transport disconnected"))
		}
		s.mu.Unlock()
		s.cancel()
	}
}

func (m *imageUploadManager) getSession(uploadID string) (*imageUploadSession, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.sessions[uploadID]
	return s, ok
}

func (m *imageUploadManager) takeSession(uploadID string) (*imageUploadSession, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.sessions[uploadID]
	if ok {
		delete(m.sessions, uploadID)
	}
	return s, ok
}

func (m *imageUploadManager) evictIdle() {
	if m.idleTimeout <= 0 {
		return
	}
	cutoff := time.Now().Add(-m.idleTimeout)
	var expired []*imageUploadSession

	m.mu.Lock()
	for id, s := range m.sessions {
		s.mu.Lock()
		idle := s.lastActivity.Before(cutoff)
		s.mu.Unlock()
		if idle {
			expired = append(expired, s)
			delete(m.sessions, id)
		}
	}
	m.mu.Unlock()

	for _, s := range expired {
		s.mu.Lock()
		if !s.closed {
			s.closed = true
			_ = s.pw.CloseWithError(errors.New("upload session timed out"))
		}
		s.mu.Unlock()
		s.cancel()
	}
}
