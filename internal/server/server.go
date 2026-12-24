package server

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/rocha-marcosm/container-lifecycle/internal/lifecycle"
)

const version = "0.1.1"

// Config carries the HTTP-layer settings derived from env config in main.
type Config struct {
	AuthToken      string
	AllowedOrigins []string
	Logger         *slog.Logger
	EnableExec     bool
}

type listIn struct {
	IncludeStopped *bool `json:"include_stopped,omitempty" jsonschema:"include stopped containers in the list (default true)"`
}

type getIn struct {
	Container string `json:"container" jsonschema:"container ID or name to inspect"`
}

type startIn struct {
	Container string `json:"container" jsonschema:"container ID or name to start"`
}

type stopIn struct {
	Container      string `json:"container" jsonschema:"container ID or name to stop"`
	TimeoutSeconds *int   `json:"timeout_seconds,omitempty" jsonschema:"seconds to wait before killing the container (default 10, 0 kills immediately)"`
}

type restartIn struct {
	Container      string `json:"container" jsonschema:"container ID or name to restart"`
	TimeoutSeconds *int   `json:"timeout_seconds,omitempty" jsonschema:"seconds to wait before killing the container on restart (default 10, 0 kills immediately)"`
}

type removeIn struct {
	Container string `json:"container" jsonschema:"container ID or name to remove"`
	Force     bool   `json:"force,omitempty" jsonschema:"stop the container first if it is running (default false); volumes are always left untouched"`
}

type updateIn struct {
	Container string `json:"container" jsonschema:"container ID or name to update to the latest image"`
	Force     bool   `json:"force,omitempty" jsonschema:"recreate even if the pulled image digest is unchanged (default false)"`
}

type runIn struct {
	Image         string   `json:"image" jsonschema:"Docker image reference to run (e.g. alpine:3.20, nginx:latest)"`
	Name          string   `json:"name,omitempty" jsonschema:"optional container name (rejected if on DENY_LIST)"`
	Cmd           []string `json:"cmd,omitempty" jsonschema:"optional command and arguments"`
	Env           []string `json:"env,omitempty" jsonschema:"optional environment variables in KEY=VALUE form"`
	Ports         []string `json:"ports,omitempty" jsonschema:"optional port mappings (hostPort:containerPort[/proto] or hostIP:hostPort:containerPort[/proto]; host IP defaults to 127.0.0.1, pass 0.0.0.0:... explicitly to expose)"`
	WorkingDir    string   `json:"working_dir,omitempty" jsonschema:"optional working directory inside the container"`
	RestartPolicy string   `json:"restart_policy,omitempty" jsonschema:"optional restart policy: no, always, unless-stopped, or on-failure (on-failure uses Docker's default retry behavior; MaximumRetryCount is not configurable)"`
	Pull          bool     `json:"pull,omitempty" jsonschema:"pull the image before creating the container (default false)"`
}

type execIn struct {
	Container      string   `json:"container" jsonschema:"running container ID or name"`
	Cmd            []string `json:"cmd" jsonschema:"non-empty command and arguments to execute"`
	WorkingDir     string   `json:"working_dir,omitempty" jsonschema:"optional working directory inside the container"`
	TimeoutSeconds *int     `json:"timeout_seconds,omitempty" jsonschema:"execution timeout in seconds (default 30, range 1-300)"`
}

func boolPtr(b bool) *bool { return &b }

