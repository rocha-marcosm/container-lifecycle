# container-lifecycle

*   **Author:** mmurilo
*   **Status:** Proposed
*   **Date:** 2026-12-21

--------------------------------------------------------------------------------

## Overview

`container-lifecycle` is a multi-architecture (`linux/amd64` and `linux/arm64`) Go MCP server packaged as a single static binary on `gcr.io/distroless/static-debian12`. It runs on a Docker host with `/var/run/docker.sock` mounted and exposes a stateless Streamable HTTP endpoint (`/mcp`) plus a liveness endpoint (`/healthz`) for trusted local AI agents on a private network.

The server exposes eight MCP tools by default, or nine when `ENABLE_EXEC=true` (see [ADR 0001](../adr/0001-add-run-and-exec-tools.md)):

*   **Mutating lifecycle tools (6 default, 7 with `ENABLE_EXEC=true`):** `start_container`, `stop_container`, `restart_container`, `remove_container`, `update_container`, `run_container`, and opt-in `exec_container`.
*   **Read-only discovery tools (2):** `list_containers` and `get_container`.

Mutating actions match the behavioral model of [Dozzle container actions](https://dozzle.dev/guide/actions). `remove_container` leaves volumes untouched and refuses to delete running containers unless `force=true` is passed. `update_container` runs synchronously: it pulls the latest image, stops and renames the existing container, recreates it in place with its configuration, bind mounts, networks, and existing volumes (including anonymous ones), waits for a 10-second stability window and any configured health check, and rolls back to the renamed backup container if creation, start, or verification fails.

A configurable environment-variable deny list blocks mutating actions against protected containers and includes the server's own container by default. Optional bearer token auth and Go 1.25's `net/http.CrossOriginProtection` protect the Streamable HTTP endpoint against cross-site and DNS rebinding requests.

## The Problem

Giving an AI agent direct access to the Docker CLI or unrestricted Docker MCP tools exposes operations unrelated to guardrailed container lifecycle management: unrestricted `exec`, privileged container creation, arbitrary host bind mounts, unguarded secret inspection from environment variables, and destructive volume/network pruning.

Existing tools do not fit interactive agent workflows:

*   Web UIs such as Dozzle require human interaction.
*   Unattended updaters such as Watchtower run on schedules rather than on-demand agent calls.
*   Docker socket proxies filter by HTTP path and method only; they cannot enforce container deny lists, omit environment variable values, or execute a pull-recreate-verify-rollback update workflow.

`container-lifecycle` provides a seven-tool MCP interface over Streamable HTTP for trusted LAN agents, with a deny list for self-protection and `Config.Env` value omission in `get_container`. The two read-only tools (`list_containers` and `get_container`) are included beyond the five mutating actions requested in [discussion #13](https://github.com/rocha-marcosm/projects/discussions/13) so agents can discover container IDs and inspect state/health before and after mutations instead of operating blind.

## Goals

*   Run as a single static Go 1.27+ binary (`CGO_ENABLED=0`) on `gcr.io/distroless/static-debian12` (no shell or package manager) supporting `linux/amd64` and `linux/arm64`.
*   Expose a stateless Streamable HTTP MCP endpoint (`/mcp`) with optional constant-time bearer token auth and cross-origin/DNS-rebinding protection via `net/http.CrossOriginProtection` and the MCP SDK.
*   Expose eight guardrailed tools by default (`start_container`, `stop_container`, `restart_container`, `remove_container`, `update_container`, `run_container`, `list_containers`, and `get_container`) plus opt-in `exec_container` when `ENABLE_EXEC=true` (see [ADR 0001](../adr/0001-add-run-and-exec-tools.md)).
*   Implement synchronous `update_container` preserving container configuration, bind mounts, existing anonymous volumes, and attached networks, with automatic rollback on creation, start, or verification failure.
*   Leave volumes untouched in `remove_container` and refuse running containers unless `force=true` is passed.
*   Block mutating calls against the server's own container by default via a configurable deny list.
*   Omit `Config.Env` values by default in `get_container` (returning `env_keys` only).
*   Build, test, and publish multi-arch images to `ghcr.io/rocha-marcosm/container-lifecycle` via GitHub Actions CI.
*   Verify the complete lifecycle workflow locally with an AI agent exercising all seven tools.

## Non-Goals

*   Exposing container logs, live resource stats/metrics, or file read/write tools. (Guardrailed `run_container` and opt-in `exec_container` were added later via [ADR 0001](../adr/0001-add-run-and-exec-tools.md).)
*   Exposing image pruning, volume management, or network management tools.
*   Modifying `docker-compose.yml` or other IaC files on disk (a subsequent `docker compose up` can revert updates made through `update_container`).
*   Scheduled auto-updates, webhook notifications, SSE progress notifications, rollback history databases, startup orphan-backup scanners, or multi-host/Swarm orchestration.
*   Providing a zero-trust security boundary over `docker.sock`. Direct socket access remains root-equivalent on the host; tool scoping and the deny list are guardrails for trusted agents on a private network.

## Critical User Journeys (CUJs)

### CUJ 1: Discover and Restart an Unhealthy Container

*   **Given**: The server is running on the Docker host with `/var/run/docker.sock` mounted and a trusted agent is connected to `/mcp`.
*   **When**: The agent calls `list_containers`, locates a container with an unhealthy status, calls `get_container` to inspect state and exit details (receiving `env_keys` without values), and calls `restart_container`.
*   **Then**: The container restarts, no `Config.Env` values are returned, and a follow-up `get_container` call reports the updated running state and health status.

### CUJ 2: Update a Container with Rollback Protection

*   **Given**: A running container uses a moving tag (for example, `latest`), has bind mounts and an anonymous volume, and is not on the deny list.
*   **When**: The agent calls `update_container` on that container.
*   **Then**: The server pulls the image before stopping the container, stops and renames the old container to `<name>-backup-<unix-nano>`, creates and starts the new container preserving configuration, mounts, anonymous volumes, and secondary networks, and waits for the 10-second stability window and health check (if configured). If verification passes, the backup container is removed and the tool returns `updated`. If creation, start, or verification fails, the new container (if created) is stopped and removed, the backup is renamed back and restarted, and the tool returns `rolled_back` with the failure reason.

### CUJ 3: Self-Protection via Deny List

*   **Given**: The server runs with default configuration and detects its own container ID.
*   **When**: An agent calls `stop_container`, `restart_container`, `remove_container`, or `update_container` using the server's container name, short ID, or full ID.
*   **Then**: The server resolves the target to its canonical 64-character ID and normalized name, matches the deny list, refuses the action with `IsError: true`, and leaves the server container running untouched.

### CUJ 4: Conservative Removal of a Running Container

*   **Given**: A running container has an anonymous volume attached and is not on the deny list.
*   **When**: The agent calls `remove_container` without `force=true`, then calls `remove_container` with `force=true` (or calls `stop_container` followed by `remove_container`).
*   **Then**: The first call fails because the container is running. The second call stops the container with the default 10-second timeout, removes it with `RemoveVolumes: false`, and leaves its volumes untouched.

## Technical Plan (Architecture)

### High-Level Architecture

`container-lifecycle` is a single static Go binary exposing two HTTP endpoints (`/mcp` and `/healthz`) and communicating with the Docker Engine API over `/var/run/docker.sock` (or `DOCKER_HOST`). It uses no database or persistent state store. The only in-memory state is a mutex-guarded set of in-flight container keys (`map[string]struct{}`) and a `sync.WaitGroup` tracking detached post-stop update operations for graceful shutdown.

```text
+-------------------------------------------------------------------+
| Trusted Local AI Agent (Private Network / LAN)                    |
+-------------------------------+-----------------------------------+
                                | HTTP (Streamable HTTP /mcp)
                                | Optional: Authorization: Bearer ...
                                v
+-------------------------------------------------------------------+
| container-lifecycle (Go 1.27 static binary, distroless/static)    |
|                                                                   |
|  [HTTP Layer: internal/server]                                    |
|   - GET /healthz (lightweight 200 OK process liveness)            |
|   - Go 1.25 http.NewCrossOriginProtection() + ALLOWED_ORIGINS     |
|   - Optional constant-time Bearer token check                     |
|   - go-sdk/mcp StreamableHTTPHandler (Stateless: true)            |
|                               |                                   |
|                               v                                   |
|  [Lifecycle Service: internal/lifecycle]                          |
|   - Read-only (2): list_containers, get_container                 |
|   - Mutating (5):  start_container, stop_container,               |
|                    restart_container, remove_container,           |
|                    update_container                               |
|   - Structured JSON audit log (tool, target, id, outcome, dur)    |
|   - Deny-list matcher (self ID + DENY_LIST env var)               |
|   - In-flight lock set (sync.Mutex + map[string]struct{})         |
|   - Env key extraction (omits Config.Env values)                  |
|   - Update state machine (detached post-stop ctx + WaitGroup)     |
|                               |                                   |
|                               v                                   |
|  [Docker Engine Client Interface]                                 |
|   - Real: github.com/moby/moby/client (FromEnv)                   |
|   - Test: fake implementation for unit tests                      |
+-------------------------------+-----------------------------------+
                                | Unix socket (/var/run/docker.sock)
                                v
+-------------------------------------------------------------------+
| Docker Engine (Host)                                              |
+-------------------------------------------------------------------+
```

### Package & Component Boundaries (3 Packages)

*   **`cmd/container-lifecycle`**: Binary entrypoint, env config loading, and `-healthcheck` flag.
    *   `-healthcheck` normalizes wildcard `LISTEN_ADDR` (`:8080`, `0.0.0.0:8080`, `[::]:8080`) to `http://127.0.0.1:<port>/healthz` (using a `2s` timeout) and exits 0/1.
    *   Environment variables (6 total in v1):
        *   `LISTEN_ADDR` (default `:8080`)
        *   `AUTH_TOKEN` (optional; trimmed; whitespace-only fails startup; if unset on a non-loopback bind, logs a `WARN` message at startup)
        *   `DENY_LIST` (optional comma-separated container names or IDs; merged with auto-detected self ID)
        *   `SELF_CONTAINER_ID` (optional explicit override for self-detection)
        *   `ALLOWED_ORIGINS` (optional comma-separated origin patterns passed to `http.CrossOriginProtection.AddTrustedOrigin`)
        *   `DOCKER_HOST` (standard Docker SDK env var via `client.FromEnv`)
    *   Hardcoded v1 constants: MCP path `/mcp`, liveness path `/healthz`, default stop timeout `10s`, update stability window `10s`, update healthcheck timeout `120s`, detached post-stop safety timeout `5m`, graceful shutdown timeout `10s` (waiting on both `http.Server.Shutdown` and the update `WaitGroup`).
*   **`internal/lifecycle`**: Holds the `DockerClient` interface, SDK adapter, deny-list matching, in-flight lock set, all seven operations, and structured JSON audit logging (`log/slog` to `stdout` recording `tool`, `target`, `resolved_id`, `outcome`, and `duration_ms`).
    *   **Self-detection (`DetectSelfID`):** Checks `SELF_CONTAINER_ID` first (validated via `ContainerInspect` if set; startup fails if explicit override cannot be inspected), then `os.Hostname()` (accepted only if `ContainerInspect` resolves it to a valid container ID). If neither resolves, logs a `WARN` message indicating automatic self-protection is inactive.
    *   **Deny-list matching:** Trims whitespace, strips leading `/` from Docker container names, and matches canonical 64-char IDs, ID prefixes (≥ 12 chars), and normalized names dynamically at mutation time so recreated protected containers remain blocked.
    *   **In-flight locking:** Single `sync.Mutex` guarding `inFlight map[string]struct{}` with delete-on-release. Non-blocking `TryLock` returns `ErrContainerBusy` immediately. During `update_container`, both the canonical 64-char ID and normalized container name are locked so concurrent calls targeting `<name>` cannot bypass the lock after the new container receives a new 64-char ID.
*   **`internal/server`**: Registers the seven typed MCP tools using `github.com/modelcontextprotocol/go-sdk/mcp` (setting `ToolAnnotations` with `ReadOnlyHint` / `DestructiveHint`), wraps `mcp.NewStreamableHTTPHandler` (`Stateless: true`, `DisableLocalhostProtection: false` on loopback or coordinated with `ALLOWED_ORIGINS`) with Go 1.25's `http.NewCrossOriginProtection()` and optional constant-time Bearer token middleware (`crypto/subtle.ConstantTimeCompare`, case-insensitive `Bearer` prefix, `WWW-Authenticate: Bearer` on `401`). Serves `GET /healthz` returning `200 OK` unconditionally (lightweight process liveness without pinging Docker).

### Tool Interface Summary

Tool failures (deny-list rejection, `ErrContainerBusy`, running container without `force`, invalid arguments, Docker API errors) return MCP tool errors (`IsError: true`) with an actionable error message.

| Tool | Kind | Inputs | Output Schema & Key Behavior |
| :--- | :--- | :--- | :--- |
| `list_containers` | Read-only | `include_stopped` (bool, default `true`) | `{containers: [{id, name, image, state, status, health, ports, created, denied}]}`. `id` is 12-char short ID; `name` has leading `/` stripped; `health` is parsed from Docker's `Status` string (`healthy`, `unhealthy`, `starting`, or empty — no N+1 `ContainerInspect`). |
| `get_container` | Read-only | `container` (string: ID or name) | `{id, name, image, image_id, state, exit_code, health_status, failing_streak, restart_policy, mounts, networks, env_keys, denied}`. `env_keys` lists `Config.Env` variable names only; values are omitted. |
| `start_container` | Mutating | `container` (string) | Checks deny list + lock; calls `ContainerStart`. Returns `{status: "started", id, name}`. |
| `stop_container` | Mutating | `container` (string), `timeout_seconds` (optional int) | Checks deny list + lock; omitted timeout defaults to `10s`, `0` allowed, negative rejected. Calls `ContainerStop`. Returns `{status: "stopped", id, name}`. |
| `restart_container` | Mutating | `container` (string), `timeout_seconds` (optional int) | Same timeout rules as `stop_container`. Checks deny list + lock; calls `ContainerRestart`. Returns `{status: "restarted", id, name}`. |
| `remove_container` | Mutating | `container` (string), `force` (bool, default `false`) | Checks deny list + lock. Refuses if running and `force=false`. When `force=true` on a running container, stops with the default `10s` timeout first, then calls `ContainerRemove` with `Force: false` and `RemoveVolumes: false`. Returns `{status: "removed", id, name}`. |
| `update_container` | Mutating | `container` (string), `force` (bool, default `false`) | Checks deny list + lock (ID + normalized name). Runs synchronous pull-recreate-verify-rollback state machine. Returns `{status, id, name, previous_image_id, new_image_id, reason?}` where `status` is one of `updated`, `already_up_to_date`, `rolled_back`, or `rollback_failed`. |

### `update_container` State Machine

```text
  [Inspect target -> canonical 64-char ID + normalized name]
                         |
                 (deny-list check)
                         |
            (acquire lock on ID + name)
                         |
        [ImagePull + drain/close body + check JSON errors] --err--> error (old untouched)
                         |
        [ImageInspect(ref).ID vs container.Image]
       (equal && !force) -----------------------------------> "already_up_to_date"
                         |
   === POINT OF NO RETURN: detach ctx (5m timeout) + WaitGroup.Add(1) ===
                         |
        [ContainerStop old + ContainerRename -> <name>-backup-<unix-nano>]
                         |
        [ContainerCreate new (dedup Mounts/Binds, strip ephemeral fields)] --err--+
                         |                                                        |
        [NetworkConnect secondary networks (skip host/none/container:*)]  --err--+
                         |                                                        |
        [ContainerStart new]                                              --err--+
                         |                                                        |
        [Wait 10s stability window; then if HEALTHCHECK configured,               |
         poll every 1s up to 120s (abort early on exit/OOM/unhealthy;             |
         "starting" at timeout = fail)]                                   --err--+
                /                                                                 |
           (pass)                                                                 |
              |                                                                   v
   [ContainerRemove backup]                          [Stop & remove new if created]
              |                                      [Rename backup -> original name]
              v                                      [Start backup container]
      return "updated"                                 /                    \
                                                   (ok)                  (fail)
                                                     |                      |
                                                     v                      v
                                           return "rolled_back"    return "rollback_failed"
                                                                   (leave backup + log ERROR)
```

Exact preservation and edge-case rules during recreate:

*   **Image digest comparison:** Compare the running container's `container.Image` (local image ID) against `ImageInspect(ref).ID` after pulling and draining/closing the `ImagePull` stream (checking for JSON error events inside the stream). Local-only images that cannot be pulled fail cleanly before stopping the old container.
*   **Anonymous volumes & mounts:** Build `HostConfig.Mounts` from `InspectResponse.Mounts` (preserving existing anonymous volume names/sources, bind mounts, and tmpfs mounts) and clear `HostConfig.Binds` for any destination present in `HostConfig.Mounts` so Docker does not reject `ContainerCreate` with HTTP 400 (`Duplicate mount point`).
*   **Multiple networks & ephemeral fields:** Select the primary network for `ContainerCreate` (skipping `NetworkConnect` when `NetworkMode` is `host`, `none`, or `container:<id>`). Attach remaining networks from `NetworkSettings.Networks` via `NetworkConnect`, copying `Aliases` (stripping auto-generated short-ID aliases) and explicit `IPAMConfig` while clearing dynamically assigned `IPAddress` and `MacAddress`. Clear auto-generated `Config.Hostname` so Docker assigns a fresh one.
*   **Rollback scope:** Any error during `ContainerCreate`, `NetworkConnect`, `ContainerStart`, the 10-second stability window, or the healthcheck wait enters the same rollback branch. If the backup container cannot be restarted, return `rollback_failed`, leave `<name>-backup-<unix-nano>` intact, and log an `ERROR`.

### Data Redaction Scope

`get_container` omits all `Config.Env` values and returns `env_keys` only. Known v1 limitation: `Config.Cmd`, `Config.Entrypoint`, `Config.Labels`, and `Config.Healthcheck.Test` are not returned or scrubbed with regex heuristics; callers relying on `get_container` do not receive those fields, and operators should still treat `docker.sock` access as high-trust.

## Alternatives Considered

### Alternative A: Python Instead of Go

*   **Pros:** Matches the initial preference noted in [discussion #13](https://github.com/rocha-marcosm/projects/discussions/13).
*   **Cons:** Ships an interpreter and standard library inside the final image (~60–100+ MB vs. ~10–15 MB static binary) and adds cross-architecture packaging complexity for `linux/amd64` + `linux/arm64`.
*   **Reason for Rejection:** Go produces a smaller multi-arch image without a runtime interpreter and matches Dozzle's Go Docker SDK usage.

### Alternative B: Asynchronous `update_container` (Job ID + Polling)

*   **Pros:** Avoids HTTP/MCP client timeouts during large image pulls or long healthcheck waits.
*   **Cons:** Requires an extra status-polling tool (breaking the seven-tool scope), adds job state storage, and requires extra agent round-trips.
*   **Reason for Rejection:** Synchronous execution matches Dozzle's update flow. Client disconnects after stopping the old container are handled with a detached post-stop context and shutdown `WaitGroup`.

### Alternative C: Default-Deny Container Allowlist

*   **Pros:** Stronger isolation because agents can act only on opted-in containers.
*   **Cons:** Adds mandatory configuration friction for trusted private-network agents expected to manage host containers directly.
*   **Reason for Rejection:** A configurable deny list defaulting to self-protection matches the trusted LAN threat model without blocking normal container management.

### Alternative D: Stateful Streamable HTTP Sessions

*   **Pros:** Supports server-initiated requests and persistent per-client session state.
*   **Cons:** Adds session tracking, expiration cleanup, and sticky proxy requirements despite having only request-response tools.
*   **Reason for Rejection:** Stateless Streamable HTTP (`Stateless: true`) fits the tool-only interface and simplifies reconnects behind proxies.

### Alternative E: `scratch` Base Image Instead of `gcr.io/distroless/static-debian12`

*   **Pros:** Saves roughly 2 MB by shipping only the compiled binary.
*   **Cons:** Omits CA certificates (needed for TLS `DOCKER_HOST`) and `tzdata`.
*   **Reason for Rejection:** `gcr.io/distroless/static-debian12` has no shell or package manager while retaining CA certs and `tzdata`.

### Alternative F: Existing Tools (Dozzle, Watchtower, Docker Socket Proxy, Raw `docker` CLI)

*   **Pros:** Reuses existing software without building a new server.
*   **Cons:** Dozzle is a human web UI; Watchtower runs on schedules; Docker socket proxies filter by HTTP path/method only and cannot enforce deny lists, omit env values, or run update-with-rollback; the raw `docker` CLI exposes `exec`, privileged mounts, secret inspection, and pruning.
*   **Reason for Rejection:** None provides the seven-tool MCP contract with `Config.Env` omission, deny-list self-protection, conservative remove defaults, and synchronous update-with-rollback.

## Risks & Mitigations

| Risk | Impact | Mitigation |
| :--- | :--- | :--- |
| **`docker.sock` is root-equivalent on the host** | A compromised caller or prompt-injected agent can mutate containers, pull arbitrary images, or (if `ENABLE_EXEC=true`) inspect secrets inside non-denied containers. | Document clearly that this server is for trusted LAN agents only; restrict tool surface to 8 guardrailed tools by default (9 with opt-in `ENABLE_EXEC=true`); refuse `exec_container` on host-escape containers; require `AUTH_TOKEN` on non-loopback binds; support `DENY_LIST`. |
| **`rollback_failed` leaves container down with backup renamed** | Target service stays offline until manual intervention. | Detach post-stop context (`5m` timeout) and drain via `WaitGroup` on `SIGTERM`; leave `<name>-backup-<unix-nano>` intact; return `rollback_failed` with backup name and log `ERROR`. |
| **`docker compose up` reverts updated containers** | Container silently rolls back to the version declared in `compose.yaml`. | Documented as a non-goal in `README.md`; Compose files on disk are never modified. |
| **Registry pull failure or rate limit during `update_container`** | Update cannot proceed. | Pull image *before* stopping the existing container; drain/check JSON stream errors; fail cleanly with old container untouched. |
| **Proxy / client HTTP timeout during long `update_container`** | Client disconnects while update is still running. | Document setting `WriteTimeout: 0` on the server and raising proxy timeouts above expected pull + healthcheck duration; post-stop swap completes via detached context so containers are not left half-swapped. |
| **Self-detection fails (overridden hostname)** | Automatic self-protection is inactive. | Document `SELF_CONTAINER_ID` override and log a `WARN` message at startup whenever self-detection fails. |
| **Unauthenticated non-loopback bind** | Other hosts on the LAN can call `/mcp`. | Support `AUTH_TOKEN` with constant-time comparison; log `WARN` at startup when binding non-loopback without `AUTH_TOKEN`; protect browsers via `http.NewCrossOriginProtection()`. |

## Non-Functional Requirements

*   **Security & Privacy:** Direct `docker.sock` access is root-equivalent on the host. Tool scoping and the deny list are guardrails for trusted private-network agents. Optional bearer token auth uses `crypto/subtle.ConstantTimeCompare`. `http.NewCrossOriginProtection()` blocks cross-site browser requests while allowing non-browser MCP clients that omit `Origin`.
*   **Performance & Latency:** `list_containers`, `get_container`, and `start_container` perform a single Docker Engine API round-trip (no N+1 `ContainerInspect` in `list_containers`). `stop_container` and `restart_container` wait up to the stop timeout (default `10s`). `update_container` duration equals image pull time + stop timeout + `10s` stability window + healthcheck wait (up to `120s`).
*   **Image Footprint & Compatibility:** Multi-stage Docker build producing a static Go 1.27 binary (`CGO_ENABLED=0`) for `linux/amd64` and `linux/arm64` on `gcr.io/distroless/static-debian12` running as `root` (so `/var/run/docker.sock` works without host-specific `--group-add` GID configuration; optional non-root `--group-add` note documented in `README.md`).
*   **Observability:** Structured JSON logs to `stdout` (`log/slog`) covering startup config (never logging `AUTH_TOKEN`), self-detection result, deny-list matches, every tool call (`tool`, `target`, `resolved_id`, `outcome`, `duration_ms`), and update/rollback phase transitions.
*   **Rollout & Rollback:** Released as multi-arch images (`latest`, `sha-<short>`, and semver tags on `v*`) to `ghcr.io/rocha-marcosm/container-lifecycle`. Operators roll back the server by pinning a previous image tag or digest.

--------------------------------------------------------------------------------

## Additional Resources

*   [Originating discussion #13](https://github.com/rocha-marcosm/projects/discussions/13)
*   [Brainstorm concepts brief](../reviews_and_drafts/concepts_brief.md)
*   [Dozzle container actions guide](https://dozzle.dev/guide/actions)
*   [Dozzle repository](https://github.com/amir20/dozzle)
*   [Official Go MCP SDK](https://github.com/modelcontextprotocol/go-sdk)

## Future Improvements

*   **Label-based deny-list rules:** Support matching protected containers via a label (for example, `container-lifecycle.protected=true`) in addition to names and IDs.
*   **Image signing and SBOM:** Publish cosign signatures and SPDX SBOMs alongside multi-arch GHCR images.

--------------------------------------------------------------------------------

## Detailed Implementation Plan

Work is organized into four incremental phases. Each phase leaves the repository compiling and passing its unit tests before moving to the next phase.

### Phase 1: Module Scaffold & Entrypoint Configuration

#### 1. `go.mod` and `go.sum` (Create)

*   **Type / Scope**: Go module definition and lockfile.
*   **Proposed Changes**: Initialize module `github.com/rocha-marcosm/container-lifecycle` targeting **`go 1.27`**. Add exactly two direct dependencies: `github.com/modelcontextprotocol/go-sdk` (latest v1.x) and `github.com/moby/moby/client` (latest stable release). Add no other direct dependencies.

#### 2. `cmd/container-lifecycle/config.go` and `cmd/container-lifecycle/config_test.go` (Create)

*   **Type / Scope**: Environment configuration loader and unit tests.
*   **Proposed Changes**: Load `LISTEN_ADDR` (default `:8080`), `AUTH_TOKEN` (optional; trimmed; reject whitespace-only), `DENY_LIST` (optional comma-separated list, trimmed), `SELF_CONTAINER_ID` (optional, trimmed), and `ALLOWED_ORIGINS` (optional comma-separated origins, trimmed). Implement `LogValue` / `String` redaction so `AUTH_TOKEN` is never logged. Unit tests cover defaults, list parsing, whitespace-only token rejection, and token redaction.

*   **Phase 1 Checkpoint:** `go vet ./... && go test -race ./cmd/...`

### Phase 2: Lifecycle Service, Deny List & Locks

#### 3. `internal/lifecycle/docker.go` (Create)

*   **Type / Scope**: Docker client interface and `github.com/moby/moby/client` adapter.
*   **Proposed Changes**: Define `DockerClient` exposing `ContainerList`, `ContainerInspect`, `ContainerStart`, `ContainerStop`, `ContainerRestart`, `ContainerRemove`, `ContainerRename`, `ContainerCreate`, `ImagePull`, `ImageInspect`, and `NetworkConnect`. Implement the adapter wrapping `github.com/moby/moby/client` initialized via `client.FromEnv` (automatic API version negotiation is enabled by default in `moby/client`; do not call deprecated `WithAPIVersionNegotiation()`).

#### 4. `internal/lifecycle/denylist.go` (Create)

*   **Type / Scope**: Self-detection and deny-list matcher.
*   **Proposed Changes**: Implement `DetectSelfID(ctx, dockerClient, explicitID)` checking `SELF_CONTAINER_ID` first (fails startup if set and `ContainerInspect` fails), then `os.Hostname()` validated via `ContainerInspect`. Return empty string (causing startup `WARN` log) if `os.Hostname()` is not a valid container ID. Implement `Matcher` normalizing names (trim whitespace, strip leading `/`) and matching full 64-char IDs, ID prefixes (≥ 12 chars), and names dynamically at mutation time.

#### 5. `internal/lifecycle/locks.go` (Create)

*   **Type / Scope**: In-flight mutation guard.
*   **Proposed Changes**: Implement `LockSet` using a single `sync.Mutex` guarding `inFlight map[string]struct{}`. Provide `TryLock(keys ...string) (unlock func(), err error)` that atomically acquires all provided keys (returning `ErrContainerBusy` if any key is already locked) and deletes them on `unlock()`.

#### 6. `internal/lifecycle/service.go` (Create)

*   **Type / Scope**: Seven lifecycle operations, `update_container` state machine, and audit logging.
*   **Proposed Changes**:
    *   Emit structured JSON `slog` audit records (`tool`, `target`, `resolved_id`, `outcome`, `duration_ms`) for every call.
    *   `ListContainers(ctx, includeStopped)`: return `{id, name, image, state, status, health, ports, created, denied}` parsing `health` from Docker's `Status` string without calling `ContainerInspect`.
    *   `GetContainer(ctx, target)`: return `{id, name, image, image_id, state, exit_code, health_status, failing_streak, restart_policy, mounts, networks, env_keys, denied}` omitting all `Config.Env` values.
    *   `StartContainer` / `StopContainer` / `RestartContainer`: validate cheap arguments up front (`timeout_seconds`: omitted → `10s`, `0` allowed, negative rejected, emitting an `"error"` audit record without inspecting or locking), resolve canonical 64-char ID and normalized name, check deny list, acquire lock on ID + name, call Docker API, return typed result (`status`: `started`, `stopped`, `restarted`).
    *   `RemoveContainer(ctx, target, force)`: resolve, check deny list, acquire lock. Reject running container when `!force`. When `force=true` on a running container, call `ContainerStop` (`10s` timeout), then `ContainerRemove` with `Force: false` and `RemoveVolumes: false`. Return `{status: "removed", id, name}`.
    *   `UpdateContainer(ctx, target, force)`: resolve, check deny list, acquire lock on ID + name. Pull image, drain and close `ImagePull` body while checking JSON error events. Compare `container.Image` vs. `ImageInspect(ref).ID`; return `already_up_to_date` if equal and `!force`. Otherwise increment `WaitGroup`, detach context with `5m` timeout, stop old container (`10s`), rename to `<name>-backup-<unix-nano>`, create new container (deduplicating `HostConfig.Mounts` and `HostConfig.Binds` by `Destination`, clearing ephemeral `Config.Hostname`), attach secondary networks (skipping `host`/`none`/`container:<id>`, stripping auto-generated short-ID aliases and dynamic `IPAddress`/`MacAddress`), start new container, wait `10s` stability window, and if `HEALTHCHECK` is configured poll every `1s` up to `120s` (aborting immediately on exit/OOM/`unhealthy`; `starting` at timeout fails). On pass, remove backup and return `updated`. On any error during create, network connect, start, stability, or healthcheck, stop/remove new container (if created), rename backup back, start backup, and return `rolled_back` (or `rollback_failed` leaving the backup intact and logging `ERROR`).

#### 7. `internal/lifecycle/service_test.go` (Create)

*   **Type / Scope**: Unit tests using fake `DockerClient`.
*   **Proposed Changes**: Cover `DetectSelfID` (explicit override, hostname match, failure), deny-list matching (leading `/`, short-ID prefix, full ID, recreated container name), `LockSet` atomicity and cleanup, `ListContainers` status health parsing, `GetContainer` omitting `Config.Env` values, `stop_container`/`restart_container` timeout validation (`0`, negative, omitted), `remove_container` refusal and `force=true` stop-then-remove (`RemoveVolumes: false`), and `UpdateContainer` paths: pull failure, matching digest (`already_up_to_date`), matching digest with `force=true`, anonymous volume dedup and multi-network preservation, `Create`/`NetworkConnect`/`Start` failure rollback, stability crash rollback, healthcheck `unhealthy`/`starting`-timeout rollback, and `rollback_failed`.

*   **Phase 2 Checkpoint:** `go vet ./... && go test -race -cover ./internal/lifecycle/...`

### Phase 3: MCP Server, HTTP Layer & Main Binary

#### 8. `internal/server/server.go` (Create)

*   **Type / Scope**: MCP tool registration, Streamable HTTP handler, cross-origin protection, auth middleware, and `/healthz`.
*   **Proposed Changes**: Register exactly the seven typed tools on `mcp.Server` with parameter descriptions and `ToolAnnotations` (`ReadOnlyHint`, `DestructiveHint`). Map lifecycle errors to MCP tool errors (`IsError: true`). Build `mcp.NewStreamableHTTPHandler` with `Stateless: true` (and `WriteTimeout: 0` on `http.Server` so synchronous updates are not cut off). Wrap `/mcp` with Go 1.25's `http.NewCrossOriginProtection()` (adding any `ALLOWED_ORIGINS` via `AddTrustedOrigin`) and optional Bearer token middleware using `crypto/subtle.ConstantTimeCompare` (case-insensitive `Bearer` prefix; `WWW-Authenticate: Bearer` on `401`). Mount `GET /healthz` returning `200 OK` without Docker API calls.

#### 9. `internal/server/server_test.go` (Create)

*   **Type / Scope**: Unit/protocol tests.
*   **Proposed Changes**: Verify `tools/list` returns exactly the seven expected tool names and annotations, missing required arguments fail schema validation, `/healthz` returns unauthenticated `200`, Bearer token accepted/rejected (`401` with `WWW-Authenticate`), requests without `Origin` are allowed, cross-site `Origin` is rejected (`403`), and `ALLOWED_ORIGINS` entries are accepted.

#### 10. `cmd/container-lifecycle/main.go` (Create)

*   **Type / Scope**: Binary entrypoint.
*   **Proposed Changes**: Parse `-healthcheck` flag (normalize wildcard `LISTEN_ADDR` to `http://127.0.0.1:<port>/healthz` with `2s` timeout and exit 0/1). Otherwise load config, initialize JSON `slog` logger to `stdout`, warn if `AUTH_TOKEN` is unset on a non-loopback bind, initialize `github.com/moby/moby/client` via `client.FromEnv`, run `DetectSelfID` (warn if empty), construct lifecycle service and HTTP server (`WriteTimeout: 0`). On `SIGINT`/`SIGTERM`, run `http.Server.Shutdown` and wait on the lifecycle `WaitGroup` up to a `10s` shutdown context (log `WARN` if a detached update is still draining).

*   **Phase 3 Checkpoint:** `go build ./... && go vet ./... && go test -race -cover ./...`

### Phase 4: Container Image, CI/CD & Docs

#### 11. `Dockerfile` and `.dockerignore` (Create)

*   **Type / Scope**: Multi-stage, multi-arch container build.
*   **Proposed Changes**: Builder stage uses `FROM --platform=$BUILDPLATFORM golang:1.27 AS builder`, runs `CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -ldflags="-s -w" -o /container-lifecycle ./cmd/container-lifecycle`. Final stage uses `gcr.io/distroless/static-debian12` (running as `root` for out-of-the-box `/var/run/docker.sock` access), copies `/container-lifecycle`, exposes `8080`, defines `HEALTHCHECK --interval=30s --timeout=5s --start-period=5s --retries=3 CMD ["/container-lifecycle", "-healthcheck"]`, and sets `ENTRYPOINT ["/container-lifecycle"]`. `.dockerignore` excludes `.git`, `docs/`, `concepts_brief.md`, `design_draft.md`, `*_report.md`, and test artifacts.

#### 12. `.github/workflows/ci.yml` (Create)

*   **Type / Scope**: GitHub Actions CI/CD workflow.
*   **Proposed Changes**: Set `permissions: { contents: read, packages: write }`. On pull requests and pushes to `main`, run `go vet ./...` and `go test -race ./...` (explicitly with `CGO_ENABLED=1`), plus a non-pushing multi-arch build check. On pushes to `main` and tags matching `v*`, use `docker/metadata-action` (`latest` on default branch, `sha-<short>`, and semver tags for `v*`) and Buildx to build and push `linux/amd64,linux/arm64` images to `ghcr.io/rocha-marcosm/container-lifecycle`.

#### 13. `README.md` (Modify)

*   **Type / Scope**: Project documentation.
*   **Proposed Changes**: Replace the bootstrap placeholder with `docker run` and `compose.yaml` examples mounting `/var/run/docker.sock`, the six-variable config reference, the seven-tool summary, optional non-root `--group-add` note, `docker.sock` trust-model note, explanation that runtime updates diverge from `compose.yaml` on disk, and local dev/test commands.

*   **Phase 4 Checkpoint:** `docker buildx build --platform linux/amd64,linux/arm64 .`

### Verification Plan

*   **Compilation/Build:** `go build ./...` and `docker buildx build --platform linux/amd64,linux/arm64 .`
*   **Unit Tests:** `CGO_ENABLED=1 go test -race -cover ./...`
*   **Static Analysis:** `go vet ./...`
*   **Image Check:** Inspect image layers with `docker history` / `docker inspect` to confirm the final image adds only the static Go binary on top of `gcr.io/distroless/static-debian12` and declares both `linux/amd64` and `linux/arm64` manifests.
*   **E2E/Integration (Local Agent Run):** Run the built container locally with `/var/run/docker.sock` mounted against disposable test containers (one with an anonymous volume and healthcheck, one running container for `remove_container` refusal, and the server's own container for self-protection). Have an MCP-capable agent call all seven tools and assert: `remove_container` refuses running containers without `force`, self-protection blocks mutating calls against the server container, `get_container` returns `env_keys` with no values, and `update_container` preserves anonymous volumes and rolls back on a failed healthcheck.

--------------------------------------------------------------------------------

*Drafted with EGM*
