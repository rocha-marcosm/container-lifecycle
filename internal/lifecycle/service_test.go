package lifecycle_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
	"github.com/moby/moby/api/types/network"
	moby "github.com/moby/moby/client"
	"github.com/rocha-marcosm/container-lifecycle/internal/lifecycle"
)

type stopCall struct {
	id      string
	timeout *int
}
type removeCall struct {
	id   string
	opts moby.ContainerRemoveOptions
}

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

	mu           sync.Mutex
	sequence     []string
	startCalls   []string
	stopCalls    []stopCall
	restartCalls []stopCall
	removeCalls  []removeCall
	startErr     error
	stopErr      error
	restartErr   error
	removeErr    error
	stopHook     func()
	stopHookOnce sync.Once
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
	f.mu.Lock()
	f.inspectIDs = append(f.inspectIDs, id)
	f.mu.Unlock()
	if f.inspectErr != nil {
		return moby.ContainerInspectResult{}, f.inspectErr
	}
	return moby.ContainerInspectResult{Container: f.inspect}, nil
}
func (f *fakeDocker) ContainerStart(_ context.Context, id string, _ moby.ContainerStartOptions) (moby.ContainerStartResult, error) {
	f.mu.Lock()
	f.sequence = append(f.sequence, "start")
	f.startCalls = append(f.startCalls, id)
	err := f.startErr
	f.mu.Unlock()
	if err != nil {
		return moby.ContainerStartResult{}, err
	}
	return moby.ContainerStartResult{}, nil
}
func timeoutCopy(p *int) *int {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}
func (f *fakeDocker) ContainerStop(_ context.Context, id string, o moby.ContainerStopOptions) (moby.ContainerStopResult, error) {
	f.mu.Lock()
	f.sequence = append(f.sequence, "stop")
	f.stopCalls = append(f.stopCalls, stopCall{id: id, timeout: timeoutCopy(o.Timeout)})
	err, hook := f.stopErr, f.stopHook
	f.mu.Unlock()
	if hook != nil {
		f.stopHookOnce.Do(hook)
	}
	if err != nil {
		return moby.ContainerStopResult{}, err
	}
	return moby.ContainerStopResult{}, nil
}
func (f *fakeDocker) ContainerRestart(_ context.Context, id string, o moby.ContainerRestartOptions) (moby.ContainerRestartResult, error) {
	f.mu.Lock()
	f.sequence = append(f.sequence, "restart")
	f.restartCalls = append(f.restartCalls, stopCall{id: id, timeout: timeoutCopy(o.Timeout)})
	err := f.restartErr
	f.mu.Unlock()
	if err != nil {
		return moby.ContainerRestartResult{}, err
	}
	return moby.ContainerRestartResult{}, nil
}
func (f *fakeDocker) ContainerRemove(_ context.Context, id string, o moby.ContainerRemoveOptions) (moby.ContainerRemoveResult, error) {
	f.mu.Lock()
	f.sequence = append(f.sequence, "remove")
	f.removeCalls = append(f.removeCalls, removeCall{id: id, opts: o})
	err := f.removeErr
	f.mu.Unlock()
	if err != nil {
		return moby.ContainerRemoveResult{}, err
	}
	return moby.ContainerRemoveResult{}, nil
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
func (f *fakeDocker) ContainerExec(context.Context, string, lifecycle.ExecSpec, int) (lifecycle.ExecOutput, error) {
	return lifecycle.ExecOutput{}, errors.New("fake: not implemented")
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

// --- Ticket #3: mutating tools, deny enforcement, locks, audit ---

func intPtr(v int) *int { return &v }

func runningInspect(id, name string, running bool) container.InspectResponse {
	st := container.State{Status: container.StateExited}
	if running {
		st = container.State{Status: container.StateRunning, Running: true}
	}
	return container.InspectResponse{
		ID: id, Name: "/" + strings.TrimPrefix(name, "/"),
		Config: &container.Config{Image: "nginx:latest"},
		State:  &st,
	}
}

func mutatingCallCount(f *fakeDocker) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.startCalls) + len(f.stopCalls) + len(f.restartCalls) + len(f.removeCalls)
}

