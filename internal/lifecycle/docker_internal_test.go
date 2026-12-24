package lifecycle

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/moby/moby/api/pkg/stdcopy"
	moby "github.com/moby/moby/client"
)

func writeStdCopyFrame(w io.Writer, stream stdcopy.StdType, data []byte) error {
	var hdr [8]byte
	hdr[0] = byte(stream)
	if len(data) > math.MaxUint32 {
		return fmt.Errorf("stdcopy frame too large: %d", len(data))
	}
	binary.BigEndian.PutUint32(hdr[4:], uint32(len(data))) //nolint:gosec // bounds checked above
	if _, err := w.Write(hdr[:]); err != nil {
		return err
	}
	_, err := w.Write(data)
	return err
}

func TestCappedBuffer(t *testing.T) {
	// Normal writes + overflow.
	b := &cappedBuffer{limit: 5}
	n, err := b.Write([]byte("abc"))
	if err != nil || n != 3 || b.truncated || b.String() != "abc" {
		t.Fatalf("write 1: n=%d err=%v trunc=%v got=%q", n, err, b.truncated, b.String())
	}
	// Exact-fit write (len(p) == rem): must NOT mark truncated.
	n, err = b.Write([]byte("de"))
	if err != nil || n != 2 || b.truncated || b.String() != "abcde" {
		t.Fatalf("exact-fit: n=%d err=%v trunc=%v got=%q", n, err, b.truncated, b.String())
	}
	// Empty write after reaching cap: must NOT mark truncated.
	n, err = b.Write(nil)
	if err != nil || n != 0 || b.truncated || b.String() != "abcde" {
		t.Fatalf("empty after cap: n=%d err=%v trunc=%v got=%q", n, err, b.truncated, b.String())
	}
	// Overflow after cap: marks truncated, keeps first 5 bytes.
	n, err = b.Write([]byte("more"))
	if err != nil || n != 4 || !b.truncated || b.String() != "abcde" {
		t.Fatalf("overflow: n=%d err=%v trunc=%v got=%q", n, err, b.truncated, b.String())
	}

	// Zero limit: discards any non-empty write and marks truncated.
	z := &cappedBuffer{limit: 0}
	n, err = z.Write([]byte("x"))
	if err != nil || n != 1 || !z.truncated || z.String() != "" {
		t.Fatalf("limit 0: n=%d err=%v trunc=%v got=%q", n, err, z.truncated, z.String())
	}
}

type fakeExecAPI struct {
	createErr   error
	attachErr   error
	attachConn  net.Conn
	inspectFn   func(call int) (moby.ExecInspectResult, error)
	inspectCall atomic.Int32
}

func (f *fakeExecAPI) ExecCreate(context.Context, string, moby.ExecCreateOptions) (moby.ExecCreateResult, error) {
	if f.createErr != nil {
		return moby.ExecCreateResult{}, f.createErr
	}
	return moby.ExecCreateResult{ID: "exec-123"}, nil
}

func (f *fakeExecAPI) ExecAttach(context.Context, string, moby.ExecAttachOptions) (moby.ExecAttachResult, error) {
	if f.attachErr != nil {
		return moby.ExecAttachResult{}, f.attachErr
	}
	return moby.ExecAttachResult{
		HijackedResponse: moby.HijackedResponse{
			Conn:   f.attachConn,
			Reader: bufio.NewReader(f.attachConn),
		},
	}, nil
}

func (f *fakeExecAPI) ExecInspect(context.Context, string, moby.ExecInspectOptions) (moby.ExecInspectResult, error) {
	n := int(f.inspectCall.Add(1))
	return f.inspectFn(n)
}