// NewHandler builds the HTTP handler: /healthz (unauthenticated) and /mcp
// wrapped in cross-origin protection outside optional bearer auth, so
// cross-site browser requests get 403 before any auth check.
//
// CrossOriginProtection is wired externally (the SDK's own
// CrossOriginProtection option is deprecated) and
// DisableLocalhostProtection stays at its default false: the SDK's
// Host-header localhost/DNS-rebinding check remains active for
// loopback-delivered requests, while ALLOWED_ORIGINS (Origin-based, via
// CrossOriginProtection) governs browser origins. Requests without an
// Origin header (non-browser MCP clients) are allowed by
// CrossOriginProtection by default.
func NewHandler(svc *lifecycle.Service, cfg Config) (http.Handler, error) {
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}
	cop := http.NewCrossOriginProtection()
	for _, origin := range cfg.AllowedOrigins {
		if err := cop.AddTrustedOrigin(origin); err != nil {
			return nil, fmt.Errorf("ALLOWED_ORIGINS: %w", err)
		}
	}

	srv := mcp.NewServer(&mcp.Implementation{Name: "container-lifecycle", Version: version},
		&mcp.ServerOptions{Logger: logger})

	// Top-level generic AddTool: schema-validates input/output and maps
	// handler errors to IsError results. Eight tools by default; nine when
	// EnableExec (ENABLE_EXEC=true) is set.
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "list_containers",
		Description: "List containers on the Docker host. By default includes stopped containers.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, DestructiveHint: boolPtr(false), OpenWorldHint: boolPtr(false)},
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in listIn) (*mcp.CallToolResult, lifecycle.ListContainersResult, error) {
		includeStopped := true
		if in.IncludeStopped != nil {
			includeStopped = *in.IncludeStopped
		}
		out, err := svc.ListContainers(ctx, includeStopped)
		return nil, out, err
	})
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "get_container",
		Description: "Inspect one container by ID or name. Returns env variable names only (env_keys), never values.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, DestructiveHint: boolPtr(false), OpenWorldHint: boolPtr(false)},
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in getIn) (*mcp.CallToolResult, lifecycle.ContainerDetail, error) {
		out, err := svc.GetContainer(ctx, in.Container)
		return nil, out, err
	})
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "start_container",
		Description: "Start a container by ID or name. Blocked for deny-listed containers (including this server's own container).",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: false, DestructiveHint: boolPtr(false), OpenWorldHint: boolPtr(false)},
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in startIn) (*mcp.CallToolResult, lifecycle.MutationResult, error) {
		out, err := svc.StartContainer(ctx, in.Container)
		return nil, out, err
	})
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "stop_container",
		Description: "Stop a container by ID or name, waiting up to timeout_seconds (default 10; 0 allowed; negative rejected).",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: false, DestructiveHint: boolPtr(false), OpenWorldHint: boolPtr(false)},
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in stopIn) (*mcp.CallToolResult, lifecycle.MutationResult, error) {
		out, err := svc.StopContainer(ctx, in.Container, in.TimeoutSeconds)
		return nil, out, err
	})
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "restart_container",
		Description: "Restart a container by ID or name, waiting up to timeout_seconds for the stop phase (default 10; 0 allowed; negative rejected).",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: false, DestructiveHint: boolPtr(false), OpenWorldHint: boolPtr(false)},
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in restartIn) (*mcp.CallToolResult, lifecycle.MutationResult, error) {
		out, err := svc.RestartContainer(ctx, in.Container, in.TimeoutSeconds)
		return nil, out, err
	})
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "remove_container",
		Description: "Remove a container by ID or name. Refuses running containers unless force=true (then stops with a 10s timeout first). Volumes are always left untouched.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: false, DestructiveHint: boolPtr(true), OpenWorldHint: boolPtr(false)},
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in removeIn) (*mcp.CallToolResult, lifecycle.MutationResult, error) {
		out, err := svc.RemoveContainer(ctx, in.Container, in.Force)
		return nil, out, err
	})
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "update_container",
		Description: "Update a container to the latest image: pull, stop/rename backup, recreate preserving config/mounts/networks, wait 10s stability + healthcheck, roll back on failure. Returns updated/already_up_to_date/rolled_back/rollback_failed.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: false, DestructiveHint: boolPtr(true), OpenWorldHint: boolPtr(false)},
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in updateIn) (*mcp.CallToolResult, lifecycle.UpdateResult, error) {
		out, err := svc.UpdateContainer(ctx, in.Container, in.Force)
		return nil, out, err
	})
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "run_container",
		Description: "Create and start a new container with guardrailed options (no privileged mode, no host bind mounts, no host namespaces). Rejects deny-listed names.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: false, DestructiveHint: boolPtr(false), OpenWorldHint: boolPtr(true)},
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in runIn) (*mcp.CallToolResult, lifecycle.RunResult, error) {
		out, err := svc.RunContainer(ctx, lifecycle.RunOptions{
			Image:         in.Image,
			Name:          in.Name,
			Cmd:           in.Cmd,
			Env:           in.Env,
			Ports:         in.Ports,
			WorkingDir:    in.WorkingDir,
			RestartPolicy: in.RestartPolicy,
			Pull:          in.Pull,
		})
		return nil, out, err
	})
	if cfg.EnableExec {
		mcp.AddTool(srv, &mcp.Tool{
			Name:        "exec_container",
			Description: "Run a non-TTY exec (not --privileged; runs as the container's default user) inside a running container. Blocked for deny-listed and host-escape containers (privileged, CapAdd, host/shared namespaces, host devices, or sensitive/socket bind mounts). Output capped at 64 KiB/stream; timeout 1-300s (default 30s). On timeout the command is detached, not killed; it may continue running inside the container.",
			Annotations: &mcp.ToolAnnotations{ReadOnlyHint: false, DestructiveHint: boolPtr(true), OpenWorldHint: boolPtr(false)},
		}, func(ctx context.Context, _ *mcp.CallToolRequest, in execIn) (*mcp.CallToolResult, lifecycle.ExecResult, error) {
			out, err := svc.ExecContainer(ctx, lifecycle.ExecOptions{
				Container:      in.Container,
				Cmd:            in.Cmd,
				WorkingDir:     in.WorkingDir,
				TimeoutSeconds: in.TimeoutSeconds,
			})
			return nil, out, err
		})
	}

	mcpHandler := mcp.NewStreamableHTTPHandler(
		func(*http.Request) *mcp.Server { return srv },
		&mcp.StreamableHTTPOptions{Stateless: true, Logger: logger})

	mux := http.NewServeMux()
	mux.Handle("GET /healthz", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "ok\n")
	}))
	mux.Handle("/mcp", cop.Handler(bearerAuth(cfg.AuthToken, mcpHandler)))
	return mux, nil
}

// bearerAuth enforces an optional case-insensitive "Bearer" token check in
// constant time. An empty token disables auth entirely.
func bearerAuth(token string, next http.Handler) http.Handler {
	if token == "" {
		return next
	}
	want := sha256.Sum256([]byte(token))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		scheme, provided, found := strings.Cut(strings.TrimSpace(r.Header.Get("Authorization")), " ")
		got := sha256.Sum256([]byte(strings.TrimSpace(provided)))
		if !found || !strings.EqualFold(scheme, "Bearer") ||
			subtle.ConstantTimeCompare(got[:], want[:]) != 1 {
			w.Header().Set("WWW-Authenticate", "Bearer")
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r)
	})
}
