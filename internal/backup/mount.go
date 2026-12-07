package backup

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"pierward/internal/protocol"
)

// ErrBackupTargetNotMounted indicates that a required mountpoint or marker file is missing.
var ErrBackupTargetNotMounted = errors.New("BACKUP_TARGET_NOT_MOUNTED")

const defaultMountInfoPath = "/proc/self/mountinfo"

// ParseMountInfo extracts unescaped mountpoint paths from /proc/self/mountinfo content.
func ParseMountInfo(content string) []string {
	var mounts []string
	for _, line := range strings.Split(content, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 5 {
			continue
		}
		mp := unescapeMountPath(fields[4])
		if mp != "" {
			mounts = append(mounts, filepath.Clean(mp))
		}
	}
	return mounts
}

func unescapeMountPath(s string) string {
	replacer := strings.NewReplacer(
		`\040`, " ",
		`\011`, "\t",
		`\012`, "\n",
		`\134`, `\`,
	)
	return replacer.Replace(s)
}

// CheckMountpoint enforces mountpoint and marker-file verification for local/smb/nfs backup targets.
func CheckMountpoint(target protocol.BackupTargetConfig, mountinfoPath string) error {
	tType := strings.ToLower(strings.TrimSpace(target.Type))
	switch tType {
	case "rest", "sftp":
		return nil
	case "smb", "nfs", "local":
	default:
		return fmt.Errorf("%w: unsupported target type %q", ErrBackupTargetNotMounted, target.Type)
	}

	mustCheckMount := tType == "smb" || tType == "nfs" || target.RequireMountpoint
	checkPath := strings.TrimSpace(target.MountRoot)
	if checkPath == "" {
		checkPath = strings.TrimSpace(target.URI)
	}
	if checkPath == "" {
		return fmt.Errorf("%w: empty mount_root and uri", ErrBackupTargetNotMounted)
	}
	checkPath = filepath.Clean(checkPath)

	info, err := os.Stat(checkPath)
	if err != nil {
		return fmt.Errorf("%w: target path %q inaccessible: %v", ErrBackupTargetNotMounted, checkPath, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("%w: target path %q is not a directory", ErrBackupTargetNotMounted, checkPath)
	}

	if mustCheckMount {
		if checkPath == "/" {
			return fmt.Errorf("%w: root filesystem '/' is not a valid dedicated backup mount", ErrBackupTargetNotMounted)
		}
		miPath := strings.TrimSpace(mountinfoPath)
		if miPath == "" {
			miPath = defaultMountInfoPath
		}
		if b, rErr := os.ReadFile(miPath); rErr == nil {
			mounts := ParseMountInfo(string(b))
			if !isPathMounted(checkPath, mounts) {
				return fmt.Errorf("%w: %q is not backed by an active non-root mountpoint", ErrBackupTargetNotMounted, checkPath)
			}
		} else {
			same, dErr := isSameDeviceAsParent(checkPath)
			if dErr != nil || same {
				return fmt.Errorf("%w: %q is not an active mountpoint (%v)", ErrBackupTargetNotMounted, checkPath, dErr)
			}
		}
	}

	marker := strings.TrimSpace(target.MarkerFile)
	if marker == "" && mustCheckMount {
		marker = ".pierward-backup-target"
	}
	if marker != "" && !strings.EqualFold(marker, "none") {
		if strings.Contains(marker, "..") || filepath.IsAbs(marker) {
			return fmt.Errorf("%w: invalid marker file %q", ErrBackupTargetNotMounted, marker)
		}
		m1 := filepath.Join(checkPath, marker)
		if _, sErr := os.Stat(m1); sErr != nil {
			uriClean := filepath.Clean(strings.TrimSpace(target.URI))
			m2 := filepath.Join(uriClean, marker)
			if uriClean == "" || uriClean == checkPath {
				return fmt.Errorf("%w: marker file %q missing", ErrBackupTargetNotMounted, m1)
			}
			if _, sErr2 := os.Stat(m2); sErr2 != nil {
				return fmt.Errorf("%w: marker file %q missing", ErrBackupTargetNotMounted, marker)
			}
		}
	}

	return nil
}

// isPathMounted returns true if the longest matching mountpoint for targetPath is a non-root mount.
func isPathMounted(targetPath string, mounts []string) bool {
	targetClean := filepath.Clean(targetPath)
	bestMount := ""
	for _, m := range mounts {
		mc := filepath.Clean(m)
		if targetClean == mc || (mc != "/" && strings.HasPrefix(targetClean, mc+string(filepath.Separator))) || (mc == "/" && strings.HasPrefix(targetClean, "/")) {
			if len(mc) > len(bestMount) {
				bestMount = mc
			}
		}
	}
	return bestMount != "" && bestMount != "/"
}
