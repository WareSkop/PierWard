//go:build unix

package backup

import (
	"fmt"
	"path/filepath"
	"syscall"
)

func isSameDeviceAsParent(dirPath string) (bool, error) {
	var cur, parent syscall.Stat_t
	if err := syscall.Stat(dirPath, &cur); err != nil {
		return true, fmt.Errorf("stat %s: %w", dirPath, err)
	}
	parentDir := filepath.Dir(dirPath)
	if err := syscall.Stat(parentDir, &parent); err != nil {
		return true, fmt.Errorf("stat parent %s: %w", parentDir, err)
	}
	return cur.Dev == parent.Dev, nil
}
