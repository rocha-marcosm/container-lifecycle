package server_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/moby/moby/api/types/container"
	moby "github.com/moby/moby/client"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/rocha-marcosm/container-lifecycle/internal/lifecycle"
	"github.com/rocha-marcosm/container-lifecycle/internal/server"
)

// stubDocker serves one list entry and one inspect fixture, recording calls.
type stubDocker struct {
	listOptsSet bool
	lastAll     bool
	inspects    int
	starts      int
	stops       []stopRec
	restarts    []stopRec
	removes     []removeRec
	creates     []moby.ContainerCreateOptions
	pulls       []string
	execs       []lifecycle.ExecSpec
}

type stopRec struct {
	id      string
	timeout *int
}
type removeRec struct {
	id   string
	opts moby.ContainerRemoveOptions
}

func timeoutVal(p *int) *int {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func (s *stubDocker) ContainerList(_ context.Context, o moby.ContainerListOptions) (moby.ContainerListResult, error) {
	s.listOptsSet = true
	s.lastAll = o.All
	return moby.ContainerListResult{Items: []container.Summary{{
		ID:    "abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789",
		Names: []string{"/web"}, Image: "nginx:latest", State: container.StateRunning,
		Status: "Up 2 hours (healthy)", Created: 1700000000,
	}}}, nil
}
func (s *stubDocker) ContainerInspect(_ context.Context, _ string, _ moby.ContainerInspectOptions) (moby.ContainerInspectResult, error) {
	s.inspects++
	return moby.ContainerInspectResult{Container: container.InspectResponse{
		ID: "abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789", Name: "/web",
		Image:  "sha256:abc",
		Config: &container.Config{Image: "nginx:latest", Env: []string{"SECRET_TOKEN=hunter2"}},
		State:  &container.State{Status: container.StateRunning, Health: &container.Health{Status: container.Healthy}},
	}}, nil
}
func (s *stubDocker) ContainerStart(_ context.Context, _ string, _ moby.ContainerStartOptions) (moby.ContainerStartResult, error) {
	s.starts++
	return moby.ContainerStartResult{}, nil
}
func (s *stubDocker) ContainerStop(_ context.Context, id string, o moby.ContainerStopOptions) (moby.ContainerStopResult, error) {
	s.stops = append(s.stops, stopRec{id: id, timeout: timeoutVal(o.Timeout)})
	return moby.ContainerStopResult{}, nil
}
func (s *stubDocker) ContainerRestart(_ context.Context, id string, o moby.ContainerRestartOptions) (moby.ContainerRestartResult, error) {
	s.restarts = append(s.restarts, stopRec{id: id, timeout: timeoutVal(o.Timeout)})
	return moby.ContainerRestartResult{}, nil
}
func (s *stubDocker) ContainerRemove(_ context.Context, id string, o moby.ContainerRemoveOptions) (moby.ContainerRemoveResult, error) {
	s.removes = append(s.removes, removeRec{id: id, opts: o})
	return moby.ContainerRemoveResult{}, nil
}
func (s *stubDocker) ContainerRename(context.Context, string, moby.ContainerRenameOptions) (moby.ContainerRenameResult, error) {
	return moby.ContainerRenameResult{}, errors.New("stub: unused")
}
func (s *stubDocker) ContainerCreate(_ context.Context, o moby.ContainerCreateOptions) (moby.ContainerCreateResult, error) {
	s.creates = append(s.creates, o)
	return moby.ContainerCreateResult{ID: "abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789"}, nil
}
func (s *stubDocker) ImagePull(_ context.Context, ref string) error {
	s.pulls = append(s.pulls, ref)
	return nil
}
func (s *stubDocker) ImageInspect(context.Context, string) (moby.ImageInspectResult, error) {
	return moby.ImageInspectResult{}, errors.New("stub: unused")
}
func (s *stubDocker) NetworkConnect(context.Context, string, moby.NetworkConnectOptions) (moby.NetworkConnectResult, error) {
	return moby.NetworkConnectResult{}, errors.New("stub: unused")
}
func (s *stubDocker) ContainerExec(_ context.Context, _ string, spec lifecycle.ExecSpec, _ int) (lifecycle.ExecOutput, error) {
	s.execs = append(s.execs, spec)
	return lifecycle.ExecOutput{ExitCode: 0, Stdout: "ok\n"}, nil
}

var _ lifecycle.DockerClient = (*stubDocker)(nil)

func newTestServer(t *testing.T, cfg server.Config) (*httptest.Server, *stubDocker) {
	t.Helper()
	stub := &stubDocker{}
	h, err := server.NewHandler(lifecycle.NewService(stub, nil, ""), cfg)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(h)
	t.Cleanup(ts.Close)
	return ts, stub
}

func connect(t *testing.T, url string) *mcp.ClientSession {
	t.Helper()
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0"}, nil).
		Connect(context.Background(), &mcp.StreamableClientTransport{
			Endpoint: url + "/mcp", DisableStandaloneSSE: true,
		}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return cs
}

func TestToolsListDefaultEightAndEnableExecNine(t *testing.T) {
	// Default (EnableExec=false): exactly 8 tools, exec_container omitted.
	tsDefault, _ := newTestServer(t, server.Config{})
	csDefault := connect(t, tsDefault.URL)
	resDefault, err := csDefault.ListTools(context.Background(), &mcp.ListToolsParams{})
	if err != nil {
		t.Fatal(err)
	}
	if len(resDefault.Tools) != 8 {
		t.Fatalf("default tools/list returned %d tools, want exactly 8", len(resDefault.Tools))
	}
	for _, tool := range resDefault.Tools {
		if tool.Name == "exec_container" {
			t.Fatal("exec_container must not be registered when EnableExec is false")
		}
	}

	// Opt-in (EnableExec=true): exactly 9 tools including exec_container.
	ts, _ := newTestServer(t, server.Config{EnableExec: true})
	cs := connect(t, ts.URL)

	res, err := cs.ListTools(context.Background(), &mcp.ListToolsParams{})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Tools) != 9 {
		t.Fatalf("EnableExec tools/list returned %d tools, want exactly 9", len(res.Tools))
	}
	seen := map[string]*mcp.Tool{}
	for _, tool := range res.Tools {
		seen[tool.Name] = tool
		if tool.Annotations == nil {
			t.Fatalf("tool %s: annotations missing", tool.Name)
		}
	}
	wantReadOnly := map[string]bool{
		"list_containers": true, "get_container": true,
		"start_container": false, "stop_container": false, "restart_container": false,
		"remove_container": false, "update_container": false,
		"run_container": false, "exec_container": false,
	}
	for name, ro := range wantReadOnly {
		tool, ok := seen[name]
		if !ok {
			t.Errorf("missing tool %s (have %v)", name, seen)
			continue
		}
		if tool.Annotations.ReadOnlyHint != ro {
			t.Errorf("tool %s: ReadOnlyHint=%v, want %v", name, tool.Annotations.ReadOnlyHint, ro)
		}
	}
	if _, ok := seen["update_container"]; !ok {
		t.Error("update_container missing (#4)")
	}
	for _, name := range []string{"remove_container", "exec_container"} {
		if d := seen[name].Annotations.DestructiveHint; d == nil || !*d {
			t.Errorf("%s: DestructiveHint=%v, want true", name, d)
		}
	}
	for _, name := range []string{"start_container", "stop_container", "restart_container", "run_container"} {
		if d := seen[name].Annotations.DestructiveHint; d != nil && *d {
			t.Errorf("%s: DestructiveHint=true, want false/nil", name)
		}
	}
	// Parameter descriptions come from jsonschema tags.
	b, _ := json.Marshal(seen["list_containers"].InputSchema)
	if !strings.Contains(string(b), "include stopped") {
		t.Errorf("list_containers input schema missing description: %s", b)
	}
	b, _ = json.Marshal(seen["get_container"].InputSchema)
	if !strings.Contains(string(b), "ID or name") {
		t.Errorf("get_container input schema missing description: %s", b)
	}
}

func TestCallListAndGetEnvKeysOnly(t *testing.T) {
	ts, stub := newTestServer(t, server.Config{})
	cs := connect(t, ts.URL)
	ctx := context.Background()

	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "list_containers", Arguments: map[string]any{}})
	if err != nil || res.IsError {
		t.Fatalf("list_containers: err=%v res=%+v", err, res)
	}
	if !stub.lastAll {
		t.Error("omitted include_stopped: want ContainerListOptions.All=true (default)")
	}
	b, _ := json.Marshal(res.StructuredContent)
	if !strings.Contains(string(b), `"web"`) || !strings.Contains(string(b), "healthy") {
		t.Errorf("list result = %s", b)
	}

	res, err = cs.CallTool(ctx, &mcp.CallToolParams{Name: "get_container", Arguments: map[string]any{"container": "web"}})
	if err != nil || res.IsError {
		t.Fatalf("get_container: err=%v res=%+v", err, res)
	}
	b, _ = json.Marshal(res)
	if strings.Contains(string(b), "hunter2") {
		t.Errorf("get_container payload leaked env value: %s", b)
	}
	if !strings.Contains(string(b), "SECRET_TOKEN") {
		t.Errorf("get_container payload missing env_keys: %s", b)
	}
}

