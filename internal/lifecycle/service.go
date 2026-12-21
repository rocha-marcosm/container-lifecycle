package lifecycle

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/moby/moby/api/types/container"
	moby "github.com/moby/moby/client"
)

// Service implements the container-lifecycle operations. Ticket #2 covers
// the read-only discovery operations; mutating operations (with deny-list
// enforcement and locking) are layered on here by later tickets.
type Service struct {
	docker      DockerClient
	denyEntries []string // normalized: trimmed, leading "/" stripped, lowercased
}

// NewService builds a Service. denyList entries are container names or IDs
// (full or >=12-char prefix); selfID (may be empty for now) is added to the
// deny set. Deny matching here is read-only reporting (the `denied` field);
// enforcement on mutations lands with the mutating tools.
func NewService(docker DockerClient, denyList []string, selfID string) *Service {
	s := &Service{docker: docker}
	for _, e := range append(append([]string{}, denyList...), selfID) {
		if e = normalizeName(e); e != "" {
			s.denyEntries = append(s.denyEntries, e)
		}
	}
	return s
}

func normalizeName(s string) string {
	return strings.ToLower(strings.TrimPrefix(strings.TrimSpace(s), "/"))
}

// isDenied matches a full ID, an ID prefix of at least 12 chars, or a name
// (all normalized: trimmed, leading "/" stripped, case-insensitive).
func (s *Service) isDenied(id, name string) bool {
	nid, nname := strings.ToLower(id), normalizeName(name)
	for _, e := range s.denyEntries {
		if e == nname || e == nid {
			return true
		}
		if len(e) >= 12 && strings.HasPrefix(nid, e) {
			return true
		}
	}
	return false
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
	res, err := s.docker.ContainerList(ctx, moby.ContainerListOptions{All: includeStopped})
	if err != nil {
		return ListContainersResult{}, fmt.Errorf("list containers: %w", err)
	}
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
	target = strings.TrimSpace(target)
	if target == "" {
		return ContainerDetail{}, fmt.Errorf("container is required")
	}
	res, err := s.docker.ContainerInspect(ctx, target, moby.ContainerInspectOptions{})
	if err != nil {
		return ContainerDetail{}, fmt.Errorf("inspect container %q: %w", target, err)
	}
	ins := res.Container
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
