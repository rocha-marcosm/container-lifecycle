# Dozzle Integration — Option 1: Side-by-Side Compose Stack (Direct MCP)

*   **Author:** mmurilo
*   **Status:** Proposed
*   **Date:** 2026-12-26

--------------------------------------------------------------------------------

## Overview

This design specifies **Option 1** for [GitHub issue #37](https://github.com/rocha-marcosm/container-lifecycle/issues/37): a hardened, co-located Docker Compose deployment example pairing `container-lifecycle` and [Dozzle](https://github.com/amir20/dozzle) side by side on the same Docker host, with **zero Go code changes, zero new environment variables, and zero upstream service dependencies** inside `container-lifecycle`.

Both services run in one Compose stack with non-colliding loopback ports, independent bearer tokens, and independent failure domains. Trusted LAN agents connect to both native MCP endpoints (`container-lifecycle` at `/mcp` and Dozzle at `/api/mcp`).

## The Problem

Operators who deploy `container-lifecycle` alongside Dozzle on a Docker host for agent-driven troubleshooting hit practical configuration footguns today:

*   **Default port collision:** Both `container-lifecycle` ([examples/compose-example.yaml](../../examples/compose-example.yaml)) and Dozzle listen on port `8080` by default.
*   **Non-obvious Dozzle MCP prerequisites:** Dozzle's MCP endpoint is disabled by default (`DOZZLE_ENABLE_MCP=true`), lives at `/api/mcp` rather than `/mcp`, and requires a static `DOZZLE_MCP_TOKEN` (at least 32 characters) for headless clients that cannot complete browser OAuth flows.
*   **Missing self-dependency protection:** Unless `dozzle` is explicitly added to `container-lifecycle`'s `DENY_LIST`, an agent can accidentally stop, restart, or remove its own log backend during troubleshooting.
*   **Missing reference stack:** The repository currently ships only a standalone `container-lifecycle` Compose example ([examples/compose-example.yaml](../../examples/compose-example.yaml)) and no documented client setup pairing it with Dozzle.

Consolidating both servers by embedding a Dozzle MCP proxy inside `container-lifecycle` was evaluated and rejected during brainstorming: deduplicating `list_containers` and `list_hosts` saves only ~170 tokens while introducing upstream MCP session coupling, mid-update OOM risk from log buffering, least-privilege token collapse, and a design that breaks as soon as remote hosts are attached to a centralized Dozzle instance.

## Goals

*   Require **zero Go code changes**, zero new environment variables, and zero new runtime dependencies in `container-lifecycle`.
*   Provide a copy-pasteable, hardened co-located Compose example (`examples/compose-dozzle-example.yaml`) running `container-lifecycle` and `dozzle` together with non-colliding loopback ports (`127.0.0.1:8080:8080` for `container-lifecycle` and `127.0.0.1:8081:8080` for Dozzle).
*   Configure Dozzle's native headless MCP interface (`DOZZLE_ENABLE_MCP=true`, `DOZZLE_MCP_TOKEN` ≥32 characters) and protect Dozzle from accidental mutation by defaulting `DENY_LIST` to include `dozzle`.
*   Preserve strict least-privilege auth separation so read-only monitoring or debugging agents can hold `DOZZLE_MCP_TOKEN` without ever receiving `container-lifecycle`'s root-equivalent `AUTH_TOKEN`.
*   Preserve full Dozzle capability parity (`list_hosts`, `list_containers` filters `state` and `include_labels`, processed logs, search, and 5-minute rolling stats) and zero-migration compatibility when remote hosts are later attached to centralized Dozzle.
*   Document `.env` generation, MCP client configuration (two-server JSON block), and security trade-offs clearly in [README.md](../../README.md).

## Non-Goals

*   Exposing a single unified `/mcp` URL or single bearer token across both servers (addressed separately in Option 3).
*   Hiding Dozzle's duplicate `list_containers` or `list_hosts` tools on the server side.
*   Keeping Dozzle's MCP port unexposed on loopback (requires an L7 reverse proxy or Option 3's external MCP gateway).
*   Modifying `container-lifecycle`'s Go code, tool schemas, `DENY_LIST` semantics, or documented "Logs/stats" Non-Goal in [README.md](../../README.md) and [docs/designs/container-lifecycle.md](./container-lifecycle.md).

