package lifecycle

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/moby/moby/api/types/container"
	moby "github.com/moby/moby/client"
)

// Service implements the container-lifecycle operations: read-only
// discovery (ticket #2) and the mutating lifecycle tools with deny-list
// enforcement, in-flight locking, and audit logging (ticket #3).
type Service struct {
	docker  DockerClient
	matcher Matcher
	locks   *LockSet
	runSem  chan struct{}
	logger  *slog.Logger

	// update state (ticket #4)
	wg              sync.WaitGroup
	updMu           sync.Mutex
	updClosed       bool // set by DrainDetached; beginUpdate refuses after
	stabilityWindow time.Duration
	healthPoll      time.Duration
	healthTimeout   time.Duration
	detachedTimeout time.Duration
}

// beginUpdate registers a detached update with the shutdown tracker.
// Called before any blocking Docker call in UpdateContainer so
// DrainDetached can never race wg.Add against wg.Wait; once draining
// has begun (updClosed), new updates are refused.
func (s *Service) beginUpdate() bool {
	s.updMu.Lock()
	defer s.updMu.Unlock()
	if s.updClosed {
		return false
	}
	s.wg.Add(1)
	return true
}

// Option configures a Service.
type Option func(*Service)

// WithLogger sets the audit logger (defaults to slog.Default()).
func WithLogger(logger *slog.Logger) Option {
	return func(s *Service) {
		if logger != nil {
			s.logger = logger
		}
	}
}

