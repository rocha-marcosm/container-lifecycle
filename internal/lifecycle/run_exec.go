package lifecycle

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
	"github.com/moby/moby/api/types/network"
	moby "github.com/moby/moby/client"
)

const (
	defaultExecTimeoutSeconds = 30
	maxExecTimeoutSeconds     = 300
	maxExecOutputBytes        = 64 * 1024

	defaultRunPidsLimit      int64 = 1024
	defaultRunMemoryBytes    int64 = 2 << 30       // 2 GiB
	defaultRunNanoCPUs       int64 = 2_000_000_000 // 2 CPUs
	defaultMaxConcurrentRuns       = 4

	CreatedByLabelKey   = "io.github.rocha-marcosm.container-lifecycle.created-by"
	CreatedByLabelValue = "run_container"
)

// RunOptions holds the guardrailed parameters for run_container.
// Privileged mode, host bind mounts, capabilities, and host namespaces are
// intentionally excluded.
type RunOptions struct {
	Image         string
	Name          string
	Cmd           []string
	Env           []string
	Ports         []string
	WorkingDir    string
	RestartPolicy string
	Pull          bool
}

// RunResult is returned by run_container on success.
type RunResult struct {
	Status string `json:"status"`
	ID     string `json:"id"`
	Name   string `json:"name"`
	Image  string `json:"image"`
}

// ExecOptions holds the parameters for exec_container.
type ExecOptions struct {
	Container      string
	Cmd            []string
	WorkingDir     string
	TimeoutSeconds *int
}

// ExecResult is returned by exec_container on completion or timeout.
type ExecResult struct {
	Status          string `json:"status"`
	ID              string `json:"id"`
	Name            string `json:"name"`
	ExitCode        int    `json:"exit_code"`
	TimedOut        bool   `json:"timed_out,omitempty"`
	Stdout          string `json:"stdout"`
	Stderr          string `json:"stderr"`
	StdoutTruncated bool   `json:"stdout_truncated,omitempty"`
	StderrTruncated bool   `json:"stderr_truncated,omitempty"`
}

func execTimeoutSeconds(timeoutSeconds *int) (int, error) {
	if timeoutSeconds == nil {
		return defaultExecTimeoutSeconds, nil
	}
	if *timeoutSeconds < 1 || *timeoutSeconds > maxExecTimeoutSeconds {
		return 0, fmt.Errorf("timeout_seconds must be between 1 and %d, got %d", maxExecTimeoutSeconds, *timeoutSeconds)
	}
	return *timeoutSeconds, nil
}

func parseRestartPolicy(raw string) (container.RestartPolicy, error) {
	p := strings.TrimSpace(raw)
	if p == "" {
		return container.RestartPolicy{}, nil
	}
	switch container.RestartPolicyMode(p) {
	case container.RestartPolicyDisabled,
		container.RestartPolicyAlways,
		container.RestartPolicyUnlessStopped,
		container.RestartPolicyOnFailure:
		return container.RestartPolicy{Name: container.RestartPolicyMode(p)}, nil
	default:
		return container.RestartPolicy{}, fmt.Errorf("invalid restart_policy %q: must be one of no, always, unless-stopped, on-failure", raw)
	}
}

func parsePorts(specs []string) (exposed network.PortSet, bindings network.PortMap, err error) {
	if len(specs) == 0 {
		return nil, nil, nil
	}
	exposed = network.PortSet{}
	bindings = network.PortMap{}
	for _, raw := range specs {
		s := strings.TrimSpace(raw)
		idx := strings.LastIndex(s, ":")
		if idx <= 0 || idx == len(s)-1 {
			return nil, nil, fmt.Errorf("invalid port mapping %q: expected hostPort:containerPort[/proto] or hostIP:hostPort:containerPort[/proto]", raw)
		}
		hostPart := s[:idx]
		containerPart := s[idx+1:]

		var hostIP netip.Addr
		hostPort := hostPart
		if strings.Contains(hostPart, ":") {
			h, p, err := net.SplitHostPort(hostPart)
			if err != nil {
				return nil, nil, fmt.Errorf("invalid port mapping %q: %w", raw, err)
			}
			ip, err := netip.ParseAddr(h)
			if err != nil {
				return nil, nil, fmt.Errorf("invalid host IP in port mapping %q: %w", raw, err)
			}
			hostIP = ip
			hostPort = p
		}
		if !hostIP.IsValid() {
			hostIP = netip.MustParseAddr("127.0.0.1")
		}
		normalizedHostPort := ""
		if hostPort != "" {
			hp, err := strconv.Atoi(hostPort)
			if err != nil || hp < 1 || hp > 65535 {
				return nil, nil, fmt.Errorf("invalid host port in %q: must be 1-65535 (or empty for ephemeral, e.g. 127.0.0.1::80)", raw)
			}
			normalizedHostPort = strconv.Itoa(hp)
		}
		cp, err := network.ParsePort(containerPart)
		if err != nil {
			return nil, nil, fmt.Errorf("invalid container port in %q: %w", raw, err)
		}
		exposed[cp] = struct{}{}
		bindings[cp] = append(bindings[cp], network.PortBinding{
			HostIP:   hostIP,
			HostPort: normalizedHostPort,
		})
	}
	return exposed, bindings, nil
}

