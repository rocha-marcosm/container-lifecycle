package lifecycle_test

import (
	"context"
	"errors"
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

type runExecFake struct {
	fakeDocker

	mu              sync.Mutex
	pullRefs        []string
	pullErr         error
	createCalls     []moby.ContainerCreateOptions
	createID        string
	createErr       error
	createHook      func()
	execCalls       []execCall
	execOut         lifecycle.ExecOutput
	execErr         error
	execHook        func(ctx context.Context)
	execHasDeadline bool
	removeCtxErr    error
}

type execCall struct {
	id             string
	spec           lifecycle.ExecSpec
	maxOutputBytes int
}

func (f *runExecFake) ImagePull(_ context.Context, ref string) error {
	f.mu.Lock()
	f.pullRefs = append(f.pullRefs, ref)
	err := f.pullErr
	f.mu.Unlock()
	return err
}

func (f *runExecFake) ContainerCreate(_ context.Context, opts moby.ContainerCreateOptions) (moby.ContainerCreateResult, error) {
	f.mu.Lock()
	f.createCalls = append(f.createCalls, opts)
	id, err, hook := f.createID, f.createErr, f.createHook
	f.mu.Unlock()
	if hook != nil {
		hook()
	}
	if err != nil {
		return moby.ContainerCreateResult{}, err
	}
	if id == "" {
		id = fullID
	}
	return moby.ContainerCreateResult{ID: id}, nil
}

func (f *runExecFake) ContainerRemove(ctx context.Context, id string, o moby.ContainerRemoveOptions) (moby.ContainerRemoveResult, error) {
	f.mu.Lock()
	f.removeCtxErr = ctx.Err()
	f.mu.Unlock()
	return f.fakeDocker.ContainerRemove(ctx, id, o)
}

func (f *runExecFake) ContainerExec(ctx context.Context, containerID string, spec lifecycle.ExecSpec, maxOutputBytes int) (lifecycle.ExecOutput, error) {
	f.mu.Lock()
	_, f.execHasDeadline = ctx.Deadline()
	f.execCalls = append(f.execCalls, execCall{id: containerID, spec: spec, maxOutputBytes: maxOutputBytes})
	out, err, hook := f.execOut, f.execErr, f.execHook
	f.mu.Unlock()
	if hook != nil {
		hook(ctx)
	}
	if err != nil {
		return lifecycle.ExecOutput{}, err
	}
	return out, nil
}

var _ lifecycle.DockerClient = (*runExecFake)(nil)

func TestRunContainerSuccessAndGuardrailDefaults(t *testing.T) {
	ctx := context.Background()
	buf := &lockedBuffer{}
	f := &runExecFake{createID: fullID}
	svc := lifecycle.NewService(f, nil, "", lifecycle.WithLogger(slog.New(slog.NewJSONHandler(buf, nil))))

	res, err := svc.RunContainer(ctx, lifecycle.RunOptions{
		Image:         "nginx:1.27",
		Name:          "web-new",
		Cmd:           []string{"nginx", "-g", "daemon off;"},
		Env:           []string{"PORT=80"},
		Ports:         []string{"0.0.0.0:8080:80/tcp", "8443:443", "[::1]:9090:9090/udp", "127.0.0.1::8081"},
		WorkingDir:    "/srv",
		RestartPolicy: "unless-stopped",
		Pull:          true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res != (lifecycle.RunResult{Status: "running", ID: fullID, Name: "web-new", Image: "nginx:1.27"}) {
		t.Errorf("res = %+v", res)
	}
	if len(f.pullRefs) != 1 || f.pullRefs[0] != "nginx:1.27" {
		t.Errorf("pullRefs = %v, want [nginx:1.27]", f.pullRefs)
	}
	if len(f.createCalls) != 1 {
		t.Fatalf("createCalls = %d, want 1", len(f.createCalls))
	}
	cc := f.createCalls[0]
	if cc.Name != "web-new" || cc.Config.Image != "nginx:1.27" || cc.Config.WorkingDir != "/srv" {
		t.Errorf("create opts = %+v", cc)
	}
	// S7: ownership label set.
	if cc.Config.Labels[lifecycle.CreatedByLabelKey] != lifecycle.CreatedByLabelValue {
		t.Errorf("labels = %+v, want %s=%s", cc.Config.Labels, lifecycle.CreatedByLabelKey, lifecycle.CreatedByLabelValue)
	}
	// S5: hardened defaults (no privileged/binds/mounts, no-new-privileges, pids & memory caps).
	if cc.HostConfig.Privileged || len(cc.HostConfig.Binds) != 0 || len(cc.HostConfig.Mounts) != 0 {
		t.Errorf("guardrail violated: HostConfig = %+v", cc.HostConfig)
	}
	if len(cc.HostConfig.SecurityOpt) != 1 || cc.HostConfig.SecurityOpt[0] != "no-new-privileges:true" {
		t.Errorf("SecurityOpt = %v, want [no-new-privileges:true]", cc.HostConfig.SecurityOpt)
	}
	if cc.HostConfig.Resources.PidsLimit == nil || *cc.HostConfig.Resources.PidsLimit != 1024 {
		t.Errorf("PidsLimit = %v, want 1024", cc.HostConfig.Resources.PidsLimit)
	}
	if cc.HostConfig.Resources.Memory != 2<<30 {
		t.Errorf("Memory = %d, want %d", cc.HostConfig.Resources.Memory, int64(2<<30))
	}
	if cc.HostConfig.Resources.NanoCPUs != 2_000_000_000 {
		t.Errorf("NanoCPUs = %d, want 2000000000", cc.HostConfig.Resources.NanoCPUs)
	}
	if cc.HostConfig.LogConfig.Type != "json-file" || cc.HostConfig.LogConfig.Config["max-size"] != "10m" || cc.HostConfig.LogConfig.Config["max-file"] != "3" {
		t.Errorf("LogConfig = %+v, want json-file max-size=10m max-file=3", cc.HostConfig.LogConfig)
	}
	if cc.HostConfig.RestartPolicy.Name != container.RestartPolicyUnlessStopped {
		t.Errorf("restart policy = %q, want unless-stopped", cc.HostConfig.RestartPolicy.Name)
	}
	// S6 + C3: omitted host IP defaults to 127.0.0.1; explicit 0.0.0.0 preserved; ephemeral host port "" supported.
	p443 := network.MustParsePort("443/tcp")
	if got := cc.HostConfig.PortBindings[p443]; len(got) != 1 || got[0].HostIP != netip.MustParseAddr("127.0.0.1") || got[0].HostPort != "8443" {
		t.Errorf("443/tcp binding = %+v, want 127.0.0.1:8443", got)
	}
	p80 := network.MustParsePort("80/tcp")
	if got := cc.HostConfig.PortBindings[p80]; len(got) != 1 || got[0].HostIP != netip.MustParseAddr("0.0.0.0") || got[0].HostPort != "8080" {
		t.Errorf("80/tcp binding = %+v, want 0.0.0.0:8080", got)
	}
	p8081 := network.MustParsePort("8081/tcp")
	if got := cc.HostConfig.PortBindings[p8081]; len(got) != 1 || got[0].HostIP != netip.MustParseAddr("127.0.0.1") || got[0].HostPort != "" {
		t.Errorf("8081/tcp ephemeral binding = %+v, want 127.0.0.1:''", got)
	}
	if len(f.startCalls) != 1 || f.startCalls[0] != fullID {
		t.Errorf("startCalls = %v, want [%s]", f.startCalls, fullID)
	}
	// S3: audit log includes image field even when name is set.
	recs := buf.lines()
	if len(recs) != 1 || recs[0]["tool"] != "run_container" || recs[0]["outcome"] != "ok" || recs[0]["resolved_id"] != fullID || recs[0]["image"] != "nginx:1.27" {
		t.Errorf("audit = %v", recs)
	}
}

func TestRunContainerValidationAndErrorPaths(t *testing.T) {
	ctx := context.Background()

	// Empty image, invalid restart_policy, invalid ports rejected before Docker.
	f := &runExecFake{}
	svc := lifecycle.NewService(f, nil, "")
	if _, err := svc.RunContainer(ctx, lifecycle.RunOptions{Image: "  "}); err == nil {
		t.Error("empty image: want error")
	}
	if _, err := svc.RunContainer(ctx, lifecycle.RunOptions{Image: "alpine", RestartPolicy: "bogus"}); err == nil {
		t.Error("invalid restart_policy: want error")
	}
	for _, bad := range []string{"80", "abc:80", "99999:80", "notip:8080:80", "8080:bad"} {
		if _, err := svc.RunContainer(ctx, lifecycle.RunOptions{Image: "alpine", Ports: []string{bad}}); err == nil {
			t.Errorf("bad port %q: want error", bad)
		}
	}
	if len(f.createCalls) != 0 || len(f.pullRefs) != 0 {
		t.Errorf("invalid args reached docker: creates=%d pulls=%d", len(f.createCalls), len(f.pullRefs))
	}

	// Deny-listed name (exact and >=12-char hex ID prefix of denied/self full ID) rejected.
	buf := &lockedBuffer{}
	svc = lifecycle.NewService(f, []string{"nginx-proxy"}, fullID, lifecycle.WithLogger(slog.New(slog.NewJSONHandler(buf, nil))))
	if _, err := svc.RunContainer(ctx, lifecycle.RunOptions{Image: "nginx", Name: "nginx-proxy"}); !errors.Is(err, lifecycle.ErrContainerDenied) {
		t.Errorf("denied name err = %v, want ErrContainerDenied", err)
	}
	if _, err := svc.RunContainer(ctx, lifecycle.RunOptions{Image: "nginx", Name: fullID[:12]}); !errors.Is(err, lifecycle.ErrContainerDenied) {
		t.Errorf("denied short-ID creation name err = %v, want ErrContainerDenied", err)
	}
	// Ordinary non-matching name is allowed.
	if _, err := svc.RunContainer(ctx, lifecycle.RunOptions{Image: "nginx", Name: "web-1"}); err != nil {
		t.Errorf("ordinary name web-1 unexpectedly failed: %v", err)
	}
	recs := buf.lines()
	if len(recs) < 2 || recs[0]["outcome"] != "denied" || recs[0]["image"] != "nginx" || recs[1]["outcome"] != "denied" {
		t.Errorf("denied audits = %v", recs)
	}

	// Pull failure stops before create.
	fPull := &runExecFake{pullErr: errors.New("manifest unknown")}
	svcPull := lifecycle.NewService(fPull, nil, "")
	if _, err := svcPull.RunContainer(ctx, lifecycle.RunOptions{Image: "no/such:tag", Pull: true}); err == nil || !strings.Contains(err.Error(), "manifest unknown") {
		t.Errorf("pull err = %v, want manifest unknown", err)
	}
	if len(fPull.createCalls) != 0 {
		t.Errorf("pull failure still called ContainerCreate")
	}

	// ContainerCreate error.
	fCreate := &runExecFake{createErr: errors.New("name conflict")}
	svcCreate := lifecycle.NewService(fCreate, nil, "")
	if _, err := svcCreate.RunContainer(ctx, lifecycle.RunOptions{Image: "alpine", Name: "dup"}); err == nil || !strings.Contains(err.Error(), "name conflict") {
		t.Errorf("create err = %v, want name conflict", err)
	}

	// Busy name lock.
	entered := make(chan struct{})
	release := make(chan struct{})
	fBusy := &runExecFake{createHook: func() { close(entered); <-release }}
	svcBusy := lifecycle.NewService(fBusy, nil, "")
	done := make(chan error, 1)
	go func() {
		_, err := svcBusy.RunContainer(ctx, lifecycle.RunOptions{Image: "alpine", Name: "job"})
		done <- err
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("first run never reached create")
	}
	if _, err := svcBusy.RunContainer(ctx, lifecycle.RunOptions{Image: "alpine", Name: "job"}); !errors.Is(err, lifecycle.ErrContainerBusy) {
		t.Errorf("concurrent run err = %v, want ErrContainerBusy", err)
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatalf("first run: %v", err)
	}

	// Aggregate concurrent creation cap (unnamed containers still bounded).
	const capSlots = 4
	semEntered := make(chan struct{}, capSlots)
	semRelease := make(chan struct{})
	fSem := &runExecFake{createHook: func() { semEntered <- struct{}{}; <-semRelease }}
	svcSem := lifecycle.NewService(fSem, nil, "")
	semDone := make(chan error, capSlots)
	for i := 0; i < capSlots; i++ {
		go func() {
			_, err := svcSem.RunContainer(ctx, lifecycle.RunOptions{Image: "alpine"})
			semDone <- err
		}()
	}
	for i := 0; i < capSlots; i++ {
		select {
		case <-semEntered:
		case <-time.After(5 * time.Second):
			t.Fatalf("slot %d never reached create", i)
		}
	}
	if _, err := svcSem.RunContainer(ctx, lifecycle.RunOptions{Image: "alpine"}); !errors.Is(err, lifecycle.ErrContainerBusy) {
		t.Errorf("5th concurrent unnamed run err = %v, want ErrContainerBusy", err)
	}
	close(semRelease)
	for i := 0; i < capSlots; i++ {
		if err := <-semDone; err != nil {
			t.Fatalf("slot %d run: %v", i, err)
		}
	}
}

func TestRunContainerCleansUpOnStartFailure(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // simulate canceled caller context during start failure
	f := &runExecFake{createID: fullID}
	f.startErr = context.Canceled
	svc := lifecycle.NewService(f, nil, "")

	if _, err := svc.RunContainer(ctx, lifecycle.RunOptions{Image: "nginx", Name: "web"}); err == nil {
		t.Fatal("want start error")
	}
	if len(f.removeCalls) != 1 || f.removeCalls[0].id != fullID {
		t.Errorf("expected cleanup ContainerRemove(%s), got %+v", fullID, f.removeCalls)
	}
	if f.removeCtxErr != nil {
		t.Errorf("cleanup ContainerRemove received canceled ctx: %v", f.removeCtxErr)
	}
}

func TestExecContainerSuccessAndTimeout(t *testing.T) {
	ctx := context.Background()
	buf := &lockedBuffer{}
	f := &runExecFake{
		execOut: lifecycle.ExecOutput{
			ExitCode:        0,
			Stdout:          "hello\n",
			Stderr:          "warn\n",
			StdoutTruncated: true,
			StderrTruncated: true,
		},
	}
	f.inspect = runningInspect(fullID, "web", true)
	svc := lifecycle.NewService(f, nil, "", lifecycle.WithLogger(slog.New(slog.NewJSONHandler(buf, nil))))

	res, err := svc.ExecContainer(ctx, lifecycle.ExecOptions{
		Container:  "web",
		Cmd:        []string{"sh", "-c", "echo hello"},
		WorkingDir: "/app",
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != "exited" || res.TimedOut || res.ID != fullID || res.Name != "web" || res.ExitCode != 0 || res.Stdout != "hello\n" || res.Stderr != "warn\n" || !res.StdoutTruncated || !res.StderrTruncated {
		t.Errorf("res = %+v", res)
	}
	if !f.execHasDeadline {
		t.Error("exec context missing deadline")
	}
	if len(f.execCalls) != 1 || f.execCalls[0].id != fullID || f.execCalls[0].maxOutputBytes != 64*1024 {
		t.Errorf("execCalls = %+v", f.execCalls)
	}
	// S3: audit record includes cmd.
	recs := buf.lines()
	if len(recs) != 1 || recs[0]["tool"] != "exec_container" || recs[0]["outcome"] != "ok" || recs[0]["resolved_id"] != fullID || recs[0]["cmd"] != "sh -c echo hello" {
		t.Errorf("audit = %v", recs)
	}

	// S4: timeout surfaces status="timed_out", timed_out=true, partial stdout.
	f.execOut = lifecycle.ExecOutput{ExitCode: -1, TimedOut: true, Stdout: "partial"}
	res, err = svc.ExecContainer(ctx, lifecycle.ExecOptions{Container: "web", Cmd: []string{"sleep", "99"}})
	if err != nil {
		t.Fatalf("timeout err = %v", err)
	}
	if res.Status != "timed_out" || !res.TimedOut || res.ExitCode != -1 || res.Stdout != "partial" {
		t.Errorf("timeout res = %+v", res)
	}

	// Docker exec error path.
	f.execErr = errors.New("daemon unavailable")
	if _, err := svc.ExecContainer(ctx, lifecycle.ExecOptions{Container: "web", Cmd: []string{"id"}}); err == nil || !strings.Contains(err.Error(), "daemon unavailable") {
		t.Errorf("docker exec err = %v, want daemon unavailable", err)
	}
}

func TestExecContainerHostEscapeGuardrails(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name      string
		mutate    func(*container.InspectResponse)
		wantDeny  bool
		wantSubst string
	}{
		{
			name:     "normal container allowed",
			mutate:   func(*container.InspectResponse) {},
			wantDeny: false,
		},
		{
			name: "privileged",
			mutate: func(ins *container.InspectResponse) {
				ins.HostConfig = &container.HostConfig{Privileged: true}
			},
			wantDeny:  true,
			wantSubst: "privileged",
		},
		{
			name: "CapAdd",
			mutate: func(ins *container.InspectResponse) {
				ins.HostConfig = &container.HostConfig{CapAdd: []string{"SYS_ADMIN"}}
			},
			wantDeny:  true,
			wantSubst: "capabilities",
		},
		{
			name: "PidMode host",
			mutate: func(ins *container.InspectResponse) {
				ins.HostConfig = &container.HostConfig{PidMode: "host"}
			},
			wantDeny:  true,
			wantSubst: "PID",
		},
		{
			name: "IpcMode host",
			mutate: func(ins *container.InspectResponse) {
				ins.HostConfig = &container.HostConfig{IpcMode: "host"}
			},
			wantDeny:  true,
			wantSubst: "IPC",
		},
		{
			name: "NetworkMode host",
			mutate: func(ins *container.InspectResponse) {
				ins.HostConfig = &container.HostConfig{NetworkMode: "host"}
			},
			wantDeny:  true,
			wantSubst: "network",
		},
		{
			name: "UTSMode host",
			mutate: func(ins *container.InspectResponse) {
				ins.HostConfig = &container.HostConfig{UTSMode: "host"}
			},
			wantDeny:  true,
			wantSubst: "UTS",
		},
		{
			name: "CgroupnsMode host",
			mutate: func(ins *container.InspectResponse) {
				ins.HostConfig = &container.HostConfig{CgroupnsMode: "host"}
			},
			wantDeny:  true,
			wantSubst: "cgroup",
		},
		{
			name: "UsernsMode host",
			mutate: func(ins *container.InspectResponse) {
				ins.HostConfig = &container.HostConfig{UsernsMode: "host"}
			},
			wantDeny:  true,
			wantSubst: "user",
		},
		{
			name: "PidMode container",
			mutate: func(ins *container.InspectResponse) {
				ins.HostConfig = &container.HostConfig{PidMode: "container:other"}
			},
			wantDeny:  true,
			wantSubst: "another container's namespace",
		},
		{
			name: "IpcMode container",
			mutate: func(ins *container.InspectResponse) {
				ins.HostConfig = &container.HostConfig{IpcMode: "container:other"}
			},
			wantDeny:  true,
			wantSubst: "another container's namespace",
		},
		{
			name: "NetworkMode container",
			mutate: func(ins *container.InspectResponse) {
				ins.HostConfig = &container.HostConfig{NetworkMode: "container:vpn"}
			},
			wantDeny:  true,
			wantSubst: "another container's namespace",
		},
		{
			name: "host Devices",
			mutate: func(ins *container.InspectResponse) {
				ins.HostConfig = &container.HostConfig{Resources: container.Resources{Devices: []container.DeviceMapping{{PathOnHost: "/dev/kvm"}}}}
			},
			wantDeny:  true,
			wantSubst: "devices",
		},
		{
			name: "host DeviceRequests",
			mutate: func(ins *container.InspectResponse) {
				ins.HostConfig = &container.HostConfig{Resources: container.Resources{DeviceRequests: []container.DeviceRequest{{Driver: "nvidia"}}}}
			},
			wantDeny:  true,
			wantSubst: "devices",
		},
		{
			name: "docker.sock bind",
			mutate: func(ins *container.InspectResponse) {
				ins.Mounts = []container.MountPoint{{Type: mount.TypeBind, Source: "/var/run/docker.sock", Destination: "/var/run/docker.sock"}}
			},
			wantDeny:  true,
			wantSubst: "docker.sock",
		},
		{
			name: "containerd.sock bind",
			mutate: func(ins *container.InspectResponse) {
				ins.Mounts = []container.MountPoint{{Type: mount.TypeBind, Source: "/run/containerd/containerd.sock", Destination: "/sock"}}
			},
			wantDeny:  true,
			wantSubst: "containerd.sock",
		},
		{
			name: "podman.sock bind",
			mutate: func(ins *container.InspectResponse) {
				ins.Mounts = []container.MountPoint{{Type: mount.TypeBind, Source: "/run/podman/podman.sock", Destination: "/sock"}}
			},
			wantDeny:  true,
			wantSubst: "podman.sock",
		},
		{
			name: "run/docker dir bind",
			mutate: func(ins *container.InspectResponse) {
				ins.Mounts = []container.MountPoint{{Type: mount.TypeBind, Source: "/run/docker", Destination: "/d"}}
			},
			wantDeny:  true,
			wantSubst: "/run/docker",
		},
		{
			name: "var/run/docker dir bind",
			mutate: func(ins *container.InspectResponse) {
				ins.Mounts = []container.MountPoint{{Type: mount.TypeBind, Source: "/var/run/docker/sub", Destination: "/d"}}
			},
			wantDeny:  true,
			wantSubst: "/var/run/docker",
		},
		{
			name: "var/lib/docker bind",
			mutate: func(ins *container.InspectResponse) {
				ins.Mounts = []container.MountPoint{{Type: mount.TypeBind, Source: "/var/lib/docker", Destination: "/d"}}
			},
			wantDeny:  true,
			wantSubst: "/var/lib/docker",
		},
		{
			name: "host etc bind",
			mutate: func(ins *container.InspectResponse) {
				ins.Mounts = []container.MountPoint{{Type: mount.TypeBind, Source: "/etc", Destination: "/host-etc"}}
			},
			wantDeny:  true,
			wantSubst: "/etc",
		},
		{
			name: "host root bind",
			mutate: func(ins *container.InspectResponse) {
				ins.Mounts = []container.MountPoint{{Type: mount.TypeBind, Source: "/", Destination: "/host"}}
			},
			wantDeny:  true,
			wantSubst: "host path /",
		},
		{
			name: "var/run bind",
			mutate: func(ins *container.InspectResponse) {
				ins.Mounts = []container.MountPoint{{Type: mount.TypeBind, Source: "/var/run/", Destination: "/var/run"}}
			},
			wantDeny:  true,
			wantSubst: "/var/run",
		},
		{
			name: "run bind",
			mutate: func(ins *container.InspectResponse) {
				ins.Mounts = []container.MountPoint{{Type: mount.TypeBind, Source: "/run", Destination: "/run"}}
			},
			wantDeny:  true,
			wantSubst: "/run",
		},
		{
			name: "named volume under /var/lib/docker/volumes allowed",
			mutate: func(ins *container.InspectResponse) {
				ins.Mounts = []container.MountPoint{{Type: mount.TypeVolume, Name: "app-data", Source: "/var/lib/docker/volumes/app-data/_data", Destination: "/data"}}
			},
			wantDeny: false,
		},
		{
			name: "ordinary app bind mount allowed",
			mutate: func(ins *container.InspectResponse) {
				ins.Mounts = []container.MountPoint{{Type: mount.TypeBind, Source: "/srv/app/config", Destination: "/app/config"}}
			},
			wantDeny: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			buf := &lockedBuffer{}
			ins := runningInspect(fullID, "target", true)
			tc.mutate(&ins)
			f := &runExecFake{execOut: lifecycle.ExecOutput{ExitCode: 0, Stdout: "ok"}}
			f.inspect = ins
			svc := lifecycle.NewService(f, nil, "", lifecycle.WithLogger(slog.New(slog.NewJSONHandler(buf, nil))))

			_, err := svc.ExecContainer(ctx, lifecycle.ExecOptions{Container: "target", Cmd: []string{"id"}})
			if tc.wantDeny {
				if !errors.Is(err, lifecycle.ErrContainerDenied) || !strings.Contains(err.Error(), tc.wantSubst) {
					t.Errorf("err = %v, want ErrContainerDenied containing %q", err, tc.wantSubst)
				}
				if len(f.execCalls) != 0 {
					t.Errorf("host-escape container reached ContainerExec")
				}
				recs := buf.lines()
				if len(recs) != 1 || recs[0]["outcome"] != "denied" || recs[0]["cmd"] != "id" {
					t.Errorf("audit = %v, want outcome=denied cmd=id", recs)
				}
			} else if err != nil {
				t.Errorf("normal container unexpectedly denied: %v", err)
			}
		})
	}
}

func TestExecContainerGuardrails(t *testing.T) {
	ctx := context.Background()

	// Empty cmd and out-of-range timeout fail before ContainerInspect.
	f := &runExecFake{}
	f.inspect = runningInspect(fullID, "web", true)
	svc := lifecycle.NewService(f, nil, "")

	if _, err := svc.ExecContainer(ctx, lifecycle.ExecOptions{Container: "web", Cmd: nil}); err == nil {
		t.Error("empty cmd: want error")
	}
	if _, err := svc.ExecContainer(ctx, lifecycle.ExecOptions{Container: "web", Cmd: []string{"  "}}); err == nil {
		t.Error("blank cmd[0]: want error")
	}
	if _, err := svc.ExecContainer(ctx, lifecycle.ExecOptions{Container: "web", Cmd: []string{"ls"}, TimeoutSeconds: intPtr(0)}); err == nil {
		t.Error("timeout 0: want error")
	}
	if _, err := svc.ExecContainer(ctx, lifecycle.ExecOptions{Container: "web", Cmd: []string{"ls"}, TimeoutSeconds: intPtr(301)}); err == nil {
		t.Error("timeout 301: want error")
	}
	if len(f.inspectIDs) != 0 {
		t.Errorf("invalid exec args called ContainerInspect %d times, want 0", len(f.inspectIDs))
	}

	// Deny-listed container refused.
	svcDenied := lifecycle.NewService(f, []string{"web"}, "")
	if _, err := svcDenied.ExecContainer(ctx, lifecycle.ExecOptions{Container: "web", Cmd: []string{"id"}}); !errors.Is(err, lifecycle.ErrContainerDenied) {
		t.Errorf("denied exec err = %v, want ErrContainerDenied", err)
	}
	if len(f.execCalls) != 0 {
		t.Errorf("denied exec reached docker")
	}

	// Stopped container refused.
	fStopped := &runExecFake{}
	fStopped.inspect = runningInspect(fullID, "web", false)
	svcStopped := lifecycle.NewService(fStopped, nil, "")
	if _, err := svcStopped.ExecContainer(ctx, lifecycle.ExecOptions{Container: "web", Cmd: []string{"id"}}); err == nil || !strings.Contains(err.Error(), "not running") {
		t.Errorf("stopped exec err = %v, want not running", err)
	}
	if len(fStopped.execCalls) != 0 {
		t.Errorf("stopped exec reached docker")
	}

	// Busy lock enforced while exec is in flight.
	entered := make(chan struct{})
	release := make(chan struct{})
	fBusy := &runExecFake{
		execHook: func(context.Context) { close(entered); <-release },
	}
	fBusy.inspect = runningInspect(fullID, "web", true)
	svcBusy := lifecycle.NewService(fBusy, nil, "")
	done := make(chan error, 1)
	go func() {
		_, err := svcBusy.ExecContainer(ctx, lifecycle.ExecOptions{Container: "web", Cmd: []string{"sleep", "1"}})
		done <- err
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("first exec never started")
	}
	if _, err := svcBusy.ExecContainer(ctx, lifecycle.ExecOptions{Container: "web", Cmd: []string{"id"}}); !errors.Is(err, lifecycle.ErrContainerBusy) {
		t.Errorf("concurrent exec err = %v, want ErrContainerBusy", err)
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatalf("first exec: %v", err)
	}
}
