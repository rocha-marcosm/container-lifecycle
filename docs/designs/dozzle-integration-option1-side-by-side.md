# Dozzle Integration — Option 1: Side-by-Side Compose Stack (Direct MCP)

*   **Author:** mmurilo
*   **Status:** Proposed — Live Checks Passed (2026-12-29)
*   **Date:** 2026-12-26

--------------------------------------------------------------------------------

## Overview

This design specifies **Option 1** for [GitHub issue #37](https://github.com/rocha-marcosm/container-lifecycle/issues/37) (the first of three deployment topologies evaluated: Option 1 side-by-side direct MCP, Option 2 L7 reverse proxy, and [Option 3 external MCP gateway](./dozzle-integration-option3-mcp-gateway.md)). It adds a co-located Docker Compose deployment example pairing `container-lifecycle` and [Dozzle](https://github.com/amir20/dozzle) on the same Docker host with **no Go code changes, no new environment variables, and no upstream service dependencies** inside `container-lifecycle`.

`container-lifecycle` retains its hardened non-root settings (`USER 1001:1001`, `read_only: true`, `cap_drop: [ALL]`, `no-new-privileges:true`), while `dozzle` runs with dropped capabilities, `no-new-privileges:true`, and loopback port binding. Both services remain decoupled at runtime on non-colliding loopback ports (`127.0.0.1:8080` and `127.0.0.1:8081`). Out of the box, these loopback bindings serve local agents running on the Docker host (remote LAN agents connect over an SSH tunnel or an operator-managed TLS reverse proxy).

## The Problem

Operators who run `container-lifecycle` alongside Dozzle on a Docker host for agent-driven troubleshooting hit four practical configuration traps today:

*   **Default port collision:** Both `container-lifecycle` ([examples/compose-example.yaml](../../examples/compose-example.yaml)) and Dozzle listen on port `8080` by default.
*   **Non-obvious Dozzle MCP setup and auth behavior:** Dozzle's MCP endpoint is disabled by default (`DOZZLE_ENABLE_MCP=true`) and lives at `/api/mcp` rather than `/mcp`. In addition, Dozzle's `DOZZLE_MCP_TOKEN` only takes effect when `DOZZLE_AUTH_PROVIDER` is set to `simple` or `oidc`; under the default `DOZZLE_AUTH_PROVIDER=none`, Dozzle ignores `DOZZLE_MCP_TOKEN` and serves both the Web UI and `/api/mcp` without authentication.
*   **Missing self-dependency protection:** Unless `dozzle` is listed in `container-lifecycle`'s `DENY_LIST`, an agent can accidentally stop, restart, or remove its own log backend during troubleshooting.
*   **Missing reference stack:** The repository currently ships only a standalone `container-lifecycle` Compose example ([examples/compose-example.yaml](../../examples/compose-example.yaml)) and no documented client setup pairing it with Dozzle.

Embedding a Dozzle proxy inside `container-lifecycle` was evaluated and ruled out in favor of stack-level composition (see [Alternatives Considered](#alternatives-considered)).

## Goals

*   Require no Go code changes, no new environment variables, and no new runtime dependencies in `container-lifecycle`.
*   Provide a ready-to-use, co-located Compose example (`examples/compose-dozzle-example.yaml`) pairing hardened `container-lifecycle` (`127.0.0.1:8080:8080`) with `amir20/dozzle:v11.6.7` (`127.0.0.1:8081:8080`), keeping both endpoints bound to loopback.
*   Enable Dozzle's native MCP endpoint (`DOZZLE_ENABLE_MCP=true`) and protect Dozzle from accidental agent mutation by setting `container_name: dozzle` and `DENY_LIST: "dozzle"`.
*   Keep `container-lifecycle`'s `AUTH_TOKEN` isolated from Dozzle so read-only troubleshooting agents can query Dozzle on loopback (or with optional `DOZZLE_AUTH_PROVIDER=simple` + `DOZZLE_MCP_TOKEN`) without ever receiving `container-lifecycle`'s root-equivalent `AUTH_TOKEN`.
*   Expose Dozzle's native MCP tools unchanged (`list_hosts`, `list_containers` with `state` and `include_labels`, `get_container_logs`, `search_container_logs`, and `get_container_stats`) so attaching remote hosts to centralized Dozzle later requires no changes to `container-lifecycle`.
*   Document `.env` generation, loopback vs. authenticated Dozzle trade-offs, and a two-server MCP client JSON example in [README.md](../../README.md).

## Non-Goals

*   Exposing a single `/mcp` URL or single bearer token across both servers (addressed in [Option 3 — External MCP Gateway](./dozzle-integration-option3-mcp-gateway.md)).
*   Hiding Dozzle's duplicate `list_containers` or `list_hosts` tools on the server side.
*   Keeping Dozzle's port unexposed on loopback or terminating TLS for remote LAN clients (requires an operator-managed reverse proxy or [Option 3](./dozzle-integration-option3-mcp-gateway.md)).
*   Configuring Dozzle Web UI identity providers (`users.yml`, OIDC, or forward-proxy auth) in the baseline loopback Compose example.
*   Modifying `container-lifecycle`'s Go code, tool schemas, `DENY_LIST` semantics, or documented "Logs/stats" Non-Goal in [README.md](../../README.md) and [docs/designs/container-lifecycle.md](./container-lifecycle.md).

## Critical User Journeys (CUJs)

### CUJ 1: Deploy a Co-Located Stack Without Port or Auth Conflicts

*   **Given:** A Docker host with `/var/run/docker.sock` and a `.env` file containing `DOCKER_GID` (from `stat -c '%g' /var/run/docker.sock`) and `AUTH_TOKEN` (generated with `openssl rand -hex 32`).
*   **When:** The operator copies `examples/compose-dozzle-example.yaml` to `compose.yaml` and runs `docker compose up -d`.
*   **Then:** Both `container-lifecycle` (`127.0.0.1:8080`) and `dozzle` (`127.0.0.1:8081`) start without port collisions, `container-lifecycle`'s `GET /healthz` returns HTTP `200` (`ok`), unauthenticated `POST /mcp` returns HTTP `401`, and Dozzle's `POST /api/mcp` responds to authenticated-free loopback MCP `initialize` and `tools/list` calls.

### CUJ 2: End-to-End Agent Troubleshooting With Dozzle Protected

*   **Given:** A local agent on the Docker host (or a remote LAN agent connected via SSH tunnel / TLS reverse proxy) is configured with both `container-lifecycle` and `dozzle` MCP endpoints, and `DENY_LIST` includes `dozzle`.
*   **When:** The agent calls `list_containers` on `container-lifecycle` (confirming `denied: true` on `dozzle`), inspects logs and stats of an unhealthy app container via Dozzle (`get_container_logs`, `search_container_logs`, `get_container_stats`), restarts or updates that app via `container-lifecycle` (`restart_container` / `update_container`), and mistakenly attempts `stop_container` on `dozzle`.
*   **Then:** The app container is diagnosed and recovered across both servers, while the mutating call against `dozzle` is refused with `IsError: true` by `container-lifecycle`'s deny list, leaving Dozzle running.

### CUJ 3: Read-Only Agent Isolation and Multi-Host Dozzle Read Access

*   **Given:** The operator configures a read-only triage agent and later attaches a second Docker host to Dozzle via Dozzle's remote agent (`DOZZLE_REMOTE_AGENT`, see [Dozzle Agent documentation](https://dozzle.dev/guide/agent)).
*   **When:** The read-only agent is configured with only Dozzle's `/api/mcp` endpoint and queries `list_hosts` and remote container logs.
*   **Then:** The read-only agent has multi-host log and stats visibility with no access to `container-lifecycle`'s mutating `docker.sock` tools, and `container-lifecycle` requires no configuration or code changes.

## Technical Plan (Architecture)

### High-Level Architecture

Option 1 keeps `container-lifecycle` and Dozzle decoupled at runtime and composes them only in a shared Docker Compose file and `.env` template. Neither container calls the other over HTTP; both connect independently to `/var/run/docker.sock:ro` on the host and expose separate loopback-bound HTTP ports.

```text
+-------------------------------------------------------------------+
| Local Agent on Docker Host                                        |
| (or Remote LAN Agent via SSH Tunnel / External TLS Reverse Proxy) |
+---------------------+-----------------------------+---------------+
                      |                             |
                      | POST /mcp                   | POST /api/mcp
                      | Bearer: $AUTH_TOKEN         | (Loopback; optional Bearer
                      | (127.0.0.1:8080)            |  with DOZZLE_AUTH_PROVIDER)
                      |                             | (127.0.0.1:8081)
                      v                             v
+-------------------------------------+  +------------------------------------+
| container-lifecycle (unchanged)     |  | dozzle (amir20/dozzle:v11.6.7)     |
|  - Hardened Compose settings        |  |  - container_name: dozzle          |
|  - DENY_LIST: "dozzle" (+ infra)    |  |  - DOZZLE_ENABLE_MCP=true          |
|  - Self-protected automatically     |  |  - cap_drop: [ALL], no-new-privs   |
|  - 8 tools default (9 w/            |  |  - Web UI + /api/mcp on 8081       |
|    ENABLE_EXEC=true)                |  |  - 5 read-only MCP tools           |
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

1.  **`container-lifecycle` service (unchanged image & binary):**
    *   Mirrors all fields of [examples/compose-example.yaml](../../examples/compose-example.yaml) verbatim (non-root `USER 1001:1001`, `group_add: ["${DOCKER_GID:?...}"]`, `read_only: true`, `cap_drop: [ALL]`, `security_opt: [no-new-privileges:true]`, `/var/run/docker.sock:/var/run/docker.sock:ro`, `ports: ["127.0.0.1:8080:8080"]`, `AUTH_TOKEN: "${AUTH_TOKEN:?...}"`, `restart: unless-stopped`).
    *   Sets `DENY_LIST: "dozzle"` as the default baseline (with an inline comment instructing operators to append databases, reverse proxies, and VPN containers). Because `container-lifecycle` evaluates `DENY_LIST` dynamically on every mutating call against normalized **container names** (stripped of leading `/`) or ≥12-character hex IDs ([internal/lifecycle/denylist.go](../../internal/lifecycle/denylist.go)), recreating Dozzle keeps it protected as long as its container name stays `dozzle`. `container-lifecycle`'s own container is already self-protected automatically.
    *   No Go code, environment variables, or `/healthz` behavior changes.

2.  **`dozzle` service (`amir20/dozzle:v11.6.7`):**
    *   Pins `amir20/dozzle:v11.6.7` (following Dozzle's recommendation to avoid `:latest` in production; operators bump this tag intentionally on upgrades).
    *   Sets `container_name: dozzle` so `DENY_LIST: "dozzle"` matches regardless of the Compose project directory name (without `container_name`, Docker Compose names the container `<project>-dozzle-1`).
    *   Binds `127.0.0.1:8081:8080` to avoid colliding with `container-lifecycle` on `8080` while exposing both Dozzle's Web UI (`http://127.0.0.1:8081/`) and MCP endpoint (`http://127.0.0.1:8081/api/mcp`) on loopback only.
    *   Sets `DOZZLE_ENABLE_MCP: "true"`, `cap_drop: [ALL]`, `security_opt: [no-new-privileges:true]`, `/var/run/docker.sock:/var/run/docker.sock:ro`, and `restart: unless-stopped`. Because `amir20/dozzle` is built `FROM scratch` without a `USER` directive (running as UID `0`) and ships `/data` and `/tmp` inside the image, the example omits `user:`, `group_add:`, `read_only: true`, and `/data` volume persistence.
    *   **Authentication behavior (`DOZZLE_AUTH_PROVIDER` vs. `DOZZLE_MCP_TOKEN`):** With `DOZZLE_AUTH_PROVIDER` unset (`none`, Dozzle's default), Dozzle serves both the Web UI and `/api/mcp` without authentication and explicitly ignores `DOZZLE_MCP_TOKEN` with a warning (`Ignoring --mcp-token: it only applies with --auth-provider simple or oidc`). Dozzle `v11.6.7` `/api/mcp` is stateless Streamable HTTP (`Mcp-Session-Id: null`). Loopback binding (`127.0.0.1:8081`) is therefore the access boundary in the baseline example. Operators who enable `DOZZLE_AUTH_PROVIDER=simple` (with `users.yml`) or `oidc` can add `DOZZLE_MCP_TOKEN` (validated by Dozzle to be ≥32 characters with no whitespace, e.g., `openssl rand -hex 32`) for headless Bearer auth on `/api/mcp`.

3.  **Shared `.env` contract:**
    *   `DOCKER_GID`: Host Docker socket GID from `stat -c '%g' /var/run/docker.sock`.
    *   `AUTH_TOKEN`: 64-character hex bearer token for `container-lifecycle` (`/mcp`), generated with `openssl rand -hex 32`.
    *   Optional `DOZZLE_MCP_TOKEN`: Needed only when `DOZZLE_AUTH_PROVIDER` is set to `simple` or `oidc`.
    *   `${VAR:?...}` interpolation in the Compose file ensures missing required variables fail `docker compose` before container start.

4.  **MCP client configuration contract:**
    *   Clients register two Streamable HTTP entries: `container-lifecycle` (`http://127.0.0.1:8080/mcp`, `Authorization: Bearer <AUTH_TOKEN>`) and `dozzle` (`http://127.0.0.1:8081/api/mcp`, adding `Authorization: Bearer <DOZZLE_MCP_TOKEN>` only if Dozzle auth is enabled).
    *   Read-only agents receive only the `dozzle` entry and never hold `AUTH_TOKEN`. Because Dozzle logs are unredacted and may contain application secrets printed to stdout/stderr, grant Dozzle access only to agents trusted to read container logs on the host.

### Failure Domains & Multi-Host Evolution

*   **Independent failure domains:** Stopping, crashing, or upgrading `dozzle` does not affect `container-lifecycle`'s availability, memory footprint, or in-flight `update_container` rollbacks, and vice versa.
*   **No cross-container credential sharing:** `container-lifecycle` never holds Dozzle credentials, and Dozzle never holds `AUTH_TOKEN`.
*   **Multi-host read access:** Adding remote hosts via `DOZZLE_REMOTE_AGENT` works with Dozzle's native `list_hosts` and `host` parameters without changing `container-lifecycle`. See [Risks & Mitigations](#risks--mitigations) for mutating-agent host-scoping cautions.

## Alternatives Considered

### Alternative A: In-Process Dozzle MCP Proxy Inside `container-lifecycle`

*   **Pros:** Removes one client MCP config entry, keeps Dozzle's MCP port off host bindings, and hides Dozzle's duplicate `list_containers` and `list_hosts` tools.
*   **Cons:** Reverses `container-lifecycle`'s documented "Logs/stats" Non-Goal; adds an upstream MCP client, session-reconnect state, and static schema maintenance to a stateless (`Stateless: true`) 3-package server; requires bounded-streaming and timeout controls so log queries do not interfere with `WriteTimeout: 0` updates; forces read-only log access to share `container-lifecycle`'s mutating `AUTH_TOKEN`; and breaks for remote hosts once remote agents join a centralized Dozzle instance. Sub-variants explored (multi-host in-process proxying, applying `DENY_LIST` or regex/entropy secret redaction to logs, and failing fast at startup when Dozzle is unreachable) either introduce mismatched local/remote container inventories, break incident log visibility and redact 64-char digests/SHAs, or create Compose startup races.
*   **Reason for Rejection:** Technical and maintenance cost (upstream protocol/schema coupling, shared auth blast radius, and conflict with future multi-host Dozzle) outweighs saving one client config entry and two discovery tool schemas.

### Alternative B: Re-Implement Dozzle's Logs and Stats Natively Inside `container-lifecycle`

*   **Pros:** Removes runtime dependency on Dozzle's MCP endpoint while exposing logs and stats from one binary.
*   **Cons:** Reverses `container-lifecycle`'s documented "Logs/stats" Non-Goal and duplicates Dozzle's log-level detection, JSON parsing, multi-line grouping, log search, and ~5-minute rolling CPU/memory stats collector (adding stateful background goroutines) while Dozzle already runs in the Compose stack for its Web UI.
*   **Reason for Rejection:** Duplicates Dozzle's core engine and ongoing maintenance while Dozzle is already deployed alongside `container-lifecycle`.

### Alternative C: L7 Reverse Proxy Stack (Option 2 — Single Host Port, Two Paths)

*   **Pros:** Terminates TLS for remote LAN clients, can gate Dozzle's unauthenticated Web UI, keeps backend ports off the host, and preserves separate per-path bearer tokens (`/lifecycle/mcp` and `/dozzle/mcp`).
*   **Cons:** Adds a third container and reverse-proxy configuration while clients still configure two MCP paths and see duplicate `list_containers`.
*   **Reason for Rejection:** Adds an extra infrastructure tier without consolidating client configuration to one `/mcp` endpoint or deduplicating `list_containers`. Operators who need remote LAN TLS access can still layer their existing reverse proxy (Caddy/Traefik/Nginx) in front of Option 1.

### Alternative D: External MCP Gateway Stack (Option 3 — Single `/mcp` Endpoint With Deduplication)

*   **Pros:** Exposes a single `/mcp` endpoint, hides Dozzle's `list_containers` and `list_hosts`, and keeps both backend MCP ports off host bindings without modifying `container-lifecycle`.
*   **Cons:** Adds a third container (`1.19 GB` Python LiteLLM `v1.115.1` image idling at `819–876 MiB` RSS, or a separate custom Go repository to maintain), introduces a single point of failure in front of `container-lifecycle`, and collapses read-only and mutating access behind one gateway token by default.
*   **Reason for Rejection:** Retained as the companion design ([Option 3 — External MCP Gateway](./dozzle-integration-option3-mcp-gateway.md)) rather than rejected outright; Option 1 is the lower-footprint choice when two client entries are acceptable.

## Risks & Mitigations

| Risk | Impact | Mitigation |
| --- | --- | --- |
| **Unauthenticated Dozzle Web UI and `/api/mcp` on `127.0.0.1:8081`** | Any local process/user on the host can read unredacted logs via port `8081`; re-binding `8081` to a LAN IP exposes all container logs in plaintext. | Bind `127.0.0.1:8081:8080` strictly to loopback in the example. Warn prominently in `README.md` never to expose port `8081` on a LAN interface without enabling `DOZZLE_AUTH_PROVIDER` (`simple`/`oidc`) and TLS. |
| **Root-equivalent `docker.sock` mounted in Dozzle** | Enabling `DOZZLE_ENABLE_ACTIONS` or `DOZZLE_ENABLE_SHELL` (or a Dozzle compromise) bypasses `container-lifecycle`'s `DENY_LIST` and `ENABLE_EXEC=false`. | Leave `DOZZLE_ENABLE_ACTIONS` and `DOZZLE_ENABLE_SHELL` at their disabled defaults, mount `/var/run/docker.sock:ro`, drop all Linux capabilities (`cap_drop: [ALL]`), and set `no-new-privileges:true`. |
| **Unredacted container logs** | Application secrets printed to stdout/stderr are visible via Dozzle MCP (unlike `container-lifecycle`'s read-only `get_container`, which returns env keys only). | Grant Dozzle MCP access only to agents trusted with host-wide log visibility; link Dozzle's `DOZZLE_FILTER` docs for operators who want to narrow visible containers. |
| **Silent `DENY_LIST` bypass if Dozzle is renamed** | Removing `container_name: dozzle` changes the container name to `<project>-dozzle-1`, silently disabling `DENY_LIST: "dozzle"` protection. | Set explicit `container_name: dozzle` in the Compose example and include verifying `denied: true` in `list_containers` as a post-deploy check. |
| **Multi-host container-name collisions for mutating agents** | A mutating agent connected to both single-host `container-lifecycle` and multi-host Dozzle could read logs for `nginx` on Host B and call `restart_container("nginx")` on local Host A. | Document that mutating agents should resolve mutation targets via `container-lifecycle`'s `list_containers` (and inspect `denied`), and avoid pairing mutating local agents with multi-host Dozzle without explicit host-scoping instructions. |

## Non-Functional Requirements

*   **Security & Privacy:** Both containers mount `/var/run/docker.sock:ro` (root-equivalent on the host; for trusted private/host agents, not a multi-tenant security boundary). Both ports bind to `127.0.0.1`. `container-lifecycle` enforces `AUTH_TOKEN` on `/mcp`; Dozzle's baseline loopback setup relies on loopback isolation (with optional `DOZZLE_AUTH_PROVIDER` + `DOZZLE_MCP_TOKEN`).
*   **Performance, Latency & Tool Overhead:** No extra network hops or proxy memory overhead. Measured on `container-lifecycle:local` (`5.79 MB`) + `amir20/dozzle:v11.6.7` (`27.8 MB`): **~33.6 MB** combined images, **~19.3 MiB** combined idle memory (`6.938 MiB` + `12.37 MiB`), and `0.4s` container startup. Connecting directly to both servers exposes `container-lifecycle`'s 8 default tools (`8,829` bytes JSON) and Dozzle's 5 read-only tools (`5,353` bytes JSON); Dozzle's two duplicate discovery tool definitions (`list_containers` and `list_hosts`) add **`914` bytes** (~228 tokens) of context overhead (clients with deferred tool loading omit full schemas until requested).
*   **Rollout & Rollback:** Additive Compose example (`examples/compose-dozzle-example.yaml`) and `README.md` subsection. Existing `container-lifecycle` deployments and [examples/compose-example.yaml](../../examples/compose-example.yaml) remain unchanged. To roll back, stop the `dozzle` service and remove its entry from the MCP client config.

--------------------------------------------------------------------------------

## Additional Resources

*   [README.md](../../README.md)
*   [docs/designs/container-lifecycle.md](./container-lifecycle.md)
*   [docs/designs/dozzle-integration-option3-mcp-gateway.md](./dozzle-integration-option3-mcp-gateway.md)
*   [examples/compose-example.yaml](../../examples/compose-example.yaml)
*   [GitHub issue #37](https://github.com/rocha-marcosm/container-lifecycle/issues/37)
*   [Dozzle MCP Documentation](https://dozzle.dev/guide/mcp)
*   [Dozzle Agent Documentation](https://dozzle.dev/guide/agent)

## Future Improvements

*   **Optional L7 reverse proxy overlay:** Document a minimal Caddy or Traefik snippet if operators later want TLS termination and remote LAN access without exposing loopback ports directly.

--------------------------------------------------------------------------------

## Detailed Implementation Plan

All changes are confined to a new Compose example and `README.md` (no Go code, `go.mod`, `Dockerfile`, or CI workflow modifications). Keeping `examples/compose-dozzle-example.yaml` as a single self-contained file prioritizes one-file copy-paste usability over a two-file Compose overlay, while keeping [examples/compose-example.yaml](../../examples/compose-example.yaml) untouched.

### Phase 1: Co-Located Compose Example & Live Verification

#### 1. `examples/compose-dozzle-example.yaml` (Create)

*   **Type / Scope:** Co-located Docker Compose deployment example
*   **Proposed Changes:**
    *   Add header comments documenting required `.env` variables (`DOCKER_GID` from `stat -c '%g' /var/run/docker.sock` and `AUTH_TOKEN` from `openssl rand -hex 32`), the loopback-only access boundary on port `8081`, and a link to Dozzle's MCP auth docs for optional `DOZZLE_AUTH_PROVIDER=simple` + `DOZZLE_MCP_TOKEN`.
    *   Define service `container-lifecycle` mirroring all fields of [examples/compose-example.yaml](../../examples/compose-example.yaml) verbatim (including `restart: unless-stopped`), with one delta: `DENY_LIST: "dozzle"` and an inline comment instructing operators to append other critical containers (databases, reverse proxies, VPNs).
    *   Define service `dozzle`:
        *   `image: amir20/dozzle:v11.6.7` (with a comment noting operators should bump the pinned tag on upgrades)
        *   `container_name: dozzle` (matches `DENY_LIST: "dozzle"` regardless of Compose project prefix)
        *   `cap_drop: [ALL]`
        *   `security_opt: [no-new-privileges:true]`
        *   `volumes: ["/var/run/docker.sock:/var/run/docker.sock:ro"]`
        *   `ports: ["127.0.0.1:8081:8080"]`
        *   `environment: { DOZZLE_ENABLE_MCP: "true" }`
        *   `restart: unless-stopped`

**Phase 1 Checkpoint:** Run the Compose validation and live smoke-test commands in [Verification Plan](#verification-plan) and confirm every check passes before updating `README.md`.

### Phase 2: Operator Documentation & Final Hygiene Check

#### 2. `README.md` (Modify)

*   **Type / Scope:** Operator documentation
*   **Proposed Changes:**
    *   Add a new H3 section `### Using alongside Dozzle` under `## Quick start`, immediately after `### Hardened deployment`.
    *   Link to [`examples/compose-dozzle-example.yaml`](examples/compose-dozzle-example.yaml) and include:
        *   `.env` setup commands (`DOCKER_GID` and `AUTH_TOKEN`).
        *   Loopback port mapping (`127.0.0.1:8080` for `container-lifecycle`, `127.0.0.1:8081` for Dozzle Web UI and `/api/mcp`) plus a warning not to bind port `8081` to a LAN interface without `DOZZLE_AUTH_PROVIDER` and TLS.
        *   A fenced two-entry MCP client JSON configuration example (`mcpServers` format with `type: "streamable-http"` and non-secret placeholder `<your-auth-token>` so CI `gitleaks` passes):
            *   `container-lifecycle`: `http://127.0.0.1:8080/mcp` with `Authorization: Bearer <your-auth-token>`
            *   `dozzle`: `http://127.0.0.1:8081/api/mcp` (no header on loopback; note adding `Authorization: Bearer <your-dozzle-mcp-token>` when `DOZZLE_AUTH_PROVIDER` is `simple` or `oidc`).
        *   Least-privilege guidance for read-only agents (configure only `dozzle`, never share `AUTH_TOKEN`) and the `DENY_LIST: "dozzle"` verification note (`list_containers` shows `denied: true`).
    *   Leave `## Configuration` (7 environment variables), `## Tools` (8 default, 9 with `ENABLE_EXEC=true`), and `## Non-goals` ("Logs/stats/file tools") unchanged.

**Phase 2 Checkpoint:** Verify `git diff --stat` touches only `examples/compose-dozzle-example.yaml` and `README.md`, and inspect the full diff for secret hygiene.

### Verification Plan

Because Option 1 modifies only a Compose example and `README.md`, Go build/vet/race tests and Dockerfile linting are skipped; validate with the checks below instead:

*   **Compose Schema & Fail-Fast Interpolation Validation:**
    *   Valid `.env` renders with exit `0`:
        `docker compose --env-file <temp.env> -f examples/compose-dozzle-example.yaml config >/dev/null`
    *   Missing `DOCKER_GID` and missing `AUTH_TOKEN` each exit non-zero with a variable-interpolation error:
        `env -u DOCKER_GID AUTH_TOKEN=test docker compose --env-file /dev/null -f examples/compose-dozzle-example.yaml config` (expect non-zero exit)
        `env -u AUTH_TOKEN DOCKER_GID=999 docker compose --env-file /dev/null -f examples/compose-dozzle-example.yaml config` (expect non-zero exit)
*   **Live Smoke Test (Both Endpoints):** Start the stack locally with `docker compose --env-file <temp.env> -f examples/compose-dozzle-example.yaml up -d` and verify:
    *   `curl -sf http://127.0.0.1:8080/healthz` returns HTTP `200` with body `ok`.
    *   `curl -sf -o /dev/null -w '%{http_code}' http://127.0.0.1:8081/` returns HTTP `200` (confirming `amir20/dozzle:v11.6.7` runs with `cap_drop: [ALL]` and `no-new-privileges:true`).
    *   Unauthenticated `POST` to `http://127.0.0.1:8080/mcp` returns HTTP `401`.
    *   Authenticated `POST http://127.0.0.1:8080/mcp` (`Content-Type: application/json`, `Accept: application/json, text/event-stream`, `Authorization: Bearer <AUTH_TOKEN>`) succeeds on `initialize` and `tools/list` (8 default tools), and `list_containers` reports `denied: true` for `dozzle`.
    *   `POST http://127.0.0.1:8081/api/mcp` (`Content-Type: application/json`, `Accept: application/json, text/event-stream`) succeeds on `initialize` and `tools/list` (5 read-only tools; Dozzle `v11.6.7` returns `Mcp-Session-Id: null` — stateless Streamable HTTP).
    *   Calling `stop_container` with `{"container":"dozzle"}` against `http://127.0.0.1:8080/mcp` returns `IsError: true` and leaves `dozzle` running (`docker ps` shows `dozzle` up).
    *   Running `docker compose -f examples/compose-dozzle-example.yaml stop dozzle` leaves `GET http://127.0.0.1:8080/healthz` returning HTTP `200` and `list_containers` succeeding on `http://127.0.0.1:8080/mcp`.
*   **Diff & Secret Hygiene Check:** Run `git diff --stat` to confirm no Go source files, `go.mod`, `go.sum`, `Dockerfile`, `examples/compose-example.yaml`, or `.github/workflows/` files were modified. Re-read the full diff to confirm no real tokens or high-entropy secrets were committed (and let CI's `gitleaks` job verify against its ruleset).

### Live Evaluation Results (2026-12-29)

Evaluated on Linux `x86_64` (Ubuntu 26.04.1 LTS, Docker `29.10.2`) using `container-lifecycle:local` (`5,792,251` bytes, `serverInfo.version: 0.1.3`) and `amir20/dozzle:v11.6.7` (`27,838,594` bytes, `USER` unset / UID `0`). Because host port `8080` was occupied, published loopback ports were remapped to `127.0.0.1:18080` (`container-lifecycle`) and `127.0.0.1:18081` (`dozzle`). Full evidence is recorded in [issue #37 comment 8172773492](https://github.com/rocha-marcosm/container-lifecycle/issues/37#issuecomment-8172773492).

| Check | Result | Measured Evidence |
| --- | --- | --- |
| Fail-fast `.env` interpolation | PASS | Valid `.env` exited `0`; missing `DOCKER_GID` or `AUTH_TOKEN` each exited non-zero |
| Startup & footprint | PASS | `0.4s` container start; idle memory `6.938 MiB` (`container-lifecycle`) + `12.37 MiB` (`dozzle`) = **~19.3 MiB**; combined images **~33.6 MB** |
| Hardening & health | PASS | `container-lifecycle`: `read_only: true`, `cap_drop: [ALL]`, `no-new-privileges:true`, `/healthz` HTTP `200` (`ok`), `docker exec /container-lifecycle -healthcheck` exit `0`. `dozzle`: `cap_drop: [ALL]`, `no-new-privileges:true`, `GET /` HTTP `200` |
| Auth boundary & Dozzle warning | PASS | Unauth `POST /mcp` returned HTTP `401`. With `DOZZLE_MCP_TOKEN` set and `DOZZLE_AUTH_PROVIDER` unset, Dozzle returned HTTP `200` on unauth `POST /api/mcp` and logged `Ignoring --mcp-token: it only applies with --auth-provider simple or oidc` |
| Tool catalogs & schema size | PASS | `container-lifecycle`: 8 tools (`8,829` bytes, all 4 annotation hints set). `dozzle`: 5 read-only tools (`5,353` bytes, `readOnlyHint: true`, `idempotentHint: false`, `Mcp-Session-Id: null`). Duplicate tools (`list_containers` + `list_hosts`): **`914` bytes** (~228 tokens) |
| 12-char ID handoff & `DENY_LIST` | PASS | `list_containers` returned `id=944612da1b80`, `denied=True`. That short ID worked directly in `get_container_logs`, `get_container_stats`, and `search_container_logs`. `stop_container` on `eval37-dozzle` returned `isError: true` (`container is deny-listed: eval37-dozzle`) |
| Browser deep-links | PASS | Log responses returned reachable loopback URLs: `http://127.0.0.1:18081/container/944612da1b80/time/{timestamp}?logId={id}` |
| Outage isolation | PASS | Stopping `dozzle` left `container-lifecycle` `/healthz` at HTTP `200` (`ok`) and `list_containers` succeeding (`isError: None`) |

--------------------------------------------------------------------------------

*Drafted with EGM*
