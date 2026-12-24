package lifecycle

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	moby "github.com/moby/moby/client"
)

// ErrContainerDenied is returned when a mutating call targets a container
// on the deny list (DENY_LIST or the server's own container).
var ErrContainerDenied = errors.New("container is deny-listed")

// hostnameFunc is a seam for tests; production uses os.Hostname.
var hostnameFunc = os.Hostname

// DetectSelfID resolves the server's own container ID.
//   - An explicit ID (SELF_CONTAINER_ID) is validated via ContainerInspect;
//     if it cannot be inspected this returns an error so startup fails.
//   - Otherwise os.Hostname() is accepted only if ContainerInspect resolves
//     it to a valid 64-character container ID.
//   - If neither resolves it returns ("", nil); the caller logs a WARN that
//     automatic self-protection is inactive.
func DetectSelfID(ctx context.Context, client DockerClient, explicitID string) (string, error) {
	if id := strings.TrimSpace(explicitID); id != "" {
		res, err := client.ContainerInspect(ctx, id, moby.ContainerInspectOptions{})
		if err != nil {
			return "", fmt.Errorf("SELF_CONTAINER_ID %q: inspect failed: %w", id, err)
		}
		if res.Container.ID == "" {
			return "", fmt.Errorf("SELF_CONTAINER_ID %q: inspect returned empty container ID", id)
		}
		return res.Container.ID, nil
	}
	host, err := hostnameFunc()
	if err != nil || strings.TrimSpace(host) == "" {
		return "", nil
	}
	return detectByHostname(ctx, client, strings.TrimSpace(host)), nil
}

// detectByHostname accepts a hostname only if it is at least 12 hex chars
// AND is a case-insensitive prefix of the resolved container ID. This stops
// an unrelated container's name (which Docker would happily resolve via
// inspect) from being mistaken for this server's own container.
func detectByHostname(ctx context.Context, client DockerClient, hostname string) string {
	hostname = strings.TrimSpace(hostname)
	if len(hostname) < 12 || !isHex(strings.ToLower(hostname)) {
		return ""
	}
	res, err := client.ContainerInspect(ctx, hostname, moby.ContainerInspectOptions{})
	if err != nil || !isValidContainerID(res.Container.ID) {
		return ""
	}
	if !strings.HasPrefix(strings.ToLower(res.Container.ID), strings.ToLower(hostname)) {
		return ""
	}
	return res.Container.ID
}

// isValidContainerID reports whether s is a 64-character hex container ID.
func isValidContainerID(s string) bool {
	return len(s) == 64 && isHex(strings.ToLower(s))
}

// normalizeName trims whitespace, strips a leading "/", and lowercases.
func normalizeName(s string) string {
	return strings.ToLower(strings.TrimPrefix(strings.TrimSpace(s), "/"))
}

func isHex(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		switch {
		case c >= '0' && c <= '9', c >= 'a' && c <= 'f':
		default:
			return false
		}
	}
	return true
}

// Matcher is the shared deny-list implementation used both for the
// discovery `denied` flag and for enforcement on every mutating call.
// Entries are matched against the target's canonical ID and normalized
// name at call time, so a recreated container reusing a denied name (or
// the self container addressed by name/short/full ID) stays blocked.
type Matcher struct {
	entries []string // normalized: trimmed, leading "/" stripped, lowercased
}

// NewMatcher builds a Matcher from the configured deny list plus the
// auto-detected self ID (which may be empty).
func NewMatcher(denyList []string, selfID string) Matcher {
	m := Matcher{}
	for _, e := range append(append([]string{}, denyList...), selfID) {
		if e = normalizeName(e); e != "" {
			m.entries = append(m.entries, e)
		}
	}
	return m
}

// Denied reports whether the container with the given canonical ID and
// name is deny-listed. An entry matches the full ID, an ID prefix of at
// least 12 hex chars, or the normalized name.
func (m Matcher) Denied(id, name string) bool {
	nid, nname := strings.ToLower(strings.TrimSpace(id)), normalizeName(name)
	for _, e := range m.entries {
		if e == nname || e == nid {
			return true
		}
		if len(e) >= 12 && len(nid) > len(e) && isHex(e) && strings.HasPrefix(nid, e) {
			return true
		}
	}
	return false
}

// DeniedCreationName reports whether name must not be used for a newly
// created container: either an exact deny-list match, or a >=12-char hex
// name that is a prefix of (or extends) a >=12-char hex deny entry (such
// as a denied container's 12-char short ID or the server's own self ID).
func (m Matcher) DeniedCreationName(name string) bool {
	nname := normalizeName(name)
	if nname == "" {
		return false
	}
	for _, e := range m.entries {
		if e == nname {
			return true
		}
		if len(e) >= 12 && len(nname) >= 12 && isHex(e) && isHex(nname) &&
			(strings.HasPrefix(e, nname) || strings.HasPrefix(nname, e)) {
			return true
		}
	}
	return false
}
