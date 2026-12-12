package runtime

import (
	"context"
	"io"
	"time"
)

// RuntimeAdapter abstracts Docker and Podman socket/compose operations on an Agent host.
type RuntimeAdapter interface {
	// Info returns capabilities, socket path, version, and rootless status.
	Info(ctx context.Context) (RuntimeInfo, error)

	// Stack operations (based on STACKS_DIR/<stackName>/compose.yaml)
	ListStacks(ctx context.Context) ([]StackSummary, error)
	DeployStack(ctx context.Context, req DeployStackRequest) (DeployStackResult, error)
	StopStack(ctx context.Context, stackName string, timeout time.Duration) error
	RemoveStack(ctx context.Context, stackName string, removeVolumes bool) error

	// Container operations
	ListContainers(ctx context.Context, stackFilter string) ([]ContainerInfo, error)
	InspectContainer(ctx context.Context, containerID string) (ContainerInspect, error)
	ContainerAction(ctx context.Context, containerID string, action ContainerAction) error
	Exec(ctx context.Context, req ExecRequest) (ExecResult, error)
	StreamLogs(ctx context.Context, req LogStreamRequest) (io.ReadCloser, error)
	ContainerStats(ctx context.Context, containerID string) (ContainerStatsSample, error)

	// Volumes, Images, Networks & Host Information
	ListVolumes(ctx context.Context, stackFilter string) ([]VolumeInfo, error)
	ListImages(ctx context.Context) ([]ImageInfo, error)
	PullImage(ctx context.Context, imageRef string, auth *RegistryAuth) error
	LoadImage(ctx context.Context, archive io.Reader) (ImageLoadResult, error)
	RemoveImage(ctx context.Context, imageID string, force bool) error
	UsedHostPorts(ctx context.Context) ([]HostPortBinding, error)
	ListNetworks(ctx context.Context) ([]NetworkInfo, error)
	EnsureNetwork(ctx context.Context, spec NetworkSpec) error
	RemoveNetwork(ctx context.Context, networkName string) error
	ListHostInterfaces(ctx context.Context) ([]HostInterface, error)
	RenderEffectiveCompose(ctx context.Context, stackName string) (string, error)
}

// StreamingDeployer is an optional RuntimeAdapter extension that streams compose output line by line.
type StreamingDeployer interface {
	DeployStackStream(ctx context.Context, req DeployStackRequest, onLine func(line string)) (DeployStackResult, error)
	StopStackStream(ctx context.Context, stackName string, timeout time.Duration, onLine func(line string)) error
}

// ExecSession represents an attached interactive TTY exec session inside a container.
type ExecSession interface {
	io.ReadWriteCloser
	Resize(ctx context.Context, rows, cols int) error
}

// InteractiveExecAdapter is an optional RuntimeAdapter extension for interactive container shells.
type InteractiveExecAdapter interface {
	ExecInteractive(ctx context.Context, containerID string, cmd []string, rows, cols int) (ExecSession, error)
}

// ContainerLifecycleAdapter is an optional RuntimeAdapter extension for renaming and removing individual containers.
type ContainerLifecycleAdapter interface {
	RenameContainer(ctx context.Context, containerID, newName string) error
	RemoveContainer(ctx context.Context, containerID string, force bool) error
}

// VolumeArchiver is an optional RuntimeAdapter extension that streams a named volume's
// contents as an uncompressed tar archive when host volume paths are not directly readable
// (e.g. from a containerized Agent without /var/lib/docker/volumes mounted).
type VolumeArchiver interface {
	ArchiveVolume(ctx context.Context, volumeName, helperImage string) (io.ReadCloser, error)
}

// VolumeManager is an optional RuntimeAdapter extension for creating, removing, and pruning volumes.
type VolumeManager interface {
	CreateVolume(ctx context.Context, spec VolumeCreateSpec) (VolumeInfo, error)
	RemoveVolume(ctx context.Context, name string, force bool) error
	PruneVolumes(ctx context.Context) (VolumePruneResult, error)
}

// VolumeExecHelper is an optional RuntimeAdapter extension for running shell commands
// inside a helper container mounted to a named volume when the host volume path is not
// directly accessible to the Agent process.
type VolumeExecHelper interface {
	RunVolumeShell(ctx context.Context, volumeName, helperImage, script string, stdin io.Reader, args ...string) ([]byte, error)
}
