//go:build windows

package telemetry

import "errors"

func collectDiskUsage(_ string) (int64, int64, error) {
	return 0, 0, errors.New("statfs unsupported on windows")
}
