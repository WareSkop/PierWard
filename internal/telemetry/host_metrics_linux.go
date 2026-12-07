//go:build !windows

package telemetry

import "syscall"

func collectDiskUsage(path string) (int64, int64, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0, 0, err
	}
	total := int64(st.Blocks) * int64(st.Bsize)
	free := int64(st.Bfree) * int64(st.Bsize)
	if free > total {
		free = total
	}
	used := total - free
	if used < 0 {
		used = 0
	}
	return total, used, nil
}
