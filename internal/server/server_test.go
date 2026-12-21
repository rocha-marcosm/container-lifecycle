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
func (s *stubDocker) ContainerStart(context.Context, string, moby.ContainerStartOptions) (moby.ContainerStartResult, error) {
	return moby.ContainerStartResult{}, errors.New("stub: unused")
}
func (s *stubDocker) ContainerStop(context.Context, string, moby.ContainerStopOptions) (moby.ContainerStopResult, error) {
	return moby.ContainerStopResult{}, errors.New("stub: unused")
}
func (s *stubDocker) ContainerRestart(context.Context, string, moby.ContainerRestartOptions) (moby.ContainerRestartResult, error) {
	return moby.ContainerRestartResult{}, errors.New("stub: unused")
}
func (s *stubDocker) ContainerRemove(context.Context, string, moby.ContainerRemoveOptions) (moby.ContainerRemoveResult, error) {
	return moby.ContainerRemoveResult{}, errors.New("stub: unused")
}
func (s *stubDocker) ContainerRename(context.Context, string, moby.ContainerRenameOptions) (moby.ContainerRenameResult, error) {
	return moby.ContainerRenameResult{}, errors.New("stub: unused")
}
func (s *stubDocker) ContainerCreate(context.Context, moby.ContainerCreateOptions) (moby.ContainerCreateResult, error) {
	return moby.ContainerCreateResult{}, errors.New("stub: unused")
}
func (s *stubDocker) ImagePull(context.Context, string) error { return errors.New("stub: unused") }
func (s *stubDocker) ImageInspect(context.Context, string) (moby.ImageInspectResult, error) {
	return moby.ImageInspectResult{}, errors.New("stub: unused")
}
func (s *stubDocker) NetworkConnect(context.Context, string, moby.NetworkConnectOptions) (moby.NetworkConnectResult, error) {
	return moby.NetworkConnectResult{}, errors.New("stub: unused")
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
	t.Cleanup(func() { cs.Close() })
	return cs
}

func TestToolsListExactlyTwoReadOnly(t *testing.T) {
	ts, _ := newTestServer(t, server.Config{})
	cs := connect(t, ts.URL)

	res, err := cs.ListTools(context.Background(), &mcp.ListToolsParams{})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Tools) != 2 {
		t.Fatalf("tools/list returned %d tools, want exactly 2", len(res.Tools))
	}
	seen := map[string]*mcp.Tool{}
	for _, tool := range res.Tools {
		seen[tool.Name] = tool
		if tool.Annotations == nil || !tool.Annotations.ReadOnlyHint {
			t.Errorf("tool %s: ReadOnlyHint not true (%+v)", tool.Name, tool.Annotations)
		}
	}
	for _, want := range []string{"list_containers", "get_container"} {
		if _, ok := seen[want]; !ok {
			t.Errorf("missing tool %s (have %v)", want, seen)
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
	t.Cleanup(func() { resp.Body.Close() })
	return resp
}

func TestHealthzUnauthenticated(t *testing.T) {
	ts, _ := newTestServer(t, server.Config{AuthToken: "tok"})
	resp, err := http.Get(ts.URL + "/healthz") //nolint:gosec // test URL
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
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
		io.Copy(io.Discard, resp.Body)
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
		io.Copy(io.Discard, resp.Body)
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
