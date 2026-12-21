package lifecycle_test

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"strings"
	"testing"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
	"github.com/moby/moby/api/types/network"
	moby "github.com/moby/moby/client"
	"github.com/rocha-marcosm/container-lifecycle/internal/lifecycle"
)

// fakeDocker is a hand-rolled DockerClient recording the calls the service
// makes. Unimplemented methods fail loudly instead of silently succeeding.
type fakeDocker struct {
	summaries  []container.Summary
	inspect    container.InspectResponse
	inspectErr error
	listErr    error
	listOpts   moby.ContainerListOptions
	inspectIDs []string
	listCalls  int
}

func (f *fakeDocker) ContainerList(_ context.Context, opts moby.ContainerListOptions) (moby.ContainerListResult, error) {
	f.listCalls++
	f.listOpts = opts
	if f.listErr != nil {
		return moby.ContainerListResult{}, f.listErr
	}
	return moby.ContainerListResult{Items: f.summaries}, nil
}
func (f *fakeDocker) ContainerInspect(_ context.Context, id string, _ moby.ContainerInspectOptions) (moby.ContainerInspectResult, error) {
	f.inspectIDs = append(f.inspectIDs, id)
	if f.inspectErr != nil {
		return moby.ContainerInspectResult{}, f.inspectErr
	}
	return moby.ContainerInspectResult{Container: f.inspect}, nil
}
func (f *fakeDocker) ContainerStart(context.Context, string, moby.ContainerStartOptions) (moby.ContainerStartResult, error) {
	return moby.ContainerStartResult{}, errors.New("fake: not implemented")
}
func (f *fakeDocker) ContainerStop(context.Context, string, moby.ContainerStopOptions) (moby.ContainerStopResult, error) {
	return moby.ContainerStopResult{}, errors.New("fake: not implemented")
}
func (f *fakeDocker) ContainerRestart(context.Context, string, moby.ContainerRestartOptions) (moby.ContainerRestartResult, error) {
	return moby.ContainerRestartResult{}, errors.New("fake: not implemented")
}
func (f *fakeDocker) ContainerRemove(context.Context, string, moby.ContainerRemoveOptions) (moby.ContainerRemoveResult, error) {
	return moby.ContainerRemoveResult{}, errors.New("fake: not implemented")
}
func (f *fakeDocker) ContainerRename(context.Context, string, moby.ContainerRenameOptions) (moby.ContainerRenameResult, error) {
	return moby.ContainerRenameResult{}, errors.New("fake: not implemented")
}
func (f *fakeDocker) ContainerCreate(context.Context, moby.ContainerCreateOptions) (moby.ContainerCreateResult, error) {
	return moby.ContainerCreateResult{}, errors.New("fake: not implemented")
}
func (f *fakeDocker) ImagePull(context.Context, string) error {
	return errors.New("fake: not implemented")
}
func (f *fakeDocker) ImageInspect(context.Context, string) (moby.ImageInspectResult, error) {
	return moby.ImageInspectResult{}, errors.New("fake: not implemented")
}
func (f *fakeDocker) NetworkConnect(context.Context, string, moby.NetworkConnectOptions) (moby.NetworkConnectResult, error) {
	return moby.NetworkConnectResult{}, errors.New("fake: not implemented")
}

var _ lifecycle.DockerClient = (*fakeDocker)(nil)

const (
	fullID  = "abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789"
	otherID = "1111111122222222333333334444444455555555666666667777777788888888"
)

func TestListContainersHealthParsingAndShape(t *testing.T) {
	f := &fakeDocker{summaries: []container.Summary{
		{
			ID: fullID, Names: []string{"/web"}, Image: "nginx:latest",
			Created: 1700000000, State: container.StateRunning,
			Status: "Up 2 hours (healthy)",
			Ports:  []container.PortSummary{{IP: netip.MustParseAddr("0.0.0.0"), PrivatePort: 80, PublicPort: 8080, Type: "tcp"}},
		},
		{ID: otherID, Names: []string{"/db"}, Image: "postgres:16", State: container.StateExited, Status: "Exited (0) 3 days ago"},
		{ID: strings.Repeat("a", 64), Names: []string{"/sick"}, Image: "app:1", State: container.StateRunning, Status: "Up 5 minutes (unhealthy)"},
		{ID: strings.Repeat("b", 64), Names: []string{"/boot"}, Image: "app:2", State: container.StateRunning, Status: "Up 3 seconds (health: starting)"},
	}}
	svc := lifecycle.NewService(f, nil, "")

	out, err := svc.ListContainers(context.Background(), true)
	if err != nil {
		t.Fatal(err)
	}
	if !f.listOpts.All {
		t.Error("includeStopped=true: ContainerListOptions.All = false")
	}
	if len(out.Containers) != 4 {
		t.Fatalf("got %d containers, want 4", len(out.Containers))
	}
	c := out.Containers[0]
	if c.ID != fullID[:12] {
		t.Errorf("short ID = %q, want %q", c.ID, fullID[:12])
	}
	if c.Name != "web" {
		t.Errorf("name = %q, want web (leading / stripped)", c.Name)
	}
	if c.Health != "healthy" || c.Image != "nginx:latest" || c.State != "running" || c.Created != 1700000000 {
		t.Errorf("container = %+v", c)
	}
	if len(c.Ports) != 1 || c.Ports[0].PrivatePort != 80 || c.Ports[0].PublicPort != 8080 || c.Ports[0].IP != "0.0.0.0" || c.Ports[0].Type != "tcp" {
		t.Errorf("ports = %+v", c.Ports)
	}
	if got := []string{out.Containers[1].Health, out.Containers[2].Health, out.Containers[3].Health}; fmt.Sprint(got) != "[ unhealthy starting]" {
		t.Errorf("healths = %v, want [, unhealthy, starting]", got)
	}
	if len(f.inspectIDs) != 0 {
		t.Errorf("ListContainers inspected %v; want no N+1 inspect calls", f.inspectIDs)
	}
}

