package lifecycle

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/moby/moby/api/types/container"
	moby "github.com/moby/moby/client"
)

// inspectStub is a minimal DockerClient for DetectSelfID/LockSet tests.
type inspectStub struct {
	inspect    container.InspectResponse
	inspectErr error
	inspectIDs []string
}

func (s *inspectStub) ContainerList(context.Context, moby.ContainerListOptions) (moby.ContainerListResult, error) {
	return moby.ContainerListResult{}, errors.New("unused")
}
func (s *inspectStub) ContainerInspect(_ context.Context, id string, _ moby.ContainerInspectOptions) (moby.ContainerInspectResult, error) {
	s.inspectIDs = append(s.inspectIDs, id)
	if s.inspectErr != nil {
		return moby.ContainerInspectResult{}, s.inspectErr
	}
	return moby.ContainerInspectResult{Container: s.inspect}, nil
}
func (s *inspectStub) ContainerStart(context.Context, string, moby.ContainerStartOptions) (moby.ContainerStartResult, error) {
	return moby.ContainerStartResult{}, errors.New("unused")
}
func (s *inspectStub) ContainerStop(context.Context, string, moby.ContainerStopOptions) (moby.ContainerStopResult, error) {
	return moby.ContainerStopResult{}, errors.New("unused")
}
func (s *inspectStub) ContainerRestart(context.Context, string, moby.ContainerRestartOptions) (moby.ContainerRestartResult, error) {
	return moby.ContainerRestartResult{}, errors.New("unused")
}
func (s *inspectStub) ContainerRemove(context.Context, string, moby.ContainerRemoveOptions) (moby.ContainerRemoveResult, error) {
	return moby.ContainerRemoveResult{}, errors.New("unused")
}
func (s *inspectStub) ContainerRename(context.Context, string, moby.ContainerRenameOptions) (moby.ContainerRenameResult, error) {
	return moby.ContainerRenameResult{}, errors.New("unused")
}
func (s *inspectStub) ContainerCreate(context.Context, moby.ContainerCreateOptions) (moby.ContainerCreateResult, error) {
	return moby.ContainerCreateResult{}, errors.New("unused")
}
func (s *inspectStub) ImagePull(context.Context, string) error { return errors.New("unused") }
func (s *inspectStub) ImageInspect(context.Context, string) (moby.ImageInspectResult, error) {
	return moby.ImageInspectResult{}, errors.New("unused")
}
func (s *inspectStub) NetworkConnect(context.Context, string, moby.NetworkConnectOptions) (moby.NetworkConnectResult, error) {
	return moby.NetworkConnectResult{}, errors.New("unused")
}

const (
	internalFullID = "abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789"
)

func stubHostname(name string) func() {
	old := hostnameFunc
	hostnameFunc = func() (string, error) { return name, nil }
	return func() { hostnameFunc = old }
}

func TestDetectSelfIDHostnamePaths(t *testing.T) {
	ctx := context.Background()
	defer stubHostname("abc123abc123")()

	// Hostname resolves via inspect to a valid 64-char ID: accepted.
	stub := &inspectStub{inspect: container.InspectResponse{ID: internalFullID, Name: "/self"}}
	got, err := DetectSelfID(ctx, stub, "")
	if err != nil || got != internalFullID {
		t.Errorf("hostname ok: got=%q err=%v, want %q", got, err, internalFullID)
	}
	if len(stub.inspectIDs) != 1 || stub.inspectIDs[0] != "abc123abc123" {
		t.Errorf("inspect called with %v, want [hostname]", stub.inspectIDs)
	}

	// Hostname does not resolve: empty, no error (caller warns).
	stub = &inspectStub{inspectErr: errors.New("no such container")}
	got, err = DetectSelfID(ctx, stub, "")
	if err != nil || got != "" {
		t.Errorf("hostname unresolvable: got=%q err=%v, want empty/nil", got, err)
	}

	// Hostname resolves but ID is not a valid 64-char container ID: rejected.
	stub = &inspectStub{inspect: container.InspectResponse{ID: "abc123abc123", Name: "/self"}}
	got, err = DetectSelfID(ctx, stub, "")
	if err != nil || got != "" {
		t.Errorf("hostname short ID: got=%q err=%v, want empty/nil", got, err)
	}

	// 64 chars but non-hex: rejected.
	stub = &inspectStub{inspect: container.InspectResponse{ID: strings.Repeat("z", 64), Name: "/self"}}
	got, err = DetectSelfID(ctx, stub, "")
	if err != nil || got != "" {
		t.Errorf("hostname non-hex ID: got=%q err=%v, want empty/nil", got, err)
	}
}

