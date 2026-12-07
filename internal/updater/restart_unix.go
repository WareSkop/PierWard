//go:build !windows

package updater

import (
	"os"
	"syscall"
	"time"
)

// ScheduleSelfRestart waits delay, invokes optional shutdownFn, and restarts the process
// cleanly (via systemd exit when supervised, or syscall.Exec otherwise).
func ScheduleSelfRestart(delay time.Duration, _ string, shutdownFn func()) {
	go func() {
		if delay > 0 {
			time.Sleep(delay)
		}
		if shutdownFn != nil {
			shutdownFn()
		}
		if os.Getenv("INVOCATION_ID") != "" || os.Getppid() == 1 {
			os.Exit(0)
			return
		}
		exePath, err := os.Executable()
		if err != nil || exePath == "" {
			os.Exit(0)
			return
		}
		if err := syscall.Exec(exePath, os.Args, os.Environ()); err != nil {
			os.Exit(0)
		}
	}()
}