## Open Questions

*   **Question 1 (Dozzle Container Hardening Compatibility):** Verify against the target pinned `amir20/dozzle` image tag whether `read_only: true`, `cap_drop: [ALL]`, `security_opt: [no-new-privileges:true]`, non-root `user`/`group_add: [${DOCKER_GID}]`, and `:ro` on `/var/run/docker.sock` work without breaking Dozzle's startup, `/api/mcp`, or Web UI, or whether Dozzle requires `tmpfs` or root/default user execution.

## Critical User Journeys (CUJs)

### CUJ 1: Deploy a Co-Located Stack Without Port or Auth Conflicts

*   **Given**: A Docker host with `/var/run/docker.sock` and a `.env` file containing `DOCKER_GID`, `AUTH_TOKEN` (32+ bytes hex), and `DOZZLE_MCP_TOKEN` (32+ bytes hex).
*   **When**: The operator copies `examples/compose-dozzle-example.yaml` to `compose.yaml` and runs `docker compose up -d`.
*   **Then**: Both `container-lifecycle` (`127.0.0.1:8080`) and `dozzle` (`127.0.0.1:8081`) start cleanly without port collisions, `container-lifecycle`'s `/healthz` returns `200 OK`, `/mcp` enforces `AUTH_TOKEN`, and Dozzle's `/api/mcp` enforces `DOZZLE_MCP_TOKEN`.

### CUJ 2: End-to-End Agent Troubleshooting With Dozzle Protected

*   **Given**: A trusted LAN agent is configured with both `container-lifecycle` and `dozzle` MCP endpoints against the co-located stack, and `DENY_LIST` includes `dozzle`.
*   **When**: The agent inspects logs and stats of an unhealthy app container via Dozzle (`get_container_logs`, `search_container_logs`, `get_container_stats`), restarts or updates that app via `container-lifecycle` (`restart_container` / `update_container`), and mistakenly attempts `stop_container` on `dozzle`.
*   **Then**: The app container is diagnosed and recovered across both servers, while the mutating call against `dozzle` is refused with `IsError: true` by `container-lifecycle`'s deny list, leaving Dozzle running untouched.

### CUJ 3: Least-Privilege Read-Only Agent and Future Multi-Host Expansion

*   **Given**: The operator adds a read-only triage agent and later attaches a second Docker host to Dozzle as a remote Dozzle agent.
*   **When**: The read-only agent is configured with only Dozzle's `/api/mcp` URL and `DOZZLE_MCP_TOKEN`, and queries `list_hosts` and remote container logs.
*   **Then**: The read-only agent has full multi-host log and stats visibility with zero access to `container-lifecycle`'s mutating `docker.sock` tools, and `container-lifecycle` requires zero configuration or code changes.

## Technical Plan (Architecture)

### High-Level Architecture

Option 1 keeps `container-lifecycle` and Dozzle completely decoupled at runtime and composes them only in a shared Docker Compose file and `.env` template. Neither container calls the other over HTTP; both read `/var/run/docker.sock` independently on the host and expose separate loopback-bound HTTP endpoints with separate bearer tokens.

```text
+-------------------------------------------------------------------+
| Trusted LAN Coding Agent (or Separate Read-Only Triage Agent)     |
+---------------------+-----------------------------+---------------+
                      |                             |
                      | POST /mcp                   | POST /api/mcp
                      | Bearer: $AUTH_TOKEN         | Bearer: $DOZZLE_MCP_TOKEN
                      | (127.0.0.1:8080)            | (127.0.0.1:8081)
                      v                             v
+-------------------------------------+  +------------------------------------+
| container-lifecycle                 |  | dozzle (amir20/dozzle)             |
|  - Image: ghcr.io/...:latest        |  |  - DOZZLE_ENABLE_MCP=true          |
|  - USER 1001:1001, group_add        |  |  - DOZZLE_MCP_TOKEN (>=32 chars)   |
|  - read_only, cap_drop: [ALL]       |  |  - Web UI at http://127.0.0.1:8081 |
|  - DENY_LIST: "dozzle,..."          |  |  - Read-only MCP tools (5):        |
|  - Tools: 8 default (9 w/ exec)     |  |    list_hosts, list_containers,    |
|  - GET /healthz (process-only)      |  |    get_container_logs,             |
|                                     |  |    search_container_logs,          |
|                                     |  |    get_container_stats             |
+------------------+------------------+  +-----------------+------------------+
                   |                                       |
                   | /var/run/docker.sock:ro               | /var/run/docker.sock:ro
                   +-------------------+-------------------+
                                       v
                        +-----------------------------+
                        | Host Docker Engine Daemon   |
                        +-----------------------------+
```

