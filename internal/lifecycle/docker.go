package lifecycle

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/moby/moby/api/pkg/stdcopy"
	moby "github.com/moby/moby/client"
)

// ExecSpec describes a command execution inside a running container.
type ExecSpec struct {
	Cmd        []string
	WorkingDir string
}

// ExecOutput holds the captured result of a container exec.
type ExecOutput struct {
	ExitCode        int
	TimedOut        bool
	Stdout          string
	Stderr          string
	StdoutTruncated bool
	StderrTruncated bool
}

// execAPI is the narrow subset of *moby.Client used by containerExecWithAPI,
// allowing unit tests to exercise stdcopy framing, cancellation, and inspect polling.
type execAPI interface {
	ExecCreate(context.Context, string, moby.ExecCreateOptions) (moby.ExecCreateResult, error)
	ExecAttach(context.Context, string, moby.ExecAttachOptions) (moby.ExecAttachResult, error)
	ExecInspect(context.Context, string, moby.ExecInspectOptions) (moby.ExecInspectResult, error)
}

// DockerClient is the subset of the moby client the lifecycle service needs.
// Signatures mirror moby/client v0.6 except ImagePull and ContainerExec, which
// the adapter collapses into high-level calls (owning stream draining,
// stdcopy demultiplexing, and output capping) to keep fakes trivial.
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
	ContainerExec(ctx context.Context, containerID string, spec ExecSpec, maxOutputBytes int) (ExecOutput, error)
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

func (a dockerAdapter) ContainerExec(ctx context.Context, containerID string, spec ExecSpec, maxOutputBytes int) (ExecOutput, error) {
	return containerExecWithAPI(ctx, a.cli, containerID, spec, maxOutputBytes, 50*time.Millisecond)
}

const execInspectMaxPolls = 20

func containerExecWithAPI(ctx context.Context, api execAPI, containerID string, spec ExecSpec, maxOutputBytes int, pollInterval time.Duration) (ExecOutput, error) {
	created, err := api.ExecCreate(ctx, containerID, moby.ExecCreateOptions{
		Cmd:          spec.Cmd,
		WorkingDir:   spec.WorkingDir,
		AttachStdout: true,
		AttachStderr: true,
		TTY:          false,
		Privileged:   false,
	})
	if err != nil {
		return ExecOutput{}, err
	}
	attach, err := api.ExecAttach(ctx, created.ID, moby.ExecAttachOptions{TTY: false})
	if err != nil {
		return ExecOutput{}, err
	}
	defer attach.Close()

	// Unblock stdcopy.StdCopy immediately if ctx is cancelled or times out.
	stop := context.AfterFunc(ctx, func() { attach.Close() })
	defer stop()

	stdoutBuf := &cappedBuffer{limit: maxOutputBytes}
	stderrBuf := &cappedBuffer{limit: maxOutputBytes}
	_, copyErr := stdcopy.StdCopy(stdoutBuf, stderrBuf, attach.Reader)
	if ctx.Err() != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return ExecOutput{
				ExitCode:        -1,
				TimedOut:        true,
				Stdout:          stdoutBuf.String(),
				Stderr:          stderrBuf.String(),
				StdoutTruncated: stdoutBuf.truncated,
				StderrTruncated: stderrBuf.truncated,
			}, nil
		}
		return ExecOutput{}, ctx.Err()
	}
	if copyErr != nil {
		return ExecOutput{}, copyErr
	}

	// Docker can briefly report Running: true right after the attach stream
	// hits EOF; poll briefly just like the docker CLI.
	var inspect moby.ExecInspectResult
	for i := 0; i < execInspectMaxPolls; i++ {
		inspect, err = api.ExecInspect(ctx, created.ID, moby.ExecInspectOptions{})
		if err != nil || !inspect.Running {
			break
		}
		if i == execInspectMaxPolls-1 {
			break
		}
		select {
		case <-ctx.Done():
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return ExecOutput{
					ExitCode:        -1,
					TimedOut:        true,
					Stdout:          stdoutBuf.String(),
					Stderr:          stderrBuf.String(),
					StdoutTruncated: stdoutBuf.truncated,
					StderrTruncated: stderrBuf.truncated,
				}, nil
			}
			return ExecOutput{}, ctx.Err()
		case <-time.After(pollInterval):
		}
	}
	if err != nil {
		return ExecOutput{}, err
	}
	if inspect.Running {
		return ExecOutput{}, fmt.Errorf("exec %s still running after stream closed", created.ID)
	}
	return ExecOutput{
		ExitCode:        inspect.ExitCode,
		Stdout:          stdoutBuf.String(),
		Stderr:          stderrBuf.String(),
		StdoutTruncated: stdoutBuf.truncated,
		StderrTruncated: stderrBuf.truncated,
	}, nil
}

// cappedBuffer captures up to limit bytes and discards any overflow,
// setting truncated=true so callers avoid unbounded memory growth.
type cappedBuffer struct {
	buf       bytes.Buffer
	limit     int
	truncated bool
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	rem := b.limit - b.buf.Len()
	if rem <= 0 {
		if len(p) > 0 {
			b.truncated = true
		}
		return len(p), nil
	}
	if len(p) > rem {
		b.buf.Write(p[:rem])
		b.truncated = true
		return len(p), nil
	}
	b.buf.Write(p)
	return len(p), nil
}

func (b *cappedBuffer) String() string {
	return b.buf.String()
}
