package lifecycle_test

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/moby/moby/api/types/container"
	moby "github.com/moby/moby/client"
	"github.com/rocha-marcosm/container-lifecycle/internal/lifecycle"
)

type runExecFake struct {
	fakeDocker

	mu          sync.Mutex
	pullRefs    []string
	pullErr     error
	createCalls []moby.ContainerCreateOptions
	createID    string
	createErr   error
	execCalls   []execCall
	execOut     lifecycle.ExecOutput
	execErr     error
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
	id, err := f.createID, f.createErr
	f.mu.Unlock()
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

func TestRunContainerSuccessAndOptions(t *testing.T) {
	ctx := context.Background()
	buf := &lockedBuffer{}
	f := &runExecFake{createID: fullID}
	svc := lifecycle.NewService(f, nil, "", lifecycle.WithLogger(slog.New(slog.NewJSONHandler(buf, nil))))

	res, err := svc.RunContainer(ctx, lifecycle.RunOptions{
		Image:         "nginx:1.27",
		Name:          "web-new",
		Cmd:           []string{"nginx", "-g", "daemon off;"},
		Env:           []string{"PORT=80"},
		Ports:         []string{"127.0.0.1:8080:80/tcp", "8443:443", "[::1]:9090:9090/udp"},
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
	if cc.HostConfig.Privileged || len(cc.HostConfig.Binds) != 0 || len(cc.HostConfig.Mounts) != 0 {
		t.Errorf("guardrail violated: HostConfig = %+v", cc.HostConfig)
	}
	if cc.HostConfig.RestartPolicy.Name != container.RestartPolicyUnlessStopped {
		t.Errorf("restart policy = %q, want unless-stopped", cc.HostConfig.RestartPolicy.Name)
	}
	if len(cc.HostConfig.PortBindings) != 3 {
		t.Errorf("port bindings = %+v, want 3", cc.HostConfig.PortBindings)
	}
	if len(f.startCalls) != 1 || f.startCalls[0] != fullID {
		t.Errorf("startCalls = %v, want [%s]", f.startCalls, fullID)
	}
	recs := buf.lines()
	if len(recs) != 1 || recs[0]["tool"] != "run_container" || recs[0]["outcome"] != "ok" || recs[0]["resolved_id"] != fullID {
		t.Errorf("audit = %v", recs)
	}
}

func TestRunContainerValidationAndGuardrails(t *testing.T) {
	ctx := context.Background()

	// Empty image rejected before Docker.
	f := &runExecFake{}
	svc := lifecycle.NewService(f, nil, "")
	if _, err := svc.RunContainer(ctx, lifecycle.RunOptions{Image: "  "}); err == nil {
		t.Error("empty image: want error")
	}
	// Invalid restart_policy rejected before Docker.
	if _, err := svc.RunContainer(ctx, lifecycle.RunOptions{Image: "alpine", RestartPolicy: "bogus"}); err == nil {
		t.Error("invalid restart_policy: want error")
	}
	// Invalid ports rejected before Docker.
	for _, bad := range []string{"80", "abc:80", "99999:80", "notip:8080:80", "8080:bad"} {
		if _, err := svc.RunContainer(ctx, lifecycle.RunOptions{Image: "alpine", Ports: []string{bad}}); err == nil {
			t.Errorf("bad port %q: want error", bad)
		}
	}
	if len(f.createCalls) != 0 || len(f.pullRefs) != 0 {
		t.Errorf("invalid args reached docker: creates=%d pulls=%d", len(f.createCalls), len(f.pullRefs))
	}

	// Deny-listed name rejected with ErrContainerDenied.
	buf := &lockedBuffer{}
	svc = lifecycle.NewService(f, []string{"nginx-proxy"}, "", lifecycle.WithLogger(slog.New(slog.NewJSONHandler(buf, nil))))
	if _, err := svc.RunContainer(ctx, lifecycle.RunOptions{Image: "nginx", Name: "nginx-proxy"}); !errors.Is(err, lifecycle.ErrContainerDenied) {
		t.Errorf("denied name err = %v, want ErrContainerDenied", err)
	}
	recs := buf.lines()
	if len(recs) != 1 || recs[0]["outcome"] != "denied" {
		t.Errorf("denied audit = %v", recs)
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

func TestExecContainerSuccess(t *testing.T) {
	ctx := context.Background()
	buf := &lockedBuffer{}
	f := &runExecFake{
		execOut: lifecycle.ExecOutput{
			ExitCode:        0,
			Stdout:          "hello\n",
			Stderr:          "warn\n",
			StdoutTruncated: true,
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
	if res.ID != fullID || res.Name != "web" || res.ExitCode != 0 || res.Stdout != "hello\n" || res.Stderr != "warn\n" || !res.StdoutTruncated {
		t.Errorf("res = %+v", res)
	}
	if !f.execHasDeadline {
		t.Error("exec context missing deadline")
	}
	if len(f.execCalls) != 1 || f.execCalls[0].id != fullID || f.execCalls[0].maxOutputBytes != 64*1024 {
		t.Errorf("execCalls = %+v", f.execCalls)
	}
	recs := buf.lines()
	if len(recs) != 1 || recs[0]["tool"] != "exec_container" || recs[0]["outcome"] != "ok" || recs[0]["resolved_id"] != fullID {
		t.Errorf("audit = %v", recs)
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
