# Dozzle Integration — Option 3: External MCP Gateway Stack (Single `/mcp` Endpoint With Tool Deduplication)

*   **Author:** mmurilo
*   **Status:** Proposed
*   **Date:** 2026-12-26

--------------------------------------------------------------------------------

## Overview

This design specifies **Option 3** for [GitHub issue #37](https://github.com/rocha-marcosm/container-lifecycle/issues/37): a co-located Docker Compose deployment pairing `container-lifecycle` and [Dozzle](https://github.com/amir20/dozzle) on an internal Docker bridge network behind a dedicated, zero-privilege **external MCP gateway** container (with **no** `/var/run/docker.sock` mount).

The gateway exposes a single authenticated Streamable HTTP `/mcp` endpoint to trusted LAN coding agents, multiplexes both upstream MCP servers (`container-lifecycle` at `/mcp` and Dozzle at `/api/mcp`), and hides Dozzle's overlapping discovery tools (`list_containers` and, on single-host stacks, `list_hosts`). `container-lifecycle` itself requires **zero Go code changes, zero new environment variables, and zero third-party credentials**.

Per the author's decision, the concrete gateway runtime remains an implementation-phase selection between two verified candidates—**LiteLLM Proxy** (`ghcr.io/berriai/litellm`) and a **custom thin Go MCP aggregator sidecar**—gated on a live Compose spike before final commitment.

## The Problem

Operators running `container-lifecycle` and Dozzle together on the same host may want three stack-level ergonomics that two direct MCP endpoints do not provide:

*   **Single MCP client configuration:** One `/mcp` URL and one auth boundary instead of registering two MCP servers per client.
*   **Internal-only backend exposure:** Keeping `container-lifecycle`'s `/mcp` and Dozzle's `/api/mcp` off host ports, exposing only the gateway endpoint on loopback (or a private LAN interface).
*   **Deduplicated tool discovery:** Eliminating the duplicate `list_containers` tool (and `list_hosts` on single-host deployments) so agents do not have to guess which server's `list_containers` to call.

Embedding a Dozzle proxy inside `container-lifecycle` was evaluated and rejected during brainstorming because it violates `container-lifecycle`'s documented "Logs/stats" Non-Goal, forces hardcoded static schemas onto a stateless server (`Stateless: true`), risks OOM-killing `container-lifecycle` mid-`update_container` when buffering unbounded log dumps, collapses read-only and mutating auth inside the `docker.sock` container, and becomes dead weight once remote hosts join a centralized Dozzle instance. Extracting aggregation into an external, zero-privilege gateway container solves the consolidation problem at the stack boundary while preserving `container-lifecycle`'s isolation.

## Goals

*   Require **zero Go code changes**, zero new environment variables, and zero third-party credentials inside `container-lifecycle`.
*   Expose a single authenticated Streamable HTTP `/mcp` endpoint via a zero-privilege MCP gateway container that never mounts `/var/run/docker.sock`.
*   Keep `container-lifecycle`'s `/mcp` and Dozzle's `/api/mcp` strictly on an internal Docker Compose network with no published host ports required for MCP traffic (Dozzle's Web UI port remains optional and separate).
*   Aggregate `container-lifecycle`'s tools (8 default, or 9 with `ENABLE_EXEC=true`) with Dozzle's three log/stats tools (`get_container_logs`, `search_container_logs`, `get_container_stats`), filtering out Dozzle's `list_containers` (and `list_hosts` in single-host mode).
*   Isolate failure domains and memory budgets: Dozzle crashes, restarts, or large log responses cannot OOM-kill `container-lifecycle` during a detached `update_container` swap, and `container-lifecycle` stays independently operational.
*   Preserve forward compatibility with multi-host Dozzle: attaching remote hosts to centralized Dozzle requires only a gateway config change (re-enabling `list_hosts` and/or exposing Dozzle's `list_containers`) with zero changes to `container-lifecycle`.
*   Protect both `dozzle` and the gateway container from accidental agent mutation by including both names in `container-lifecycle`'s `DENY_LIST`.

## Non-Goals

*   Modifying `container-lifecycle`'s Go source code, tool schemas, `/healthz` contract, or documented "Logs/stats" Non-Goal in [README.md](../../README.md) and [docs/designs/container-lifecycle.md](./container-lifecycle.md).
*   Re-implementing Dozzle's log parsing, log search, or rolling stats collection.
*   Enforcing `DENY_LIST` or secret/token regex redaction on Dozzle's read-only log and stats tools.
*   Adding multi-host container mutation to `container-lifecycle`.
*   Using `agentgateway` as the gateway runtime (ruled out by the author during drafting).

## Open Questions

*   **Question 1 (Gateway Runtime Selection — Live Spike Required):** Choose between **Candidate A: LiteLLM Proxy** (`ghcr.io/berriai/litellm`, Dozzle-documented YAML with `disallowed_tools` and static `master_key`, ~1+ GB Python image) and **Candidate B: Custom Thin Go MCP Aggregator Sidecar** (separate distroless binary using `github.com/modelcontextprotocol/go-sdk` with zero `docker.sock`, ~15 MB image, bespoke code to maintain). A live Compose spike must benchmark idle/peak RAM, degraded startup and Dozzle-restart recovery, Streamable HTTP compatibility with real `amir20/dozzle`, and response-size handling before committing to one runtime.
*   **Question 2 (Tool Name Prefixing & Parameter Asymmetry):** Confirm during the live spike whether Candidate A (LiteLLM) prefixes multiplexed tool names (for example, `dozzle-get_container_logs`) and whether preserving Dozzle's `container_id` parameter alongside `container-lifecycle`'s `container` parameter causes agent retry friction in practice.
*   **Question 3 (Least-Privilege Auth Scoping):** Decide whether initial rollout uses a single gateway bearer token (accepting that all gateway callers hold both read-only Dozzle access and mutating `container-lifecycle` access) or immediately configures separate scoped tokens (e.g., LiteLLM virtual keys with Postgres, or two static tokens in a custom Go sidecar) for read-only vs. mutating agents.
*   **Question 4 (Dozzle Container Hardening Compatibility):** Verify against the pinned `amir20/dozzle` image tag whether `read_only: true`, `cap_drop: [ALL]`, `security_opt: [no-new-privileges:true]`, and `group_add: [${DOCKER_GID}]` work without breaking `/api/mcp` or the Web UI.

## Critical User Journeys (CUJs)

### CUJ 1: Single-Endpoint Compose Deployment With Internal-Only Backends

*   **Given**: A Docker host with `/var/run/docker.sock` and a `.env` file containing `DOCKER_GID`, `GATEWAY_AUTH_TOKEN`, `LIFECYCLE_AUTH_TOKEN`, and `DOZZLE_MCP_TOKEN` (≥32 characters).
*   **When**: The operator runs `docker compose up -d` using the gateway Compose stack.
*   **Then**: Only the gateway container publishes a loopback MCP port (for example, `127.0.0.1:8080`), while `container-lifecycle` and `dozzle` communicate exclusively over an internal Compose bridge network. An MCP client configured with a single URL and `GATEWAY_AUTH_TOKEN` connects and discovers 11 tools (8 lifecycle tools + 3 Dozzle log/stats tools; 12 with `ENABLE_EXEC=true`), with no duplicate `list_containers` or `list_hosts`.

### CUJ 2: Deduplicated Agent Debugging Loop With Self-Protection

*   **Given**: A trusted LAN agent is connected to the gateway's single `/mcp` endpoint, and `container-lifecycle`'s `DENY_LIST` includes both `dozzle` and the gateway container name.
*   **When**: The agent calls `list_containers` (routed unambiguously to `container-lifecycle`), inspects logs and stats via `get_container_logs` / `search_container_logs` / `get_container_stats` (routed to Dozzle), calls `restart_container` or `update_container` on the target app, and attempts `stop_container` on `dozzle` or the gateway.
*   **Then**: Target app diagnosis and lifecycle actions succeed through one endpoint, while mutating calls against `dozzle` or the gateway are rejected with `IsError: true` by `container-lifecycle`.

### CUJ 3: Upstream Outage Isolation & Recovery

*   **Given**: The Compose stack is running and `dozzle` is stopped, slow to boot, or restarted during an upgrade.
*   **When**: An agent calls `get_container_logs` while Dozzle is down, then calls `list_containers` or `restart_container` on `container-lifecycle`, and later retries `get_container_logs` after Dozzle comes back up.
*   **Then**: The log call fails with an actionable error from the gateway, `container-lifecycle` tools and `/healthz` remain completely unaffected, and subsequent log calls succeed automatically once Dozzle recovers without restarting `container-lifecycle`.

### CUJ 4: Reconfiguring for Multi-Host Dozzle Without Touching `container-lifecycle`

*   **Given**: The operator later connects a remote Docker host to centralized Dozzle via a Dozzle agent.
*   **When**: The operator updates the gateway's tool filter config to stop hiding `list_hosts` (and optionally exposes Dozzle's `list_containers` under a distinct prefix or route) and reloads the gateway.
*   **Then**: Agents immediately gain multi-host log and stats visibility through the gateway while `container-lifecycle` requires zero code, image, or configuration changes.

## Technical Plan (Architecture)

### High-Level Architecture

Option 3 places a dedicated, zero-privilege **external MCP gateway** container in front of `container-lifecycle` and `dozzle` inside a single Docker Compose stack. Only the gateway publishes a loopback MCP port to the host. Both backend MCP servers communicate exclusively over an internal Docker bridge network (`mcp-internal`), and the gateway never mounts `/var/run/docker.sock`.

```text
+-------------------------------------------------------------------+
| Trusted LAN Coding Agent                                          |
+-------------------------------+-----------------------------------+
                                |
                                | POST /mcp (Single Streamable HTTP endpoint)
                                | Authorization: Bearer $GATEWAY_AUTH_TOKEN
                                | (127.0.0.1:8080)
                                v
+-------------------------------------------------------------------+
| mcp-gateway (Zero-Privilege Container — NO docker.sock mount)     |
|  - Candidate A: LiteLLM Proxy (config.yaml + disallowed_tools)    |
|  - Candidate B: Custom Thin Go Aggregator Sidecar (distroless)    |
|  - Exposes 11 tools (12 w/ ENABLE_EXEC):                          |
|      * container-lifecycle: all 8/9 tools (owns list_containers)  |
|      * dozzle: get_container_logs, search_container_logs,         |
|                get_container_stats                                |
|      * Hidden from dozzle: list_containers, list_hosts            |
+----------------+---------------------------------+----------------+
                 |                                 |
      Docker internal bridge network (mcp-internal — no host MCP ports)
                 |                                 |
   POST http://container-lifecycle:8080/mcp   POST http://dozzle:8080/api/mcp
   Bearer: $LIFECYCLE_AUTH_TOKEN              Bearer: $DOZZLE_MCP_TOKEN
                 |                                 |
                 v                                 v
+----------------------------------+  +----------------------------------+
| container-lifecycle (unchanged)  |  | dozzle (amir20/dozzle)           |
|  - container_name:               |  |  - container_name: dozzle        |
|      container-lifecycle         |  |  - DOZZLE_ENABLE_MCP=true        |
|  - DENY_LIST:                    |  |  - DOZZLE_MCP_TOKEN (>=32 chars) |
|      "dozzle,mcp-gateway"        |  |  - Optional Web UI port          |
|  - AUTH_TOKEN required (:8080)   |  |    127.0.0.1:8081:8080 (note:    |
|  - GET /healthz (process-only)   |  |    also exposes /api/mcp locally)|
+----------------+-----------------+  +----------------+-----------------+
                 |                                     |
                 | /var/run/docker.sock:ro             | /var/run/docker.sock:ro
                 +------------------+------------------+
                                    v
                     +-----------------------------+
                     | Host Docker Engine Daemon   |
                     +-----------------------------+
```

### Runtime-Agnostic Gateway Contract

Regardless of which candidate runtime is chosen after the live spike, the stack enforces five architectural invariants:

1. **Zero changes to `container-lifecycle`:** `container-lifecycle` runs its unmodified image on `mcp-internal` without published host ports. Because it binds `:8080` (non-loopback inside the container), `AUTH_TOKEN` (`$LIFECYCLE_AUTH_TOKEN`) remains mandatory and enforced on every internal request from the gateway.
2. **Explicit `DENY_LIST` protection for the control plane:** Both `dozzle` and `mcp-gateway` set explicit `container_name` values in Compose and are listed in `container-lifecycle`'s `DENY_LIST: "dozzle,mcp-gateway"` so an agent cannot stop, remove, or restart either its gateway or its log backend.
3. **Tool aggregation & deduplication contract:**
   * All `container-lifecycle` tools (8 default, or 9 with `ENABLE_EXEC=true`) pass through unmodified; `container-lifecycle` is the sole provider of `list_containers` and `get_container`.
   * Only Dozzle's three read-only log/stats tools (`get_container_logs`, `search_container_logs`, `get_container_stats`) are exposed; Dozzle's `list_containers` and `list_hosts` are filtered out in single-host mode.
   * When remote hosts are later attached to Dozzle, removing `list_hosts` (and optionally exposing Dozzle's `list_containers` under a distinct prefix) is a gateway config change only.
4. **Failure and memory isolation:**
   * `container-lifecycle`'s `/healthz` remains strictly process-only (`200 OK`) and independent of gateway or Dozzle state.
   * Gateway startup must not block `container-lifecycle` startup, and Dozzle outages/restarts must degrade only Dozzle tools (`IsError: true`) while lifecycle tools continue working and Dozzle tools self-heal once Dozzle returns.
   * Log response buffering happens in the gateway container (which carries an explicit Docker memory limit, e.g., `mem_limit`), never inside `container-lifecycle`—eliminating the risk of OOM-killing `container-lifecycle` during a detached `update_container` swap.
5. **Credential separation & hygiene:**
   * Three distinct secrets in `.env`: `GATEWAY_AUTH_TOKEN` (client → gateway), `LIFECYCLE_AUTH_TOKEN` (gateway → `container-lifecycle`), and `DOZZLE_MCP_TOKEN` (gateway → `dozzle`, ≥32 chars).
   * Upstream tokens stay inside the gateway container and are never echoed in MCP errors or gateway logs.
   * **Optional Dozzle Web UI port caveat:** Dozzle serves both the Web UI and `/api/mcp` on port `8080`. If the operator publishes `127.0.0.1:8081:8080` for the Web UI, `/api/mcp` is also reachable on loopback (still protected by `DOZZLE_MCP_TOKEN`). Keeping Dozzle strictly internal hides both; exposing only the Web UI without `/api/mcp` requires an L7 reverse proxy rule blocking `/api/mcp` externally.

### Candidate Gateway Runtimes (Gated on Live Spike)

#### Candidate A: LiteLLM Proxy (`ghcr.io/berriai/litellm`)

* **Mechanism:** Mounts a declarative `config.yaml` using LiteLLM's native `mcp_servers` block (explicitly documented in Dozzle's MCP guide):
  * Registers `container_lifecycle` (`url: http://container-lifecycle:8080/mcp`, `transport: http`, `auth_type: bearer_token`, `auth_value: os.environ/LIFECYCLE_AUTH_TOKEN`).
  * Registers `dozzle` (`url: http://dozzle:8080/api/mcp`, `transport: http`, `auth_type: bearer_token`, `auth_value: os.environ/DOZZLE_MCP_TOKEN`, `disallowed_tools: ["list_containers", "list_hosts"]`).
  * Enforces inbound client auth via `general_settings.master_key: os.environ/GATEWAY_AUTH_TOKEN` (stateless YAML mode with no database required for single-token operation; optional Postgres + virtual keys with `mcp_tool_permissions` if read-only vs. mutating token separation is added later).
* **Trade-offs:** Zero bespoke Go code to maintain, directly supported by Dozzle docs, built-in static bearer auth, and optional path to scoped virtual keys. Heavy container image (~1+ GB Python runtime) and higher idle memory footprint, with a large non-MCP feature surface (LLM routing).

#### Candidate B: Custom Thin Go MCP Aggregator Sidecar (Separate Distroless Binary)

* **Mechanism:** A dedicated minimal Go static binary (`CGO_ENABLED=0`, `gcr.io/distroless/static-debian12`, `USER 1001:1001`, zero `/var/run/docker.sock`) built on `github.com/modelcontextprotocol/go-sdk`:
  * Exposes Streamable HTTP `/mcp` with `http.NewCrossOriginProtection()` and constant-time bearer auth (`GATEWAY_AUTH_TOKEN`), plus process-only `GET /healthz`.
  * Connects to internal upstreams using `mcp.NewClient` + `mcp.StreamableClientTransport` (`DisableStandaloneSSE: true`, custom `http.RoundTripper` injecting per-upstream Bearer headers and blocking cross-host redirects).
  * Applies a per-upstream tool blocklist (`list_containers`, `list_hosts` on `dozzle`), preserves bare unprefixed tool names, enforces hard memory/latency guardrails (per-call timeout e.g. `30s`, `io.LimitReader` response-body byte cap e.g. `4 MiB`, concurrency semaphore e.g. `8` in-flight), and handles degraded startup and upstream restarts via singleflight lazy connect + single-retry session reconnect on `404`/EOF.
  * Emits structured JSON audit records (`tool`, `upstream`, `outcome`, `duration_ms`, `reconnected`) without logging credentials or log payloads.
* **Trade-offs:** ~15 MB distroless image, low idle RAM (<20 MiB), deterministic bare tool names, explicit OOM/timeout caps, and full control over static bearer auth (including optional two-token read-only vs. read-write scoping without Postgres). Requires building, testing, publishing, and maintaining a separate Go service and keeping its MCP client/schema handling compatible with upstream Dozzle releases.

### Live Spike Decision Matrix (Candidate A vs. Candidate B)

Before committing to one candidate for implementation, execute a local Compose spike against both candidates and evaluate these concrete criteria:

| Criterion | Measurement / Pass Bar | Candidate A (LiteLLM) Focus | Candidate B (Thin Go Sidecar) Focus |
| --- | --- | --- | --- |
| **Resource footprint** | Image size, idle RSS, and peak RSS under concurrent 5-minute log queries | Verify acceptable RAM on target Docker host | Confirm <30 MiB idle RSS and bounded peak under `4 MiB` cap |
| **Tool catalog & naming** | `tools/list` returns 11 tools (12 w/ `ENABLE_EXEC`); no duplicate `list_containers`/`list_hosts` | Check whether tool names are prefixed (e.g., `dozzle-get_container_logs`) and whether agents handle it cleanly | Verify bare tool names and stateless `tools/list` stability during degraded startup |
| **Boot race & restart recovery** | Stop/restart `dozzle` while stack runs; lifecycle tools unaffected; Dozzle tools recover without restarting gateway or `container-lifecycle` | Test `docker compose restart dozzle` + boot before Dozzle is ready | Test lazy connect + `404`/EOF auto-reconnect under `-race` |
| **Large log payload safety** | Wide `get_container_logs` query against noisy container does not OOM gateway or `container-lifecycle` | Test memory behavior under uncapped `limit` and container `mem_limit` | Verify `io.LimitReader` byte cap returns actionable `IsError: true` |
| **Auth & least-privilege path** | Invalid token returns `401`; upstream tokens never appear in logs/errors; clear path if read-only agent separation is needed later | Verify `master_key` redaction and whether Postgres is needed for scoped keys | Verify constant-time auth and optional dual-token config |
| **Maintenance cost** | Ongoing upgrade, CVE, and upstream Dozzle schema-drift effort | Track LiteLLM upgrade cadence and image CVE surface | Estimate ongoing Go codebase + CI/release maintenance |

## Alternatives Considered

### Alternative A: In-Process Opt-In Same-Host Dozzle MCP Proxy Inside `container-lifecycle`

*   **Pros**: Eliminates the third gateway container while delivering a single `/mcp` endpoint and deduplicated `list_containers`.
*   **Cons**: Violates `container-lifecycle`'s documented "Logs/stats" Non-Goal; forces hardcoded static schemas onto a stateless server (`Stateless: true`) to survive degraded startup; stores third-party credentials inside the `docker.sock` container; risks OOM-killing `container-lifecycle` mid-`update_container` when buffering unbounded log dumps under `WriteTimeout: 0`; and breaks once remote hosts join centralized Dozzle.
*   **Reason for Rejection**: Rejected by author (in favor of the Ideal Final Result): negative return on investment and unacceptable coupling inside the privileged lifecycle server. Extracting aggregation to an external zero-`docker.sock` gateway container isolates failure domains, memory budgets, and future multi-host reconfiguration.

### Alternative B: Re-Implement Dozzle's Logs and Stats Natively Inside `container-lifecycle`

*   **Pros**: Removes runtime dependency on Dozzle's MCP server altogether.
*   **Cons**: Duplicates Dozzle's log-level detection, JSON parsing, multi-line grouping, log search, and ~5-minute rolling stats collector while Dozzle already runs in the Compose stack for its Web UI.
*   **Reason for Rejection**: Rejected by author: unnecessary duplication of Dozzle's engine and maintenance burden.

### Alternative C: Multi-Host Dozzle Support Inside a Single-Host `container-lifecycle` Proxy

*   **Pros**: Allows querying remote hosts from an in-process proxy.
*   **Cons**: Creates split-brain container discovery and name collisions between multi-host Dozzle visibility and local-only `docker.sock` lifecycle mutations.
*   **Reason for Rejection**: Rejected by author: incompatible with `container-lifecycle`'s single-host boundary (resolved cleanly in Option 3 by keeping multi-host routing and tool-visibility rules in the external gateway config).

### Alternative D: Apply `DENY_LIST` or Secret/Token Content Redaction to Dozzle Read-Only Tools

*   **Pros**: Aims to block log reads on protected containers or scrub accidental credential leaks from log lines.
*   **Cons**: Blocking `DENY_LIST` containers breaks read-only incident debugging on protected services; regex/entropy log redaction misses custom formats (false confidence) while corrupting 64-char Docker digests, commit SHAs, and IDs needed during debugging.
*   **Reason for Rejection**: Rejected by author: `DENY_LIST` is not useful on read-only tools, and content redaction carries higher breakage risk than benefit.

### Alternative E: Fail Fast at Startup When Dozzle Is Unreachable

*   **Pros**: Catches misconfigured Dozzle URLs or tokens at boot.
*   **Cons**: Causes Compose startup races and prevents lifecycle tools from starting whenever Dozzle is down or restarting.
*   **Reason for Rejection**: Rejected by author: degraded startup with per-call errors and self-healing recovery is required so Dozzle outages never block lifecycle management.

### Alternative F: L7 Reverse Proxy Stack (Single Host Port, Two Paths)

*   **Pros**: Lightweight reverse proxy keeps Dozzle internal and separates per-path auth tokens cleanly.
*   **Cons**: Does not merge tools into one `/mcp` endpoint or filter out duplicate `list_containers` / `list_hosts`.
*   **Reason for Rejection**: Not selected by author: adds a third container without achieving single-endpoint tool deduplication.

### Alternative G: `agentgateway` as the Option 3 Gateway Runtime

*   **Pros**: Small, database-free Rust static binary with native Streamable HTTP multiplexing and CEL `mcpAuthorization` tool filtering.
*   **Cons**: Younger ecosystem with evolving standalone YAML schemas; inbound authentication centers on OAuth/JWT (`mcpAuthentication`) rather than simple static bearer tokens without an external IdP or proxy.
*   **Reason for Rejection**: Rejected by author during drafting: narrowed the live-spike candidates to LiteLLM Proxy (Dozzle-documented static `master_key` YAML) and a custom thin Go sidecar.

### Alternative H: `TBXark/mcp-proxy` as the Option 3 Gateway Runtime

*   **Pros**: Lightweight Go binary supporting `streamable-http`, static bearer tokens, and `toolFilter` blocklists.
*   **Cons**: Exposes each upstream server on its own per-server URL path (`/<serverName>/mcp`) rather than aggregating multiple backends into a single unified `/mcp` endpoint.
*   **Reason for Rejection**: Rejected during technical verification: does not satisfy Option 3's single `/mcp` endpoint aggregation requirement.

*(Note: **Option 1 — Side-by-Side Compose Stack** is not rejected; it is drafted separately as the zero-extra-container companion option for deployments that prefer minimal footprint and native read-only vs. mutating token separation over single-endpoint deduplication.)*

--------------------------------------------------------------------------------

## Non-Functional Requirements

*   **Security & Privacy**: The gateway container mounts **no** `/var/run/docker.sock` and runs read-only/non-root where supported by the chosen runtime. However, because the gateway holds `LIFECYCLE_AUTH_TOKEN`, compromising the gateway grants access to `container-lifecycle`'s guardrailed tool surface (and under a single `GATEWAY_AUTH_TOKEN`, all gateway clients share both read-only Dozzle and mutating lifecycle permissions unless scoped keys/tokens are configured). All three tokens (`GATEWAY_AUTH_TOKEN`, `LIFECYCLE_AUTH_TOKEN`, `DOZZLE_MCP_TOKEN`) must be distinct 64-char hex values, never logged, and never echoed in MCP errors. `DENY_LIST` on `container-lifecycle` must include both `dozzle` and `mcp-gateway`. Note that proxied Dozzle logs remain unredacted and may contain application secrets.
*   **Performance, Latency & Resource Footprint**: Adds one local Docker bridge hop (<1–2 ms) per MCP call and eliminates ~170 tokens of duplicate discovery schemas (`list_containers`, `list_hosts`). The gateway container must set an explicit Docker memory cap (`mem_limit`) and upstream request timeouts so large Dozzle log queries cannot starve host memory or affect `container-lifecycle`.
*   **Rollout & Rollback**: `container-lifecycle` itself is completely unchanged. Adopting Option 3 only adds Compose services and a gateway config file; rolling back to Option 1 (two direct MCP endpoints) or standalone `container-lifecycle` requires only removing the gateway service from Compose and updating the MCP client config, with zero persistent state migration.

### Additional Resources

*   [README.md](../../README.md)
*   [docs/designs/container-lifecycle.md](./container-lifecycle.md)
*   [examples/compose-example.yaml](../../examples/compose-example.yaml)
*   [GitHub Issue #37](https://github.com/rocha-marcosm/container-lifecycle/issues/37)
*   [Dozzle MCP Documentation](https://dozzle.dev/guide/mcp)

### Future Improvements

*   **Scoped read-only vs. mutating gateway tokens**: Add per-key tool permissions (LiteLLM virtual keys with Postgres, or dual static tokens in the thin Go sidecar) so read-only troubleshooting agents can use the single gateway endpoint without holding lifecycle mutation access.
*   **Multi-host Dozzle profile**: Add a commented multi-host gateway config block showing how to re-enable `list_hosts` and disambiguate Dozzle's `list_containers` once remote Dozzle agents are attached.

--------------------------------------------------------------------------------

## Detailed Implementation Plan

Option 3 requires **zero modifications to `container-lifecycle`'s Go source code, `go.mod`, `Dockerfile`, or existing CI jobs**. Implementation proceeds in two stages: a short **Phase 0 Live Spike** to select between Candidate A (LiteLLM Proxy) and Candidate B (Custom Thin Go MCP Aggregator Sidecar), followed by creating the selected gateway artifacts and Compose stack.

### Phase 0: Live Spike (Gateway Runtime Selection — Resolves Open Questions 1–4)

Execute a throwaway local Compose spike (outside committed repo files, in a scratch directory) running `container-lifecycle:local` and `amir20/dozzle` on an internal bridge network behind both candidates:

1.  **Spike Candidate A (LiteLLM Proxy):** Stand up `ghcr.io/berriai/litellm` with a minimal YAML configuring `container_lifecycle` (`/mcp`) and `dozzle` (`/api/mcp`, `disallowed_tools: ["list_containers", "list_hosts"]`) and `master_key`. Measure image size, idle/peak RSS (`docker stats`), `tools/list` names (checking for target prefixes), behavior when `dozzle` is stopped at boot or restarted mid-session, and behavior under an uncapped `get_container_logs` query.
2.  **Spike Candidate B (Thin Go Sidecar Prototype):** Build a minimal throwaway Go prototype using `github.com/modelcontextprotocol/go-sdk` (`mcp.StreamableHTTPHandler` + `mcp.StreamableClientTransport` with `DisableStandaloneSSE: true`, `io.LimitReader` 4 MiB cap, 30s per-call timeout, singleflight lazy connect/reconnect) with zero `docker.sock`. Measure image size, idle/peak RSS, bare tool names, degraded startup/reconnect under `docker compose restart dozzle`, and exact implementation complexity.
3.  **Record Decision:** Compare measured results against the Live Spike Decision Matrix in **Technical Plan (Architecture)**, record the chosen candidate (and resolve Open Questions 1–4) in the final design doc / issue #37, and execute **either** Path A or Path B below.

### Target Files to Create/Modify

#### Shared Stack & Documentation Files (Both Paths)

##### 1. `examples/compose-dozzle-gateway-example.yaml` (Create)

*   **Type / Scope**: Co-located Docker Compose stack with external zero-privilege MCP gateway
*   **Proposed Changes**:
    *   Define an internal Docker bridge network (`mcp-internal`, `internal: true` if outbound internet access is not needed by the gateway or backends; otherwise standard user-defined bridge with no published host ports on `container-lifecycle` and `dozzle`).
    *   Define `container-lifecycle` (`ghcr.io/rocha-marcosm/container-lifecycle:latest`, `container_name: container-lifecycle`, hardened flags matching [examples/compose-example.yaml](../../examples/compose-example.yaml), `AUTH_TOKEN: "${LIFECYCLE_AUTH_TOKEN:?...}"`, `DENY_LIST: "dozzle,mcp-gateway"`, attached to `mcp-internal`, **no `ports:`**).
    *   Define `dozzle` (`amir20/dozzle`, `container_name: dozzle`, `DOZZLE_ENABLE_MCP: "true"`, `DOZZLE_MCP_TOKEN: "${DOZZLE_MCP_TOKEN:?...}"`, `/var/run/docker.sock:/var/run/docker.sock:ro`, attached to `mcp-internal`, **no `ports:`** by default, with a commented optional `127.0.0.1:8081:8080` Web UI block noting the loopback `/api/mcp` exposure caveat).
    *   Define `mcp-gateway` (`container_name: mcp-gateway`, **no `/var/run/docker.sock` mount**, `ports: ["127.0.0.1:8080:8080"]`, explicit `mem_limit`, attached to `mcp-internal`, wired to either Path A's LiteLLM image + config mount or Path B's thin Go sidecar image + env/config).
    *   Require all four `.env` variables via `${VAR:?...}` interpolation (`DOCKER_GID`, `GATEWAY_AUTH_TOKEN`, `LIFECYCLE_AUTH_TOKEN`, `DOZZLE_MCP_TOKEN`).

##### 2. `README.md` (Modify)

*   **Type / Scope**: Operator documentation
*   **Proposed Changes**:
    *   Add a short section documenting the external MCP gateway option linking to `examples/compose-dozzle-gateway-example.yaml` (and contrasting it against Option 1's two-endpoint setup: single `/mcp` endpoint + deduplicated `list_containers` vs. extra container + single-token caveat).
    *   Include the `.env` template (3 distinct `openssl rand -hex 32` tokens + `DOCKER_GID`), the single-entry MCP client JSON configuration schema (`http://127.0.0.1:8080/mcp` with `Authorization: Bearer <GATEWAY_AUTH_TOKEN>`), and instructions for re-enabling `list_hosts` when remote Dozzle agents are added later.
    *   Leave `container-lifecycle`'s **Configuration** ("7 total"), **Tools** ("8 default, 9 with ENABLE_EXEC=true"), and **Non-goals** ("Logs/stats/file tools") unchanged.

##### 3. `examples/compose-example.yaml` (Modify — Optional Cross-Reference)

*   **Type / Scope**: Existing standalone Compose example
*   **Proposed Changes**:
    *   Add a comment line pointing to `examples/compose-dozzle-gateway-example.yaml` (alongside Option 1 if both examples are shipped). Do not modify runtime fields.

#### Path A Files (Only If Candidate A — LiteLLM Proxy Is Selected After Spike)

##### 4A. `examples/litellm-mcp-config.yaml` (Create)

*   **Type / Scope**: Declarative LiteLLM MCP gateway configuration mounted read-only into `mcp-gateway`
*   **Proposed Changes**:
    *   Define `general_settings.master_key: os.environ/GATEWAY_AUTH_TOKEN` (stateless YAML mode, `store_model_in_db: false` for single-token operation).
    *   Define `mcp_servers.container_lifecycle` pointing to `http://container-lifecycle:8080/mcp` (`transport: http`, `auth_type: bearer_token`, `auth_value: os.environ/LIFECYCLE_AUTH_TOKEN`).
    *   Define `mcp_servers.dozzle` pointing to `http://dozzle:8080/api/mcp` (`transport: http`, `auth_type: bearer_token`, `auth_value: os.environ/DOZZLE_MCP_TOKEN`, `disallowed_tools: ["list_containers", "list_hosts"]`).
    *   Include commented guidance for multi-host Dozzle (removing `list_hosts` from `disallowed_tools`) and optional Postgres-backed virtual keys for read-only vs. mutating token separation.

#### Path B Files (Only If Candidate B — Custom Thin Go Sidecar Is Selected After Spike)

*Note: Candidate B should live in a separate companion repository (for example, `rocha-marcosm/mcp-gateway`) rather than expanding `container-lifecycle`'s binary and release matrix, so `container-lifecycle` keeps its single-purpose repo scope. If placed in a companion repository, create the following minimal package layout:*

##### 4B. `cmd/mcp-gateway/config.go` & `cmd/mcp-gateway/main.go` (Create in companion repo)

*   **Type / Scope**: CLI entry point, configuration parsing, and graceful shutdown
*   **Proposed Changes**:
    *   Parse `LISTEN_ADDR` (`:8080`), `GATEWAY_AUTH_TOKEN` (required on non-loopback binds, redacted in `String()`/`LogValue()`), `ALLOWED_ORIGINS`, upstream config file/env vars (name, URL, bearer token, blocked tool names), and hard caps (`UPSTREAM_TIMEOUT` default `30s`, `MAX_RESPONSE_BYTES` default `4 MiB`, `MAX_CONCURRENT_CALLS` default `8`).
    *   Fail fast on malformed URLs, URL-embedded userinfo, or whitespace-only tokens; start degraded if an upstream is temporarily unreachable on the network.
    *   Wire `http.Server` with `http.NewCrossOriginProtection()`, constant-time bearer auth, process-only `GET /healthz`, `-healthcheck` flag, and deterministic upstream transport cleanup on `SIGINT`/`SIGTERM`.

##### 5B. `internal/gateway/aggregator.go` & `internal/gateway/client.go` (Create in companion repo)

*   **Type / Scope**: Upstream MCP client pool, tool filtering, and bounded forwarding
*   **Proposed Changes**:
    *   Implement a `Client` wrapper around `mcp.NewClient` + `mcp.StreamableClientTransport` (`DisableStandaloneSSE: true`, custom `http.RoundTripper` injecting upstream `Authorization: Bearer ...` headers, refusing HTTP redirects via `CheckRedirect`, and bounding response reads with `io.LimitReader`).
    *   Implement singleflight lazy connect and single-retry session reconnect on `404`/EOF when Dozzle or `container-lifecycle` restarts.
    *   Implement an `Aggregator` registering unfiltered `container-lifecycle` tools plus non-blocked Dozzle tools (`get_container_logs`, `search_container_logs`, `get_container_stats`) onto a stateless `mcp.Server`, guarded by a concurrency semaphore and structured JSON audit logging (`tool`, `upstream`, `outcome`, `duration_ms`, `reconnected`; never logging tokens or log payloads).

##### 6B. `internal/gateway/aggregator_test.go`, `cmd/mcp-gateway/config_test.go`, `Dockerfile`, `.github/workflows/ci.yml` (Create in companion repo)

*   **Type / Scope**: Race-checked unit/integration tests, distroless multi-arch build, and CI
*   **Proposed Changes**:
    *   In-process fake MCP upstreams (`httptest.NewServer` + `mcp.NewStreamableHTTPHandler`) testing: tool filtering (11/12 tools, no `list_hosts` or duplicate `list_containers`), `401` inbound auth, token redaction in logs/errors, degraded startup + self-healing after upstream restart, timeout/cancellation, and `io.LimitReader` response-size rejection under `-race`.
    *   Multi-arch (`linux/amd64`, `linux/arm64`) distroless `Dockerfile` (`CGO_ENABLED=0`, `USER 1001:1001`, `HEALTHCHECK`) and CI mirroring `container-lifecycle`'s validation gates (`gofmt`, `go vet`, `go test -race`, `golangci-lint`, `hadolint`, `gitleaks`, smoke test).

### Verification Plan

*   **Compose Validation (Both Paths)**: Run `docker compose --env-file <temp.env> -f examples/compose-dozzle-gateway-example.yaml config` and confirm valid YAML, zero host port bindings on `container-lifecycle` and `dozzle`, and fail-fast errors when any required `.env` variable is missing.
*   **Path A Validation (LiteLLM)**:
    *   Start the full 3-container stack and inspect `docker ps` / `ss -tlnp` to verify only `127.0.0.1:8080` is published on the host.
    *   Verify unauthenticated `POST http://127.0.0.1:8080/mcp` returns `401`.
    *   Verify authenticated `tools/list` returns 11 tools (12 with `ENABLE_EXEC=true`) with Dozzle's `list_containers` and `list_hosts` absent.
    *   Verify end-to-end tool calls: `list_containers`, `get_container_logs`, `search_container_logs`, `get_container_stats`, and `stop_container` against `dozzle` and `mcp-gateway` (both refused by `DENY_LIST`).
    *   Verify failure isolation: `docker compose stop dozzle` → `list_containers` still succeeds and `container-lifecycle` `/healthz` stays `200 OK` → `docker compose start dozzle` → `get_container_logs` recovers without restarting `container-lifecycle` or `mcp-gateway`.
*   **Path B Validation (Custom Thin Go Sidecar — in addition to the live stack checks above)**:
    *   Format, vet, and race tests inside the builder image: `test -z "$(gofmt -l .)" && go vet ./... && CGO_ENABLED=1 go test -race ./...`.
    *   Linting: `golangci-lint run` and `hadolint --failure-threshold warning - < Dockerfile`.
    *   Multi-arch build (`docker buildx build --platform linux/amd64,linux/arm64`) and smoke test verifying `USER 1001:1001`, `/healthz` `200 ok`, `-healthcheck` exit `0`, unauthenticated `/mcp` `401`, and `io.LimitReader` cap under an oversized log response.
*   **Secret Hygiene & `container-lifecycle` Integrity Check**: Confirm `git status` / `git diff` in `container-lifecycle` shows zero changes to Go code, `go.mod`, `Dockerfile`, or `.github/workflows/`, and zero hardcoded credentials.

--------------------------------------------------------------------------------

*Drafted with EGM*