### Component Boundaries & Configuration Contract

1. **`container-lifecycle` service (unchanged image & binary):**
   * Keeps the exact hardened configuration already established in [examples/compose-example.yaml](../../examples/compose-example.yaml): `USER 1001:1001` (image default), `group_add: ["${DOCKER_GID:?...}"]`, `read_only: true`, `cap_drop: [ALL]`, `security_opt: [no-new-privileges:true]`, `/var/run/docker.sock:/var/run/docker.sock:ro`, and `ports: ["127.0.0.1:8080:8080"]`.
   * Sets `DENY_LIST: "dozzle"` as the default baseline (with an inline comment instructing operators to append databases, reverse proxies, and VPN containers). Because `container-lifecycle` evaluates `DENY_LIST` dynamically on every mutating call by resolved container name or ID, recreating or updating Dozzle keeps it protected as long as its container/service name matches.
   * No Go code, env vars, or `/healthz` behavior changes.

2. **`dozzle` service (`amir20/dozzle`):**
   * Binds `127.0.0.1:8081:8080` on the host so it never collides with `container-lifecycle`'s `127.0.0.1:8080:8080` binding while exposing both the Dozzle Web UI (`http://127.0.0.1:8081/`) and MCP endpoint (`http://127.0.0.1:8081/api/mcp`) on loopback only.
   * Sets `DOZZLE_ENABLE_MCP: "true"` and `DOZZLE_MCP_TOKEN: "${DOZZLE_MCP_TOKEN:?...}"` (enforcing ≥32 characters via operator generation instructions using `openssl rand -hex 32`, which produces 64 hex characters).
   * Mounts `/var/run/docker.sock:/var/run/docker.sock:ro` and sets `container_name: dozzle` (or documents matching the Compose container name in `DENY_LIST`, since Docker Compose defaults container names to `<project>-dozzle-1` unless `container_name` is set — setting `container_name: dozzle` ensures `DENY_LIST: "dozzle"` matches deterministically without requiring the operator to guess the Compose project prefix).
   * Applies container hardening flags (`read_only`, `cap_drop`, `security_opt`, `group_add`) only after verifying compatibility against the pinned `amir20/dozzle` image (see Open Question 1).

3. **Shared `.env` contract:**
   * `DOCKER_GID`: Host Docker socket GID from `stat -c '%g' /var/run/docker.sock`.
   * `AUTH_TOKEN`: Independent 64-char hex bearer token for `container-lifecycle` (`/mcp`).
   * `DOZZLE_MCP_TOKEN`: Independent 64-char hex bearer token for Dozzle (`/api/mcp`).
   * Using `${VAR:?...}` interpolation in the Compose file ensures missing secrets fail fast before containers start.

4. **MCP client configuration contract:**
   * Clients register two Streamable HTTP entries: `container-lifecycle` (`http://127.0.0.1:8080/mcp`, `Authorization: Bearer <AUTH_TOKEN>`) and `dozzle` (`http://127.0.0.1:8081/api/mcp`, `Authorization: Bearer <DOZZLE_MCP_TOKEN>`).
   * Read-only agents receive only the `dozzle` entry; mutating agents receive both.

### Failure Domains, Security & Multi-Host Evolution

