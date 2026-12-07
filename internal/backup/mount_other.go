//go:build !unix

package backup

import "errors"

func isSameDeviceAsParent(_ string) (bool, error) {
	return true, errors.New("mountpoint device check unsupported on this platform")
}