// hasPathPrefix reports whether p equals prefix or lies under it.
func hasPathPrefix(p, prefix string) bool {
	return p == prefix || strings.HasPrefix(p, prefix+"/")
}

// hostEscapeReason reports why exec into ins would be root-equivalent on the
// host or share another container's namespaces, or "" if none of the known
// escape vectors apply.
func hostEscapeReason(ins container.InspectResponse) string {
	if hc := ins.HostConfig; hc != nil {
		switch {
		case hc.Privileged:
			return "container is privileged"
		case len(hc.CapAdd) > 0:
			return "container has added capabilities"
		case hc.PidMode.IsHost():
			return "container shares the host PID namespace"
		case hc.IpcMode.IsHost():
			return "container shares the host IPC namespace"
		case hc.NetworkMode.IsHost():
			return "container shares the host network namespace"
		case hc.UTSMode.IsHost():
			return "container shares the host UTS namespace"
		case hc.CgroupnsMode.IsHost():
			return "container shares the host cgroup namespace"
		case hc.UsernsMode.IsHost():
			return "container shares the host user namespace"
		case hc.PidMode.IsContainer() || hc.IpcMode.IsContainer() || hc.NetworkMode.IsContainer():
			return "container shares another container's namespace"
		case len(hc.Devices) > 0 || len(hc.DeviceRequests) > 0:
			return "container has host devices"
		}
	}
	for _, m := range ins.Mounts {
		if m.Source == "" || m.Type != mount.TypeBind {
			continue
		}
		src := path.Clean(m.Source)
		switch {
		case src == "/", src == "/var/run", src == "/run", src == "/etc",
			hasPathPrefix(src, "/run/docker"),
			hasPathPrefix(src, "/var/run/docker"),
			hasPathPrefix(src, "/var/lib/docker"),
			hasPathPrefix(src, "/run/podman"),
			hasPathPrefix(src, "/run/crio"),
			strings.HasSuffix(src, ".sock"):
			return fmt.Sprintf("container mounts host path %s", m.Source)
		}
	}
	return ""
}