* **Independent failure domains:** Stopping, crashing, or upgrading `dozzle` has zero effect on `container-lifecycle`'s availability, memory footprint, or in-flight `update_container` rollbacks, and vice versa.
* **No cross-container credential sharing:** `container-lifecycle` never holds `DOZZLE_MCP_TOKEN`, and Dozzle never holds `AUTH_TOKEN`.
* **Container name matching trap (`DENY_LIST`):** In `container-lifecycle`, `DENY_LIST` matches exact normalized container names (stripped of leading `/`) or ≥12-character container ID prefixes ([internal/lifecycle/denylist.go](../../internal/lifecycle/denylist.go)). Setting `container_name: dozzle` in the Compose example guarantees that `DENY_LIST: "dozzle"` works out of the box regardless of the directory/project name where the operator runs `docker compose up -d`.
* **Multi-host forward compatibility:** Adding remote hosts via `DOZZLE_REMOTE_AGENT` (or Dozzle agent containers on other hosts) works immediately through Dozzle's native `list_hosts` and `host` parameters without changing `container-lifecycle` or client configuration.

## Alternatives Considered

### Alternative A: In-Process Opt-In Same-Host Dozzle MCP Proxy Inside `container-lifecycle`

*   **Pros**: Removes one ~5-line MCP client entry, keeps Dozzle's MCP port internal to the Compose network, and saves ~170 tokens of duplicate `list_containers` and `list_hosts` schemas.
*   **Cons**: Adds an upstream MCP client, stateful session-reconnect logic, and static schema drift to a stateless (`Stateless: true`) 3-package server; collapses read-only observability behind `container-lifecycle`'s root-equivalent `AUTH_TOKEN`; risks OOM-killing `container-lifecycle` mid-`update_container` when buffering unbounded log dumps under `WriteTimeout: 0`; and becomes unusable for remote hosts the day a second host joins centralized Dozzle.
*   **Reason for Rejection**: Rejected by author (in favor of the Ideal Final Result): negative return on investment relative to permanent upstream coupling, least-privilege token collapse, mid-update OOM risk, and dead-end conflict with future multi-host Dozzle expansion.

### Alternative B: Re-Implement Dozzle's Logs and Stats Natively Inside `container-lifecycle`

*   **Pros**: Removes runtime dependency on Dozzle's MCP endpoint while exposing logs and stats from one binary.
*   **Cons**: Reverses `container-lifecycle`'s documented "Logs/stats" Non-Goal and requires duplicating Dozzle's log-level detection, JSON parsing, multi-line grouping, log search, and ~5-minute rolling CPU/memory stats ring buffer (adding stateful background goroutines) while Dozzle already runs in the same Compose stack for its Web UI.
*   **Reason for Rejection**: Rejected by author: duplicates Dozzle's core functionality and maintenance burden while Dozzle is already deployed alongside `container-lifecycle`.

### Alternative C: Multi-Host Dozzle Support Through an In-Process `container-lifecycle` Proxy

*   **Pros**: Avoids breaking when remote hosts are attached to a centralized Dozzle instance.
*   **Cons**: `container-lifecycle` only accesses local `/var/run/docker.sock`. Exposing remote-host containers inside a single-host lifecycle MCP server creates split-brain discovery and container name collisions when agents invoke mutating lifecycle actions.
*   **Reason for Rejection**: Rejected by author: incompatible with `container-lifecycle`'s single-host `docker.sock` scope.

### Alternative D: Apply `DENY_LIST` or Secret/Token Content Redaction to Dozzle Read-Only Tools

*   **Pros**: Attempts to restrict log exposure for critical containers or scrub accidental credential leaks from log lines.
*   **Cons**: Blocking `DENY_LIST` containers from read-only logs removes troubleshooting visibility into protected databases and reverse proxies; regex/entropy log redaction misses custom secret formats (false confidence) while mangling 64-char Docker digests, commit SHAs, and IDs needed for debugging.
*   **Reason for Rejection**: Rejected by author: `DENY_LIST` adds little value on read-only tools (matching `get_container`), and log content redaction introduces more risk and breakage than benefit.

### Alternative E: Fail Fast at Startup When Dozzle Is Unreachable

