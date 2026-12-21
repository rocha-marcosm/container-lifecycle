package lifecycle_test

import (
	"bytes"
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

// --- Stateful fake for update_container ---

type netConnectCall struct {
	network string
	opts    moby.NetworkConnectOptions
}

type updFake struct {
	mu sync.Mutex

	oldID   string
	oldName string // current name (changes on rename)
	insOld  container.InspectResponse

	newID      string
	newName    string
	created    bool
	createOpts moby.ContainerCreateOptions
	oldRunning bool
	newRunning bool
	backupID   string // id under backup name, "" = not renamed

	pulledRef   string
	pullErr     error
	imgID       string
	createErr   error
	netErr      error
	startNewErr error
	backupErr   error // ContainerStart on old/backup fails
	newExited   bool  // inspect(new) reports exited
	oomKilled   bool
	healthSeq   []container.HealthStatus

	connects    []netConnectCall
	renames     [][2]string
	removes     []removeCall
	stops       []string
	sequence    []string
	createHook  func()
	stopHook    func()
	pullHook    func()
	removedIDs  map[string]bool
	runningByID map[string]bool
}

func newUpdFake(ins container.InspectResponse) *updFake {
	return &updFake{
		oldID: ins.ID, oldName: strings.TrimPrefix(ins.Name, "/"), insOld: ins,
		newID: otherID, imgID: "sha256:newimage", removedIDs: map[string]bool{},
		runningByID: map[string]bool{ins.ID: true}, oldRunning: true,
	}
}

func (f *updFake) ContainerList(context.Context, moby.ContainerListOptions) (moby.ContainerListResult, error) {
	return moby.ContainerListResult{}, errors.New("not used")
}

func (f *updFake) ContainerInspect(_ context.Context, target string, _ moby.ContainerInspectOptions) (moby.ContainerInspectResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	// New container?
	if f.created && (target == f.newID || target == f.newName || target == f.newID[:12]) {
		ins := f.insOld
		ins.ID = f.newID
		ins.Name = "/" + f.newName
		ins.Image = f.imgID
		st := &container.State{Status: container.StateRunning, Running: f.newRunning}
		if f.newExited {
			st.Status = container.StateExited
			st.Running = false
			st.ExitCode = 1
		}
		if f.oomKilled {
			st.OOMKilled = true
		}
		if ins.Config != nil && ins.Config.Healthcheck != nil {
			status := container.Healthy
			if len(f.healthSeq) > 0 {
				status = f.healthSeq[0]
				f.healthSeq = f.healthSeq[1:]
				if len(f.healthSeq) == 0 {
					f.healthSeq = []container.HealthStatus{status}
				}
			}
			st.Health = &container.Health{Status: status}
		}
		ins.State = st
		return moby.ContainerInspectResult{Container: ins}, nil
	}
	// Old / backup container (by current name, any id form, or original name after rollback rename handled via oldName)
	if target == f.oldID || target == f.oldID[:12] || target == f.oldName ||
		(f.backupID != "" && target == f.backupID) {
		ins := f.insOld
		ins.Name = "/" + f.oldName
		st := &container.State{Status: container.StateExited}
		if f.runningByID[f.oldID] {
			st.Status = container.StateRunning
			st.Running = true
		}
		ins.State = st
		return moby.ContainerInspectResult{Container: ins}, nil
	}
	return moby.ContainerInspectResult{}, errors.New("no such container: " + target)
}

func (f *updFake) ContainerStart(_ context.Context, id string, _ moby.ContainerStartOptions) (moby.ContainerStartResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sequence = append(f.sequence, "start:"+id[:min(12, len(id))])
	if id == f.newID && f.startNewErr != nil {
		return moby.ContainerStartResult{}, f.startNewErr
	}
	if id == f.oldID && f.backupErr != nil {
		return moby.ContainerStartResult{}, f.backupErr
	}
	f.runningByID[id] = true
	if id == f.newID {
		f.newRunning = true
	}
	return moby.ContainerStartResult{}, nil
}

func (f *updFake) ContainerStop(_ context.Context, id string, _ moby.ContainerStopOptions) (moby.ContainerStopResult, error) {
	f.mu.Lock()
	f.sequence = append(f.sequence, "stop:"+id[:min(12, len(id))])
	f.stops = append(f.stops, id)
	f.runningByID[id] = false
	if id == f.oldID {
		f.oldRunning = false
	}
	hook := f.stopHook
	f.mu.Unlock()
	if hook != nil {
		hook()
	}
	return moby.ContainerStopResult{}, nil
}

func (f *updFake) ContainerRestart(context.Context, string, moby.ContainerRestartOptions) (moby.ContainerRestartResult, error) {
	return moby.ContainerRestartResult{}, errors.New("not used")
}

func (f *updFake) ContainerRemove(_ context.Context, id string, o moby.ContainerRemoveOptions) (moby.ContainerRemoveResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sequence = append(f.sequence, "remove:"+id[:min(12, len(id))])
	f.removes = append(f.removes, removeCall{id: id, opts: o})
	f.removedIDs[id] = true
	delete(f.runningByID, id)
	if id == f.newID {
		f.created = false
		f.newRunning = false
	}
	return moby.ContainerRemoveResult{}, nil
}

func (f *updFake) ContainerRename(_ context.Context, id string, o moby.ContainerRenameOptions) (moby.ContainerRenameResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sequence = append(f.sequence, "rename:"+o.NewName)
	f.renames = append(f.renames, [2]string{id, o.NewName})
	f.oldName = o.NewName
	if id == f.oldID {
		f.backupID = f.oldID
	}
	return moby.ContainerRenameResult{}, nil
}

func (f *updFake) ContainerCreate(_ context.Context, o moby.ContainerCreateOptions) (moby.ContainerCreateResult, error) {
	f.mu.Lock()
	f.sequence = append(f.sequence, "create")
	f.createOpts = o
	err := f.createErr
	hook := f.createHook
	if err == nil && !f.created {
		f.created = true
		f.newName = o.Name
	}
	f.mu.Unlock()
	if hook != nil {
		hook()
	}
	if err != nil {
		return moby.ContainerCreateResult{}, err
	}
	return moby.ContainerCreateResult{ID: f.newID}, nil
}

func (f *updFake) ImagePull(_ context.Context, ref string) error {
	f.mu.Lock()
	f.pulledRef = ref
	f.sequence = append(f.sequence, "pull")
	hook := f.pullHook
	err := f.pullErr
	f.mu.Unlock()
	if hook != nil {
		hook()
	}
	return err
}

func (f *updFake) ImageInspect(context.Context, string) (moby.ImageInspectResult, error) {
	var r moby.ImageInspectResult
	r.ID = f.imgID
	return r, nil
}

func (f *updFake) NetworkConnect(_ context.Context, net string, o moby.NetworkConnectOptions) (moby.NetworkConnectResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sequence = append(f.sequence, "netconnect:"+net)
	f.connects = append(f.connects, netConnectCall{network: net, opts: o})
	return moby.NetworkConnectResult{}, f.netErr
}

var _ lifecycle.DockerClient = (*updFake)(nil)

func mustIP2(s string) netip.Addr { return netip.MustParseAddr(s) }

func updateInspect() container.InspectResponse {
	return container.InspectResponse{
		ID:    fullID,
		Image: "sha256:oldimage",
		Name:  "/web",
		Config: &container.Config{
			Image:    "nginx:latest",
			Hostname: fullID[:12],
			Env:      []string{"SECRET=x"},
		},
		HostConfig: &container.HostConfig{
			NetworkMode:   "appnet",
			RestartPolicy: container.RestartPolicy{Name: "unless-stopped"},
			Binds:         []string{"/host/conf:/etc/conf:ro", "/other:/other"},
		},
		Mounts: []container.MountPoint{
			{Type: mount.TypeVolume, Name: "anonvol123", Source: "/var/lib/docker/volumes/anonvol123/_data", Destination: "/data", RW: true},
			{Type: mount.TypeBind, Source: "/host/conf", Destination: "/etc/conf", Propagation: mount.Propagation("rprivate")},
			{Type: mount.TypeTmpfs, Destination: "/run/tmp", RW: true},
		},
		NetworkSettings: &container.NetworkSettings{Networks: map[string]*network.EndpointSettings{
			"appnet":   {Aliases: []string{fullID[:12], "webalias"}, IPAMConfig: &network.EndpointIPAMConfig{IPv4Address: mustIP2("10.0.0.5")}},
			"bridge":   {},
			"extranet": {Aliases: []string{"ext"}, IPAMConfig: &network.EndpointIPAMConfig{IPv4Address: mustIP2("10.1.0.9")}},
		}},
		State: &container.State{Status: container.StateRunning, Running: true},
	}
}

func updateSvc(f *updFake) *lifecycle.Service {
	return lifecycle.NewService(f, nil, "", lifecycle.WithUpdateTimings(20*time.Millisecond, 5*time.Millisecond, 60*time.Millisecond))
}

func TestUpdatePullFailureLeavesOldUntouched(t *testing.T) {
	f := newUpdFake(updateInspect())
	f.pullErr = errors.New("manifest unknown")
	svc := updateSvc(f)
	_, err := svc.UpdateContainer(context.Background(), "web", false)
	if err == nil {
		t.Fatal("pull failure: want error")
	}
	if len(f.stops) != 0 || len(f.renames) != 0 || f.created {
		t.Errorf("pull failure touched old container: stops=%v renames=%v created=%v", f.stops, f.renames, f.created)
	}
}

func TestUpdateAlreadyUpToDateAndForce(t *testing.T) {
	f := newUpdFake(updateInspect())
	f.imgID = "sha256:oldimage" // equal to ins.Image
	svc := updateSvc(f)
	out, err := svc.UpdateContainer(context.Background(), "web", false)
	if err != nil {
		t.Fatal(err)
	}
	if out.Status != "already_up_to_date" || out.PreviousImageID != "sha256:oldimage" || out.NewImageID != "sha256:oldimage" {
		t.Errorf("out=%+v", out)
	}
	if len(f.stops) != 0 || f.created {
		t.Errorf("already_up_to_date recreated: stops=%v created=%v", f.stops, f.created)
	}
	// force=true recreates
	out, err = svc.UpdateContainer(context.Background(), "web", true)
	if err != nil {
		t.Fatal(err)
	}
	if out.Status != "updated" {
		t.Errorf("force out=%+v, want updated", out)
	}
}

func TestUpdateHappyPathPreservesAndRemovesBackup(t *testing.T) {
	ins := updateInspect()
	ins.Config.Healthcheck = &container.HealthConfig{Test: []string{"CMD", "true"}}
	f := newUpdFake(ins)
	f.healthSeq = []container.HealthStatus{container.Starting, container.Healthy}
	svc := updateSvc(f)
	out, err := svc.UpdateContainer(context.Background(), "web", false)
	if err != nil {
		t.Fatal(err)
	}
	if out.Status != "updated" || out.ID != otherID || out.Name != "web" ||
		out.PreviousImageID != "sha256:oldimage" || out.NewImageID != "sha256:newimage" {
		t.Errorf("out=%+v", out)
	}
	// backup removed, new remains
	if !f.removedIDs[fullID] || f.removedIDs[otherID] {
		t.Errorf("removed=%v, want old(backup) removed only", f.removedIDs)
	}
	// create fidelity
	co := f.createOpts
	if co.Name != "web" || co.Image != "" || co.Config == nil || co.Config.Image != "nginx:latest" {
		t.Errorf("create name/image opts=%+v configImage=%v", co, co.Config)
	}
	if co.Config.Hostname != "" {
		t.Errorf("auto hostname not cleared: %q", co.Config.Hostname)
	}
	hc := co.HostConfig
	if hc == nil || len(hc.Mounts) != 3 {
		t.Fatalf("hostconfig=%+v", hc)
	}
	var vol, bind *mount.Mount
	for i := range hc.Mounts {
		switch hc.Mounts[i].Target {
		case "/data":
			vol = &hc.Mounts[i]
		case "/etc/conf":
			bind = &hc.Mounts[i]
		}
	}
	if vol == nil || vol.Source != "anonvol123" || vol.Type != mount.TypeVolume {
		t.Errorf("anon volume mount = %+v, want Source=anonvol123 (name, not host path)", vol)
	}
	if bind == nil || bind.Source != "/host/conf" || bind.Type != mount.TypeBind {
		t.Errorf("bind mount = %+v", bind)
	}
	// Binds deduped: /etc/conf removed, /other kept
	if len(hc.Binds) != 1 || hc.Binds[0] != "/other:/other" {
		t.Errorf("binds=%v, want only /other (dup /etc/conf cleared)", hc.Binds)
	}
	// Primary network = appnet at create; secondary via NetworkConnect
	if co.NetworkingConfig == nil || len(co.NetworkingConfig.EndpointsConfig) != 1 {
		t.Fatalf("networking=%+v", co.NetworkingConfig)
	}
	prim, ok := co.NetworkingConfig.EndpointsConfig["appnet"]
	if !ok {
		t.Fatalf("primary endpoint keys=%v, want appnet", keysOf(co.NetworkingConfig.EndpointsConfig))
	}
	if len(prim.Aliases) != 1 || prim.Aliases[0] != "webalias" {
		t.Errorf("primary aliases=%v, want [webalias] (short-ID alias stripped)", prim.Aliases)
	}
	if prim.IPAddress.IsValid() || len(prim.MacAddress) != 0 {
		t.Errorf("primary dynamic fields leaked: ip=%v mac=%v", prim.IPAddress, prim.MacAddress)
	}
	if prim.IPAMConfig == nil || prim.IPAMConfig.IPv4Address.String() != "10.0.0.5" {
		t.Errorf("primary IPAM=%+v", prim.IPAMConfig)
	}
	gotNets := map[string]bool{}
	for _, c := range f.connects {
		gotNets[c.network] = true
		if c.opts.Container != otherID {
			t.Errorf("connect container=%q want newID", c.opts.Container)
		}
	}
	if !gotNets["bridge"] || !gotNets["extranet"] || len(f.connects) != 2 {
		t.Errorf("secondary connects=%v, want bridge+extranet", gotNets)
	}
}

func keysOf(m map[string]*network.EndpointSettings) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}