// RunContainer creates and starts a new container with guardrailed options
// (no privileged mode, no host bind mounts, no host namespaces, loopback
// port default, no-new-privileges, PID/memory caps, and ownership label).
func (s *Service) RunContainer(ctx context.Context, opts RunOptions) (RunResult, error) {
	start := time.Now()
	outcome := "error"
	var resolvedID string

	image := strings.TrimSpace(opts.Image)
	name := strings.TrimPrefix(strings.TrimSpace(opts.Name), "/")
	auditTarget := name
	if auditTarget == "" {
		auditTarget = image
	}
	defer func() {
		s.audit(start, "run_container", auditTarget, resolvedID, outcome, "image", truncateAuditField(image))
	}()

	if image == "" {
		return RunResult{}, fmt.Errorf("image is required")
	}
	restartPolicy, err := parseRestartPolicy(opts.RestartPolicy)
	if err != nil {
		return RunResult{}, err
	}
	exposed, bindings, err := parsePorts(opts.Ports)
	if err != nil {
		return RunResult{}, err
	}

	if name != "" {
		if s.matcher.Denied("", name) || s.matcher.DeniedCreationName(name) {
			outcome = "denied"
			return RunResult{}, fmt.Errorf("%w: %s", ErrContainerDenied, name)
		}
		unlock, err := s.locks.TryLock(normalizeName(name))
		if err != nil {
			outcome = "busy"
			return RunResult{}, err
		}
		defer unlock()
	}

	// Bound aggregate concurrent container creations (including unnamed calls).
	select {
	case s.runSem <- struct{}{}:
		defer func() { <-s.runSem }()
	default:
		outcome = "busy"
		return RunResult{}, ErrContainerBusy
	}

	if opts.Pull {
		if err := s.docker.ImagePull(ctx, image); err != nil {
			return RunResult{}, fmt.Errorf("pull image %q: %w", image, err)
		}
	}

	pids := defaultRunPidsLimit
	cfg := &container.Config{
		Image:        image,
		Cmd:          opts.Cmd,
		Env:          opts.Env,
		WorkingDir:   opts.WorkingDir,
		ExposedPorts: exposed,
		Labels: map[string]string{
			CreatedByLabelKey: CreatedByLabelValue,
		},
	}
	hostCfg := &container.HostConfig{
		PortBindings:  bindings,
		RestartPolicy: restartPolicy,
		SecurityOpt:   []string{"no-new-privileges:true"},
		LogConfig: container.LogConfig{
			Type:   "json-file",
			Config: map[string]string{"max-size": "10m", "max-file": "3"},
		},
		Resources: container.Resources{
			PidsLimit: &pids,
			Memory:    defaultRunMemoryBytes,
			NanoCPUs:  defaultRunNanoCPUs,
		},
	}

	created, err := s.docker.ContainerCreate(ctx, moby.ContainerCreateOptions{
		Config:     cfg,
		HostConfig: hostCfg,
		Name:       name,
	})
	if err != nil {
		return RunResult{}, fmt.Errorf("create container from %q: %w", image, err)
	}
	resolvedID = created.ID

	if _, err := s.docker.ContainerStart(ctx, created.ID, moby.ContainerStartOptions{}); err != nil {
		// Best-effort cleanup with a fresh uncanceled context so a canceled
		// caller ctx does not leave an orphaned created container behind.
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		if _, rmErr := s.docker.ContainerRemove(cleanupCtx, created.ID, moby.ContainerRemoveOptions{Force: false, RemoveVolumes: false}); rmErr != nil {
			s.log().Error("cleanup created container after start failure", "id", created.ID, "error", rmErr)
		}
		cancel()
		return RunResult{}, fmt.Errorf("start created container %q: %w", created.ID, err)
	}

	outcome = "ok"
	return RunResult{
		Status: "running",
		ID:     created.ID,
		Name:   name,
		Image:  image,
	}, nil
}

// ExecContainer runs a non-TTY, not-privileged exec inside a running
// container with deny-list enforcement, host-escape refusal, in-flight
// locking, timeout cap (detaching on timeout), and per-stream output cap.
func (s *Service) ExecContainer(ctx context.Context, opts ExecOptions) (ExecResult, error) {
	start := time.Now()
	cmdAudit := truncateAuditField(strings.Join(opts.Cmd, " "))
	if len(opts.Cmd) == 0 || strings.TrimSpace(opts.Cmd[0]) == "" {
		s.audit(start, "exec_container", opts.Container, "", "error", "cmd", cmdAudit)
		return ExecResult{}, fmt.Errorf("cmd must be a non-empty command array")
	}
	timeoutSecs, err := execTimeoutSeconds(opts.TimeoutSeconds)
	if err != nil {
		s.audit(start, "exec_container", opts.Container, "", "error", "cmd", cmdAudit)
		return ExecResult{}, err
	}

	return runMutation(ctx, s, "exec_container", opts.Container, func(ins container.InspectResponse, r resolvedTarget) (ExecResult, error) {
		if reason := hostEscapeReason(ins); reason != "" {
			return ExecResult{}, fmt.Errorf("%w: %s (%s)", ErrContainerDenied, r.name, reason)
		}
		if !r.running {
			return ExecResult{}, fmt.Errorf("container %q is not running", r.name)
		}

		execCtx, cancel := context.WithTimeout(ctx, time.Duration(timeoutSecs)*time.Second)
		defer cancel()

		out, err := s.docker.ContainerExec(execCtx, r.id, ExecSpec{
			Cmd:        opts.Cmd,
			WorkingDir: opts.WorkingDir,
		}, maxExecOutputBytes)
		if err != nil {
			return ExecResult{}, fmt.Errorf("exec in container %q: %w", r.name, err)
		}

		status := "exited"
		if out.TimedOut {
			status = "timed_out"
		}
		return ExecResult{
			Status:          status,
			ID:              r.id,
			Name:            r.name,
			ExitCode:        out.ExitCode,
			TimedOut:        out.TimedOut,
			Stdout:          out.Stdout,
			Stderr:          out.Stderr,
			StdoutTruncated: out.StdoutTruncated,
			StderrTruncated: out.StderrTruncated,
		}, nil
	}, "cmd", cmdAudit)
}
