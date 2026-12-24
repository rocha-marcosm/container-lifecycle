package lifecycle

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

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
func (s *inspectStub) ContainerExec(context.Context, string, ExecSpec, int) (ExecOutput, error) {
	return ExecOutput{}, errors.New("unused")
}

const (
	internalFullID = "abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789"
)

func stubHostname(name string) func() {
	old := hostnameFunc
	hostnameFunc = func() (string, error) { return name, nil }
	return func() { hostnameFunc = old }
}

func TestDetectByHostnameGuard(t *testing.T) {
	ctx := context.Background()
	mk := func(id string) *inspectStub {
		return &inspectStub{inspect: container.InspectResponse{ID: id, Name: "/self"}}
	}
	cases := []struct {
		name     string
		hostname string
		id       string
		want     string
	}{
		{"non-hex hostname (other container name)", "other-container", internalFullID, ""},
		{"hex but not a prefix of resolved ID", "111111111111", internalFullID, ""},
		{"too short (<12)", "abcdef01234", internalFullID, ""},
		{"12-char prefix", internalFullID[:12], internalFullID, internalFullID},
		{"uppercase prefix (case-insensitive)", strings.ToUpper(internalFullID[:12]), internalFullID, internalFullID},
		{"full ID hostname", internalFullID, internalFullID, internalFullID},
		{"invalid resolved ID", internalFullID[:12], "not-a-valid-id", ""},
	}
	for _, tc := range cases {
		if got := detectByHostname(ctx, mk(tc.id), tc.hostname); got != tc.want {
			t.Errorf("%s: detectByHostname(%q) = %q, want %q", tc.name, tc.hostname, got, tc.want)
		}
	}
	// Inspect error => "".
	if got := detectByHostname(ctx, &inspectStub{inspectErr: errors.New("nope")}, internalFullID[:12]); got != "" {
		t.Errorf("inspect error: got %q, want empty", got)
	}
}

func TestDetectSelfIDHostnamePaths(t *testing.T) {
	ctx := context.Background()
	defer stubHostname(internalFullID[:12])()

	// Hostname resolves via inspect to a valid 64-char ID with hostname as prefix: accepted.
	stub := &inspectStub{inspect: container.InspectResponse{ID: internalFullID, Name: "/self"}}
	got, err := DetectSelfID(ctx, stub, "")
	if err != nil || got != internalFullID {
		t.Errorf("hostname ok: got=%q err=%v, want %q", got, err, internalFullID)
	}
	if len(stub.inspectIDs) != 1 || stub.inspectIDs[0] != internalFullID[:12] {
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
	const n = 16

	// Holder goroutine acquires and blocks until released, so exclusivity
	// is deterministic: every contender must observe ErrContainerBusy.
	acquired := make(chan func(), 1)
	release := make(chan struct{})
	go func() {
		unlock, err := ls.TryLock("same")
		if err != nil {
			t.Errorf("holder TryLock: %v", err)
			return
		}
		acquired <- unlock
		<-release
		unlock()
	}()
	var holderUnlock func()
	select {
	case holderUnlock = <-acquired:
	case <-time.After(5 * time.Second):
		t.Fatal("holder never acquired lock")
	}
	_ = holderUnlock

	start := make(chan struct{})
	results := make(chan error, n)
	for i := 0; i < n; i++ {
		go func() {
			<-start
			unlock, err := ls.TryLock("same")
			if err == nil {
				unlock() // must not happen while holder holds; reported so failure is visible
			}
			results <- err
		}()
	}
	close(start)
	for i := 0; i < n; i++ {
		if err := <-results; !errors.Is(err, ErrContainerBusy) {
			t.Errorf("contender %d while holder holds: err=%v, want ErrContainerBusy", i, err)
		}
	}
	close(release)

	// After release, a final acquire must succeed (poll briefly for holder goroutine to unlock).
	deadline := time.Now().Add(5 * time.Second)
	for {
		unlock, err := ls.TryLock("same")
		if err == nil {
			unlock()
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("lock never released after holder finished: %v", err)
		}
		time.Sleep(time.Millisecond)
	}
	if len(ls.inFlight) != 0 {
		t.Errorf("inFlight leaked: %v", ls.inFlight)
	}
}
