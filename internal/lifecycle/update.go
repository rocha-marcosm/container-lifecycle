package lifecycle

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
	"github.com/moby/moby/api/types/network"
	moby "github.com/moby/moby/client"
)

// WithUpdateTimings overrides update stability/healthcheck durations
// (defaults 10s stability, 1s poll, 120s health timeout). Tests use tiny
// values; production uses defaults.
func WithUpdateTimings(stability, poll, healthTimeout time.Duration) Option {
	return func(s *Service) {
		if stability > 0 {
			s.stabilityWindow = stability
		}
		if poll > 0 {
			s.healthPoll = poll
		}
		if healthTimeout > 0 {
			s.healthTimeout = healthTimeout
		}
	}
}

// DrainDetached blocks until in-flight detached updates finish or ctx
// expires. Returns false on ctx expiry (still running). Used by main
// graceful shutdown alongside http.Server.Shutdown.
func (s *Service) DrainDetached(ctx context.Context) bool {
	done := make(chan struct{})
	go func() {
		s.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return true
	case <-ctx.Done():
		return false
	}
}

// UpdateResult is returned by update_container. Status is one of
// "updated", "already_up_to_date", "rolled_back", "rollback_failed".
type UpdateResult struct {
	Status          string `json:"status"`
	ID              string `json:"id"`
	Name            string `json:"name"`
	PreviousImageID string `json:"previous_image_id"`
	NewImageID      string `json:"new_image_id,omitempty"`
	Reason          string `json:"reason,omitempty"`
}

func freshEndpoint(old *network.EndpointSettings, short string) *network.EndpointSettings {
	ep := &network.EndpointSettings{}
	if old == nil {
		return ep
	}
	for _, a := range old.Aliases {
		if a != short {
			ep.Aliases = append(ep.Aliases, a)
		}
	}
	if old.IPAMConfig != nil {
		cp := *old.IPAMConfig
		ep.IPAMConfig = &cp
	}
	if len(old.DriverOpts) > 0 {
		ep.DriverOpts = make(map[string]string, len(old.DriverOpts))
		for k, v := range old.DriverOpts {
			ep.DriverOpts[k] = v
		}
	}
	// IPAddress/MacAddress/Gateway/DNSNames intentionally left zero.
	return ep
}

func bindDestination(b string) string {
	parts := strings.Split(b, ":")
	if len(parts) >= 2 {
		return parts[1]
	}
	return ""
}

// buildCreateOptions builds ContainerCreateOptions from an inspect response.
func buildCreateOptions(ins container.InspectResponse, imageRef string) moby.ContainerCreateOptions {
	cfg := container.Config{}
	if ins.Config != nil {
		cfg = *ins.Config
	}
	// Clear auto-generated hostname (equals old short ID); keep user-set.
	if ins.ID != "" && cfg.Hostname == shortID(ins.ID) {
		cfg.Hostname = ""
	}
	cfg.Image = imageRef

	hc := container.HostConfig{}
	if ins.HostConfig != nil {
		hc = *ins.HostConfig
	}
	// Mounts from inspect Mounts (preserves anonymous volume names etc.).
	if len(ins.Mounts) > 0 {
		hc.Mounts = nil
		dests := map[string]bool{}
		for _, mp := range ins.Mounts {
			m := mount.Mount{
				Type:     mp.Type,
				Target:   mp.Destination,
				ReadOnly: !mp.RW || strings.Contains(mp.Mode, "ro"),
			}
			switch mp.Type {
			case mount.TypeVolume:
				m.Source = mp.Name // NOT mp.Source (daemon host path)
				if mp.Driver != "" {
					m.VolumeOptions = &mount.VolumeOptions{DriverConfig: &mount.Driver{Name: mp.Driver}}
				}
			case mount.TypeBind:
				m.Source = mp.Source
				if mp.Propagation != "" {
					m.BindOptions = &mount.BindOptions{Propagation: mp.Propagation}
				}
			case mount.TypeTmpfs:
				m.Source = ""
			default:
				m.Source = mp.Source
				if mp.Type == mount.TypeVolume {
					m.Source = mp.Name
				}
			}
			if mp.Type == mount.TypeVolume && mp.Name != "" {
				m.Source = mp.Name
			}
			hc.Mounts = append(hc.Mounts, m)
			dests[mp.Destination] = true
		}
		// Dedup Binds against Mounts destinations (else 400 duplicate mount point).
		filtered := hc.Binds[:0]
		for _, b := range hc.Binds {
			if !dests[bindDestination(b)] {
				filtered = append(filtered, b)
			}
		}
		hc.Binds = filtered
	}

	opts := moby.ContainerCreateOptions{
		Config:     &cfg,
		HostConfig: &hc,
		Name:       strings.TrimPrefix(ins.Name, "/"),
	}

	specialNet := hc.NetworkMode.IsHost() || hc.NetworkMode.IsNone() || hc.NetworkMode.IsContainer()
	if !specialNet && ins.NetworkSettings != nil && len(ins.NetworkSettings.Networks) > 0 {
		primary := ""
		if name := hc.NetworkMode.NetworkName(); name != "" {
			if _, ok := ins.NetworkSettings.Networks[name]; ok {
				primary = name
			}
		}
		if primary == "" {
			// bridge/default when present, else first sorted name
			if _, ok := ins.NetworkSettings.Networks["bridge"]; ok {
				primary = "bridge"
			} else {
				names := make([]string, 0, len(ins.NetworkSettings.Networks))
				for n := range ins.NetworkSettings.Networks {
					names = append(names, n)
				}
				sort.Strings(names)
				primary = names[0]
			}
		}
		opts.NetworkingConfig = &network.NetworkingConfig{
			EndpointsConfig: map[string]*network.EndpointSettings{
				primary: freshEndpoint(ins.NetworkSettings.Networks[primary], shortID(ins.ID)),
			},
		}
	}
	return opts
}

