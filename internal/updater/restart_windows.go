//go:build windows

package updater

import (
	"fmt"
	"os"
	"os/exec"
	"syscall"
	"time"

	"golang.org/x/sys/windows/svc"
)

// ScheduleSelfRestart waits delay, invokes optional shutdownFn, and restarts either the
// Windows Service via SCM or a standalone detached process.
func ScheduleSelfRestart(delay time.Duration, serviceName string, shutdownFn func()) {
	go func() {
		if delay > 0 {
			time.Sleep(delay)
		}
		isSvc, err := svc.IsWindowsService()
		if err == nil && isSvc && serviceName != "" {
			script := fmt.Sprintf("ping -n 3 127.0.0.1 >nul & sc stop %s >nul 2>&1 & ping -n 3 127.0.0.1 >nul & sc start %s", serviceName, serviceName)
			cmd := exec.Command("cmd.exe", "/C", script)
			cmd.SysProcAttr = &syscall.SysProcAttr{
				CreationFlags: 0x00000008 | 0x00000200, // DETACHED_PROCESS | CREATE_NEW_PROCESS_GROUP
			}
			_ = cmd.Start()
			if shutdownFn != nil {
				shutdownFn()
			}
			return
		}

		if shutdownFn != nil {
			shutdownFn()
		}
		exePath, eErr := os.Executable()
		if eErr == nil && exePath != "" {
			cmd := exec.Command(exePath, os.Args[1:]...)
			cmd.SysProcAttr = &syscall.SysProcAttr{
				CreationFlags: 0x00000008 | 0x00000200,
			}
			_ = cmd.Start()
		}
		os.Exit(0)
	}()
}
