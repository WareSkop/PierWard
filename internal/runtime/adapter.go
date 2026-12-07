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