func secondaryNetworks(ins container.InspectResponse, opts moby.ContainerCreateOptions) []string {
	hc := ins.HostConfig
	if hc != nil && (hc.NetworkMode.IsHost() || hc.NetworkMode.IsNone() || hc.NetworkMode.IsContainer()) {
		return nil
	}
	if ins.NetworkSettings == nil {
		return nil
	}
	primary := ""
	if opts.NetworkingConfig != nil {
		for name := range opts.NetworkingConfig.EndpointsConfig {
			primary = name
		}
	}
	var out []string
	for name := range ins.NetworkSettings.Networks {
		if name != primary {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out
}

func hasHealthcheck(ins container.InspectResponse) bool {
	if ins.Config == nil || ins.Config.Healthcheck == nil {
		return false
	}
	test := ins.Config.Healthcheck.Test
	if len(test) == 0 {
		return false
	}
	// ["NONE"] disables inherited healthcheck.
	if len(test) == 1 && strings.EqualFold(test[0], "NONE") {
		return false
	}
	return true
}

type updateOutcome struct {
	result UpdateResult
	err    error // non-nil => tool error (IsError), result ignored
}

// UpdateContainer pull-recreate-verify-rollback. Synchronous.
// On rolled_back/rollback_failed returns result with nil error.
func (s *Service) UpdateContainer(ctx context.Context, target string, force bool) (UpdateResult, error) {
	start := time.Now()
	outcome := "error"
	var resolvedID string
	defer func() { s.audit(start, "update_container", target, resolvedID, outcome) }()

	// Resolve full inspect (need config/mounts/networks), deny, lock.
	target = strings.TrimSpace(target)
	if target == "" {
		return UpdateResult{}, fmt.Errorf("container is required")
	}
	res, err := s.docker.ContainerInspect(ctx, target, moby.ContainerInspectOptions{})
	if err != nil {
		return UpdateResult{}, fmt.Errorf("inspect container %q: %w", target, err)
	}
	ins := res.Container
	if ins.ID == "" {
		return UpdateResult{}, fmt.Errorf("inspect container %q: empty container ID", target)
	}
	resolvedID = ins.ID
	name := strings.TrimPrefix(ins.Name, "/")
	if s.matcher.Denied(ins.ID, name) {
		outcome = "denied"
		return UpdateResult{}, fmt.Errorf("%w: %s", ErrContainerDenied, name)
	}
	unlock, err := s.locks.TryLock(ins.ID, normalizeName(name))
	if err != nil {
		outcome = "busy"
		return UpdateResult{}, err
	}
	defer unlock()

	imageRef := ""
	if ins.Config != nil {
		imageRef = ins.Config.Image
	}
	if imageRef == "" {
		imageRef = ins.Image
	}
	if imageRef == "" {
		return UpdateResult{}, fmt.Errorf("container %q has no image reference", name)
	}
	// Pull BEFORE touching old container. Adapter drains stream + surfaces JSON errors.
	if err := s.docker.ImagePull(ctx, imageRef); err != nil {
		return UpdateResult{}, fmt.Errorf("pull image %q: %w", imageRef, err)
	}
	imgRes, err := s.docker.ImageInspect(ctx, imageRef)
	if err != nil {
		return UpdateResult{}, fmt.Errorf("inspect image %q: %w", imageRef, err)
	}
	newImageID := imgRes.ID
	prevImageID := ins.Image
	if !force && prevImageID != "" && newImageID == prevImageID {
		outcome = "ok"
		return UpdateResult{Status: "already_up_to_date", ID: ins.ID, Name: name, PreviousImageID: prevImageID, NewImageID: newImageID}, nil
	}

	// Point of no return: detached ctx + WaitGroup.
	s.wg.Add(1)
	defer s.wg.Done()
	dctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.detachedTimeout)
	defer cancel()

	result, oerr := s.swap(dctx, ins, name, imageRef, prevImageID, newImageID)
	if oerr != nil {
		// Pre-rename failures (stop/rename) return a tool error.
		return UpdateResult{}, oerr
	}
	switch result.Status {
	case "updated", "already_up_to_date":
		outcome = "ok"
	default:
		outcome = "error"
	}
	return result, nil
}

// swap executes stop→rename→create→connect→start→verify. Errors returned
// before the rename completes are tool errors; after rename, failures go
// through rollback and return a result.
func (s *Service) swap(ctx context.Context, ins container.InspectResponse, name, imageRef, prevImageID, newImageID string) (UpdateResult, error) {
	secs := 10
	if _, err := s.docker.ContainerStop(ctx, ins.ID, moby.ContainerStopOptions{Timeout: &secs}); err != nil {
		// Best-effort restart; old container still has original name.
		_, _ = s.docker.ContainerStart(ctx, ins.ID, moby.ContainerStartOptions{})
		return UpdateResult{}, fmt.Errorf("stop container %q before update: %w", name, err)
	}
	backupName := fmt.Sprintf("%s-backup-%d", name, time.Now().UnixNano())
	if _, err := s.docker.ContainerRename(ctx, ins.ID, moby.ContainerRenameOptions{NewName: backupName}); err != nil {
		_, _ = s.docker.ContainerStart(ctx, ins.ID, moby.ContainerStartOptions{})
		return UpdateResult{}, fmt.Errorf("rename container %q to backup: %w", name, err)
	}
	// Renamed: from here, failures roll back.
	newID := ""
	fail := func(cause error) (UpdateResult, error) {
		return s.rollbackNew(ctx, ins, name, backupName, newID, prevImageID, newImageID, cause)
	}

	opts := buildCreateOptions(ins, imageRef)
	created, err := s.docker.ContainerCreate(ctx, opts)
	if err != nil {
		return fail(fmt.Errorf("create replacement container: %w", err))
	}
	newID = created.ID

	for _, netName := range secondaryNetworks(ins, opts) {
		ep := freshEndpoint(ins.NetworkSettings.Networks[netName], shortID(ins.ID))
		if _, err := s.docker.NetworkConnect(ctx, netName, moby.NetworkConnectOptions{Container: newID, EndpointConfig: ep}); err != nil {
			return fail(fmt.Errorf("connect network %q: %w", netName, err))
		}
	}

	if _, err := s.docker.ContainerStart(ctx, newID, moby.ContainerStartOptions{}); err != nil {
		return fail(fmt.Errorf("start replacement container: %w", err))
	}

	if err := s.verify(ctx, newID, ins); err != nil {
		return fail(err)
	}

	// Success: remove backup (best-effort; log ERROR if it fails but new is healthy).
	if _, err := s.docker.ContainerRemove(ctx, ins.ID, moby.ContainerRemoveOptions{Force: false, RemoveVolumes: false}); err != nil {
		s.logger.Error("update_container: remove backup failed", "backup", backupName, "error", err)
	}
	return UpdateResult{Status: "updated", ID: newID, Name: name, PreviousImageID: prevImageID, NewImageID: newImageID}, nil
}

func (s *Service) verify(ctx context.Context, newID string, orig container.InspectResponse) error {
	// Stability window: fail fast if container exits/OOM.
	deadline := time.Now().Add(s.stabilityWindow)
	for {
		ins, err := s.inspectState(ctx, newID)
		if err != nil {
			return fmt.Errorf("inspect new container during stability: %w", err)
		}
		if ins.exited || ins.oom {
			return fmt.Errorf("new container exited during stability window (exit=%d oom=%v)", ins.exitCode, ins.oom)
		}
		if time.Now().After(deadline) || !time.Now().Before(deadline) {
			break
		}
		if err := sleepCtx(ctx, minDur(s.healthPoll, time.Until(deadline))); err != nil {
			return err
		}
		if !time.Now().Before(deadline) {
			break
		}
	}
	if !hasHealthcheck(orig) {
		return nil
	}
	hdeadline := time.Now().Add(s.healthTimeout)
	for {
		ins, err := s.inspectState(ctx, newID)
		if err != nil {
			return fmt.Errorf("inspect new container during healthcheck: %w", err)
		}
		if ins.exited || ins.oom {
			return fmt.Errorf("new container exited/OOM during healthcheck (exit=%d oom=%v)", ins.exitCode, ins.oom)
		}
		switch ins.health {
		case string(container.Healthy), "":
			// "" (no health reported yet) treated as pass only if no healthcheck actually reported;
			// orig has healthcheck, so empty means not yet starting — keep polling until timeout unless healthy.
			if ins.health == string(container.Healthy) {
				return nil
			}
		case string(container.Unhealthy):
			return fmt.Errorf("new container unhealthy")
		case string(container.Starting):
			// keep polling
		default:
			if ins.health == string(container.Healthy) {
				return nil
			}
		}
		if !time.Now().Before(hdeadline) {
			return fmt.Errorf("healthcheck still %q after %s", ins.health, s.healthTimeout)
		}
		if err := sleepCtx(ctx, minDur(s.healthPoll, time.Until(hdeadline))); err != nil {
			return err
		}
	}
}

type liveState struct {
	exited   bool
	oom      bool
	exitCode int
	health   string
}

func (s *Service) inspectState(ctx context.Context, id string) (liveState, error) {
	res, err := s.docker.ContainerInspect(ctx, id, moby.ContainerInspectOptions{})
	if err != nil {
		return liveState{}, err
	}
	ins := res.Container
	var st liveState
	if ins.State != nil {
		st.oom = ins.State.OOMKilled
		st.exitCode = ins.State.ExitCode
		running := ins.State.Running || ins.State.Status == container.StateRunning
		st.exited = !running
		if ins.State.Health != nil {
			h := string(ins.State.Health.Status)
			if h != string(container.NoHealthcheck) {
				st.health = h
			}
		}
	}
	return st, nil
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func minDur(a, b time.Duration) time.Duration {
	if b < 0 {
		return 0
	}
	if a < b {
		return a
	}
	return b
}

func (s *Service) rollbackNew(ctx context.Context, ins container.InspectResponse, name, backupName, newID, prevImageID, newImageID string, cause error) (UpdateResult, error) {
	reason := cause.Error()
	if newID != "" {
		secs := 10
		_, _ = s.docker.ContainerStop(ctx, newID, moby.ContainerStopOptions{Timeout: &secs})
		_, _ = s.docker.ContainerRemove(ctx, newID, moby.ContainerRemoveOptions{Force: true, RemoveVolumes: false})
	}
	if _, err := s.docker.ContainerRename(ctx, ins.ID, moby.ContainerRenameOptions{NewName: name}); err != nil {
		s.logger.Error("update_container rollback_failed: rename backup back failed", "backup", backupName, "error", err, "reason", reason)
		return UpdateResult{Status: "rollback_failed", ID: ins.ID, Name: backupName, PreviousImageID: prevImageID, NewImageID: newImageID, Reason: reason + "; rollback rename failed: " + err.Error()}, nil
	}
	if _, err := s.docker.ContainerStart(ctx, ins.ID, moby.ContainerStartOptions{}); err != nil {
		// Leave backup intact under its backup name (rename back, best-effort).
		curName := name
		if _, rerr := s.docker.ContainerRename(ctx, ins.ID, moby.ContainerRenameOptions{NewName: backupName}); rerr == nil {
			curName = backupName
		}
		s.logger.Error("update_container rollback_failed: start backup failed", "backup", backupName, "error", err, "reason", reason)
		return UpdateResult{Status: "rollback_failed", ID: ins.ID, Name: curName, PreviousImageID: prevImageID, NewImageID: newImageID, Reason: reason + "; rollback start failed: " + err.Error()}, nil
	}
	return UpdateResult{Status: "rolled_back", ID: ins.ID, Name: name, PreviousImageID: prevImageID, NewImageID: newImageID, Reason: reason}, nil
}