*   **Pros**: Surfaces misconfigured Dozzle URLs or tokens immediately at container boot.
*   **Cons**: Creates Compose boot-order races and prevents `container-lifecycle` from starting when Dozzle is down or restarting—when lifecycle recovery tools are needed most.
*   **Reason for Rejection**: Rejected by author: Compose startup races and coupled availability undermine operational reliability (avoided altogether in Option 1 because neither container depends on the other).

### Alternative F: L7 Reverse Proxy Stack (Single Host Port, Two Paths)

*   **Pros**: Keeps Dozzle's MCP port off host bindings while routing `/lifecycle/mcp` and `/dozzle/mcp` under one host port/TLS listener and preserving per-path auth separation.
*   **Cons**: Adds a third container and reverse-proxy configuration while clients still configure two MCP paths and see duplicate `list_containers`.
*   **Reason for Rejection**: Not selected by author: adds a third container without solving single-endpoint tool deduplication. (Operators who want a single unified `/mcp` endpoint with deduplication can implement the companion Option 3 design instead.)

--------------------------------------------------------------------------------

## Non-Functional Requirements

*   **Security & Privacy**: Both containers mount `/var/run/docker.sock:ro` (which remains root-equivalent on the host—this stack is for trusted private/LAN agents, not a multi-tenant security boundary). Separate 64-character hex tokens (`AUTH_TOKEN` and `DOZZLE_MCP_TOKEN`) maintain least-privilege isolation between mutating lifecycle actions and read-only log/stats access. Note that Dozzle logs are unredacted and may contain application secrets printed to stdout/stderr. Both ports bind strictly to `127.0.0.1`.
*   **Performance, Latency & Token Overhead**: Zero additional network hops or memory amplification. Keeping both MCP endpoints exposes two `list_containers` schemas plus `list_hosts`, adding ~170 tokens of tool definitions (<0.1% of a 200k context window; ~0 tokens in clients with deferred tool loading).
*   **Rollout & Rollback**: Purely additive documentation and Compose example (`examples/compose-dozzle-example.yaml`). Existing `container-lifecycle` deployments and [examples/compose-example.yaml](../../examples/compose-example.yaml) are untouched. Rollback consists of stopping the Dozzle service or removing its entry from the MCP client config.

### Additional Resources

