package hub

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"

	"pierward/internal/logging"
)

// CronSchedule represents a parsed 5-field cron expression (minute hour dom month dow).
type CronSchedule struct {
	minutes map[int]bool
	hours   map[int]bool
	doms    map[int]bool
	months  map[int]bool
	dows    map[int]bool
}

// ParseCron parses a standard 5-field cron expression (*, */n, a,b, a-b, a-b/n).
func ParseCron(expr string) (*CronSchedule, error) {
	fields := strings.Fields(strings.TrimSpace(expr))
	if len(fields) != 5 {
		return nil, fmt.Errorf("cron expression must have exactly 5 fields, got %d", len(fields))
	}
	mins, err := parseCronField(fields[0], 0, 59)
	if err != nil {
		return nil, fmt.Errorf("minute field: %w", err)
	}
	hrs, err := parseCronField(fields[1], 0, 23)
	if err != nil {
		return nil, fmt.Errorf("hour field: %w", err)
	}
	doms, err := parseCronField(fields[2], 1, 31)
	if err != nil {
		return nil, fmt.Errorf("day-of-month field: %w", err)
	}
	months, err := parseCronField(fields[3], 1, 12)
	if err != nil {
		return nil, fmt.Errorf("month field: %w", err)
	}
	dows, err := parseCronField(fields[4], 0, 7)
	if err != nil {
		return nil, fmt.Errorf("day-of-week field: %w", err)
	}
	if dows[7] {
		dows[0] = true // 7 and 0 both mean Sunday
		delete(dows, 7)
	}
	return &CronSchedule{
		minutes: mins,
		hours:   hrs,
		doms:    doms,
		months:  months,
		dows:    dows,
	}, nil
}

// Matches reports whether t satisfies all 5 cron fields (in t's location, typically UTC).
func (c *CronSchedule) Matches(t time.Time) bool {
	if c == nil {
		return false
	}
	return c.minutes[t.Minute()] &&
		c.hours[t.Hour()] &&
		c.doms[t.Day()] &&
		c.months[int(t.Month())] &&
		c.dows[int(t.Weekday())]
}

func parseCronField(field string, minVal, maxVal int) (map[int]bool, error) {
	if field == "" {
		return nil, errors.New("empty cron field")
	}
	out := make(map[int]bool)
	for _, part := range strings.Split(field, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			return nil, fmt.Errorf("empty element in %q", field)
		}
		step := 1
		rangePart := part
		if strings.Contains(part, "/") {
			halves := strings.Split(part, "/")
			if len(halves) != 2 {
				return nil, fmt.Errorf("invalid step syntax %q", part)
			}
			rangePart = halves[0]
			s, err := strconv.Atoi(halves[1])
			if err != nil || s <= 0 {
				return nil, fmt.Errorf("invalid step %q", halves[1])
			}
			step = s
		}

		start, end := minVal, maxVal
		if rangePart == "*" {
			// Full range
		} else if strings.Contains(rangePart, "-") {
			bounds := strings.Split(rangePart, "-")
			if len(bounds) != 2 {
				return nil, fmt.Errorf("invalid range %q", rangePart)
			}
			a, err1 := strconv.Atoi(bounds[0])
			b, err2 := strconv.Atoi(bounds[1])
			if err1 != nil || err2 != nil || a < minVal || b > maxVal || a > b {
				return nil, fmt.Errorf("range %q out of [%d..%d]", rangePart, minVal, maxVal)
			}
			start, end = a, b
		} else {
			v, err := strconv.Atoi(rangePart)
			if err != nil || v < minVal || v > maxVal {
				return nil, fmt.Errorf("value %q out of [%d..%d]", rangePart, minVal, maxVal)
			}
			start = v
			if !strings.Contains(part, "/") {
				end = v
			}
		}

		for v := start; v <= end; v += step {
			out[v] = true
		}
	}
	return out, nil
}

// BackupScheduler periodically checks enabled backup policies and dispatches due runs.
type BackupScheduler struct {
	store  *Store
	logger *slog.Logger
	runFn  func(ctx context.Context, policy BackupPolicyRecord, trigger string)

	mu       sync.Mutex
	inFlight map[string]bool
	lastMin  string
}

func NewBackupScheduler(store *Store, logger *slog.Logger, runFn func(ctx context.Context, policy BackupPolicyRecord, trigger string)) *BackupScheduler {
	if logger == nil {
		logger = slog.Default()
	}
	return &BackupScheduler{
		store:    store,
		logger:   logger,
		runFn:    runFn,
		inFlight: make(map[string]bool),
	}
}

// Start launches the 1-minute scheduler loop safely until ctx is canceled.
func (bs *BackupScheduler) Start(ctx context.Context) {
	logging.SafeGo(bs.logger, "backup-scheduler", func() {
		ticker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-ticker.C:
				bs.Tick(ctx, now.UTC())
			}
		}
	})
}