func TestStartStopRestartSuccess(t *testing.T) {
	ctx := context.Background()

	f := &fakeDocker{inspect: runningInspect(fullID, "web", false)}
	svc := lifecycle.NewService(f, nil, "")
	out, err := svc.StartContainer(ctx, "web")
	if err != nil {
		t.Fatal(err)
	}
	if out != (lifecycle.MutationResult{Status: "started", ID: fullID, Name: "web"}) {
		t.Errorf("start out = %+v", out)
	}
	if len(f.startCalls) != 1 || f.startCalls[0] != fullID {
		t.Errorf("start docker calls = %v, want [fullID] (canonical, not raw target)", f.startCalls)
	}

	for name, tc := range map[string]struct {
		timeout *int
		want    int
	}{
		"omitted defaults 10": {nil, 10},
		"zero allowed":        {intPtr(0), 0},
		"explicit 5":          {intPtr(5), 5},
	} {
		f := &fakeDocker{inspect: runningInspect(fullID, "web", true)}
		svc := lifecycle.NewService(f, nil, "")
		out, err := svc.StopContainer(ctx, "web", tc.timeout)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if out.Status != "stopped" || out.ID != fullID || out.Name != "web" {
			t.Errorf("%s: out = %+v", name, out)
		}
		if len(f.stopCalls) != 1 || f.stopCalls[0].id != fullID || f.stopCalls[0].timeout == nil || *f.stopCalls[0].timeout != tc.want {
			t.Errorf("%s: stop calls = %+v, want timeout %d", name, f.stopCalls, tc.want)
		}
	}

	f = &fakeDocker{inspect: runningInspect(fullID, "web", true)}
	svc = lifecycle.NewService(f, nil, "")
	out, err = svc.RestartContainer(ctx, fullID[:12], nil)
	if err != nil {
		t.Fatal(err)
	}
	if out.Status != "restarted" || len(f.restartCalls) != 1 || *f.restartCalls[0].timeout != 10 {
		t.Errorf("restart out=%+v calls=%+v, want restarted/10s", out, f.restartCalls)
	}
}

func TestNegativeTimeoutRejectedNoDockerCallAndLockReleased(t *testing.T) {
	ctx := context.Background()
	buf := &lockedBuffer{}
	f := &fakeDocker{inspect: runningInspect(fullID, "web", true)}
	svc := lifecycle.NewService(f, nil, "", lifecycle.WithLogger(slog.New(slog.NewJSONHandler(buf, nil))))

	if _, err := svc.StopContainer(ctx, "web", intPtr(-1)); err == nil {
		t.Error("stop timeout -1: want error")
	}
	if _, err := svc.RestartContainer(ctx, "web", intPtr(-5)); err == nil {
		t.Error("restart timeout -5: want error")
	}
	if len(f.inspectIDs) != 0 {
		t.Errorf("negative timeout called ContainerInspect %d times (%v), want 0", len(f.inspectIDs), f.inspectIDs)
	}
	if mutatingCallCount(f) != 0 {
		t.Errorf("negative timeout made %d docker calls, want 0: seq=%v", mutatingCallCount(f), f.sequence)
	}
	// Both invalid calls must still emit error audit records.
	recs := buf.lines()
	if len(recs) != 2 {
		t.Fatalf("got %d audit records for negative timeouts, want 2: %v", len(recs), recs)
	}
	for i, wantTool := range []string{"stop_container", "restart_container"} {
		if recs[i]["tool"] != wantTool || recs[i]["outcome"] != "error" || recs[i]["target"] != "web" || recs[i]["resolved_id"] != "" {
			t.Errorf("audit[%d] = %v, want tool=%s outcome=error target=web resolved_id=''", i, recs[i], wantTool)
		}
	}
	// Lock must not leak: a valid call afterwards succeeds.
	if _, err := svc.StopContainer(ctx, "web", nil); err != nil {
		t.Errorf("stop after negative rejection (lock leak?): %v", err)
	}
}