func TestCallMutatingTools(t *testing.T) {
	ts, stub := newTestServer(t, server.Config{EnableExec: true})
	cs := connect(t, ts.URL)
	ctx := context.Background()
	call := func(name string, args map[string]any) *mcp.CallToolResult {
		t.Helper()
		res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		return res
	}

	// start (container is running in fixture; stub start just records)
	res := call("start_container", map[string]any{"container": "web"})
	if res.IsError {
		t.Fatalf("start_container IsError: %+v", res)
	}
	if stub.starts != 1 {
		t.Errorf("starts = %d, want 1", stub.starts)
	}

	// stop omitted timeout -> docker receives 10
	res = call("stop_container", map[string]any{"container": "web"})
	if res.IsError {
		t.Fatalf("stop_container IsError: %+v", res)
	}
	b, _ := json.Marshal(res.StructuredContent)
	if !strings.Contains(string(b), `"stopped"`) {
		t.Errorf("stop structured = %s, want status stopped", b)
	}
	if len(stub.stops) != 1 || stub.stops[0].timeout == nil || *stub.stops[0].timeout != 10 {
		t.Errorf("stops = %+v, want one 10s stop", stub.stops)
	}

	// stop explicit 0 -> docker receives 0
	res = call("stop_container", map[string]any{"container": "web", "timeout_seconds": 0})
	if res.IsError || len(stub.stops) != 2 || stub.stops[1].timeout == nil || *stub.stops[1].timeout != 0 {
		t.Errorf("stop 0: res=%+v stops=%+v", res, stub.stops)
	}

	// stop negative -> IsError, no new docker call
	res = call("stop_container", map[string]any{"container": "web", "timeout_seconds": -1})
	if !res.IsError {
		t.Errorf("stop -1: IsError=false, want true (%+v)", res)
	}
	if len(stub.stops) != 2 {
		t.Errorf("negative stop reached docker: stops=%+v", stub.stops)
	}

	// restart omitted -> 10
	res = call("restart_container", map[string]any{"container": "web"})
	if res.IsError || len(stub.restarts) != 1 || stub.restarts[0].timeout == nil || *stub.restarts[0].timeout != 10 {
		t.Errorf("restart: res=%+v restarts=%+v", res, stub.restarts)
	}

	// remove running without force -> IsError, untouched
	res = call("remove_container", map[string]any{"container": "web"})
	if !res.IsError {
		t.Errorf("remove running no-force: IsError=false (%+v)", res)
	}
	if len(stub.removes) != 0 {
		t.Errorf("remove running no-force reached docker: %+v", stub.removes)
	}

	// remove running with force -> stop 10s then remove Force:false RemoveVolumes:false
	stopsBefore := len(stub.stops)
	res = call("remove_container", map[string]any{"container": "web", "force": true})
	if res.IsError {
		t.Fatalf("remove force IsError: %+v", res)
	}
	if len(stub.stops) != stopsBefore+1 || stub.stops[len(stub.stops)-1].timeout == nil || *stub.stops[len(stub.stops)-1].timeout != 10 {
		t.Errorf("force remove stops=%+v, want preceding 10s stop", stub.stops)
	}
	if len(stub.removes) != 1 || stub.removes[0].opts.Force || stub.removes[0].opts.RemoveVolumes {
		t.Errorf("removes=%+v, want Force:false RemoveVolumes:false", stub.removes)
	}
	b, _ = json.Marshal(res.StructuredContent)
	if !strings.Contains(string(b), `"removed"`) {
		t.Errorf("remove structured = %s, want status removed", b)
	}

	// run_container with pull: true
	res = call("run_container", map[string]any{"image": "alpine:3.20", "name": "job1", "cmd": []string{"echo", "hi"}, "pull": true})
	if res.IsError {
		t.Fatalf("run_container IsError: %+v", res)
	}
	if len(stub.pulls) != 1 || stub.pulls[0] != "alpine:3.20" {
		t.Errorf("pulls = %v, want [alpine:3.20]", stub.pulls)
	}
	if len(stub.creates) != 1 || stub.creates[0].Name != "job1" {
		t.Errorf("creates = %+v", stub.creates)
	}
	b, _ = json.Marshal(res.StructuredContent)
	if !strings.Contains(string(b), `"running"`) {
		t.Errorf("run structured = %s, want status running", b)
	}

	// exec_container (registered because EnableExec=true)
	res = call("exec_container", map[string]any{"container": "web", "cmd": []string{"echo", "ok"}})
	if res.IsError {
		t.Fatalf("exec_container IsError: %+v", res)
	}
	if len(stub.execs) != 1 || len(stub.execs[0].Cmd) != 2 {
		t.Errorf("execs = %+v", stub.execs)
	}
	b, _ = json.Marshal(res.StructuredContent)
	if !strings.Contains(string(b), `"exited"`) || !strings.Contains(string(b), `"ok\n"`) {
		t.Errorf("exec structured = %s, want status exited and stdout ok", b)
	}
}