func TestUpdateHostNetworkSkipsConnect(t *testing.T) {
	ins := updateInspect()
	ins.HostConfig.NetworkMode = "host"
	f := newUpdFake(ins)
	svc := updateSvc(f)
	out, err := svc.UpdateContainer(context.Background(), "web", false)
	if err != nil {
		t.Fatal(err)
	}
	if out.Status != "updated" || len(f.connects) != 0 {
		t.Errorf("out=%+v connects=%v, want updated + no connects", out, f.connects)
	}
	if f.createOpts.NetworkingConfig != nil {
		t.Errorf("host mode set NetworkingConfig=%+v", f.createOpts.NetworkingConfig)
	}
}

func TestUpdateRollbackOnCreateNetworkStartFailure(t *testing.T) {
	cases := []struct {
		name  string
		setup func(f *updFake)
	}{
		{"create", func(f *updFake) { f.createErr = errors.New("create boom") }},
		{"network", func(f *updFake) { f.netErr = errors.New("net boom") }},
		{"start", func(f *updFake) { f.startNewErr = errors.New("start boom") }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newUpdFake(updateInspect())
			tc.setup(f)
			svc := updateSvc(f)
			out, err := svc.UpdateContainer(context.Background(), "web", false)
			if err != nil {
				t.Fatalf("rollback must be a result, not error: %v", err)
			}
			if out.Status != "rolled_back" || out.Reason == "" {
				t.Fatalf("out=%+v, want rolled_back with reason", out)
			}
			if f.oldName != "web" || !f.runningByID[fullID] {
				t.Errorf("backup not restored: oldName=%q running=%v", f.oldName, f.runningByID[fullID])
			}
			if f.created && !f.removedIDs[otherID] {
				t.Errorf("new container not removed on rollback")
			}
			// lock released
			if _, err := svc.StopContainer(context.Background(), "web", nil); err != nil {
				t.Errorf("lock leak after rollback: %v", err)
			}
		})
	}
}