func TestRemoveContainerRules(t *testing.T) {
	ctx := context.Background()

	// Running + !force: refused, untouched (CUJ-4 first half).
	f := &fakeDocker{inspect: runningInspect(fullID, "web", true)}
	svc := lifecycle.NewService(f, nil, "")
	if _, err := svc.RemoveContainer(ctx, "web", false); err == nil {
		t.Error("remove running without force: want error")
	}
	if mutatingCallCount(f) != 0 {
		t.Errorf("remove running without force touched docker: seq=%v", f.sequence)
	}

	// Running + force: stop 10s, then remove Force:false RemoveVolumes:false (CUJ-4).
	f = &fakeDocker{inspect: runningInspect(fullID, "web", true)}
	svc = lifecycle.NewService(f, nil, "")
	out, err := svc.RemoveContainer(ctx, "web", true)
	if err != nil {
		t.Fatal(err)
	}
	if out != (lifecycle.MutationResult{Status: "removed", ID: fullID, Name: "web"}) {
		t.Errorf("remove out = %+v", out)
	}
	if got := strings.Join(f.sequence, ","); got != "stop,remove" {
		t.Errorf("sequence = %q, want stop,remove", got)
	}
	if len(f.stopCalls) != 1 || f.stopCalls[0].timeout == nil || *f.stopCalls[0].timeout != 10 {
		t.Errorf("force-remove stop calls = %+v, want one 10s stop", f.stopCalls)
	}
	if len(f.removeCalls) != 1 || f.removeCalls[0].id != fullID || f.removeCalls[0].opts.Force || f.removeCalls[0].opts.RemoveVolumes {
		t.Errorf("remove calls = %+v, want Force:false RemoveVolumes:false on canonical ID", f.removeCalls)
	}

	// Stopped,force: remove directly, no stop.
	f = &fakeDocker{inspect: runningInspect(fullID, "web", false)}
	svc = lifecycle.NewService(f, nil, "")
	if _, err := svc.RemoveContainer(ctx, "web", true); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(f.sequence, ","); got != "remove" {
		t.Errorf("stopped force-remove sequence = %q, want remove only", got)
	}
}

func TestDenyBlocksEveryMutatingToolRecreatedSameName(t *testing.T) {
	ctx := context.Background()
	// Deny entry is the (old) name with a leading slash. Inspect resolves to a
	// brand-new canonical ID with the same name: must still block (dynamic).
	calls := []struct {
		name string
		call func(svc *lifecycle.Service) error
	}{
		{"start", func(s *lifecycle.Service) error { _, e := s.StartContainer(ctx, "web"); return e }},
		{"stop", func(s *lifecycle.Service) error { _, e := s.StopContainer(ctx, "web", nil); return e }},
		{"restart", func(s *lifecycle.Service) error { _, e := s.RestartContainer(ctx, "web", nil); return e }},
		{"remove", func(s *lifecycle.Service) error { _, e := s.RemoveContainer(ctx, "web", true); return e }},
	}
	for _, tc := range calls {
		f := &fakeDocker{inspect: runningInspect(otherID, "web", true)} // recreated: new ID
		svc := lifecycle.NewService(f, []string{"/web"}, "")
		err := tc.call(svc)
		if !errors.Is(err, lifecycle.ErrContainerDenied) {
			t.Errorf("%s on denied recreated container: err = %v, want ErrContainerDenied", tc.name, err)
		}
		if mutatingCallCount(f) != 0 {
			t.Errorf("%s reached docker despite deny: seq=%v", tc.name, f.sequence)
		}
	}
}

func TestSelfProtectionByNameShortAndFullID(t *testing.T) {
	ctx := context.Background()
	// CUJ-3: own container addressed by name, short ID, or full ID.
	for _, target := range []string{"container-lifecycle", fullID[:12], fullID} {
		f := &fakeDocker{inspect: runningInspect(fullID, "container-lifecycle", true)}
		svc := lifecycle.NewService(f, nil, fullID) // selfID = fullID via DetectSelfID
		_, err := svc.StopContainer(ctx, target, nil)
		if !errors.Is(err, lifecycle.ErrContainerDenied) {
			t.Errorf("target %q: err = %v, want ErrContainerDenied", target, err)
		}
		if mutatingCallCount(f) != 0 {
			t.Errorf("target %q reached docker: seq=%v", target, f.sequence)
		}
	}
}