// NewService builds a Service. denyList entries are container names or IDs
// (full or >=12-char prefix); selfID (from DetectSelfID, may be empty) is
// added to the deny set. The same Matcher backs the discovery `denied`
// flag and mutating-call enforcement.
func NewService(docker DockerClient, denyList []string, selfID string, opts ...Option) *Service {
	s := &Service{
		docker:          docker,
		matcher:         NewMatcher(denyList, selfID),
		locks:           NewLockSet(),
		runSem:          make(chan struct{}, defaultMaxConcurrentRuns),
		logger:          slog.Default(),
		stabilityWindow: 10 * time.Second,
		healthPoll:      time.Second,
		healthTimeout:   120 * time.Second,
		detachedTimeout: 5 * time.Minute,
	}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

func (s *Service) isDenied(id, name string) bool {
	return s.matcher.Denied(id, name)
}

func (s *Service) log() *slog.Logger {
	if s.logger == nil {
		return slog.Default()
	}
	return s.logger
}

const maxAuditFieldRunes = 128

func truncateAuditField(v string) string {
	trimmed := strings.TrimSpace(v)
	runes := []rune(trimmed)
	if len(runes) <= maxAuditFieldRunes {
		return trimmed
	}
	return string(runes[:maxAuditFieldRunes]) + "..."
}

// audit outcomes: "ok", "denied", "busy", "error".
func (s *Service) audit(start time.Time, tool, target, resolvedID, outcome string, extra ...any) {
	args := make([]any, 0, 10+len(extra))
	args = append(args,
		"tool", tool,
		"target", truncateAuditField(target),
		"resolved_id", resolvedID,
		"outcome", outcome,
		"duration_ms", time.Since(start).Milliseconds(),
	)
	args = append(args, extra...)
	s.log().Info("audit", args...)
}

func shortID(id string) string {
	if len(id) > 12 {
		return id[:12]
	}
	return id
}

// parseHealth extracts health from Docker's list Status string, e.g.
// "Up 2 hours (healthy)". Returns "" when there is no healthcheck.
func parseHealth(status string) string {
	switch {
	case strings.Contains(status, "(healthy)"):
		return "healthy"
	case strings.Contains(status, "(unhealthy)"):
		return "unhealthy"
	case strings.Contains(status, "(health: starting)"):
		return "starting"
	default:
		return ""
	}
}

type PortInfo struct {
	IP          string `json:"ip,omitempty"`
	PrivatePort uint16 `json:"private_port"`
	PublicPort  uint16 `json:"public_port,omitempty"`
	Type        string `json:"type"`
}

type ContainerSummary struct {
	ID      string     `json:"id"`
	Name    string     `json:"name"`
	Image   string     `json:"image"`
	State   string     `json:"state"`
	Status  string     `json:"status"`
	Health  string     `json:"health"`
	Ports   []PortInfo `json:"ports"`
	Created int64      `json:"created"`
	Denied  bool       `json:"denied"`
}

type ListContainersResult struct {
	Containers []ContainerSummary `json:"containers"`
}

func (s *Service) ListContainers(ctx context.Context, includeStopped bool) (ListContainersResult, error) {
	start := time.Now()
	outcome := "error"
	defer func() { s.audit(start, "list_containers", "", "", outcome) }()
	res, err := s.docker.ContainerList(ctx, moby.ContainerListOptions{All: includeStopped})
	if err != nil {
		return ListContainersResult{}, fmt.Errorf("list containers: %w", err)
	}
	outcome = "ok"
	out := ListContainersResult{Containers: []ContainerSummary{}}
	for _, c := range res.Items {
		name := ""
		if len(c.Names) > 0 {
			name = strings.TrimPrefix(c.Names[0], "/")
		}
		ports := []PortInfo{}
		for _, p := range c.Ports {
			pi := PortInfo{PrivatePort: p.PrivatePort, PublicPort: p.PublicPort, Type: p.Type}
			if p.IP.IsValid() {
				pi.IP = p.IP.String()
			}
			ports = append(ports, pi)
		}
		out.Containers = append(out.Containers, ContainerSummary{
			ID: shortID(c.ID), Name: name, Image: c.Image,
			State: string(c.State), Status: c.Status, Health: parseHealth(c.Status),
			Ports: ports, Created: c.Created, Denied: s.isDenied(c.ID, name),
		})
	}
	return out, nil
}

type MountInfo struct {
	Type        string `json:"type"`
	Name        string `json:"name,omitempty"`
	Source      string `json:"source"`
	Destination string `json:"destination"`
	RW          bool   `json:"rw"`
}

type ContainerDetail struct {
	ID            string      `json:"id"`
	Name          string      `json:"name"`
	Image         string      `json:"image"`
	ImageID       string      `json:"image_id"`
	State         string      `json:"state"`
	ExitCode      int         `json:"exit_code"`
	HealthStatus  string      `json:"health_status"`
	FailingStreak int         `json:"failing_streak"`
	RestartPolicy string      `json:"restart_policy"`
	Mounts        []MountInfo `json:"mounts"`
	Networks      []string    `json:"networks"`
	EnvKeys       []string    `json:"env_keys"`
	Denied        bool        `json:"denied"`
}

// GetContainer inspects one container by ID or name. It returns env_keys
// (variable names from Config.Env) only — never values. Cmd, Entrypoint,
// Labels and Healthcheck.Test are deliberately not returned (documented v1
// limitation; no regex scrubbing).
func (s *Service) GetContainer(ctx context.Context, target string) (ContainerDetail, error) {
	start := time.Now()
	outcome := "error"
	var resolvedID string
	defer func() { s.audit(start, "get_container", target, resolvedID, outcome) }()
	target = strings.TrimSpace(target)
	if target == "" {
		return ContainerDetail{}, fmt.Errorf("container is required")
	}
	res, err := s.docker.ContainerInspect(ctx, target, moby.ContainerInspectOptions{})
	if err != nil {
		return ContainerDetail{}, fmt.Errorf("inspect container %q: %w", target, err)
	}
	ins := res.Container
	resolvedID = ins.ID
	outcome = "ok"
	d := ContainerDetail{
		ID: ins.ID, Name: strings.TrimPrefix(ins.Name, "/"),
		ImageID: ins.Image, Mounts: []MountInfo{}, Networks: []string{}, EnvKeys: []string{},
		Denied: s.isDenied(ins.ID, ins.Name),
	}
	if ins.Config != nil {
		d.Image = ins.Config.Image
		for _, e := range ins.Config.Env {
			name, _, _ := strings.Cut(e, "=")
			if name != "" {
				d.EnvKeys = append(d.EnvKeys, name)
			}
		}
	}
	if ins.State != nil {
		d.State = string(ins.State.Status)
		d.ExitCode = ins.State.ExitCode
		if ins.State.Health != nil {
			hs := string(ins.State.Health.Status)
			if hs != string(container.NoHealthcheck) {
				d.HealthStatus = hs
			}
			d.FailingStreak = ins.State.Health.FailingStreak
		}
	}
	if ins.HostConfig != nil {
		d.RestartPolicy = string(ins.HostConfig.RestartPolicy.Name)
	}
	for _, m := range ins.Mounts {
		d.Mounts = append(d.Mounts, MountInfo{
			Type: string(m.Type), Name: m.Name, Source: m.Source,
			Destination: m.Destination, RW: m.RW,
		})
	}
	if ins.NetworkSettings != nil {
		for name := range ins.NetworkSettings.Networks {
			d.Networks = append(d.Networks, name)
		}
		sort.Strings(d.Networks)
	}
	return d, nil
}

// --- Mutating operations (ticket #3) ---
//
// Every mutating call validates cheap arguments up front, then resolves
// the target to its canonical ID + normalized name via ContainerInspect,
// checks the deny list dynamically against DENY_LIST ∪ {selfID}, acquires
// the in-flight lock on ID + name, and calls Docker. Each call emits one
// audit record (tool, target, resolved_id, outcome, duration_ms) with
// outcome "ok", "denied", "busy", or "error".

// MutationResult is returned by the mutating tools on success.
type MutationResult struct {
	Status string `json:"status"`
	ID     string `json:"id"`
	Name   string `json:"name"`
}

type resolvedTarget struct {
	id         string
	name       string
	running    bool
	autoRemove bool
}

func (s *Service) resolveInspect(ctx context.Context, target string) (container.InspectResponse, resolvedTarget, error) {
	target = strings.TrimSpace(target)
	if target == "" {
		return container.InspectResponse{}, resolvedTarget{}, fmt.Errorf("container is required")
	}
	res, err := s.docker.ContainerInspect(ctx, target, moby.ContainerInspectOptions{})
	if err != nil {
		return container.InspectResponse{}, resolvedTarget{}, fmt.Errorf("inspect container %q: %w", target, err)
	}
	ins := res.Container
	if ins.ID == "" {
		return container.InspectResponse{}, resolvedTarget{}, fmt.Errorf("inspect container %q: empty container ID", target)
	}
	r := resolvedTarget{id: ins.ID, name: strings.TrimPrefix(ins.Name, "/")}
	if ins.State != nil {
		r.running = ins.State.Running || ins.State.Status == container.StateRunning
	}
	if ins.HostConfig != nil {
		r.autoRemove = ins.HostConfig.AutoRemove
	}
	return ins, r, nil
}

// prepareMutationInspect resolves the full inspect response, deny-checks, and
// locks. On error the returned outcome is the audit outcome to record
// ("denied", "busy", or "error").
func (s *Service) prepareMutationInspect(ctx context.Context, target string) (ins container.InspectResponse, r resolvedTarget, unlock func(), outcome string, err error) {
	ins, r, err = s.resolveInspect(ctx, target)
	if err != nil {
		return container.InspectResponse{}, r, nil, "error", err
	}
	if s.matcher.Denied(r.id, r.name) {
		return container.InspectResponse{}, r, nil, "denied", fmt.Errorf("%w: %s", ErrContainerDenied, r.name)
	}
	unlock, err = s.locks.TryLock(r.id, normalizeName(r.name))
	if err != nil {
		return container.InspectResponse{}, r, nil, "busy", err
	}
	return ins, r, unlock, "", nil
}

// runMutation wraps a mutating lifecycle tool with audit logging, resolve,
// deny-list enforcement, and in-flight locking.
func runMutation[T any](ctx context.Context, s *Service, tool, target string, fn func(container.InspectResponse, resolvedTarget) (T, error), extra ...any) (T, error) {
	start := time.Now()
	outcome := "error"
	var resolvedID string
	defer func() { s.audit(start, tool, target, resolvedID, outcome, extra...) }()

	var zero T
	ins, r, unlock, oc, err := s.prepareMutationInspect(ctx, target)
	resolvedID = r.id
	if oc != "" {
		outcome = oc
	}
	if err != nil {
		return zero, err
	}
	defer unlock()

	result, err := fn(ins, r)
	if err != nil {
		if errors.Is(err, ErrContainerDenied) {
			outcome = "denied"
		}
		return zero, err
	}
	outcome = "ok"
	return result, nil
}

// stopTimeoutSeconds validates the optional timeout: nil → 10, 0 allowed,
// negative rejected.
func stopTimeoutSeconds(timeoutSeconds *int) (int, error) {
	if timeoutSeconds == nil {
		return 10, nil
	}
	if *timeoutSeconds < 0 {
		return 0, fmt.Errorf("timeout_seconds must be >= 0, got %d", *timeoutSeconds)
	}
	return *timeoutSeconds, nil
}

func (s *Service) StartContainer(ctx context.Context, target string) (MutationResult, error) {
	return runMutation(ctx, s, "start_container", target, func(_ container.InspectResponse, r resolvedTarget) (MutationResult, error) {
		if _, err := s.docker.ContainerStart(ctx, r.id, moby.ContainerStartOptions{}); err != nil {
			return MutationResult{}, fmt.Errorf("start container %q: %w", target, err)
		}
		return MutationResult{Status: "started", ID: r.id, Name: r.name}, nil
	})
}

func (s *Service) runMutationWithTimeout(ctx context.Context, tool, target string, timeoutSeconds *int, fn func(resolvedTarget, int) (MutationResult, error)) (MutationResult, error) {
	start := time.Now()
	secs, err := stopTimeoutSeconds(timeoutSeconds)
	if err != nil {
		s.audit(start, tool, target, "", "error")
		return MutationResult{}, err
	}
	return runMutation(ctx, s, tool, target, func(_ container.InspectResponse, r resolvedTarget) (MutationResult, error) {
		return fn(r, secs)
	})
}

func (s *Service) StopContainer(ctx context.Context, target string, timeoutSeconds *int) (MutationResult, error) {
	return s.runMutationWithTimeout(ctx, "stop_container", target, timeoutSeconds, func(r resolvedTarget, secs int) (MutationResult, error) {
		if _, err := s.docker.ContainerStop(ctx, r.id, moby.ContainerStopOptions{Timeout: &secs}); err != nil {
			return MutationResult{}, fmt.Errorf("stop container %q: %w", target, err)
		}
		return MutationResult{Status: "stopped", ID: r.id, Name: r.name}, nil
	})
}

func (s *Service) RestartContainer(ctx context.Context, target string, timeoutSeconds *int) (MutationResult, error) {
	return s.runMutationWithTimeout(ctx, "restart_container", target, timeoutSeconds, func(r resolvedTarget, secs int) (MutationResult, error) {
		if _, err := s.docker.ContainerRestart(ctx, r.id, moby.ContainerRestartOptions{Timeout: &secs}); err != nil {
			return MutationResult{}, fmt.Errorf("restart container %q: %w", target, err)
		}
		return MutationResult{Status: "restarted", ID: r.id, Name: r.name}, nil
	})
}

func (s *Service) RemoveContainer(ctx context.Context, target string, force bool) (MutationResult, error) {
	return runMutation(ctx, s, "remove_container", target, func(_ container.InspectResponse, r resolvedTarget) (MutationResult, error) {
		if r.running && !force {
			return MutationResult{}, fmt.Errorf("container %q is running; pass force=true to stop and remove it", r.name)
		}
		if r.running {
			secs := 10
			if _, err := s.docker.ContainerStop(ctx, r.id, moby.ContainerStopOptions{Timeout: &secs}); err != nil {
				return MutationResult{}, fmt.Errorf("stop container %q before remove: %w", target, err)
			}
		}
		if _, err := s.docker.ContainerRemove(ctx, r.id, moby.ContainerRemoveOptions{Force: false, RemoveVolumes: false}); err != nil {
			// AutoRemove containers are deleted by the daemon on stop; a
			// subsequent remove then reports "no such container" although
			// the desired end state (gone) is already reached.
			if r.autoRemove && r.running {
				if _, ierr := s.docker.ContainerInspect(ctx, r.id, moby.ContainerInspectOptions{}); ierr != nil {
					return MutationResult{Status: "removed", ID: r.id, Name: r.name}, nil
				}
			}
			return MutationResult{}, fmt.Errorf("remove container %q: %w", target, err)
		}
		return MutationResult{Status: "removed", ID: r.id, Name: r.name}, nil
	})
}
