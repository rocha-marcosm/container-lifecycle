package lifecycle_test

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
	"github.com/rocha-marcosm/container-lifecycle/internal/lifecycle"
)

// Council round-1 regression tests.

func TestUpdateStoppedContainerRefused(t *testing.T) {
	ins := updateInspect()
	ins.State = &container.State{Status: container.StateExited}
	f := newUpdFake(ins)
	f.runningByID[fullID] = false
	svc := updateSvc(f)
	_, err := svc.UpdateContainer(context.Background(), "web", true)
	if err == nil || !strings.Contains(err.Error(), "not running") {
		t.Fatalf("stopped update err=%v, want 'not running' refusal", err)
	}
	if f.pulledRef != "" || len(f.stops) != 0 || f.created {
		t.Errorf("refused stopped update did work: pulled=%q stops=%v created=%v", f.pulledRef, f.stops, f.created)
	}
}

func TestUpdateRefusedAfterDrainClosed(t *testing.T) {
	f := newUpdFake(updateInspect())
	svc := updateSvc(f)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if !svc.DrainDetached(ctx) {
		t.Fatal("drain with no updates should succeed")
	}
	_, err := svc.UpdateContainer(context.Background(), "web", false)
	if err == nil || !strings.Contains(err.Error(), "shutting down") {
		t.Fatalf("post-drain update err=%v, want shutting-down refusal", err)
	}
}

func TestUpdateHealthcheckFromNewImageHonored(t *testing.T) {
	ins := updateInspect() // no healthcheck on old container
	f := newUpdFake(ins)
	f.newHealthCfg = true
	f.healthSeq = []container.HealthStatus{container.Unhealthy}
	svc := updateSvc(f)
	out, err := svc.UpdateContainer(context.Background(), "web", false)
	if err != nil {
		t.Fatal(err)
	}
	if out.Status != "rolled_back" {
		t.Fatalf("new-image unhealthy healthcheck: out=%+v, want rolled_back", out)
	}
}

func TestUpdateVerifyToleratesTransientInspectErrors(t *testing.T) {
	f := newUpdFake(updateInspect())
	f.flakeNewInspect = 2 // first two inspects of replacement fail
	svc := updateSvc(f)
	out, err := svc.UpdateContainer(context.Background(), "web", false)
	if err != nil {
		t.Fatal(err)
	}
	if out.Status != "updated" {
		t.Fatalf("transient inspect flakes: out=%+v want updated", out)
	}
}

func TestUpdateAuditOutcomeRolledBack(t *testing.T) {
	buf := &lockedBuffer{}
	f := newUpdFake(updateInspect())
	f.createErr = errors.New("create boom")
	svc := lifecycle.NewService(f, nil, "", lifecycle.WithLogger(slog.New(slog.NewJSONHandler(buf, nil))), lifecycle.WithUpdateTimings(20*time.Millisecond, 5*time.Millisecond, 60*time.Millisecond))
	out, err := svc.UpdateContainer(context.Background(), "web", false)
	if err != nil {
		t.Fatal(err)
	}
	if out.Status != "rolled_back" {
		t.Fatalf("out=%+v", out)
	}
	found := false
	for _, r := range buf.lines() {
		if r["tool"] == "update_container" && r["outcome"] == "rolled_back" {
			found = true
		}
	}
	if !found {
		t.Errorf("no audit outcome=rolled_back in %v", buf.lines())
	}
}

func TestUpdateBackupRemovalFailureSurfacedInResult(t *testing.T) {
	f := newUpdFake(updateInspect())
	f.removeOldErr = errors.New("backup busy")
	svc := updateSvc(f)
	out, err := svc.UpdateContainer(context.Background(), "web", false)
	if err != nil {
		t.Fatal(err)
	}
	if out.Status != "updated" || !strings.Contains(out.Reason, "backup") {
		t.Fatalf("out=%+v, want updated with backup reason", out)
	}
}

func TestUpdateBindColonInSourceFiltered(t *testing.T) {
	ins := updateInspect()
	ins.HostConfig.Binds = []string{"/host/a:b:/etc/conf:ro", "/keep:/keep"}
	f := newUpdFake(ins)
	svc := updateSvc(f)
	out, err := svc.UpdateContainer(context.Background(), "web", false)
	if err != nil {
		t.Fatal(err)
	}
	if out.Status != "updated" {
		t.Fatalf("out=%+v", out)
	}
	binds := f.createOpts.HostConfig.Binds
	if len(binds) != 1 || binds[0] != "/keep:/keep" {
		t.Errorf("binds=%v, want only /keep:/keep (colon-source dup filtered)", binds)
	}
}

func TestRemoveAutoRemoveRunningSucceeds(t *testing.T) {
	ins := runningInspect(fullID, "web", true)
	ins.HostConfig = &container.HostConfig{AutoRemove: true}
	f := &fakeDocker{inspect: ins, removeErr: errors.New("no such container: web")}
	// After stop, daemon auto-removed it: subsequent inspect also fails.
	f.stopHook = func() {
		f.mu.Lock()
		f.inspectErr = errors.New("no such container: web")
		f.mu.Unlock()
	}
	svc := lifecycle.NewService(f, nil, "")
	out, err := svc.RemoveContainer(context.Background(), "web", true)
	if err != nil {
		t.Fatalf("auto-remove: err=%v, want removed success", err)
	}
	if out.Status != "removed" {
		t.Errorf("out=%+v", out)
	}
	_ = mount.TypeBind
}