func TestDenyPrefixRules(t *testing.T) {
	ctx := context.Background()

	// 12-char prefix entry blocks.
	f := &fakeDocker{inspect: runningInspect(fullID, "web", true)}
	svc := lifecycle.NewService(f, []string{fullID[:12]}, "")
	if _, err := svc.StopContainer(ctx, "web", nil); !errors.Is(err, lifecycle.ErrContainerDenied) {
		t.Errorf("12-char prefix deny: err=%v, want ErrContainerDenied", err)
	}

	// 11-char prefix must NOT block as an ID prefix.
	f = &fakeDocker{inspect: runningInspect(fullID, "web", true)}
	svc = lifecycle.NewService(f, []string{fullID[:11]}, "")
	if _, err := svc.StopContainer(ctx, "web", nil); err != nil {
		t.Errorf("11-char prefix should not deny, got: %v", err)
	}

	// Full-ID entry blocks; whitespace/case/leading-slash name entry blocks.
	for name, deny := range map[string][]string{
		"full ID":      {fullID},
		"slash name":   {"/web"},
		"spaced Upper": {"  WEB  "},
	} {
		f := &fakeDocker{inspect: runningInspect(fullID, "web", true)}
		svc := lifecycle.NewService(f, deny, "")
		if _, err := svc.StopContainer(ctx, "web", nil); !errors.Is(err, lifecycle.ErrContainerDenied) {
			t.Errorf("%s deny %v: err=%v, want ErrContainerDenied", name, deny, err)
		}
	}
}

func TestBusyWhileMutationInFlightAndRelease(t *testing.T) {
	ctx := context.Background()
	entered := make(chan struct{})
	release := make(chan struct{})
	f := &fakeDocker{inspect: runningInspect(fullID, "web", true)}
	f.stopHook = func() { close(entered); <-release }
	svc := lifecycle.NewService(f, nil, "")

	done := make(chan error, 1)
	go func() { _, err := svc.StopContainer(ctx, "web", nil); done <- err }()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("first stop never reached docker")
	}

	// Same container via its full ID (different raw target) must be busy.
	if _, err := svc.RestartContainer(ctx, fullID, nil); !errors.Is(err, lifecycle.ErrContainerBusy) {
		t.Errorf("concurrent restart err = %v, want ErrContainerBusy", err)
	}
	if _, err := svc.StopContainer(ctx, fullID[:12], nil); !errors.Is(err, lifecycle.ErrContainerBusy) {
		t.Errorf("concurrent stop err = %v, want ErrContainerBusy", err)
	}

	close(release)
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("first stop: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("first stop never finished")
	}

	// Released after success.
	if _, err := svc.StopContainer(ctx, "web", nil); err != nil {
		t.Errorf("stop after release: %v", err)
	}
}

func TestLockReleasedAfterDockerError(t *testing.T) {
	ctx := context.Background()
	f := &fakeDocker{inspect: runningInspect(fullID, "web", true), stopErr: errors.New("docker exploded")}
	svc := lifecycle.NewService(f, nil, "")
	if _, err := svc.StopContainer(ctx, "web", nil); err == nil {
		t.Fatal("want docker error")
	}
	f.mu.Lock()
	f.stopErr = nil
	f.mu.Unlock()
	if _, err := svc.StopContainer(ctx, "web", nil); err != nil {
		t.Errorf("retry after docker error (lock leak?): %v", err)
	}
}

type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}
func (b *lockedBuffer) lines() []map[string]any {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(b.buf.String()), "\n") {
		if line == "" {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err == nil {
			out = append(out, m)
		}
	}
	return out
}

