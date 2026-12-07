package telemetry

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"pierward/internal/protocol"

	"github.com/klauspost/compress/zstd"
)

const (
	// DefaultLogMaxAgeDays is the default retention horizon for compressed log files.
	DefaultLogMaxAgeDays = 30
	// DefaultLogMaxSizeMB is the default per-agent storage cap in MiB.
	DefaultLogMaxSizeMB = 1024
	defaultQueryLimit   = 500
	maxQueryLimit       = 5000
	standaloneStackDir  = "_standalone"
)

// LogRecord is a persisted container log line returned by Query and stored inside .log.zst archives.
type LogRecord struct {
	AgentID       string `json:"agent_id"`
	StackName     string `json:"stack_name"`
	ContainerName string `json:"container_name"`
	ContainerID   string `json:"container_id,omitempty"`
	Stream        string `json:"stream"`
	Timestamp     string `json:"timestamp"`
	Line          string `json:"line"`
}

// LogQueryFilter narrows persisted log searches and downloads.
type LogQueryFilter struct {
	AgentID       string
	StackName     string
	ContainerName string
	Stream        string
	Search        string
	From          time.Time
	To            time.Time
	Limit         int
}

// RetentionPolicy configures log retention limits per agent (or "*" default).
type RetentionPolicy struct {
	AgentID    string `json:"agent_id"`
	MaxAgeDays int    `json:"max_age_days"`
	MaxSizeMB  int    `json:"max_size_mb"`
	UpdatedAt  string `json:"updated_at"`
}

// RetentionStats reports files and bytes reclaimed by a retention pass.
type RetentionStats struct {
	DeletedFiles   int   `json:"deleted_files"`
	FreedBytes     int64 `json:"freed_bytes"`
	RemainingBytes int64 `json:"remaining_bytes"`
}

// LogStore manages zstd-compressed daily container log files under <baseDir>/<agent>/<stack>/<container>/YYYY-MM-DD.log.zst.
type LogStore struct {
	baseDir string
	logger  *slog.Logger
	mu      sync.Mutex
}

// NewLogStore creates a LogStore rooted at baseDir and ensures the root directory exists.
func NewLogStore(baseDir string, logger *slog.Logger) (*LogStore, error) {
	clean := filepath.Clean(strings.TrimSpace(baseDir))
	if clean == "" || clean == "." {
		return nil, errors.New("logstore baseDir is required")
	}
	if err := os.MkdirAll(clean, 0o750); err != nil {
		return nil, fmt.Errorf("create logstore root %s: %w", clean, err)
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &LogStore{baseDir: clean, logger: logger}, nil
}

// BaseDir returns the root directory of the log store.
func (s *LogStore) BaseDir() string {
	return s.baseDir
}

func sanitizeSegment(raw, fallback string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		s = fallback
	}
	var b strings.Builder
	for _, r := range s {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9'):
			b.WriteRune(r)
		case r == '-' || r == '_' || r == '.':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	out := strings.Trim(b.String(), ".")
	if out == "" || out == "." || out == ".." {
		return fallback
	}
	return out
}

func parseEntryTimestamp(ts string) time.Time {
	trimmed := strings.TrimSpace(ts)
	if trimmed != "" {
		if parsed, err := time.Parse(time.RFC3339Nano, trimmed); err == nil {
			return parsed.UTC()
		}
		if parsed, err := time.Parse(time.RFC3339, trimmed); err == nil {
			return parsed.UTC()
		}
	}
	return time.Now().UTC()
}

func (s *LogStore) safeJoin(parts ...string) (string, error) {
	full := filepath.Clean(filepath.Join(append([]string{s.baseDir}, parts...)...))
	rel, err := filepath.Rel(s.baseDir, full)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("invalid log path outside baseDir: %v", parts)
	}
	return full, nil
}

type logBucketKey struct {
	stackDir     string
	containerDir string
	date         string
}