func TestMissingRequiredArgFailsValidationHandlerNotCalled(t *testing.T) {
	ts, stub := newTestServer(t, server.Config{})
	cs := connect(t, ts.URL)

	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{
		Name: "get_container", Arguments: map[string]any{},
	})
	if err != nil {
		t.Fatalf("validation failure should be a tool result, not a Go error: %v", err)
	}
	if !res.IsError {
		t.Errorf("missing required arg: IsError = false, want true (%+v)", res)
	}
	if stub.inspects != 0 {
		t.Errorf("handler ran %d times on invalid args, want 0", stub.inspects)
	}
}

const listBody = `{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}`

func postMCP(t *testing.T, url string, headers map[string]string) *http.Response {
	t.Helper()
	req, err := http.NewRequest("POST", url+"/mcp", strings.NewReader(listBody))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })
	return resp
}

func TestHealthzUnauthenticated(t *testing.T) {
	ts, _ := newTestServer(t, server.Config{AuthToken: "tok"})
	resp, err := http.Get(ts.URL + "/healthz") //nolint:gosec // test URL
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("/healthz = %d, want 200", resp.StatusCode)
	}
}

func TestBearerAuth(t *testing.T) {
	ts, _ := newTestServer(t, server.Config{AuthToken: "s3cret"})
	for name, tc := range map[string]struct {
		header string
		want   int
	}{
		"missing":        {"", http.StatusUnauthorized},
		"wrong":          {"Bearer nope", http.StatusUnauthorized},
		"correct":        {"Bearer s3cret", http.StatusOK},
		"lower bearer":   {"bearer s3cret", http.StatusOK},
		"upper BEARER":   {"BEARER s3cret", http.StatusOK},
		"mixed + spaces": {"BeArEr   s3cret", http.StatusOK},
	} {
		h := map[string]string{}
		if tc.header != "" {
			h["Authorization"] = tc.header
		}
		resp := postMCP(t, ts.URL, h)
		_, _ = io.Copy(io.Discard, resp.Body)
		if resp.StatusCode != tc.want {
			t.Errorf("%s: status = %d, want %d", name, resp.StatusCode, tc.want)
		}
		if tc.want == http.StatusUnauthorized && resp.Header.Get("WWW-Authenticate") != "Bearer" {
			t.Errorf("%s: WWW-Authenticate = %q, want Bearer", name, resp.Header.Get("WWW-Authenticate"))
		}
	}
}