func TestListContainersIncludeStoppedFalse(t *testing.T) {
	f := &fakeDocker{}
	svc := lifecycle.NewService(f, nil, "")
	if _, err := svc.ListContainers(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	if f.listOpts.All {
		t.Error("includeStopped=false: ContainerListOptions.All = true")
	}
}

func TestListContainersDeniedFlag(t *testing.T) {
	f := &fakeDocker{summaries: []container.Summary{
		{ID: fullID, Names: []string{"/web"}, Image: "nginx", Status: "Up"},
		{ID: otherID, Names: []string{"/other"}, Image: "redis", Status: "Up"},
	}}
	svc := lifecycle.NewService(f, []string{"web"}, otherID[:12]) // name + short-ID prefix
	out, err := svc.ListContainers(context.Background(), true)
	if err != nil {
		t.Fatal(err)
	}
	if !out.Containers[0].Denied {
		t.Error("web (deny-listed by name): Denied = false, want true")
	}
	if !out.Containers[1].Denied {
		t.Error("other (deny-listed by 12-char ID prefix): Denied = false, want true")
	}
}

func TestGetContainerEnvKeysOnly(t *testing.T) {
	f := &fakeDocker{inspect: container.InspectResponse{
		ID:    fullID,
		Image: "sha256:deadbeef",
		Name:  "/web",
		Config: &container.Config{
			Image:       "nginx:latest",
			Env:         []string{"SECRET_TOKEN=hunter2", "PLAIN", "EMPTY="},
			Cmd:         []string{"should-not-appear"},
			Entrypoint:  []string{"also-hidden"},
			Labels:      map[string]string{"k": "v"},
			Healthcheck: &container.HealthConfig{Test: []string{"CMD", "hidden"}},
		},
		HostConfig: &container.HostConfig{
			RestartPolicy: container.RestartPolicy{Name: "unless-stopped"},
		},
		State: &container.State{
			Status:   container.StateRunning,
			ExitCode: 0,
			Health:   &container.Health{Status: container.Healthy, FailingStreak: 0},
		},
		Mounts: []container.MountPoint{
			{Type: mount.TypeVolume, Name: "vol1", Source: "/var/lib/docker/volumes/vol1/_data", Destination: "/data", RW: true},
			{Type: mount.TypeBind, Source: "/host/conf", Destination: "/etc/conf", RW: false},
		},
		NetworkSettings: &container.NetworkSettings{Networks: map[string]*network.EndpointSettings{
			"bridge": {},
			"appnet": {},
		}},
	}}
	svc := lifecycle.NewService(f, nil, "")

	out, err := svc.GetContainer(context.Background(), "web")
	if err != nil {
		t.Fatal(err)
	}
	if len(f.inspectIDs) != 1 || f.inspectIDs[0] != "web" {
		t.Errorf("inspect called with %v, want [web]", f.inspectIDs)
	}
	if out.ID != fullID || out.Name != "web" || out.Image != "nginx:latest" || out.ImageID != "sha256:deadbeef" {
		t.Errorf("detail = %+v", out)
	}
	if out.State != "running" || out.HealthStatus != "healthy" || out.RestartPolicy != "unless-stopped" {
		t.Errorf("detail = %+v", out)
	}
	if got := strings.Join(out.EnvKeys, ","); got != "SECRET_TOKEN,PLAIN,EMPTY" {
		t.Errorf("EnvKeys = %q, want names only", got)
	}
	if got := strings.Join(out.Networks, ","); got != "appnet,bridge" {
		t.Errorf("Networks = %q, want sorted", got)
	}
	if len(out.Mounts) != 2 || out.Mounts[0].Destination != "/data" || !out.Mounts[0].RW || out.Mounts[1].Source != "/host/conf" {
		t.Errorf("Mounts = %+v", out.Mounts)
	}
}

func TestGetContainerErrors(t *testing.T) {
	svc := lifecycle.NewService(&fakeDocker{inspectErr: errors.New("no such container")}, nil, "")
	if _, err := svc.GetContainer(context.Background(), "  "); err == nil {
		t.Error("empty target: want error")
	}
	if _, err := svc.GetContainer(context.Background(), "missing"); err == nil || !strings.Contains(err.Error(), "missing") {
		t.Errorf("inspect failure err = %v, want error mentioning target", err)
	}
	if _, err := svc.ListContainers(context.Background(), true); err != nil {
		t.Errorf("list with empty fake: %v", err)
	}
	svc2 := lifecycle.NewService(&fakeDocker{listErr: errors.New("socket gone")}, nil, "")
	if _, err := svc2.ListContainers(context.Background(), true); err == nil {
		t.Error("list failure: want error")
	}
}