// WriteBatch appends incoming log entries into zstd-compressed daily JSON-lines archives.
func (s *LogStore) WriteBatch(agentID string, entries []protocol.LogBatchEntry) (int, error) {
	if s == nil {
		return 0, errors.New("logstore is nil")
	}
	safeAgent := sanitizeSegment(agentID, "")
	if safeAgent == "" {
		return 0, errors.New("agentID is required")
	}
	if len(entries) == 0 {
		return 0, nil
	}

	grouped := make(map[logBucketKey][]LogRecord)
	for _, entry := range entries {
		stack := strings.TrimSpace(entry.StackName)
		stackDir := sanitizeSegment(stack, standaloneStackDir)
		containerName := strings.TrimSpace(entry.ContainerName)
		if containerName == "" {
			containerName = entry.ContainerID
		}
		containerDir := sanitizeSegment(containerName, "unknown")
		ts := parseEntryTimestamp(entry.Timestamp)
		date := ts.Format("2006-01-02")

		stream := strings.TrimSpace(entry.Stream)
		if stream == "" {
			stream = "stdout"
		}

		rec := LogRecord{
			AgentID:       agentID,
			StackName:     stack,
			ContainerName: containerName,
			ContainerID:   entry.ContainerID,
			Stream:        stream,
			Timestamp:     ts.Format(time.RFC3339Nano),
			Line:          entry.Line,
		}
		key := logBucketKey{stackDir: stackDir, containerDir: containerDir, date: date}
		grouped[key] = append(grouped[key], rec)
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	written := 0
	for key, records := range grouped {
		targetFile, err := s.safeJoin(safeAgent, key.stackDir, key.containerDir, key.date+".log.zst")
		if err != nil {
			return written, err
		}
		if err := os.MkdirAll(filepath.Dir(targetFile), 0o750); err != nil {
			return written, fmt.Errorf("mkdir log bucket %s: %w", filepath.Dir(targetFile), err)
		}
		if err := appendZstdJSONLines(targetFile, records); err != nil {
			return written, err
		}
		written += len(records)
	}
	return written, nil
}

func appendZstdJSONLines(path string, records []LogRecord) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o640)
	if err != nil {
		return fmt.Errorf("open log archive %s: %w", path, err)
	}
	enc, err := zstd.NewWriter(f)
	if err != nil {
		_ = f.Close()
		return fmt.Errorf("init zstd writer: %w", err)
	}
	for _, rec := range records {
		raw, err := json.Marshal(rec)
		if err != nil {
			_ = enc.Close()
			_ = f.Close()
			return fmt.Errorf("marshal log record: %w", err)
		}
		if _, err := enc.Write(append(raw, '\n')); err != nil {
			_ = enc.Close()
			_ = f.Close()
			return fmt.Errorf("write zstd frame: %w", err)
		}
	}
	if err := enc.Close(); err != nil {
		_ = f.Close()
		return fmt.Errorf("flush zstd frame: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("close log archive %s: %w", path, err)
	}
	return nil
}

// Query searches persisted .log.zst archives matching filter criteria.
func (s *LogStore) Query(filter LogQueryFilter) ([]LogRecord, error) {
	if s == nil {
		return nil, errors.New("logstore is nil")
	}
	var searchRe *regexp.Regexp
	if strings.TrimSpace(filter.Search) != "" {
		var err error
		searchRe, err = regexp.Compile(filter.Search)
		if err != nil {
			return nil, fmt.Errorf("invalid search regex: %w", err)
		}
	}

	limit := filter.Limit
	if limit <= 0 {
		limit = defaultQueryLimit
	}
	if limit > maxQueryLimit {
		limit = maxQueryLimit
	}

	files, err := s.matchingFiles(filter)
	if err != nil {
		return nil, err
	}

	var matched []LogRecord
	for _, path := range files {
		records, err := s.readArchive(path)
		if err != nil {
			s.logger.Warn("skipping unreadable log archive", "path", path, "error", err)
			continue
		}
		for _, rec := range records {
			if !recordMatchesFilter(rec, filter, searchRe) {
				continue
			}
			matched = append(matched, rec)
		}
	}

	sort.Slice(matched, func(i, j int) bool {
		return matched[i].Timestamp < matched[j].Timestamp
	})

	if len(matched) > limit {
		matched = matched[len(matched)-limit:]
	}
	return matched, nil
}