// Audit outcomes are exactly: "ok", "denied", "busy", "error".
func TestAuditLogPerOutcome(t *testing.T) {
	ctx := context.Background()
	find := func(recs []map[string]any, outcome string) map[string]any {
		for _, r := range recs {
			if r["outcome"] == outcome {
				return r
			}
		}
		return nil
	}
	assertFields := func(t *testing.T, r map[string]any, tool, target, resolvedID string) {
		t.Helper()
		for _, k := range []string{"tool", "target", "resolved_id", "outcome", "duration_ms"} {
			if _, ok := r[k]; !ok {
				t.Errorf("audit record missing %q: %v", k, r)
			}
		}
		if r["tool"] != tool || r["target"] != target || r["resolved_id"] != resolvedID {
			t.Errorf("audit = tool:%v target:%v resolved_id:%v, want %s/%s/%s", r["tool"], r["target"], r["resolved_id"], tool, target, resolvedID)
		}
	}

	// ok
	buf := &lockedBuffer{}
	f := &fakeDocker{inspect: runningInspect(fullID, "web", true)}
	svc := lifecycle.NewService(f, nil, "", lifecycle.WithLogger(slog.New(slog.NewJSONHandler(buf, nil))))
	if _, err := svc.StopContainer(ctx, "web", nil); err != nil {
		t.Fatal(err)
	}
	if r := find(buf.lines(), "ok"); r == nil {
		t.Errorf("no ok audit record in %v", buf.lines())
	} else {
		assertFields(t, r, "stop_container", "web", fullID)
	}

	// denied
	buf = &lockedBuffer{}
	f = &fakeDocker{inspect: runningInspect(fullID, "web", true)}
	svc = lifecycle.NewService(f, []string{"web"}, "", lifecycle.WithLogger(slog.New(slog.NewJSONHandler(buf, nil))))
	_, _ = svc.StopContainer(ctx, "web", nil)
	if r := find(buf.lines(), "denied"); r == nil {
		t.Errorf("no denied audit record in %v", buf.lines())
	} else {
		assertFields(t, r, "stop_container", "web", fullID)
	}

	// error: docker failure
	buf = &lockedBuffer{}
	f = &fakeDocker{inspect: runningInspect(fullID, "web", true), stopErr: errors.New("boom")}
	svc = lifecycle.NewService(f, nil, "", lifecycle.WithLogger(slog.New(slog.NewJSONHandler(buf, nil))))
	_, _ = svc.StopContainer(ctx, "web", nil)
	if r := find(buf.lines(), "error"); r == nil {
		t.Errorf("no error audit record in %v", buf.lines())
	} else {
		assertFields(t, r, "stop_container", "web", fullID)
	}

	// busy: first call blocks in docker, second is rejected.
	buf = &lockedBuffer{}
	entered := make(chan struct{})
	release := make(chan struct{})
	f = &fakeDocker{inspect: runningInspect(fullID, "web", true)}
	f.stopHook = func() { close(entered); <-release }
	svc = lifecycle.NewService(f, nil, "", lifecycle.WithLogger(slog.New(slog.NewJSONHandler(buf, nil))))
	done := make(chan error, 1)
	go func() { _, err := svc.StopContainer(ctx, "web", nil); done <- err }()
	<-entered
	_, _ = svc.StopContainer(ctx, "web", nil)
	close(release)
	if err := <-done; err != nil {
		t.Errorf("first StopContainer failed: %v", err)
	}
	if r := find(buf.lines(), "busy"); r == nil {
		t.Errorf("no busy audit record in %v", buf.lines())
	} else {
		assertFields(t, r, "stop_container", "web", fullID)
	}
}