func TestUpdateRollbackStabilityAndHealth(t *testing.T) {
	mkHealth := func() container.InspectResponse {
		ins := updateInspect()
		ins.Config.Healthcheck = &container.HealthConfig{Test: []string{"CMD", "true"}}
		return ins
	}
	cases := []struct {
		name  string
		setup func(f *updFake)
	}{
		{"exited during stability", func(f *updFake) { f.newExited = true }},
		{"oom during stability", func(f *updFake) { f.oomKilled = true }},
		{"unhealthy", func(f *updFake) { f.healthSeq = []container.HealthStatus{container.Unhealthy} }},
		{"starting at timeout", func(f *updFake) { f.healthSeq = []container.HealthStatus{container.Starting} }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newUpdFake(mkHealth())
			tc.setup(f)
			svc := updateSvc(f)
			start := time.Now()
			out, err := svc.UpdateContainer(context.Background(), "web", false)
			if err != nil {
				t.Fatal(err)
			}
			if out.Status != "rolled_back" {
				t.Fatalf("out=%+v want rolled_back", out)
			}
			if f.oldName != "web" || !f.runningByID[fullID] {
				t.Errorf("backup not restored running under web: name=%q running=%v", f.oldName, f.runningByID[fullID])
			}
			if time.Since(start) > 5*time.Second {
				t.Errorf("rollback took too long (early abort broken?)")
			}
		})
	}
}