// Download writes matching log lines in human-readable plain text format to w.
func (s *LogStore) Download(w io.Writer, filter LogQueryFilter) (int, error) {
	if w == nil {
		return 0, errors.New("writer is required")
	}
	if filter.Limit <= 0 {
		filter.Limit = maxQueryLimit
	}
	records, err := s.Query(filter)
	if err != nil {
		return 0, err
	}
	written := 0
	for _, rec := range records {
		stack := rec.StackName
		if stack == "" {
			stack = standaloneStackDir
		}
		line := fmt.Sprintf("%s [%s] %s/%s: %s\n", rec.Timestamp, rec.Stream, stack, rec.ContainerName, rec.Line)
		if _, err := io.WriteString(w, line); err != nil {
			return written, err
		}
		written++
	}
	return written, nil
}

func (s *LogStore) matchingFiles(filter LogQueryFilter) ([]string, error) {
	root := s.baseDir
	if strings.TrimSpace(filter.AgentID) != "" {
		safeAgent := sanitizeSegment(filter.AgentID, "")
		if safeAgent != "" {
			candidate, err := s.safeJoin(safeAgent)
			if err != nil {
				return nil, err
			}
			root = candidate
			if strings.TrimSpace(filter.StackName) != "" {
				safeStack := sanitizeSegment(filter.StackName, standaloneStackDir)
				candidate, err = s.safeJoin(safeAgent, safeStack)
				if err != nil {
					return nil, err
				}
				root = candidate
				if strings.TrimSpace(filter.ContainerName) != "" {
					safeCont := sanitizeSegment(filter.ContainerName, "unknown")
					candidate, err = s.safeJoin(safeAgent, safeStack, safeCont)
					if err != nil {
						return nil, err
					}
					root = candidate
				}
			}
		}
	}

	if _, err := os.Stat(root); errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}

	var files []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		if d.IsDir() || !strings.HasSuffix(d.Name(), ".log.zst") {
			return nil
		}
		dateStr := strings.TrimSuffix(d.Name(), ".log.zst")
		if fileDate, err := time.Parse("2006-01-02", dateStr); err == nil {
			if !filter.From.IsZero() && fileDate.Add(24*time.Hour).Before(filter.From.UTC()) {
				return nil
			}
			if !filter.To.IsZero() && fileDate.After(filter.To.UTC()) {
				return nil
			}
		}
		files = append(files, path)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("walk log store: %w", err)
	}
	sort.Strings(files)
	return files, nil
}

func (s *LogStore) readArchive(path string) ([]LogRecord, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()

	dec, err := zstd.NewReader(f)
	if err != nil {
		return nil, err
	}
	defer dec.Close()

	scanner := bufio.NewScanner(dec)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)

	var records []LogRecord
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var rec LogRecord
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			s.logger.Warn("skipping corrupt log json line", "path", path, "error", err)
			continue
		}
		records = append(records, rec)
	}
	if err := scanner.Err(); err != nil {
		return records, fmt.Errorf("decode zstd stream: %w", err)
	}
	return records, nil
}

func recordMatchesFilter(rec LogRecord, filter LogQueryFilter, searchRe *regexp.Regexp) bool {
	if filter.AgentID != "" && rec.AgentID != filter.AgentID {
		return false
	}
	if filter.StackName != "" {
		wantStack := filter.StackName
		if wantStack == standaloneStackDir {
			if rec.StackName != "" && rec.StackName != standaloneStackDir {
				return false
			}
		} else if rec.StackName != wantStack {
			return false
		}
	}
	if filter.ContainerName != "" && rec.ContainerName != filter.ContainerName {
		return false
	}
	if filter.Stream != "" && rec.Stream != filter.Stream {
		return false
	}
	if !filter.From.IsZero() || !filter.To.IsZero() {
		ts := parseEntryTimestamp(rec.Timestamp)
		if !filter.From.IsZero() && ts.Before(filter.From.UTC()) {
			return false
		}
		if !filter.To.IsZero() && ts.After(filter.To.UTC()) {
			return false
		}
	}
	if searchRe != nil && !searchRe.MatchString(rec.Line) {
		return false
	}
	return true
}

type archiveFileInfo struct {
	path    string
	date    time.Time
	size    int64
	modTime time.Time
}

