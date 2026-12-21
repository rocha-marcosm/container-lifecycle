# container-lifecycle

* **Author:** mmurilo
* **Date:** 2026-12-21

## Overview

`container-lifecycle` is a multi-arch (`linux/amd64` and `linux/arm64`) Go MCP server packaged as a minimal `distroless/static` or `scratch` container image. It runs on a Docker host with access to `/var/run/docker.sock` and exposes a Streamable HTTP endpoint for trusted local AI agents on a private network.

The server exposes strictly seven tools:
* **Five mutating lifecycle tools:** `start_container`, `stop_container`, `restart_container`, `remove_container`, and `update_container`.
* **Two read-only discovery tools:** `list_containers` and `get_container` (which omits or redacts environment variable values by default so secrets are not leaked).

Mutating actions are modeled after [Dozzle container actions](https://dozzle.dev/guide/actions). `remove_container` leaves volumes untouched and refuses to remove running containers unless `force=true` is passed. `update_container` runs synchronously: it pulls the latest image, recreates the container in place while preserving configuration, bind mounts, networks, and existing volumes (including anonymous ones), waits 10 seconds plus health checks (if configured), and automatically rolls back to the renamed previous container if the new one fails.

A configurable environment-variable deny list blocks mutating actions against protected containers and includes the server's own container by default. Optional bearer token auth and default `Origin`/`Host` checks protect the Streamable HTTP endpoint against accidental cross-site or DNS rebinding requests.

## Analysis

### Review Note
The seven-lens Goldfish review (`egm-design`, `egm-codebase-details`, `egm-zoom-out`, `egm-comprehension`, `egm-implementation-readiness`, `egm-structural`, `egm-inventive-catalyst`) was synthesized inline by the synthesizer because nested subagent spawning was unavailable in its runtime.

### Key Risks & Edge Cases

1. **`update_container` carries most of the complexity and failure risk.**
   * **Client timeouts and disconnects:** Pulling a large image, stopping the old container, running a 10-second stability check, and waiting for a Docker `HEALTHCHECK` (`StartPeriod` + `Interval * Retries`) can easily exceed 30–60 second MCP client timeouts. If request cancellation kills the swap after the old container has been stopped and renamed, both old and new containers can be left broken.
   * **Rollback limits:** Keeping the old container renamed reverts the container and image, not database migrations or file changes made inside shared bind mounts or volumes.
   * **Port, IP, and name collisions:** Two containers cannot share the same name or host port, so the old container must be stopped and renamed before starting the new one (brief downtime, not zero-downtime blue/green).
   * **Anonymous volumes and multiple networks:** Recreating from `Config.Volumes` creates new empty anonymous volumes; existing volume sources from `InspectResponse.Mounts` must be copied directly. `ContainerCreate` attaches only one network, so additional networks, static IPs, and DNS aliases must be reattached via `NetworkConnect` before starting.
   * **Concurrent calls:** Two overlapping mutations on the same container (for example, `update_container` and `stop_container`) will race unless guarded by a per-container lock.
   * **Pinned tags, local images, and no-op pulls:** Pulling a locally built image fails; pulling an unchanged digest should be clearly reported as `already_up_to_date` rather than blindly recreating the container (unless overridden).
   * **Healthcheck timing:** A container with a 60-second `StartPeriod` will fail a strict 10-second check. A clear max verification timeout and handling for `starting` vs. `healthy` vs. `unhealthy` states are required.

2. **Self-identification and deny-list bypasses.**
   * `os.Hostname()` does not match the container ID when `--hostname` is overridden or `network_mode: host` is used. On modern Linux hosts with cgroup v2, `/proc/self/cgroup` typically shows only `0::/`, so self-detection needs `/proc/self/mountinfo` parsing with `os.Hostname()` fallback and an explicit env-var override.
   * Always resolve the caller's target (name, short ID, or full ID) via `ContainerInspect` to its canonical 64-character ID before checking the deny list.
   * The deny list is a safety guardrail against accidents, not a security sandbox. Direct `docker.sock` access still grants host-root capability within the trusted LAN model.

3. **Secret redaction and HTTP hardening.**
   * Redacting `Config.Env` values covers the main leak vector, though secrets can also appear in `Config.Cmd`, `Config.Entrypoint`, and `Config.Labels`. Document the exact redaction scope (for example, env keys only or `KEY=[REDACTED]`).
   * Streamable HTTP `Origin`/`Host` checks must allow requests with no `Origin` header (normal for non-browser MCP clients and CLI agents) while rejecting mismatched cross-site `Origin` headers. Bearer token comparison should use constant-time equality (`crypto/subtle.ConstantTimeCompare`).

4. **Contract clarity on `remove_container` and `update_container` results.**
   * Clarify whether `force=true` on `remove_container` performs a graceful stop then remove, or sends immediate `SIGKILL` via Docker's `Force: true`.
   * Return structured outcomes from `update_container` that distinguish `updated`, `already_up_to_date`, `rolled_back` (with reason and digests), and `rollback_failed` (critical alert state leaving a renamed backup container behind).

5. **Minimal image trade-off (`distroless/static` vs. `scratch`).**
   * `scratch` has zero base files, which omits CA certificates, `tzdata`, and any `curl`/`wget` binary for a Docker `HEALTHCHECK`. `gcr.io/distroless/static-debian12` adds ~2 MB for CA certs and `tzdata` with no shell or package manager. Either option can embed a `-healthcheck` flag in the Go binary itself.

### Reuse Opportunities
* **MCP SDK:** Use the official Go SDK (`github.com/modelcontextprotocol/go-sdk/mcp`) with `NewStreamableHTTPHandler` (consider `Stateless: true` since the server keeps no cross-request session state beyond in-flight per-container locks).
* **Docker SDK:** Use the official Docker/Moby Go SDK (`client.FromEnv`, `client.WithAPIVersionNegotiation()`).

### Inventive Contradictions & Patterns
* **Safety vs. exclusive resources (Separation in Time / Preliminary Action):** Keep the old container intact until the new image is pulled and ready. Stop and rename only after the pull succeeds, then verify before deleting the backup.
* **Synchronous UX vs. long-running reliability (Detached Execution with Synchronous Wait):** Once the swap reaches the point of no return (stopping the old container), detach the operation context from HTTP request cancellation so a client disconnect never strands both containers. Keep the HTTP call open and return the final verdict when the client stays connected.
* **Minimal image vs. healthcheckability (Self-Service):** Embed a `-healthcheck` subcommand/flag in the single static Go binary instead of shipping shell tools or `curl`.
* **Frictionless LAN access vs. accident prevention (Default-Safe Guardrails):** Zero mandatory config on a private network, with auto-detected self-protection, optional bearer token, and non-browser-friendly `Origin`/`Host` checks.

### Secondary Trade-Offs
* **Per-container locking** causes concurrent mutations on the same target to fail immediately with a busy error rather than silently racing.
* **Detaching swap execution on disconnect** avoids corrupted containers, though a retrying client will encounter the lock or the already-updated container state.
* **Leaving volumes untouched on `remove_container`** protects user data at the cost of potential orphaned anonymous volumes.

### Ideal Final Result
A ~10–15 MB static multi-arch Go binary on `distroless/static` (or `scratch`) that runs with only `/var/run/docker.sock` mounted on a trusted LAN. Agents receive exactly seven typed MCP tools, the server refuses to break itself, never leaks env secret values, never deletes volumes, never corrupts a container during a failed update or client disconnect, and reports clear structured outcomes.

## Goals vs. Non-Goals

* **In-Scope Goals:**
  * Multi-arch (`linux/amd64`, `linux/arm64`) Go MCP server using Streamable HTTP.
  * Exactly five mutating tools (`start_container`, `stop_container`, `restart_container`, `remove_container`, `update_container`) and two read-only tools (`list_containers`, `get_container`).
  * Synchronous Dozzle-style `update_container` preserving config, mounts, existing anonymous volumes, and networks, with 10s + healthcheck verification and automatic rollback.
  * Conservative `remove_container` defaults (volumes untouched; running containers require `force=true`).
  * Configurable env-var deny list including the server's own container by default.
  * Env var value redaction in `get_container`.
  * Optional bearer token auth and default `Origin`/`Host` checks.
  * CI workflow that builds, tests, and pushes multi-arch images to a public registry (e.g., GHCR).
  * Local end-to-end verification with an agent executing all scoped lifecycle actions.
* **Out-of-Scope Non-Goals:**
  * Container logs, live stats/metrics, `exec`, or file access.
  * Image pruning, volume management, or network management tools.
  * Updating `docker-compose.yml` files on disk.
  * Scheduled auto-updates, webhook alerts, rollback history databases, or multi-host/Swarm orchestration.
  * Zero-trust container allowlisting or replacing a full host-level security boundary over `docker.sock`.

## Alternatives Weighed

* **Python (initial preference) vs. Go:** Rejected Python in favor of Go to satisfy both the smallest hardened image target (static binary on `distroless/static` or `scratch`) and straightforward `linux/amd64` + `linux/arm64` cross-compilation, matching Dozzle's own Docker SDK approach.
* **Asynchronous `update_container` (job ID + polling) vs. Synchronous:** Rejected async polling because it requires extra tool surface beyond the scoped seven tools and adds server state. Synchronous execution matches Dozzle's model (mitigated by detaching the swap context after stopping the old container).
* **Allowlist vs. Deny-list default:** Rejected allowlist-only access because the target deployment is trusted local agents on a private network where allowlist setup adds friction. A deny list defaulting to self-protection avoids accidental self-destruction.
* **Stateless vs. Stateful Streamable HTTP:** Leaning toward stateless (`Stateless: true`) to simplify reconnects and proxies since no cross-request session state is required beyond in-flight per-container locks.
* **`scratch` vs. `distroless/static`:** Kept open for formal drafting; `distroless/static` adds ~2 MB for CA certs and `tzdata` while keeping zero shell/package manager.
* **Existing tools (Dozzle, Watchtower, `docker-socket-proxy`, raw `docker` CLI):** None combine a narrow 7-tool MCP interface, env value redaction, canonical ID deny-list guardrails, conservative remove defaults, and interactive Dozzle-style update-with-rollback.

## Key Decisions & Staging for Next Steps

Decisions still open to resolve before `/egm-draft`:
1. **Deny-list specification:** Env var name, accepted matchers (names, IDs, prefixes, labels), self-detection precedence, and failure behavior when self-ID cannot be detected.
2. **`update_container` edge cases:** Behavior when pulled digest equals running digest (`already_up_to_date` vs. `force`), max healthcheck wait timeout, what happens if healthcheck stays `starting` at timeout, disconnect-detachment rule, per-container lock error behavior, and backup container naming/cleanup on `rollback_failed`.
3. **`remove_container` `force=true` behavior:** Graceful stop then remove vs. raw Docker `Force: true` (`SIGKILL`).
4. **`get_container` redaction scope:** Env values only vs. redacting `Cmd`/`Entrypoint`/`Labels`.
5. **Base image & user:** `gcr.io/distroless/static-debian12` vs. `scratch`, and root vs. non-root (documenting `--group-add` for `docker.sock` GID variance).
6. **HTTP/Config contract:** Listen address/port, `/mcp` and `/healthz` paths, env var names for auth token and allowed `Host`/`Origin` values, and warning vs. fail-closed when binding non-loopback without a token.
7. **CI & Registry:** Confirm `ghcr.io/rocha-marcosm/container-lifecycle`, tagging strategy (`latest`, semver, SHA), integration test approach, and whether SBOM/signing is in scope for v1.
