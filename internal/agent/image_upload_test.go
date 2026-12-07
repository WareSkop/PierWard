package agent

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"testing"

	"pierward/internal/protocol"
	"pierward/internal/runtime"

	"github.com/klauspost/compress/zstd"
)

func buildTestImageTar(t *testing.T, tag string) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	cfg := []byte(`{"architecture":"amd64","os":"linux"}`)
	cfgSum := sha256.Sum256(cfg)
	cfgName := hex.EncodeToString(cfgSum[:]) + ".json"
	manifest := `[{"Config":"` + cfgName + `","RepoTags":["` + tag + `"],"Layers":[]}]`

	for name, body := range map[string][]byte{
		cfgName:         cfg,
		"manifest.json": []byte(manifest),
	} {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(body))}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(body); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestImageUploadManagerChunkedAndZstd(t *testing.T) {
	ctx := context.Background()
	adapter := runtime.NewMockAdapter()
	mgr := newImageUploadManager(adapter)

	tarData := buildTestImageTar(t, "airgap/demo:1.0")
	// Add padding after tar EOF to exercise multi-chunk streaming
	rawPayload := append(append([]byte(nil), tarData...), bytes.Repeat([]byte{0}, 128*1024)...)
	rawSum := sha256.Sum256(rawPayload)
	rawSumHex := hex.EncodeToString(rawSum[:])

	if _, err := mgr.Start(ctx, protocol.ImageUploadStartPayload{UploadID: "up-1", Filename: "demo.tar"}); err != nil {
		t.Fatalf("Start failed: %v", err)
	}

	enc, err := zstd.NewWriter(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer enc.Close()

	chunkSize := 48 * 1024
	var seq uint64
	for off := 0; off < len(rawPayload); off += chunkSize {
		end := off + chunkSize
		if end > len(rawPayload) {
			end = len(rawPayload)
		}
		wire := enc.EncodeAll(rawPayload[off:end], nil)
		cSum := sha256.Sum256(wire)
		ack, cErr := mgr.WriteChunk(ctx, protocol.ImageUploadChunkPayload{
			UploadID:   "up-1",
			Seq:        seq,
			Data:       wire,
			SHA256:     hex.EncodeToString(cSum[:]),
			Compressed: true,
		})
		if cErr != nil {
			t.Fatalf("WriteChunk seq=%d failed: %v", seq, cErr)
		}
		if ack.Seq != seq {
			t.Fatalf("unexpected ack seq: got %d want %d", ack.Seq, seq)
		}
		seq++
	}

	res, err := mgr.Finish(ctx, protocol.ImageUploadFinishPayload{
		UploadID:       "up-1",
		TotalChunks:    seq,
		ExpectedSHA256: rawSumHex,
	})
	if err != nil {
		t.Fatalf("Finish failed: %v", err)
	}
	if len(res.LoadedImages) != 1 || res.LoadedImages[0] != "airgap/demo:1.0" {
		t.Fatalf("unexpected loaded images: %+v", res)
	}

	imgs, err := adapter.ListImages(ctx)
	if err != nil || len(imgs) != 1 || imgs[0].RepoTags[0] != "airgap/demo:1.0" {
		t.Fatalf("MockAdapter ListImages mismatch: imgs=%+v err=%v", imgs, err)
	}
}

func TestImageUploadManagerZstdArchiveAndErrorPaths(t *testing.T) {
	ctx := context.Background()
	adapter := runtime.NewMockAdapter()
	mgr := newImageUploadManager(adapter)

	tarData := buildTestImageTar(t, "airgap/zstd:2.0")
	enc, _ := zstd.NewWriter(nil)
	defer enc.Close()
	zstdArchive := enc.EncodeAll(tarData, nil)

	// 1. .tar.zst on-the-fly archive decompression
	if _, err := mgr.Start(ctx, protocol.ImageUploadStartPayload{UploadID: "up-zst", ArchiveFormat: "zstd"}); err != nil {
		t.Fatal(err)
	}
	cSum := sha256.Sum256(zstdArchive)
	if _, err := mgr.WriteChunk(ctx, protocol.ImageUploadChunkPayload{
		UploadID: "up-zst",
		Seq:      0,
		Data:     zstdArchive,
		SHA256:   hex.EncodeToString(cSum[:]),
	}); err != nil {
		t.Fatalf("WriteChunk zstd archive failed: %v", err)
	}
	res, err := mgr.Finish(ctx, protocol.ImageUploadFinishPayload{UploadID: "up-zst", TotalChunks: 1})
	if err != nil || len(res.LoadedImages) != 1 || res.LoadedImages[0] != "airgap/zstd:2.0" {
		t.Fatalf("zstd archive finish failed: res=%+v err=%v", res, err)
	}

	// 2. Out-of-order seq & bad chunk SHA-256 & concurrency limit
	if _, err := mgr.Start(ctx, protocol.ImageUploadStartPayload{UploadID: "up-a"}); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.Start(ctx, protocol.ImageUploadStartPayload{UploadID: "up-b"}); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.Start(ctx, protocol.ImageUploadStartPayload{UploadID: "up-c"}); err == nil {
		t.Fatalf("expected concurrency limit error on 3rd parallel upload")
	}

	if _, err := mgr.WriteChunk(ctx, protocol.ImageUploadChunkPayload{UploadID: "up-a", Seq: 1, Data: []byte("abc")}); err == nil {
		t.Fatalf("expected out-of-order seq error")
	}
	if _, err := mgr.WriteChunk(ctx, protocol.ImageUploadChunkPayload{
		UploadID: "up-a",
		Seq:      0,
		Data:     []byte("abc"),
		SHA256:   "0000000000000000",
	}); err == nil {
		t.Fatalf("expected chunk sha256 mismatch error")
	}

	mgr.AbortAll()
}
