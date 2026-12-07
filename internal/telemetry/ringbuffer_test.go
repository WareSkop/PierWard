package telemetry

import (
	"fmt"
	"sync"
	"testing"

	"pierward/internal/protocol"
)

func TestRingBufferFIFOEvictionAndRequeue(t *testing.T) {
	// nil safety
	var nilRB *RingBuffer
	if nilRB.Push(protocol.Envelope{}) {
		t.Fatal("nil Push should return false")
	}
	if nilRB.PopBatch(5) != nil || nilRB.Len() != 0 || nilRB.UsedBytes() != 0 || nilRB.DroppedCount() != 0 {
		t.Fatal("nil accessors should return zero values")
	}
	nilRB.RequeueFront([]protocol.Envelope{{ID: "x"}})

	// Default capacity when <= 0
	defRB := NewRingBuffer(0)
	if defRB.maxBytes != DefaultOfflineBufferBytes {
		t.Fatalf("expected default maxBytes %d, got %d", DefaultOfflineBufferBytes, defRB.maxBytes)
	}

	env1, _ := protocol.NewEnvelope("agent-1", "hub", protocol.TypeLogsBatch, map[string]string{"msg": "first"})
	env2, _ := protocol.NewEnvelope("agent-1", "hub", protocol.TypeLogsBatch, map[string]string{"msg": "second"})
	env3, _ := protocol.NewEnvelope("agent-1", "hub", protocol.TypeLogsBatch, map[string]string{"msg": "third"})
	sz := estimateEnvelopeSize(env1)

	// Capacity fits ~2 envelopes, pushing 3rd evicts 1st
	rb := NewRingBuffer(sz*2 + 20)
	if !rb.Push(env1) || !rb.Push(env2) {
		t.Fatal("expected first two pushes to succeed")
	}
	if rb.Len() != 2 {
		t.Fatalf("expected len 2, got %d", rb.Len())
	}
	if !rb.Push(env3) {
		t.Fatal("expected third push to evict oldest and succeed")
	}
	if rb.DroppedCount() != 1 || rb.Len() != 2 {
		t.Fatalf("expected dropped=1 len=2, got dropped=%d len=%d", rb.DroppedCount(), rb.Len())
	}

	// Single item exceeding maxBytes gets rejected and increments DroppedCount
	huge, _ := protocol.NewEnvelope("agent-1", "hub", protocol.TypeLogsBatch, map[string]string{"blob": string(make([]byte, sz*5))})
	if rb.Push(huge) {
		t.Fatal("oversized item should not be buffered")
	}
	if rb.DroppedCount() != 2 {
		t.Fatalf("expected dropped=2, got %d", rb.DroppedCount())
	}

	// PopBatch & RequeueFront preserve order
	batch := rb.PopBatch(1)
	if len(batch) != 1 || batch[0].ID != env2.ID {
		t.Fatalf("expected env2 first, got %+v", batch)
	}
	rb.RequeueFront(batch)
	all := rb.PopBatch(10)
	if len(all) != 2 || all[0].ID != env2.ID || all[1].ID != env3.ID {
		t.Fatalf("unexpected FIFO order after requeue: %+v", all)
	}
	if rb.Len() != 0 || rb.UsedBytes() != 0 {
		t.Fatalf("expected empty buffer after full pop, got len=%d used=%d", rb.Len(), rb.UsedBytes())
	}

	// Concurrent safety
	conc := NewRingBuffer(1024 * 64)
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 20; i++ {
				e, _ := protocol.NewEnvelope("a", "hub", protocol.TypeMetricsBatch, fmt.Sprintf("%d-%d", id, i))
				conc.Push(e)
				if i%3 == 0 {
					_ = conc.PopBatch(2)
				}
			}
		}(g)
	}
	wg.Wait()
	_ = conc.PopBatch(1000)
}