// Tick evaluates all enabled backup policies against now (UTC, truncated to minute) without double-firing.
func (bs *BackupScheduler) Tick(ctx context.Context, now time.Time) {
	if bs.store == nil || bs.runFn == nil {
		return
	}
	nowMin := now.UTC().Truncate(time.Minute)
	minKey := nowMin.Format("2006-01-02T15:04")

	bs.mu.Lock()
	if bs.lastMin == minKey {
		bs.mu.Unlock()
		return
	}
	bs.lastMin = minKey
	bs.mu.Unlock()

	policies, err := bs.store.ListBackupPolicies(ctx)
	if err != nil {
		bs.logger.Warn("backup scheduler failed to list policies", "error", err)
		return
	}

	for _, pol := range policies {
		if !pol.Enabled || strings.TrimSpace(pol.ScheduleCron) == "" {
			continue
		}
		sched, err := ParseCron(pol.ScheduleCron)
		if err != nil {
			bs.logger.Warn("skipping invalid backup policy cron", "policy_id", pol.ID, "cron", pol.ScheduleCron, "error", err)
			continue
		}
		if !sched.Matches(nowMin) {
			continue
		}
		if pol.LastRunAt != "" {
			if lr, pErr := time.Parse(time.RFC3339, pol.LastRunAt); pErr == nil && lr.UTC().Truncate(time.Minute).Equal(nowMin) {
				continue
			}
		}

		bs.mu.Lock()
		if bs.inFlight[pol.ID] {
			bs.mu.Unlock()
			continue
		}
		bs.inFlight[pol.ID] = true
		bs.mu.Unlock()

		policyCopy := pol
		_ = bs.store.UpdateBackupPolicyLastRun(ctx, policyCopy.ID, nowMin.Format(time.RFC3339))
		logging.SafeGo(bs.logger, "scheduled-backup-"+policyCopy.ID, func() {
			defer func() {
				bs.mu.Lock()
				delete(bs.inFlight, policyCopy.ID)
				bs.mu.Unlock()
			}()
			runCtx, cancel := context.WithTimeout(ctx, 2*time.Hour)
			defer cancel()
			bs.runFn(runCtx, policyCopy, "scheduled")
		})
	}
}

// UpdateScheduler periodically checks update policies whose cron expression matches the current minute.
type UpdateScheduler struct {
	store  *Store
	logger *slog.Logger
	runFn  func(ctx context.Context, policy UpdatePolicyRecord)

	mu       sync.Mutex
	inFlight map[string]bool
	lastMin  string
}

func NewUpdateScheduler(store *Store, logger *slog.Logger, runFn func(ctx context.Context, policy UpdatePolicyRecord)) *UpdateScheduler {
	if logger == nil {
		logger = slog.Default()
	}
	return &UpdateScheduler{
		store:    store,
		logger:   logger,
		runFn:    runFn,
		inFlight: make(map[string]bool),
	}
}

func (us *UpdateScheduler) Start(ctx context.Context) {
	logging.SafeGo(us.logger, "update-scheduler", func() {
		ticker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-ticker.C:
				us.Tick(ctx, now.UTC())
			}
		}
	})
}

func (us *UpdateScheduler) Tick(ctx context.Context, now time.Time) {
	if us.store == nil || us.runFn == nil {
		return
	}
	nowMin := now.UTC().Truncate(time.Minute)
	minKey := nowMin.Format("2006-01-02T15:04")

	us.mu.Lock()
	if us.lastMin == minKey {
		us.mu.Unlock()
		return
	}
	us.lastMin = minKey
	us.mu.Unlock()

	policies, err := us.store.ListUpdatePolicies(ctx)
	if err != nil {
		us.logger.Warn("update scheduler failed to list policies", "error", err)
		return
	}
	for _, pol := range policies {
		if pol.Mode == "" || pol.Mode == "off" || strings.TrimSpace(pol.ScheduleCron) == "" {
			continue
		}
		sched, err := ParseCron(pol.ScheduleCron)
		if err != nil {
			us.logger.Warn("skipping invalid update policy cron", "stack_id", pol.StackID, "cron", pol.ScheduleCron, "error", err)
			continue
		}
		if !sched.Matches(nowMin) {
			continue
		}
		us.mu.Lock()
		if us.inFlight[pol.StackID] {
			us.mu.Unlock()
			continue
		}
		us.inFlight[pol.StackID] = true
		us.mu.Unlock()

		polCopy := pol
		_ = us.store.UpdateUpdatePolicyLastCheck(ctx, polCopy.StackID, nowMin.Format(time.RFC3339))
		logging.SafeGo(us.logger, "scheduled-update-"+polCopy.StackID, func() {
			defer func() {
				us.mu.Lock()
				delete(us.inFlight, polCopy.StackID)
				us.mu.Unlock()
			}()
			runCtx, cancel := context.WithTimeout(ctx, 15*time.Minute)
			defer cancel()
			us.runFn(runCtx, polCopy)
		})
	}
}