*   [README.md](../../README.md)
*   [docs/designs/container-lifecycle.md](./container-lifecycle.md)
*   [examples/compose-example.yaml](../../examples/compose-example.yaml)
*   [GitHub Issue #37](https://github.com/rocha-marcosm/container-lifecycle/issues/37)
*   [Dozzle MCP Documentation](https://dozzle.dev/guide/mcp)

### Future Improvements

*   **Optional L7 reverse proxy overlay**: Document a minimal Caddy/Traefik snippet if operators later want TLS or remote LAN access without exposing raw container ports.

--------------------------------------------------------------------------------

## Detailed Implementation Plan

Option 1 requires **zero Go source code, `go.mod`, `Dockerfile`, or CI workflow modifications**. All changes are confined to Compose examples and documentation.

### Target Files to Create/Modify

#### 1. `examples/compose-dozzle-example.yaml` (Create)

*   **Type / Scope**: Co-located Docker Compose deployment example
*   **Proposed Changes**:
    *   Define two services: `container-lifecycle` and `dozzle`.
    *   Configure `container-lifecycle` mirroring [examples/compose-example.yaml](../../examples/compose-example.yaml) (`ghcr.io/rocha-marcosm/container-lifecycle:latest`, `group_add: ["${DOCKER_GID:?...}"]`, `read_only: true`, `cap_drop: [ALL]`, `security_opt: [no-new-privileges:true]`, `/var/run/docker.sock:/var/run/docker.sock:ro`, `ports: ["127.0.0.1:8080:8080"]`, `AUTH_TOKEN: "${AUTH_TOKEN:?...}"`), and set `DENY_LIST: "dozzle"` with an inline comment noting to append other critical containers (databases, reverse proxies, VPNs).
    *   Configure `dozzle` using a pinned official `amir20/dozzle` tag (or `:latest` matching repo example convention), explicit `container_name: dozzle` (so `DENY_LIST: "dozzle"` matches regardless of Compose project prefix), `ports: ["127.0.0.1:8081:8080"]`, `/var/run/docker.sock:/var/run/docker.sock:ro`, `DOZZLE_ENABLE_MCP: "true"`, `DOZZLE_MCP_TOKEN: "${DOZZLE_MCP_TOKEN:?...}"`, and `restart: unless-stopped`. Apply `read_only`, `cap_drop`, `security_opt`, and `group_add` only after verifying compatibility during implementation (Open Question 1).
    *   Include top-of-file header comments explaining required `.env` variables (`DOCKER_GID`, `AUTH_TOKEN`, `DOZZLE_MCP_TOKEN`) and the 32-character minimum for `DOZZLE_MCP_TOKEN`.

#### 2. `README.md` (Modify)

*   **Type / Scope**: Operator documentation
*   **Proposed Changes**:
    *   Add a short subsection under Hardened deployment (or a sibling section "Using alongside Dozzle") linking to `examples/compose-dozzle-example.yaml`.
    *   Document the `.env` generation commands (`stat -c '%g' /var/run/docker.sock` and two separate `openssl rand -hex 32` tokens), the non-colliding loopback ports (`8080` and `8081`), the two-entry MCP client JSON configuration schema (`container-lifecycle` at `/mcp` and `dozzle` at `/api/mcp`), and the least-privilege note explaining how to give read-only agents Dozzle access without `AUTH_TOKEN`.
    *   Keep the existing **Non-goals** ("Logs/stats/file tools") and **Configuration** ("7 total") sections untouched and consistent.

#### 3. `examples/compose-example.yaml` (Modify — Optional Cross-Reference)

*   **Type / Scope**: Existing standalone Compose example
*   **Proposed Changes**:
    *   Add a single comment line referencing `examples/compose-dozzle-example.yaml` for operators deploying `container-lifecycle` alongside Dozzle. Do not alter any runtime fields of the standalone example.

### Verification Plan

Because Option 1 changes only Compose examples and documentation (no Go code, `go.mod`, `Dockerfile`, or CI changes):

*   **Compose Schema Validation**: Run `docker compose --env-file <temp.env> -f examples/compose-dozzle-example.yaml config` with dummy `.env` values and verify zero syntax or interpolation errors; also verify missing `DOCKER_GID`, `AUTH_TOKEN`, or `DOZZLE_MCP_TOKEN` fails fast before container start.
*   **Dozzle Hardening Check (Resolves Open Question 1)**: Start the stack locally against a real `amir20/dozzle` image and test whether `read_only: true`, `cap_drop: [ALL]`, `security_opt: [no-new-privileges:true]`, and `group_add` allow Dozzle's Web UI (`GET http://127.0.0.1:8081/`) and MCP endpoint (`POST http://127.0.0.1:8081/api/mcp`) to function cleanly; adjust `dozzle` hardening keys in `examples/compose-dozzle-example.yaml` if Dozzle requires default user or `tmpfs`.
*   **Live Smoke Test (Both Endpoints)**:
    *   Verify `GET http://127.0.0.1:8080/healthz` returns HTTP `200` with body `ok`.
    *   Verify unauthenticated `POST http://127.0.0.1:8080/mcp` and `POST http://127.0.0.1:8081/api/mcp` both reject requests (`401`).
    *   Verify authenticated `initialize` + `tools/list` succeeds on both endpoints (8 default tools on `container-lifecycle`; 5 tools on `dozzle`).
    *   Verify `stop_container(container="dozzle")` against `container-lifecycle` returns `IsError: true` (blocked by `DENY_LIST: "dozzle"`) and leaves Dozzle running.
    *   Verify stopping `dozzle` manually does not affect `container-lifecycle`'s `/healthz` or `list_containers`.
*   **Diff & Secret Hygiene Check**: Re-read the final `git diff` to confirm zero hardcoded tokens or secrets (ensuring CI `gitleaks` passes cleanly) and that no Go source files were modified.

--------------------------------------------------------------------------------

*Drafted with EGM*