func TestUpdateRollbackFailedLeavesBackup(t *testing.T) {
	buf := &lockedBuffer{}
	f := newUpdFake(updateInspect())
	f.createErr = errors.New("create boom")
	f.backupErr = errors.New("backup refuses to start")
	svc := lifecycle.NewService(f, nil, "", lifecycle.WithLogger(slog.New(slog.NewJSONHandler(buf, nil))), lifecycle.WithUpdateTimings(20*time.Millisecond, 5*time.Millisecond, 60*time.Millisecond))
	out, err := svc.UpdateContainer(context.Background(), "web", false)
	if err != nil {
		t.Fatal(err)
	}
	if out.Status != "rollback_failed" {
		t.Fatalf("out=%+v want rollback_failed", out)
	}
	if !strings.HasPrefix(f.oldName, "web-backup-") {
		t.Errorf("backup name=%q, want web-backup-* left intact", f.oldName)
	}
	foundErr := false
	for _, r := range buf.lines() {
		if r["level"] == "ERROR" {
			foundErr = true
		}
	}
	if !foundErr {
		t.Errorf("no ERROR log on rollback_failed: %v", buf.lines())
	}
	// lock released even here: resolving backup name now works for stop attempt (will hit backupErr? stop is separate) — use denied-free check via second update error type? simplest: StopContainer on backup name should not be busy.
	if _, err := svc.StopContainer(context.Background(), f.oldName, nil); errors.Is(err, lifecycle.ErrContainerBusy) {
		t.Errorf("lock leaked after rollback_failed: %v", err)
	}
}

