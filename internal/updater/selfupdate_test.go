package updater

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

type fakeContainerOps struct {
	mu               sync.Mutex
	containers       map[string]InspectedAgentContainer
	createErr        error
	removedRollbacks []string
	startedNames     []string
}

func (f *fakeContainerOps) InspectAgentContainer(_ context.Context, target string) (InspectedAgentContainer, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.containers {
		if c.ID == target || c.Name == target {
			return c, nil
		}
	}
	return InspectedAgentContainer{}, errors.New("container not found")
}

func (f *fakeContainerOps) RenameContainer(_ context.Context, idOrName, newName string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for k, c := range f.containers {
		if c.ID == idOrName || c.Name == idOrName {
			c.Name = newName
			f.containers[k] = c
			return nil
		}
	}
	return errors.New("rename target missing")
}

func (f *fakeContainerOps) StopContainer(_ context.Context, idOrName string, _ int) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for k, c := range f.containers {
		if c.ID == idOrName || c.Name == idOrName {
			c.Running = false
			f.containers[k] = c
			return nil
		}
	}
	return nil
}

func (f *fakeContainerOps) CreateAndStartReplacement(_ context.Context, orig InspectedAgentContainer, newImage string) (string, error) {
	if f.createErr != nil {
		return "", f.createErr
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	next := orig
	next.ID = "cid-new-2"
	next.Image = newImage
	next.Running = true
	f.containers[next.ID] = next
	return next.ID, nil
}

func (f *fakeContainerOps) StartContainer(_ context.Context, idOrName string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for k, c := range f.containers {
		if c.ID == idOrName || c.Name == idOrName {
			c.Running = true
			f.containers[k] = c
			f.startedNames = append(f.startedNames, c.Name)
			return nil
		}
	}
	return errors.New("start target missing")
}

func (f *fakeContainerOps) RemoveContainer(_ context.Context, idOrName string, _ bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for k, c := range f.containers {
		if c.ID == idOrName || c.Name == idOrName {
			if c.Name == "pierward-agent-rollback" {
				f.removedRollbacks = append(f.removedRollbacks, c.ID)
			}
			delete(f.containers, k)
			return nil
		}
	}
	return nil
}

func TestRunContainerSelfUpdateSuccessAndAutoRollback(t *testing.T) {
	if _, err := RunContainerSelfUpdate(context.Background(), nil, ContainerSelfUpdateOptions{}); err == nil {
		t.Fatal("expected error for nil ContainerOps")
	}

	// 1. Success path with readiness marker
	dataDir := t.TempDir()
	ops := &fakeContainerOps{
		containers: map[string]InspectedAgentContainer{
			"cid-old-1": {ID: "cid-old-1", Name: "pierward-agent", Image: "ghcr.io/pierward/pierward-agent:0.1.0", Running: true},
		},
	}

	go func() {
		time.Sleep(40 * time.Millisecond)
		_ = WriteReadyMarker(dataDir, "0.2.0")
	}()

	res, err := RunContainerSelfUpdate(context.Background(), ops, ContainerSelfUpdateOptions{
		TargetContainer: "cid-old-1",
		NewImage:        "ghcr.io/pierward/pierward-agent:0.2.0",
		TargetVersion:   "0.2.0",
		DataDir:         dataDir,
		Timeout:         2 * time.Second,
		PollInterval:    20 * time.Millisecond,
	})
	if err != nil || res.Status != "updated" || len(ops.removedRollbacks) != 1 {
		t.Fatalf("expected successful container self-update, got res=%+v err=%v", res, err)
	}

	// 2. Timeout -> automatic rollback restores original container name & starts it
	timeoutDataDir := t.TempDir()
	opsTimeout := &fakeContainerOps{
		containers: map[string]InspectedAgentContainer{
			"cid-old-1": {ID: "cid-old-1", Name: "pierward-agent", Image: "ghcr.io/pierward/pierward-agent:0.1.0", Running: true},
		},
	}
	resTimeout, errTimeout := RunContainerSelfUpdate(context.Background(), opsTimeout, ContainerSelfUpdateOptions{
		TargetContainer: "cid-old-1",
		NewImage:        "ghcr.io/pierward/pierward-agent:bad",
		TargetVersion:   "0.2.1",
		DataDir:         timeoutDataDir,
		Timeout:         80 * time.Millisecond,
		PollInterval:    15 * time.Millisecond,
	})
	if errTimeout == nil || resTimeout.Status != "rolled_back" {
		t.Fatalf("expected rolled_back on timeout, got res=%+v err=%v", resTimeout, errTimeout)
	}
	restored, iErr := opsTimeout.InspectAgentContainer(context.Background(), "cid-old-1")
	if iErr != nil || restored.Name != "pierward-agent" || !restored.Running {
		t.Fatalf("expected old container restored and restarted, got %+v err=%v", restored, iErr)
	}

	// 3. Create failure -> immediate rollback
	opsCreateErr := &fakeContainerOps{
		containers: map[string]InspectedAgentContainer{
			"cid-old-1": {ID: "cid-old-1", Name: "pierward-agent", Running: true},
		},
		createErr: errors.New("boom"),
	}
	resCreateErr, _ := RunContainerSelfUpdate(context.Background(), opsCreateErr, ContainerSelfUpdateOptions{
		TargetContainer: "cid-old-1",
		NewImage:        "img:bad",
	})
	if resCreateErr.Status != "rolled_back" {
		t.Fatalf("expected rollback on create error, got %+v", resCreateErr)
	}
}

func TestBinarySelfUpdateAndRollback(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "pierward-proxy")
	_ = os.WriteFile(exe, []byte("old-binary-v1"), 0o755)

	newContent := []byte("new-binary-v2")
	sum := sha256.Sum256(newContent)
	sumHex := hex.EncodeToString(sum[:])

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(newContent)
	}))
	defer srv.Close()

	// Wrong checksum rejected without touching exe
	if err := ApplyBinarySelfUpdate(context.Background(), exe, srv.URL, "deadbeef"); err == nil {
		t.Fatal("expected sha256 mismatch error")
	}
	cur, _ := os.ReadFile(exe)
	if string(cur) != "old-binary-v1" {
		t.Fatalf("original binary altered on failed checksum: %s", string(cur))
	}

	// Valid checksum swaps atomically and writes .prev
	if err := ApplyBinarySelfUpdate(context.Background(), exe, srv.URL, sumHex); err != nil {
		t.Fatalf("ApplyBinarySelfUpdate: %v", err)
	}
	cur, _ = os.ReadFile(exe)
	if string(cur) != "new-binary-v2" {
		t.Fatalf("expected new binary active, got %s", string(cur))
	}
	if err := RollbackBinarySelfUpdate(exe); err != nil {
		t.Fatalf("RollbackBinarySelfUpdate: %v", err)
	}
	cur, _ = os.ReadFile(exe)
	if string(cur) != "old-binary-v1" {
		t.Fatalf("expected rollback to restore old binary, got %s", string(cur))
	}
}