func TestCrossOriginProtection(t *testing.T) {
	ts, _ := newTestServer(t, server.Config{AllowedOrigins: []string{"http://trusted.example"}})
	for name, tc := range map[string]struct {
		headers map[string]string
		want    int
	}{
		"no Origin (non-browser client)": {nil, http.StatusOK},
		"cross-site Sec-Fetch-Site":      {map[string]string{"Sec-Fetch-Site": "cross-site"}, http.StatusForbidden},
		"evil Origin":                    {map[string]string{"Origin": "http://evil.example"}, http.StatusForbidden},
		"trusted Origin":                 {map[string]string{"Origin": "http://trusted.example"}, http.StatusOK},
	} {
		resp := postMCP(t, ts.URL, tc.headers)
		_, _ = io.Copy(io.Discard, resp.Body)
		if resp.StatusCode != tc.want {
			t.Errorf("%s: status = %d, want %d", name, resp.StatusCode, tc.want)
		}
	}
}

func TestInvalidAllowedOriginFailsConstruction(t *testing.T) {
	for _, origin := range []string{"example.com", "http://x.example/path"} {
		if _, err := server.NewHandler(lifecycle.NewService(&stubDocker{}, nil, ""),
			server.Config{AllowedOrigins: []string{origin}}); err == nil {
			t.Errorf("origin %q: want construction error", origin)
		}
	}
}