func TestUpdateBusyDuringUpdateAndDetachedCtx(t *testing.T) {
	// Busy: concurrent mutation by name while create in flight.
	f := newUpdFake(updateInspect())
	svc := updateSvc(f)
	var busyErr error
	f.createHook = func() {
		_, busyErr = svc.StopContainer(context.Background(), "web", nil)
	}
	if _, err := svc.UpdateContainer(context.Background(), "web", false); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(busyErr, lifecycle.ErrContainerBusy) {
		t.Errorf("concurrent stop during update err=%v, want busy", busyErr)
	}

	// Detached: cancelling request ctx at stop (point of no return) must not abort swap.
	f2 := newUpdFake(updateInspect())
	svc2 := updateSvc(f2)
	ctx, cancel := context.WithCancel(context.Background())
	f2.stopHook = func() { cancel() }
	out, err := svc2.UpdateContainer(ctx, "web", false)
	if err != nil {
		t.Fatal(err)
	}
	if out.Status != "updated" {
		t.Errorf("detached ctx cancel aborted swap: out=%+v", out)
	}
}

func TestUpdateDenied(t *testing.T) {
	f := newUpdFake(updateInspect())
	svc := lifecycle.NewService(f, []string{"web"}, "", lifecycle.WithUpdateTimings(20*time.Millisecond, 5*time.Millisecond, 60*time.Millisecond))
	_, err := svc.UpdateContainer(context.Background(), "web", false)
	if !errors.Is(err, lifecycle.ErrContainerDenied) {
		t.Errorf("err=%v want denied", err)
	}
	if len(f.stops) != 0 {
		t.Errorf("denied update touched docker")
	}
	_ = bytes.MinRead
}
