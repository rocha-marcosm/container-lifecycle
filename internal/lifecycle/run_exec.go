package lifecycle

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/network"
	moby "github.com/moby/moby/client"
)

const (
	defaultExecTimeoutSeconds = 30
	maxExecTimeoutSeconds     = 300
	maxExecOutputBytes        = 64 * 1024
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

// ExecResult is returned by exec_container on completion.
type ExecResult struct {
	ID              string `json:"id"`
	Name            string `json:"name"`
	ExitCode        int    `json:"exit_code"`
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

func parsePorts(specs []string) (network.PortSet, network.PortMap, error) {
	if len(specs) == 0 {
		return nil, nil, nil
	}
	exposed := network.PortSet{}
	bindings := network.PortMap{}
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
		hp, err := strconv.Atoi(hostPort)
		if err != nil || hp < 1 || hp > 65535 {
			return nil, nil, fmt.Errorf("invalid host port in %q: must be 1-65535", raw)
		}
		cp, err := network.ParsePort(containerPart)
		if err != nil {
			return nil, nil, fmt.Errorf("invalid container port in %q: %w", raw, err)
		}
		exposed[cp] = struct{}{}
		bindings[cp] = append(bindings[cp], network.PortBinding{
			HostIP:   hostIP,
			HostPort: strconv.Itoa(hp),
		})
	}
	return exposed, bindings, nil
}

// RunContainer creates and starts a new container with guardrailed options
// (no privileged mode, no host bind mounts, no host namespaces).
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
	defer func() { s.audit(start, "run_container", auditTarget, resolvedID, outcome) }()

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
		if s.matcher.Denied("", name) {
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

	if opts.Pull {
		if err := s.docker.ImagePull(ctx, image); err != nil {
			return RunResult{}, fmt.Errorf("pull image %q: %w", image, err)
		}
	}

	cfg := &container.Config{
		Image:        image,
		Cmd:          opts.Cmd,
		Env:          opts.Env,
		WorkingDir:   opts.WorkingDir,
		ExposedPorts: exposed,
	}
	hostCfg := &container.HostConfig{
		PortBindings:  bindings,
		RestartPolicy: restartPolicy,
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
		_, _ = s.docker.ContainerRemove(cleanupCtx, created.ID, moby.ContainerRemoveOptions{Force: false, RemoveVolumes: false})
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

// ExecContainer runs a non-privileged, non-TTY command inside a running
// container with deny-list enforcement, in-flight locking, timeout cap,
// and per-stream output size cap.
func (s *Service) ExecContainer(ctx context.Context, opts ExecOptions) (ExecResult, error) {
	start := time.Now()
	outcome := "error"
	var resolvedID string
	defer func() { s.audit(start, "exec_container", opts.Container, resolvedID, outcome) }()

	if len(opts.Cmd) == 0 || strings.TrimSpace(opts.Cmd[0]) == "" {
		return ExecResult{}, fmt.Errorf("cmd must be a non-empty command array")
	}
	timeoutSecs, err := execTimeoutSeconds(opts.TimeoutSeconds)
	if err != nil {
		return ExecResult{}, err
	}

	_, r, unlock, oc, err := s.prepareMutationInspect(ctx, opts.Container)
	resolvedID = r.id
	if oc != "" {
		outcome = oc
	}
	if err != nil {
		return ExecResult{}, err
	}
	defer unlock()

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

	outcome = "ok"
	return ExecResult{
		ID:              r.id,
		Name:            r.name,
		ExitCode:        out.ExitCode,
		Stdout:          out.Stdout,
		Stderr:          out.Stderr,
		StdoutTruncated: out.StdoutTruncated,
		StderrTruncated: out.StderrTruncated,
	}, nil
}
