package lifecycle

import (
	"context"

	moby "github.com/moby/moby/client"
)

// DockerClient is the subset of the moby client the lifecycle service needs.
// Signatures mirror moby/client v0.6 except ImagePull, which the adapter
// collapses to a plain error (stream draining and in-stream JSON errors are
// owned by the adapter via resp.Wait), keeping fakes trivial.
type DockerClient interface {
	ContainerList(ctx context.Context, opts moby.ContainerListOptions) (moby.ContainerListResult, error)
	ContainerInspect(ctx context.Context, id string, opts moby.ContainerInspectOptions) (moby.ContainerInspectResult, error)
	ContainerStart(ctx context.Context, id string, opts moby.ContainerStartOptions) (moby.ContainerStartResult, error)
	ContainerStop(ctx context.Context, id string, opts moby.ContainerStopOptions) (moby.ContainerStopResult, error)
	ContainerRestart(ctx context.Context, id string, opts moby.ContainerRestartOptions) (moby.ContainerRestartResult, error)
	ContainerRemove(ctx context.Context, id string, opts moby.ContainerRemoveOptions) (moby.ContainerRemoveResult, error)
	ContainerRename(ctx context.Context, id string, opts moby.ContainerRenameOptions) (moby.ContainerRenameResult, error)
	ContainerCreate(ctx context.Context, opts moby.ContainerCreateOptions) (moby.ContainerCreateResult, error)
	ImagePull(ctx context.Context, ref string) error
	ImageInspect(ctx context.Context, ref string) (moby.ImageInspectResult, error)
	NetworkConnect(ctx context.Context, networkID string, opts moby.NetworkConnectOptions) (moby.NetworkConnectResult, error)
}

// dockerAdapter is the real DockerClient over moby/client.
type dockerAdapter struct{ cli *moby.Client }

var _ DockerClient = dockerAdapter{}

// NewDockerClient builds the real adapter via client.FromEnv (DOCKER_HOST
// etc.). API-version negotiation is on by default in moby/client; the
// deprecated WithAPIVersionNegotiation opt must not be called.
func NewDockerClient() (DockerClient, func() error, error) {
	cli, err := moby.New(moby.FromEnv)
	if err != nil {
		return nil, nil, err
	}
	return dockerAdapter{cli}, cli.Close, nil
}

func (a dockerAdapter) ContainerList(ctx context.Context, o moby.ContainerListOptions) (moby.ContainerListResult, error) {
	return a.cli.ContainerList(ctx, o)
}
func (a dockerAdapter) ContainerInspect(ctx context.Context, id string, o moby.ContainerInspectOptions) (moby.ContainerInspectResult, error) {
	return a.cli.ContainerInspect(ctx, id, o)
}
func (a dockerAdapter) ContainerStart(ctx context.Context, id string, o moby.ContainerStartOptions) (moby.ContainerStartResult, error) {
	return a.cli.ContainerStart(ctx, id, o)
}
func (a dockerAdapter) ContainerStop(ctx context.Context, id string, o moby.ContainerStopOptions) (moby.ContainerStopResult, error) {
	return a.cli.ContainerStop(ctx, id, o)
}
func (a dockerAdapter) ContainerRestart(ctx context.Context, id string, o moby.ContainerRestartOptions) (moby.ContainerRestartResult, error) {
	return a.cli.ContainerRestart(ctx, id, o)
}
func (a dockerAdapter) ContainerRemove(ctx context.Context, id string, o moby.ContainerRemoveOptions) (moby.ContainerRemoveResult, error) {
	return a.cli.ContainerRemove(ctx, id, o)
}
func (a dockerAdapter) ContainerRename(ctx context.Context, id string, o moby.ContainerRenameOptions) (moby.ContainerRenameResult, error) {
	return a.cli.ContainerRename(ctx, id, o)
}
func (a dockerAdapter) ContainerCreate(ctx context.Context, o moby.ContainerCreateOptions) (moby.ContainerCreateResult, error) {
	return a.cli.ContainerCreate(ctx, o)
}
func (a dockerAdapter) ImagePull(ctx context.Context, ref string) error {
	resp, err := a.cli.ImagePull(ctx, ref, moby.ImagePullOptions{})
	if err != nil {
		return err
	}
	// Wait drains the pull stream, closes the body, and surfaces any
	// in-stream JSON error (manifest unknown, unauthorized, ...).
	return resp.Wait(ctx)
}
func (a dockerAdapter) ImageInspect(ctx context.Context, ref string) (moby.ImageInspectResult, error) {
	return a.cli.ImageInspect(ctx, ref)
}
func (a dockerAdapter) NetworkConnect(ctx context.Context, n string, o moby.NetworkConnectOptions) (moby.NetworkConnectResult, error) {
	return a.cli.NetworkConnect(ctx, n, o)
}