func TestContainerExecAdapterStdcopyAndPolling(t *testing.T) {
	clientConn, serverConn := net.Pipe()
	go func() {
		defer func() { _ = serverConn.Close() }()
		_ = writeStdCopyFrame(serverConn, stdcopy.Stdout, []byte("hello stdout\n"))
		_ = writeStdCopyFrame(serverConn, stdcopy.Stderr, []byte("hello stderr\n"))
	}()

	api := &fakeExecAPI{
		attachConn: clientConn,
		inspectFn: func(call int) (moby.ExecInspectResult, error) {
			// Simulate Docker reporting Running: true for the first 2 polls,
			// then settling to Running: false on poll 3 (C2).
			if call < 3 {
				return moby.ExecInspectResult{ID: "exec-123", Running: true}, nil
			}
			return moby.ExecInspectResult{ID: "exec-123", Running: false, ExitCode: 7}, nil
		},
	}

	out, err := containerExecWithAPI(context.Background(), api, "cid", ExecSpec{Cmd: []string{"sh"}}, 64, time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	if out.ExitCode != 7 || out.TimedOut || out.Stdout != "hello stdout\n" || out.Stderr != "hello stderr\n" {
		t.Errorf("out = %+v", out)
	}
	if got := api.inspectCall.Load(); got != 3 {
		t.Errorf("inspect polls = %d, want 3", got)
	}
}

func TestContainerExecAdapterCancelAndTimeout(t *testing.T) {
	// Context canceled while streaming -> returns context.Canceled (AfterFunc unblocks).
	clientConn, serverConn := net.Pipe()
	defer func() { _ = serverConn.Close() }()
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(15 * time.Millisecond)
		cancel()
	}()
	api := &fakeExecAPI{
		attachConn: clientConn,
		inspectFn:  func(int) (moby.ExecInspectResult, error) { return moby.ExecInspectResult{}, nil },
	}
	if _, err := containerExecWithAPI(ctx, api, "cid", ExecSpec{Cmd: []string{"sleep"}}, 64, time.Millisecond); !errors.Is(err, context.Canceled) {
		t.Errorf("cancel err = %v, want context.Canceled", err)
	}

	// Context deadline exceeded while streaming -> returns partial output + TimedOut: true.
	clientConn2, serverConn2 := net.Pipe()
	defer func() { _ = serverConn2.Close() }()
	go func() {
		_ = writeStdCopyFrame(serverConn2, stdcopy.Stdout, []byte("partial"))
		// Keep serverConn2 open until deadline fires.
	}()
	dctx, dcancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer dcancel()
	api2 := &fakeExecAPI{
		attachConn: clientConn2,
		inspectFn:  func(int) (moby.ExecInspectResult, error) { return moby.ExecInspectResult{}, nil },
	}
	out, err := containerExecWithAPI(dctx, api2, "cid", ExecSpec{Cmd: []string{"sleep"}}, 64, time.Millisecond)
	if err != nil {
		t.Fatalf("timeout returned err = %v, want nil with TimedOut=true", err)
	}
	if !out.TimedOut || out.ExitCode != -1 || out.Stdout != "partial" {
		t.Errorf("timeout out = %+v, want TimedOut=true ExitCode=-1 Stdout=partial", out)
	}
}

func TestContainerExecAdapterErrors(t *testing.T) {
	// Corrupted stdcopy frame -> copyErr.
	clientConn, serverConn := net.Pipe()
	go func() {
		defer func() { _ = serverConn.Close() }()
		_, _ = serverConn.Write([]byte{99, 0, 0, 0, 0, 0, 0, 1, 'x'}) // invalid stream type 99
	}()
	api := &fakeExecAPI{
		attachConn: clientConn,
		inspectFn:  func(int) (moby.ExecInspectResult, error) { return moby.ExecInspectResult{}, nil },
	}
	if _, err := containerExecWithAPI(context.Background(), api, "cid", ExecSpec{Cmd: []string{"x"}}, 64, time.Millisecond); err == nil {
		t.Error("corrupt frame: want error")
	}

	// ExecInspect error.
	c2, s2 := net.Pipe()
	_ = s2.Close()
	api2 := &fakeExecAPI{
		attachConn: c2,
		inspectFn: func(int) (moby.ExecInspectResult, error) {
			return moby.ExecInspectResult{}, errors.New("inspect failed")
		},
	}
	if _, err := containerExecWithAPI(context.Background(), api2, "cid", ExecSpec{Cmd: []string{"x"}}, 64, time.Millisecond); err == nil || !strings.Contains(err.Error(), "inspect failed") {
		t.Errorf("inspect err = %v, want inspect failed", err)
	}

	// Still running after max polls.
	c3, s3 := net.Pipe()
	_ = s3.Close()
	api3 := &fakeExecAPI{
		attachConn: c3,
		inspectFn:  func(int) (moby.ExecInspectResult, error) { return moby.ExecInspectResult{Running: true}, nil },
	}
	if _, err := containerExecWithAPI(context.Background(), api3, "cid", ExecSpec{Cmd: []string{"x"}}, 64, time.Millisecond); err == nil || !strings.Contains(err.Error(), "still running") {
		t.Errorf("still running err = %v", err)
	}
}
