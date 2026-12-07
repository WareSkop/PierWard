package backup

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"pierward/internal/protocol"
)

func TestParseMountInfoAndIsPathMounted(t *testing.T) {
	sample := `
22 1 8:1 / / rw,relatime - ext4 /dev/sda1 rw
36 22 0:42 / /mnt/nas\040backups rw,relatime - nfs4 192.168.1.50:/export rw
bad line
`
	mounts := ParseMountInfo(sample)
	if len(mounts) != 2 || mounts[0] != "/" || mounts[1] != "/mnt/nas backups" {
		t.Fatalf("unexpected parsed mounts: %+v", mounts)
	}

	if !isPathMounted("/mnt/nas backups/pierward", mounts) {
		t.Fatal("expected subpath of NFS mount to be detected as mounted")
	}
	if isPathMounted("/mnt/unmounted/pierward", mounts) {
		t.Fatal("expected unmounted dir on '/' NOT to be detected as mounted")
	}
	if isPathMounted("/", mounts) {
		t.Fatal("expected '/' NOT to be treated as dedicated backup mount")
	}
}

func TestCheckMountpointRules(t *testing.T) {
	// rest and sftp bypass mountpoint checks
	for _, tp := range []string{"rest", "sftp"} {
		if err := CheckMountpoint(protocol.BackupTargetConfig{Type: tp, URI: "sftp:u@h:/repo"}, ""); err != nil {
			t.Fatalf("CheckMountpoint(%s) unexpected error: %v", tp, err)
		}
	}

	// Unsupported type must abort with ErrBackupTargetNotMounted
	if err := CheckMountpoint(protocol.BackupTargetConfig{Type: "ftp"}, ""); !errors.Is(err, ErrBackupTargetNotMounted) {
		t.Fatalf("expected ErrBackupTargetNotMounted for ftp, got %v", err)
	}

	// Simulated SMB/NFS mountinfo + marker file
	tmpDir := t.TempDir()
	mountDir := filepath.Join(tmpDir, "nas")
	repoDir := filepath.Join(mountDir, "repo")
	_ = os.MkdirAll(repoDir, 0o755)

	miFile := filepath.Join(tmpDir, "mountinfo")
	_ = os.WriteFile(miFile, []byte("22 1 8:1 / / rw - ext4 /dev/sda1 rw\n"), 0o644)

	// 1. Not mounted -> hard abort
	err := CheckMountpoint(protocol.BackupTargetConfig{
		Type:      "nfs",
		MountRoot: mountDir,
		URI:       repoDir,
	}, miFile)
	if !errors.Is(err, ErrBackupTargetNotMounted) {
		t.Fatalf("expected hard abort when not mounted, got %v", err)
	}

	// 2. Mounted in mountinfo, but missing .pierward-backup-target -> hard abort
	_ = os.WriteFile(miFile, []byte("22 1 8:1 / / rw - ext4 /dev/sda1 rw\n45 22 0:45 / "+mountDir+" rw - nfs4 nas:/b rw\n"), 0o644)
	err = CheckMountpoint(protocol.BackupTargetConfig{
		Type:      "smb",
		MountRoot: mountDir,
		URI:       repoDir,
	}, miFile)
	if !errors.Is(err, ErrBackupTargetNotMounted) {
		t.Fatalf("expected hard abort when marker file is missing, got %v", err)
	}

	// 3. Path traversal in MarkerFile rejected
	err = CheckMountpoint(protocol.BackupTargetConfig{
		Type:       "smb",
		MountRoot:  mountDir,
		URI:        repoDir,
		MarkerFile: "../escape",
	}, miFile)
	if !errors.Is(err, ErrBackupTargetNotMounted) {
		t.Fatalf("expected marker traversal rejection, got %v", err)
	}

	// 4. Mounted + marker file present -> succeeds!
	_ = os.WriteFile(filepath.Join(mountDir, ".pierward-backup-target"), []byte("ok\n"), 0o644)
	if err := CheckMountpoint(protocol.BackupTargetConfig{
		Type:      "smb",
		MountRoot: mountDir,
		URI:       repoDir,
	}, miFile); err != nil {
		t.Fatalf("expected CheckMountpoint to pass with mount + marker, got %v", err)
	}

	// 5. Local without RequireMountpoint succeeds when directory exists
	if err := CheckMountpoint(protocol.BackupTargetConfig{
		Type:              "local",
		URI:               repoDir,
		RequireMountpoint: false,
	}, miFile); err != nil {
		t.Fatalf("expected plain local target to succeed, got %v", err)
	}
}