func TestAuditReadOnlyTools(t *testing.T) {
	ctx := context.Background()
	find := func(recs []map[string]any, tool string) map[string]any {
		for _, r := range recs {
			if r["tool"] == tool {
				return r
			}
		}
		return nil
	}
	checkFields := func(t *testing.T, r map[string]any, tool, target, outcome string) {
		t.Helper()
		if r == nil {
			t.Fatalf("no audit record for %s", tool)
		}
		for _, k := range []string{"tool", "target", "resolved_id", "outcome", "duration_ms"} {
			if _, ok := r[k]; !ok {
				t.Errorf("%s audit missing %q: %v", tool, k, r)
			}
		}
		if r["tool"] != tool || r["target"] != target || r["outcome"] != outcome {
			t.Errorf("audit = tool:%v target:%v outcome:%v, want %s/%s/%s (%v)", r["tool"], r["target"], r["outcome"], tool, target, outcome, r)
		}
	}

	// list ok: target ""
	buf := &lockedBuffer{}
	f := &fakeDocker{summaries: []container.Summary{{ID: fullID, Names: []string{"/web"}, Image: "nginx", Status: "Up"}}}
	svc := lifecycle.NewService(f, nil, "", lifecycle.WithLogger(slog.New(slog.NewJSONHandler(buf, nil))))
	if _, err := svc.ListContainers(ctx, true); err != nil {
		t.Fatal(err)
	}
	checkFields(t, find(buf.lines(), "list_containers"), "list_containers", "", "ok")

	// get ok: target param
	buf = &lockedBuffer{}
	f2 := &fakeDocker{inspect: runningInspect(fullID, "web", true)}
	svc = lifecycle.NewService(f2, nil, "", lifecycle.WithLogger(slog.New(slog.NewJSONHandler(buf, nil))))
	if _, err := svc.GetContainer(ctx, "web"); err != nil {
		t.Fatal(err)
	}
	r := find(buf.lines(), "get_container")
	checkFields(t, r, "get_container", "web", "ok")
	if r["resolved_id"] != fullID {
		t.Errorf("get resolved_id=%v want %s", r["resolved_id"], fullID)
	}

	// get error
	buf = &lockedBuffer{}
	svc = lifecycle.NewService(&fakeDocker{inspectErr: errors.New("no such")}, nil, "", lifecycle.WithLogger(slog.New(slog.NewJSONHandler(buf, nil))))
	_, _ = svc.GetContainer(ctx, "missing")
	checkFields(t, find(buf.lines(), "get_container"), "get_container", "missing", "error")

	// list error
	buf = &lockedBuffer{}
	svc = lifecycle.NewService(&fakeDocker{listErr: errors.New("gone")}, nil, "", lifecycle.WithLogger(slog.New(slog.NewJSONHandler(buf, nil))))
	_, _ = svc.ListContainers(ctx, true)
	checkFields(t, find(buf.lines(), "list_containers"), "list_containers", "", "error")
}

func TestAuditTruncatesOversizedTarget(t *testing.T) {
	ctx := context.Background()
	buf := &lockedBuffer{}
	svc := lifecycle.NewService(&fakeDocker{inspectErr: errors.New("no such")}, nil, "", lifecycle.WithLogger(slog.New(slog.NewJSONHandler(buf, nil))))

	oversized := strings.Repeat("x", 1024)
	_, _ = svc.GetContainer(ctx, oversized)

	recs := buf.lines()
	if len(recs) != 1 {
		t.Fatalf("got %d audit records, want 1", len(recs))
	}
	loggedTarget, _ := recs[0]["target"].(string)
	if got := len([]rune(loggedTarget)); got != 128+3 {
		t.Errorf("logged target rune length = %d, want %d", got, 128+3)
	}
	if !strings.HasSuffix(loggedTarget, "...") {
		t.Errorf("logged target %q should indicate truncation with ...", loggedTarget)
	}
}

func TestDetectSelfIDExplicitPaths(t *testing.T) {
	ctx := context.Background()

	// Explicit + inspectable: returns canonical ID from inspect.
	f := &fakeDocker{inspect: container.InspectResponse{ID: fullID, Name: "/self"}}
	got, err := lifecycle.DetectSelfID(ctx, f, fullID[:12])
	if err != nil || got != fullID {
		t.Errorf("explicit ok: got=%q err=%v, want %q", got, err, fullID)
	}

	// Explicit but uninspectable: error (startup must fail in main).
	f = &fakeDocker{inspectErr: errors.New("no such container")}
	if _, err := lifecycle.DetectSelfID(ctx, f, "deadbeefdeadbeef"); err == nil {
		t.Error("explicit uninspectable: want error")
	}
}
