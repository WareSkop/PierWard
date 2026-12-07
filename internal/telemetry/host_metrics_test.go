package telemetry

import (
	"context"
	"math"
	"os"
	"path/filepath"
	"testing"
)

func TestProcParsersAndCPUPercent(t *testing.T) {
	stat1 := "cpu  100 0 50 850 0 0 0 0 0 0\ncpu0 100 0 50 850\n"
	stat2 := "cpu  200 0 100 950 0 0 0 0 0 0\n"

	s1, err := ParseProcStat(stat1)
	if err != nil || !s1.Valid {
		t.Fatalf("ParseProcStat 1 failed: %v %+v", err, s1)
	}
	s2, err := ParseProcStat(stat2)
	if err != nil {
		t.Fatalf("ParseProcStat 2 failed: %v", err)
	}
	// Delta total = (200+100+950)-(100+50+850) = 250; idle delta = 100 => busy = 150/250 = 60%
	cpu := ComputeCPUPercent(s1, s2)
	if math.Abs(cpu-60.0) > 0.01 {
		t.Fatalf("expected 60.0%% CPU, got %.2f", cpu)
	}

	if ComputeCPUPercent(ProcStatSample{}, s2) != 0 {
		t.Fatal("invalid previous sample should yield 0")
	}
	if ComputeCPUPercent(s2, s1) != 0 {
		t.Fatal("counter reset / smaller curr should yield 0")
	}
	if _, err := ParseProcStat("intr 1 2 3\n"); err == nil {
		t.Fatal("expected error for missing cpu line")
	}
	if _, err := ParseProcStat("cpu  bad 0 0 0\n"); err == nil {
		t.Fatal("expected error for non-numeric cpu tick")
	}

	l1, l5, l15, err := ParseProcLoadavg("0.42 0.75 1.10 2/314 9812\n")
	if err != nil || l1 != 0.42 || l5 != 0.75 || l15 != 1.10 {
		t.Fatalf("unexpected loadavg: %v %v %v err=%v", l1, l5, l15, err)
	}
	if _, _, _, err := ParseProcLoadavg("0.1 0.2"); err == nil {
		t.Fatal("expected error for short loadavg")
	}
	if _, _, _, err := ParseProcLoadavg("x 0.2 0.3"); err == nil {
		t.Fatal("expected error for malformed loadavg")
	}

	memTotal, memUsed, err := ParseProcMeminfo("MemTotal:       1000000 kB\nMemAvailable:    250000 kB\n")
	if err != nil || memTotal != 1000000*1024 || memUsed != 750000*1024 {
		t.Fatalf("unexpected meminfo with MemAvailable: total=%d used=%d err=%v", memTotal, memUsed, err)
	}

	// Legacy kernel fallback without MemAvailable
	memTotal, memUsed, err = ParseProcMeminfo("MemTotal: 1000 kB\nMemFree: 200 kB\nBuffers: 50 kB\nCached: 150 kB\n")
	if err != nil || memTotal != 1000*1024 || memUsed != 600*1024 {
		t.Fatalf("unexpected legacy meminfo: total=%d used=%d err=%v", memTotal, memUsed, err)
	}
	if _, _, err := ParseProcMeminfo("MemFree: 100 kB\n"); err == nil {
		t.Fatal("expected error when MemTotal missing")
	}
}

func TestCollectHostMetricsWithTempProc(t *testing.T) {
	procDir := t.TempDir()
	_ = os.WriteFile(filepath.Join(procDir, "stat"), []byte("cpu  100 0 0 900 0\n"), 0o644)
	_ = os.WriteFile(filepath.Join(procDir, "loadavg"), []byte("1.25 0.90 0.50 1/100 1\n"), 0o644)
	_ = os.WriteFile(filepath.Join(procDir, "meminfo"), []byte("MemTotal: 4096 kB\nMemAvailable: 1024 kB\n"), 0o644)

	if got := ResolveProcRoot(procDir); got != procDir {
		t.Fatalf("expected explicit proc root %s, got %s", procDir, got)
	}
	if got := ResolveProcRoot(""); got != "/host/proc" && got != "/proc" {
		t.Fatalf("unexpected resolved proc root: %s", got)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, err := CollectHostMetrics(ctx, procDir, procDir, nil); err == nil {
		t.Fatal("expected context canceled error")
	}

	_, prev, err := CollectHostMetrics(context.Background(), procDir, procDir, nil)
	if err != nil || !prev.Valid {
		t.Fatalf("first CollectHostMetrics failed: %v", err)
	}

	_ = os.WriteFile(filepath.Join(procDir, "stat"), []byte("cpu  150 0 0 950 0\n"), 0o644)
	sample, _, err := CollectHostMetrics(context.Background(), procDir, procDir, &prev)
	if err != nil {
		t.Fatalf("second CollectHostMetrics failed: %v", err)
	}
	if math.Abs(sample.CPUPercent-50.0) > 0.01 {
		t.Fatalf("expected 50%% CPU delta, got %.2f", sample.CPUPercent)
	}
	if sample.Load1 != 1.25 || sample.MemTotalBytes != 4096*1024 || sample.MemUsedBytes != 3072*1024 {
		t.Fatalf("unexpected host sample: %+v", sample)
	}
	if sample.DiskTotalBytes <= 0 {
		t.Fatalf("expected positive disk total on linux temp dir, got %+v", sample)
	}
}