func TestDetectSelfIDExplicitCheckedBeforeHostname(t *testing.T) {
	ctx := context.Background()
	defer stubHostname("should-not-be-used")()
	stub := &inspectStub{inspect: container.InspectResponse{ID: internalFullID, Name: "/self"}}
	if _, err := DetectSelfID(ctx, stub, "explicit123456"); err != nil {
		t.Fatal(err)
	}
	if len(stub.inspectIDs) != 1 || stub.inspectIDs[0] != "explicit123456" {
		t.Errorf("inspectIDs = %v, want only the explicit ID", stub.inspectIDs)
	}
}

func TestLockSetAtomicityAndCleanup(t *testing.T) {
	ls := NewLockSet()
	unlock, err := ls.TryLock("id-1", "web")
	if err != nil {
		t.Fatal(err)
	}

	// Any overlapping key fails immediately, and acquiring nothing.
	if _, err := ls.TryLock("web", "other"); !errors.Is(err, ErrContainerBusy) {
		t.Errorf("overlap by name: err=%v, want ErrContainerBusy", err)
	}
	if _, err := ls.TryLock("id-1"); !errors.Is(err, ErrContainerBusy) {
		t.Errorf("overlap by id: err=%v, want ErrContainerBusy", err)
	}
	// Failed TryLock must not have taken "other".
	unlockOther, err := ls.TryLock("other")
	if err != nil {
		t.Fatalf("other key after failed multi-lock: %v", err)
	}
	unlockOther()

	unlock()
	if len(ls.inFlight) != 0 {
		t.Fatalf("inFlight after unlock = %v, want empty", ls.inFlight)
	}

	// Idempotent + stale unlock must not release a later holder's lock.
	u1, err := ls.TryLock("k")
	if err != nil {
		t.Fatal(err)
	}
	u1()
	u2, err := ls.TryLock("k")
	if err != nil {
		t.Fatal(err)
	}
	u1() // stale second unlock: no-op
	if _, err := ls.TryLock("k"); !errors.Is(err, ErrContainerBusy) {
		t.Errorf("stale unlock released live lock: err=%v, want busy", err)
	}
	u2()
	u2() // idempotent
	if len(ls.inFlight) != 0 {
		t.Fatalf("inFlight at end = %v, want empty", ls.inFlight)
	}
}

func TestLockSetConcurrentTryLock(t *testing.T) {
	ls := NewLockSet()
	const n = 32
	results := make(chan error, n)
	for i := 0; i < n; i++ {
		go func() {
			unlock, err := ls.TryLock("same")
			if err == nil {
				unlock() // release before reporting, so the count below is ordered
			}
			results <- err
		}()
	}
	var ok, busy int
	for i := 0; i < n; i++ {
		err := <-results
		switch {
		case err == nil:
			ok++
		case errors.Is(err, ErrContainerBusy):
			busy++
		default:
			t.Errorf("unexpected err %v", err)
		}
	}
	// Winner may unlock before others try, so ok>=1 is the only invariant;
	// crucially no key is retained and no deadlock/panic occurred.
	if ok < 1 {
		t.Errorf("ok=%d busy=%d, want at least one winner", ok, busy)
	}
	if len(ls.inFlight) != 0 {
		t.Errorf("inFlight leaked: %v", ls.inFlight)
	}
}
