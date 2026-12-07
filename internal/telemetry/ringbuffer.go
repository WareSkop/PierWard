package telemetry

import (
	"encoding/json"
	"sync"

	"pierward/internal/protocol"
)

// DefaultOfflineBufferBytes bounds the agent's offline telemetry ringbuffer to 32 MiB.
const DefaultOfflineBufferBytes = 32 * 1024 * 1024

type bufferedEnvelope struct {
	env       protocol.Envelope
	sizeBytes int
}

// RingBuffer is a thread-safe byte-bounded FIFO buffer for telemetry envelopes while the agent is offline.
type RingBuffer struct {
	mu           sync.Mutex
	maxBytes     int
	usedBytes    int
	droppedCount int64
	items        []bufferedEnvelope
}

// NewRingBuffer creates a byte-bounded FIFO ring buffer. If maxBytes <= 0, DefaultOfflineBufferBytes is used.
func NewRingBuffer(maxBytes int) *RingBuffer {
	if maxBytes <= 0 {
		maxBytes = DefaultOfflineBufferBytes
	}
	return &RingBuffer{maxBytes: maxBytes}
}

func estimateEnvelopeSize(env protocol.Envelope) int {
	raw, err := json.Marshal(env)
	if err != nil {
		return len(env.Payload) + len(env.Type) + len(env.ID) + 64
	}
	if len(raw) == 0 {
		return 1
	}
	return len(raw)
}

// Push appends an envelope to the buffer, evicting oldest entries FIFO if maxBytes would be exceeded.
// Returns true if enqueued, or false if the single item exceeds maxBytes on its own.
func (rb *RingBuffer) Push(env protocol.Envelope) bool {
	if rb == nil {
		return false
	}
	size := estimateEnvelopeSize(env)

	rb.mu.Lock()
	defer rb.mu.Unlock()

	if size > rb.maxBytes {
		rb.droppedCount++
		return false
	}

	for rb.usedBytes+size > rb.maxBytes && len(rb.items) > 0 {
		evicted := rb.items[0]
		rb.items[0] = bufferedEnvelope{}
		rb.items = rb.items[1:]
		rb.usedBytes -= evicted.sizeBytes
		if rb.usedBytes < 0 {
			rb.usedBytes = 0
		}
		rb.droppedCount++
	}

	rb.items = append(rb.items, bufferedEnvelope{env: env, sizeBytes: size})
	rb.usedBytes += size
	return true
}

// PopBatch removes and returns up to maxItems envelopes in FIFO order.
func (rb *RingBuffer) PopBatch(maxItems int) []protocol.Envelope {
	if rb == nil || maxItems <= 0 {
		return nil
	}

	rb.mu.Lock()
	defer rb.mu.Unlock()

	if len(rb.items) == 0 {
		return nil
	}
	n := maxItems
	if n > len(rb.items) {
		n = len(rb.items)
	}

	out := make([]protocol.Envelope, n)
	for i := 0; i < n; i++ {
		out[i] = rb.items[i].env
		rb.usedBytes -= rb.items[i].sizeBytes
		rb.items[i] = bufferedEnvelope{}
	}
	if rb.usedBytes < 0 {
		rb.usedBytes = 0
	}
	rb.items = rb.items[n:]
	if len(rb.items) == 0 {
		rb.items = nil
		rb.usedBytes = 0
	}
	return out
}

// RequeueFront restores unsent envelopes to the front of the buffer while honoring maxBytes.
func (rb *RingBuffer) RequeueFront(items []protocol.Envelope) {
	if rb == nil || len(items) == 0 {
		return
	}

	rb.mu.Lock()
	defer rb.mu.Unlock()

	prep := make([]bufferedEnvelope, 0, len(items))
	prepBytes := 0
	for _, env := range items {
		sz := estimateEnvelopeSize(env)
		if sz > rb.maxBytes {
			rb.droppedCount++
			continue
		}
		prep = append(prep, bufferedEnvelope{env: env, sizeBytes: sz})
		prepBytes += sz
	}
	if len(prep) == 0 {
		return
	}

	combined := make([]bufferedEnvelope, 0, len(prep)+len(rb.items))
	combined = append(combined, prep...)
	combined = append(combined, rb.items...)
	total := prepBytes + rb.usedBytes

	for total > rb.maxBytes && len(combined) > 0 {
		evicted := combined[0]
		combined[0] = bufferedEnvelope{}
		combined = combined[1:]
		total -= evicted.sizeBytes
		rb.droppedCount++
	}
	if total < 0 {
		total = 0
	}
	rb.items = combined
	rb.usedBytes = total
}

// Len returns the number of buffered envelopes.
func (rb *RingBuffer) Len() int {
	if rb == nil {
		return 0
	}
	rb.mu.Lock()
	defer rb.mu.Unlock()
	return len(rb.items)
}

// UsedBytes returns the current byte footprint inside the buffer.
func (rb *RingBuffer) UsedBytes() int {
	if rb == nil {
		return 0
	}
	rb.mu.Lock()
	defer rb.mu.Unlock()
	return rb.usedBytes
}

// DroppedCount returns the total number of items evicted or rejected due to size limits.
func (rb *RingBuffer) DroppedCount() int64 {
	if rb == nil {
		return 0
	}
	rb.mu.Lock()
	defer rb.mu.Unlock()
	return rb.droppedCount
}
