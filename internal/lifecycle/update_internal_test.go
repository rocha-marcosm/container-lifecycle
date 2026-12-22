package lifecycle

import (
	"context"
	"errors"
	"testing"

	"github.com/moby/moby/api/types/container"
	moby "github.com/moby/moby/client"
)

func TestBindTargets(t *testing.T) {
	cases := []struct {
		bind string
		dest string
		want bool
	}{
		{"/mnt:/data", "/data", true},
		{"/mnt:/data:ro", "/data", true},
		{"/mnt:/data:ro,z,rslave", "/data", true},
		{"/mnt/a:b:/data:ro", "/data", true},
		{"/mnt/a:b:/data", "/data", true},
		{"/a:/data:/other", "/data", false},
		{"/a:/data:/other:ro", "/data", false},
		{"/a:/data:/other", "/other", true},
		{"/a:/data:/other:ro", "/other", true},
		{"/mnt:/data2", "/data", false},
		{"/mnt:/data2:ro", "/data", false},
		{"/mnt:/app/data", "/data", false},
		{"invalid-no-colon", "/data", false},
	}
	for _, tc := range cases {
		if got := bindTargets(tc.bind, tc.dest); got != tc.want {
			t.Errorf("bindTargets(%q, %q) = %v, want %v", tc.bind, tc.dest, got, tc.want)
		}
	}
}

type startCtxFake struct {
	DockerClient
	gotCtxErr error
	started   bool
}

func (f *startCtxFake) ContainerStart(ctx context.Context, _ string, _ moby.ContainerStartOptions) (moby.ContainerStartResult, error) {
	f.started = true
	f.gotCtxErr = ctx.Err()
	return moby.ContainerStartResult{}, nil
}

func TestBestEffortStartDetachesCancelledContext(t *testing.T) {
	f := &startCtxFake{}
	s := &Service{docker: f} // also exercises nil-logger safety on s.log()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	s.bestEffortStart(ctx, "deadbeef")
	if !f.started {
		t.Fatal("expected ContainerStart to be called")
	}
	if f.gotCtxErr != nil {
		t.Fatalf("expected non-cancelled context for bestEffortStart, got %v", f.gotCtxErr)
	}
	if s.log() == nil {
		t.Fatal("expected s.log() to fall back to slog.Default() when logger is nil")
	}
}

type stopFailFake struct {
	DockerClient
	cancelFn   context.CancelFunc
	startCalls int
	startErr   error
}

func (f *stopFailFake) ContainerStop(_ context.Context, _ string, _ moby.ContainerStopOptions) (moby.ContainerStopResult, error) {
	if f.cancelFn != nil {
		f.cancelFn()
	}
	return moby.ContainerStopResult{}, errors.New("stop deadline exceeded")
}

func (f *stopFailFake) ContainerStart(ctx context.Context, _ string, _ moby.ContainerStartOptions) (moby.ContainerStartResult, error) {
	f.startCalls++
	f.startErr = ctx.Err()
	return moby.ContainerStartResult{}, nil
}

func TestSwapPreRenameStopFailureUsesFreshRestartContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	f := &stopFailFake{cancelFn: cancel}
	s := &Service{docker: f}
	ins := container.InspectResponse{ID: "1234567890abcdef1234567890abcdef1234567890abcdef1234567890abcdef"}

	_, err := s.swap(ctx, ins, "web", "img:latest", "sha256:old", "sha256:new")
	if err == nil {
		t.Fatal("expected error from failed stop")
	}
	if f.startCalls != 1 {
		t.Fatalf("startCalls = %d, want 1", f.startCalls)
	}
	if f.startErr != nil {
		t.Fatalf("pre-rename restart received cancelled ctx: %v", f.startErr)
	}
}
