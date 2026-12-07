package agent

import (
	"bufio"
	"context"
	"strings"
	"sync"
	"time"

	"pierward/internal/logging"
	"pierward/internal/protocol"
	"pierward/internal/runtime"
)

const (
	defaultLogDiscoverInterval = 5 * time.Second
	defaultLogFlushInterval    = 5 * time.Second
	maxLogBatchBytes           = 256 * 1024
	maxLogBatchCount           = 500
	maxLogLineBytes            = 64 * 1024
)

func (a *Agent) runLogCollector(ctx context.Context) {
	if a.cfg.Adapter == nil {
		return
	}
	discoverInterval := a.cfg.LogDiscoverInterval
	if discoverInterval <= 0 {
		discoverInterval = defaultLogDiscoverInterval
	}
	flushInterval := a.cfg.LogFlushInterval
	if flushInterval <= 0 {
		flushInterval = defaultLogFlushInterval
	}

	entryCh := make(chan protocol.LogBatchEntry, 1024)

	var (
		mu     sync.Mutex
		active = make(map[string]context.CancelFunc)
		lastTS = make(map[string]string)
	)

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		a.runLogFlusher(ctx, entryCh, flushInterval)
	}()

	reconcile := func() {
		listCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		containers, err := a.cfg.Adapter.ListContainers(listCtx, "")
		cancel()
		if err != nil {
			return
		}

		running := make(map[string]runtime.ContainerInfo)
		for _, c := range containers {
			if c.State == "" || strings.EqualFold(c.State, "running") {
				running[c.ID] = c
			}
		}

		mu.Lock()
		for cid, cancelFn := range active {
			if _, ok := running[cid]; !ok {
				cancelFn()
				delete(active, cid)
			}
		}
		for cid, c := range running {
			if _, ok := active[cid]; ok {
				continue
			}
			cCtx, cCancel := context.WithCancel(ctx)
			active[cid] = cCancel
			since := lastTS[cid]
			container := c
			logging.SafeGo(nil, "agent-log-stream-"+cid, func() {
				defer func() {
					cCancel()
					mu.Lock()
					delete(active, cid)
					mu.Unlock()
				}()
				a.streamContainerLogs(cCtx, container, since, entryCh, func(ts string) {
					mu.Lock()
					lastTS[cid] = ts
					mu.Unlock()
				})
			})
		}
		mu.Unlock()
	}

	reconcile()

	ticker := time.NewTicker(discoverInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			mu.Lock()
			for cid, cancelFn := range active {
				cancelFn()
				delete(active, cid)
			}
			mu.Unlock()
			wg.Wait()
			return
		case <-ticker.C:
			reconcile()
		}
	}
}

func (a *Agent) streamContainerLogs(
	ctx context.Context,
	c runtime.ContainerInfo,
	since string,
	out chan<- protocol.LogBatchEntry,
	onTimestamp func(string),
) {
	req := runtime.LogStreamRequest{
		ContainerID: c.ID,
		Follow:      true,
		Timestamps:  true,
	}
	if since != "" {
		req.Since = since
	} else {
		req.Tail = 50
	}

	rc, err := a.cfg.Adapter.StreamLogs(ctx, req)
	if err != nil {
		return
	}
	defer func() { _ = rc.Close() }()

	scanner := bufio.NewScanner(rc)
	scanner.Buffer(make([]byte, 0, 64*1024), 512*1024)
	for scanner.Scan() {
		if ctx.Err() != nil {
			return
		}
		raw := scanner.Text()
		stream, cleaned := parseDockerLogFrame(raw)
		ts, line := extractLogTimestamp(cleaned)
		if len(line) > maxLogLineBytes {
			line = line[:maxLogLineBytes]
		}
		tsStr := ts.UTC().Format(time.RFC3339Nano)
		if onTimestamp != nil {
			onTimestamp(tsStr)
		}
		entry := protocol.LogBatchEntry{
			Timestamp:     tsStr,
			Stream:        stream,
			Line:          line,
			StackName:     c.Stack,
			ContainerID:   c.ID,
			ContainerName: c.Name,
		}
		select {
		case out <- entry:
		case <-ctx.Done():
			return
		}
	}
}

func (a *Agent) runLogFlusher(ctx context.Context, in <-chan protocol.LogBatchEntry, flushInterval time.Duration) {
	ticker := time.NewTicker(flushInterval)
	defer ticker.Stop()

	var batch []protocol.LogBatchEntry
	batchBytes := 0

	flush := func(sendCtx context.Context) {
		if len(batch) == 0 {
			return
		}
		toSend := batch
		batch = nil
		batchBytes = 0
		_ = a.SendLogsBatch(sendCtx, toSend)
	}

	for {
		select {
		case <-ctx.Done():
			// Drain any buffered entries before exiting.
			for {
				select {
				case entry := <-in:
					batch = append(batch, entry)
					batchBytes += len(entry.Line) + 64
					if len(batch) >= maxLogBatchCount || batchBytes >= maxLogBatchBytes {
						flush(context.Background())
					}
				default:
					flush(context.Background())
					return
				}
			}
		case entry := <-in:
			batch = append(batch, entry)
			batchBytes += len(entry.Line) + 64
			if len(batch) >= maxLogBatchCount || batchBytes >= maxLogBatchBytes {
				flush(ctx)
			}
		case <-ticker.C:
			flush(ctx)
		}
	}
}

func parseDockerLogFrame(s string) (stream, line string) {
	stream = "stdout"
	if len(s) >= 8 && (s[0] == 1 || s[0] == 2) && s[1] == 0 && s[2] == 0 && s[3] == 0 {
		if s[0] == 2 {
			stream = "stderr"
		}
		return stream, strings.TrimRight(s[8:], "\r\n")
	}
	return stream, strings.TrimRight(s, "\r\n")
}

func extractLogTimestamp(s string) (time.Time, string) {
	if idx := strings.IndexByte(s, ' '); idx > 0 {
		if parsed, err := time.Parse(time.RFC3339Nano, s[:idx]); err == nil {
			return parsed.UTC(), s[idx+1:]
		}
	}
	return time.Now().UTC(), s
}