// EnforceRetention deletes compressed log files exceeding per-agent max age or size limits.
func (s *LogStore) EnforceRetention(policies []RetentionPolicy, defaultMaxAgeDays, defaultMaxSizeMB int) (RetentionStats, error) {
	if s == nil {
		return RetentionStats{}, errors.New("logstore is nil")
	}
	if defaultMaxAgeDays <= 0 {
		defaultMaxAgeDays = DefaultLogMaxAgeDays
	}
	if defaultMaxSizeMB <= 0 {
		defaultMaxSizeMB = DefaultLogMaxSizeMB
	}

	policyMap := make(map[string]RetentionPolicy, len(policies))
	var wildcard *RetentionPolicy
	for _, p := range policies {
		if p.AgentID == "*" {
			cp := p
			wildcard = &cp
			continue
		}
		if p.AgentID != "" {
			policyMap[sanitizeSegment(p.AgentID, p.AgentID)] = p
			policyMap[p.AgentID] = p
		}
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	agentDirs, err := os.ReadDir(s.baseDir)
	if err != nil {
		return RetentionStats{}, fmt.Errorf("read logstore root: %w", err)
	}

	var stats RetentionStats
	now := time.Now().UTC()

	for _, entry := range agentDirs {
		if !entry.IsDir() {
			continue
		}
		agentKey := entry.Name()
		maxAgeDays := defaultMaxAgeDays
		maxSizeMB := defaultMaxSizeMB
		if p, ok := policyMap[agentKey]; ok {
			if p.MaxAgeDays > 0 {
				maxAgeDays = p.MaxAgeDays
			}
			if p.MaxSizeMB > 0 {
				maxSizeMB = p.MaxSizeMB
			}
		} else if wildcard != nil {
			if wildcard.MaxAgeDays > 0 {
				maxAgeDays = wildcard.MaxAgeDays
			}
			if wildcard.MaxSizeMB > 0 {
				maxSizeMB = wildcard.MaxSizeMB
			}
		}

		agentRoot := filepath.Join(s.baseDir, agentKey)
		files, err := collectArchives(agentRoot)
		if err != nil {
			return stats, err
		}

		cutoff := now.Add(-time.Duration(maxAgeDays) * 24 * time.Hour)
		var kept []archiveFileInfo
		var totalSize int64

		for _, fi := range files {
			refTime := fi.date
			if refTime.IsZero() {
				refTime = fi.modTime
			} else {
				// Use end of UTC day so today's logs aren't purged on day boundary.
				refTime = refTime.Add(24 * time.Hour)
			}
			if refTime.Before(cutoff) {
				if err := os.Remove(fi.path); err == nil {
					stats.DeletedFiles++
					stats.FreedBytes += fi.size
					continue
				}
			}
			kept = append(kept, fi)
			totalSize += fi.size
		}

		maxBytes := int64(maxSizeMB) * 1024 * 1024
		if maxBytes > 0 && totalSize > maxBytes {
			sort.Slice(kept, func(i, j int) bool {
				if !kept[i].date.Equal(kept[j].date) {
					return kept[i].date.Before(kept[j].date)
				}
				return kept[i].modTime.Before(kept[j].modTime)
			})
			for i := 0; i < len(kept) && totalSize > maxBytes; i++ {
				if err := os.Remove(kept[i].path); err == nil {
					stats.DeletedFiles++
					stats.FreedBytes += kept[i].size
					totalSize -= kept[i].size
				}
			}
		}
		stats.RemainingBytes += totalSize
		pruneEmptyDirs(agentRoot)
	}

	return stats, nil
}

func collectArchives(root string) ([]archiveFileInfo, error) {
	var files []archiveFileInfo
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		if d.IsDir() || !strings.HasSuffix(d.Name(), ".log.zst") {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		dateStr := strings.TrimSuffix(d.Name(), ".log.zst")
		parsedDate, _ := time.Parse("2006-01-02", dateStr)
		files = append(files, archiveFileInfo{
			path:    path,
			date:    parsedDate.UTC(),
			size:    info.Size(),
			modTime: info.ModTime().UTC(),
		})
		return nil
	})
	return files, err
}

func pruneEmptyDirs(root string) {
	var dirs []string
	_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err == nil && d.IsDir() && path != root {
			dirs = append(dirs, path)
		}
		return nil
	})
	for i := len(dirs) - 1; i >= 0; i-- {
		entries, err := os.ReadDir(dirs[i])
		if err == nil && len(entries) == 0 {
			_ = os.Remove(dirs[i])
		}
	}
}
