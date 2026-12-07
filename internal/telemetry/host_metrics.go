package telemetry

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"pierward/internal/protocol"
)

// ProcStatSample captures cumulative CPU jiffies from /proc/stat for delta percentage calculation.
type ProcStatSample struct {
	Idle  uint64
	Total uint64
	Valid bool
}

// ParseProcStat extracts cumulative CPU ticks from the aggregate "cpu ..." line of /proc/stat.
func ParseProcStat(content string) (ProcStatSample, error) {
	for _, line := range strings.Split(content, "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 5 && fields[0] == "cpu" {
			var total uint64
			var idle uint64
			for idx, raw := range fields[1:] {
				val, err := strconv.ParseUint(raw, 10, 64)
				if err != nil {
					return ProcStatSample{}, fmt.Errorf("parse cpu field %d: %w", idx, err)
				}
				total += val
				// Field 3 is idle, field 4 (when present) is iowait.
				if idx == 3 || idx == 4 {
					idle += val
				}
			}
			return ProcStatSample{Idle: idle, Total: total, Valid: true}, nil
		}
	}
	return ProcStatSample{}, errors.New("cpu line not found in proc stat")
}

// ComputeCPUPercent computes non-idle CPU percentage between two cumulative /proc/stat samples.
func ComputeCPUPercent(prev, curr ProcStatSample) float64 {
	if !prev.Valid || !curr.Valid || curr.Total <= prev.Total {
		return 0
	}
	totalDelta := float64(curr.Total - prev.Total)
	var idleDelta float64
	if curr.Idle >= prev.Idle {
		idleDelta = float64(curr.Idle - prev.Idle)
	}
	busy := ((totalDelta - idleDelta) / totalDelta) * 100.0
	if busy < 0 {
		return 0
	}
	if busy > 100 {
		return 100
	}
	return busy
}

// ParseProcLoadavg extracts 1-, 5-, and 15-minute load averages from /proc/loadavg.
func ParseProcLoadavg(content string) (float64, float64, float64, error) {
	fields := strings.Fields(strings.TrimSpace(content))
	if len(fields) < 3 {
		return 0, 0, 0, errors.New("loadavg expects at least 3 fields")
	}
	l1, err := strconv.ParseFloat(fields[0], 64)
	if err != nil {
		return 0, 0, 0, fmt.Errorf("parse load1: %w", err)
	}
	l5, err := strconv.ParseFloat(fields[1], 64)
	if err != nil {
		return 0, 0, 0, fmt.Errorf("parse load5: %w", err)
	}
	l15, err := strconv.ParseFloat(fields[2], 64)
	if err != nil {
		return 0, 0, 0, fmt.Errorf("parse load15: %w", err)
	}
	return l1, l5, l15, nil
}

// ParseProcMeminfo extracts total and used memory in bytes from /proc/meminfo.
func ParseProcMeminfo(content string) (int64, int64, error) {
	var totalKB int64
	var availKB int64
	var freeKB int64
	var buffersKB int64
	var cachedKB int64
	var hasTotal bool
	var hasAvail bool

	for _, line := range strings.Split(content, "\n") {
		parts := strings.SplitN(line, ":", 2)
		if len(parts) != 2 {
			continue
		}
		key := strings.TrimSpace(parts[0])
		valFields := strings.Fields(parts[1])
		if len(valFields) == 0 {
			continue
		}
		val, err := strconv.ParseInt(valFields[0], 10, 64)
		if err != nil {
			continue
		}
		switch key {
		case "MemTotal":
			totalKB = val
			hasTotal = true
		case "MemAvailable":
			availKB = val
			hasAvail = true
		case "MemFree":
			freeKB = val
		case "Buffers":
			buffersKB = val
		case "Cached":
			cachedKB = val
		}
	}

	if !hasTotal || totalKB <= 0 {
		return 0, 0, errors.New("MemTotal missing in meminfo")
	}
	if !hasAvail {
		availKB = freeKB + buffersKB + cachedKB
	}
	if availKB > totalKB {
		availKB = totalKB
	}
	usedKB := totalKB - availKB
	if usedKB < 0 {
		usedKB = 0
	}
	return totalKB * 1024, usedKB * 1024, nil
}

// ResolveProcRoot picks an explicit proc root, falling back to /host/proc then /proc.
func ResolveProcRoot(preferred string) string {
	if strings.TrimSpace(preferred) != "" {
		return preferred
	}
	if _, err := os.Stat("/host/proc/stat"); err == nil {
		return "/host/proc"
	}
	return "/proc"
}

// CollectHostMetrics gathers current host CPU, load, memory, and disk utilization.
func CollectHostMetrics(ctx context.Context, procRoot, diskPath string, prev *ProcStatSample) (protocol.HostMetricSample, ProcStatSample, error) {
	sample := protocol.HostMetricSample{
		Timestamp: time.Now().UTC().Format(time.RFC3339Nano),
	}
	if ctx != nil && ctx.Err() != nil {
		return sample, ProcStatSample{}, ctx.Err()
	}

	var nextStat ProcStatSample
	root := ResolveProcRoot(procRoot)

	if statRaw, err := os.ReadFile(filepath.Join(root, "stat")); err == nil {
		if parsed, err := ParseProcStat(string(statRaw)); err == nil {
			nextStat = parsed
			if prev != nil {
				sample.CPUPercent = ComputeCPUPercent(*prev, parsed)
			}
		}
	}

	if loadRaw, err := os.ReadFile(filepath.Join(root, "loadavg")); err == nil {
		if l1, l5, l15, err := ParseProcLoadavg(string(loadRaw)); err == nil {
			sample.Load1 = l1
			sample.Load5 = l5
			sample.Load15 = l15
		}
	}

	if memRaw, err := os.ReadFile(filepath.Join(root, "meminfo")); err == nil {
		if total, used, err := ParseProcMeminfo(string(memRaw)); err == nil {
			sample.MemTotalBytes = total
			sample.MemUsedBytes = used
		}
	}

	targetDisk := strings.TrimSpace(diskPath)
	if targetDisk == "" {
		targetDisk = "/"
	}
	if total, used, err := collectDiskUsage(targetDisk); err == nil {
		sample.DiskTotalBytes = total
		sample.DiskUsedBytes = used
	}

	return sample, nextStat, nil
}
