# Dozzle Integration — Option 3: External MCP Gateway Stack (Single `/mcp` Endpoint With Tool Deduplication)

*   **Author:** mmurilo
*   **Status:** Phase 0 Complete — Candidate A Rejected, Candidate B Deferred (2026-12-29)
*   **Date:** 2026-12-26

--------------------------------------------------------------------------------

## Overview

This design specifies **Option 3** for [GitHub issue #37](https://github.com/rocha-marcosm/container-lifecycle/issues/37) (the third of three deployment topologies evaluated: [Option 1 side-by-side direct MCP](./dozzle-integration-option1-side-by-side.md), Option 2 L7 reverse proxy, and Option 3 external MCP gateway). It places a dedicated, socketless **external MCP gateway** container (no `/var/run/docker.sock` mount) in front of `container-lifecycle` and [Dozzle](https://github.com/amir20/dozzle) on a user-defined Docker bridge network.

The gateway exposes a single authenticated Streamable HTTP `/mcp` endpoint bound to host loopback (`127.0.0.1:8080`), keeps both backend MCP endpoints off published host ports, aggregates `container-lifecycle`'s tools with Dozzle's three read-only log/stats tools (`get_container_logs`, `search_container_logs`, `get_container_stats`), and filters out Dozzle's overlapping `list_containers` and `list_hosts` tools. `container-lifecycle` itself requires **no Go code changes, no new environment variables, and no third-party credentials**. Out of the box, `127.0.0.1:8080` serves local agents on the Docker host (remote LAN agents connect over an SSH tunnel or an operator-managed TLS reverse proxy).

Phase 0 live evaluation ran on 2026-12-29 against **Candidate A: LiteLLM Proxy** (`ghcr.io/berriai/litellm:v1.115.1`). Candidate A **failed** the `<= 512 MiB` idle RSS hard pass bar (`819–876 MiB` idle, `890.1 MiB` under concurrent 1 MB log queries, `1.19 GB` image, `~17s` startup) and exposed unauthenticated non-MCP HTTP routes on the gateway listener. Candidate A is **rejected**, and **Candidate B: Custom Thin Go Sidecar** is **deferred** pending a concrete single-endpoint requirement; [Option 1](./dozzle-integration-option1-side-by-side.md) is the recommended path forward for issue #37 (see [Phase 0 Spike Decision Matrix](#phase-0-spike-decision-matrix) and [issue #37 comment 8172809652](https://github.com/rocha-marcosm/container-lifecycle/issues/37#issuecomment-8172809652)).

## The Problem

Operators running `container-lifecycle` and Dozzle together on the same host may want three stack-level capabilities that two direct MCP endpoints do not provide:

*   **Single MCP client configuration:** One `/mcp` URL and one auth token instead of registering two MCP servers per client.
*   **Internal-only backend exposure:** Keeping `container-lifecycle`'s `/mcp` and Dozzle's `/api/mcp` off published host ports so only the gateway binds `127.0.0.1:8080`.
*   **Deduplicated tool discovery:** Hiding Dozzle's `list_containers` and `list_hosts` so agents see one `list_containers` tool (`container-lifecycle`'s) alongside Dozzle's log and stats tools.

Embedding a Dozzle proxy inside `container-lifecycle` was ruled out because it reverses `container-lifecycle`'s "Logs/stats" Non-Goal, adds stateful upstream coupling to a stateless server, and mixes third-party credentials into the `docker.sock` container (see [Alternative A](#alternative-a-in-process-dozzle-mcp-proxy-inside-container-lifecycle)). Extracting aggregation into a socketless gateway container keeps `container-lifecycle` unchanged.

## Goals

*   Require no Go code changes, no new environment variables, and no third-party credentials inside `container-lifecycle`.
*   Expose a single authenticated Streamable HTTP `/mcp` endpoint on `127.0.0.1:8080` via a socketless MCP gateway container (no `/var/run/docker.sock` mount).
*   Keep `container-lifecycle` and `dozzle` on a user-defined Docker bridge network (`mcp-internal`) with no published host ports required for MCP traffic (optional Dozzle Web UI port publishing shares port `8080` with `/api/mcp` unless filtered externally).
*   Aggregate `container-lifecycle`'s tools (8 default, or 9 with `ENABLE_EXEC=true`) with Dozzle's three read-only log/stats tools (`get_container_logs`, `search_container_logs`, `get_container_stats`), filtering out Dozzle's `list_containers` and `list_hosts`.
*   Preserve independent `container-lifecycle` process health: Dozzle restarts or crashes never affect `container-lifecycle`'s `/healthz` or in-flight `update_container` swaps, and gateway timeouts for `container-lifecycle` never cut off long-running updates or `exec_container` calls.
*   Protect `dozzle` and `mcp-gateway` from accidental agent mutation by listing both container names in `container-lifecycle`'s `DENY_LIST`.

## Non-Goals

*   Modifying `container-lifecycle`'s Go source code, tool schemas, `/healthz` contract, or documented "Logs/stats" Non-Goal in [README.md](../../README.md) and [docs/designs/container-lifecycle.md](./container-lifecycle.md).
*   Re-implementing Dozzle's log parsing, log search, or rolling stats collection.
*   Enforcing `DENY_LIST` or secret/token regex redaction on Dozzle's read-only log and stats tools.
*   Supporting multi-host Dozzle discovery or tool-name aliasing inside the gateway (`multi-host/Swarm` is a Non-Goal in [README.md](../../README.md); operators who later attach remote hosts to centralized Dozzle should register centralized Dozzle directly in their MCP client).
*   Per-token read-only vs. mutating RBAC or database-backed virtual keys inside the gateway (operators who require separate read-only vs. mutating tokens should use [Option 1](./dozzle-integration-option1-side-by-side.md)).
*   Using [`agentgateway`](https://agentgateway.dev/) or [`TBXark/mcp-proxy`](https://github.com/TBXark/mcp-proxy) (see [Alternatives Considered](#alternatives-considered)).

## Open Questions

*   **Question 1 (Gateway Runtime Selection — Resolved 2026-12-29):** **Candidate A: LiteLLM Proxy** (`ghcr.io/berriai/litellm:v1.115.1`) **failed** the Phase 0 resource-footprint threshold (`819–876 MiB` idle vs. `<= 512 MiB` hard pass bar) and is rejected. **Candidate B: Custom Thin Go Sidecar** (`rocha-marcosm/mcp-gateway`) is deferred rather than built speculatively because Option 3 removes only one client MCP config entry and `914` bytes (~228 tokens) of duplicate discovery schemas.
*   **Question 2 (LiteLLM Tool Name Prefixing & Parameter Asymmetry — Answered 2026-12-29):** LiteLLM `v1.115.1` **does** prepend `<server_name>-` prefixes to all aggregated tool names (`container_lifecycle-list_containers`, `container_lifecycle-stop_container`, `dozzle-get_container_logs`, `dozzle-get_container_stats`, `dozzle-search_container_logs`, etc.). `initialize.instructions` also passed through Dozzle's instruction string.

## Critical User Journeys (CUJs)

### CUJ 1: Single-Endpoint Compose Deployment With Internal-Only Backends

*   **Given:** A Docker host with `/var/run/docker.sock` and a `.env` file containing `DOCKER_GID` (from `stat -c '%g' /var/run/docker.sock`), `GATEWAY_AUTH_TOKEN` (`sk-` prefixed for LiteLLM), and `LIFECYCLE_AUTH_TOKEN`.
*   **When:** The operator runs `docker compose up -d` using the gateway Compose stack.
*   **Then:** Only `mcp-gateway` publishes a loopback MCP port (`127.0.0.1:8080`), while `container-lifecycle` and `dozzle` publish no host ports and communicate only over `mcp-internal`. An MCP client configured with one URL and `GATEWAY_AUTH_TOKEN` discovers 11 tools (8 lifecycle + 3 Dozzle log/stats; 12 with `ENABLE_EXEC=true`), with Dozzle's `list_containers` and `list_hosts` excluded.

### CUJ 2: Deduplicated Agent Debugging Loop With Control-Plane Protection

*   **Given:** A local agent on the Docker host (or a remote LAN agent via SSH tunnel / operator-managed TLS reverse proxy) is connected to `http://127.0.0.1:8080/mcp`, and `container-lifecycle`'s `DENY_LIST` includes `dozzle,mcp-gateway` (while `container-lifecycle` self-protects automatically).
*   **When:** The agent calls `list_containers` (routed to `container-lifecycle`), passes a returned 12-char container short ID to `get_container_logs` / `search_container_logs` / `get_container_stats` (routed to Dozzle), invokes `restart_container` or `update_container` on the target app, and mistakenly attempts `stop_container` on `dozzle` or `mcp-gateway`.
*   **Then:** Target app diagnosis and lifecycle mutations succeed through one endpoint, while mutating calls against `dozzle`, `mcp-gateway`, or `container-lifecycle` itself are refused with `IsError: true`.

### CUJ 3: Upstream Outage Isolation & Recovery

*   **Given:** The Compose stack is running and `dozzle` is stopped, slow to boot, or restarted during an upgrade.
*   **When:** An agent calls `get_container_logs` while Dozzle is down, calls `list_containers` or `restart_container` on `container-lifecycle`, and later retries `get_container_logs` after Dozzle returns.
*   **Then:** The log call returns an MCP tool error (`IsError: true`) naming the unreachable upstream, `container-lifecycle` tools and `docker exec container-lifecycle /container-lifecycle -healthcheck` remain healthy, and subsequent log calls succeed once Dozzle recovers without restarting `container-lifecycle`.

## Technical Plan (Architecture)

### High-Level Architecture

Option 3 places a socketless **external MCP gateway** container (`mcp-gateway`, no `/var/run/docker.sock` mount) in front of `container-lifecycle` and `dozzle` on a standard user-defined Docker bridge network (`mcp-internal`). Only `mcp-gateway` publishes a host loopback port (`127.0.0.1:8080`). Neither `container-lifecycle` nor `dozzle` publishes host ports for MCP traffic.

```text
+-------------------------------------------------------------------+
| Local Agent on Docker Host                                        |
| (or Remote LAN Agent via SSH Tunnel / External TLS Reverse Proxy) |
+-------------------------------+-----------------------------------+
                                |
                                | POST /mcp (Single Streamable HTTP endpoint)
                                | Authorization: Bearer $GATEWAY_AUTH_TOKEN
                                | (127.0.0.1:8080)
                                v
+-------------------------------------------------------------------+
| mcp-gateway (Socketless — NO /var/run/docker.sock mount)          |
|  - Primary candidate: LiteLLM Proxy (config.yaml, port 4000)      |
|  - Fallback if spike fails: Companion Go repo (distroless)        |
|  - Exposes 11 tools (12 w/ ENABLE_EXEC=true):                     |
|      * container-lifecycle: all 8/9 tools (owns list_containers)  |
|      * dozzle: get_container_logs, search_container_logs,         |
|                get_container_stats                                |
|      * Hidden from dozzle: list_containers, list_hosts            |
+----------------+---------------------------------+----------------+
                 |                                 |
      User-defined Docker bridge (mcp-internal — no backend host ports)
                 |                                 |
   POST http://container-lifecycle:8080/mcp   POST http://dozzle:8080/api/mcp
   Bearer: $LIFECYCLE_AUTH_TOKEN              No auth on internal bridge
                 |                            (optional DOZZLE_AUTH_PROVIDER)
                 v                                 v
+----------------------------------+  +----------------------------------+
| container-lifecycle (unchanged)  |  | dozzle (amir20/dozzle:v11.6.7)   |
|  - container_name:               |  |  - container_name: dozzle        |
|      container-lifecycle         |  |  - DOZZLE_ENABLE_MCP=true        |
|  - Self-protected + DENY_LIST:   |  |  - cap_drop: [ALL], no-new-privs |
|      "dozzle,mcp-gateway"        |  |  - Native 1 MB MCP log cap       |
|  - AUTH_TOKEN required (:8080)   |  |  - Optional Web UI port          |
|  - /healthz (process-only)       |  |    127.0.0.1:8081:8080 (shares   |
+----------------+-----------------+  |    8080 with /api/mcp locally)   |
                 |                    +----------------+-----------------+
                 | /var/run/docker.sock:ro             | /var/run/docker.sock:ro
                 +------------------+------------------+
                                    v
                     +-----------------------------+
                     | Host Docker Engine Daemon   |
                     +-----------------------------+
```

### Runtime-Agnostic Gateway Contract

Any gateway runtime selected after Phase 0 must satisfy six invariants:

1.  **Unmodified `container-lifecycle`:** `container-lifecycle` runs its unmodified image on `mcp-internal` with no published host ports. Because it listens on `:8080` (non-loopback inside the container), `AUTH_TOKEN` (`$LIFECYCLE_AUTH_TOKEN`) remains mandatory on every internal request from `mcp-gateway`.
2.  **Control-plane `DENY_LIST` protection:** `container-lifecycle` auto-protects its own container via `DetectSelfID` and enforces `DENY_LIST: "dozzle,mcp-gateway"` against exact normalized container names (`container_name: dozzle` and `container_name: mcp-gateway`), preventing agents from stopping or removing the gateway or log provider.
3.  **Tool aggregation & deduplication:** All `container-lifecycle` tools (8 default, or 9 with `ENABLE_EXEC=true`) pass through unmodified; `container-lifecycle` is the sole provider of `list_containers` and `get_container`. Only Dozzle's `get_container_logs`, `search_container_logs`, and `get_container_stats` are exposed; Dozzle's `list_containers` and `list_hosts` are filtered out. Per [Dozzle's MCP guide](https://dozzle.dev/guide/mcp), Dozzle accepts 12-char short container IDs (matching `container-lifecycle`'s `list_containers` output) in `container_id`.
4.  **Per-upstream timeout contract:** `container-lifecycle` sets `WriteTimeout: 0` because synchronous `update_container` runs an image pull, a 10s stop, a detached post-stop swap (recreate + 10s stability window + up to 120s healthcheck, 5-minute safety cap), and `exec_container` allows timeouts up to 300s. The gateway must therefore use **per-upstream timeouts**: a short timeout (e.g., `30s`) for Dozzle calls, and a long timeout (`>= 360s`, plus unbounded gateway HTTP `WriteTimeout`) for `container-lifecycle` calls so updates and exec calls are never cut off mid-flight.
5.  **Failure & memory isolation:** `container-lifecycle`'s `/healthz` remains process-only (`200 OK`) and independent of gateway/Dozzle state. Dozzle natively caps MCP log responses at `1 MB` ([Dozzle MCP guide](https://dozzle.dev/guide/mcp)), and `mcp-gateway` sets an explicit Docker `mem_limit` so log buffering occurs outside `container-lifecycle`'s process memory. Note that because `container-lifecycle` publishes no host ports, a gateway crash or OOM still severs agent access to both backends until `mcp-gateway` restarts (see [Risks & Mitigations](#risks--mitigations)).
6.  **Credential & network boundary:**
    *   In the default internal-only topology, `.env` holds two distinct tokens: `GATEWAY_AUTH_TOKEN` (client → gateway; `sk-` prefixed for LiteLLM) and `LIFECYCLE_AUTH_TOKEN` (gateway → `container-lifecycle`). Because `dozzle` sits solely on `mcp-internal` with `DOZZLE_AUTH_PROVIDER` unset (`none`), Dozzle ignores `DOZZLE_MCP_TOKEN` and uses `auth_type: none` over the internal bridge.
    *   If an operator uncomments Dozzle's optional loopback Web UI port (`127.0.0.1:8081:8080`), Dozzle serves both the Web UI and `/api/mcp` on port `8080`; enable `DOZZLE_AUTH_PROVIDER=simple` (with `users.yml`) + `DOZZLE_MCP_TOKEN` (≥32 chars) if authenticated `/api/mcp` is required on loopback.
    *   Upstream tokens stay inside `mcp-gateway` and must never appear in gateway logs or MCP error payloads.

### Shortlisted Gateway Candidates (Gated on Phase 0 Spike)

#### Candidate A: LiteLLM Proxy (`ghcr.io/berriai/litellm`, Tested First)

*   **Mechanism:** Mounts a read-only `examples/litellm-mcp-config.yaml` using LiteLLM's native `mcp_servers` block (documented in [Dozzle's MCP guide](https://dozzle.dev/guide/mcp) and [LiteLLM MCP docs](https://docs.litellm.ai/docs/mcp)):
    *   Listens on container port `4000` (mapped to `127.0.0.1:8080:4000`, or run with `--port 8080`), started with `command: ["--config", "/app/config.yaml"]`.
    *   Enforces inbound static bearer auth via `general_settings.master_key: os.environ/GATEWAY_AUTH_TOKEN` (`sk-` prefix required by LiteLLM, `store_model_in_db: false`, `model_list: []` — verified working in `v1.115.1`).
    *   Registers `container_lifecycle` (`url: http://container-lifecycle:8080/mcp`, `transport: http`, `auth_type: bearer_token`, `auth_value: os.environ/LIFECYCLE_AUTH_TOKEN`, `timeout: 360`) and `dozzle` (`url: http://dozzle:8080/api/mcp`, `transport: http`, `auth_type: none`, `disallowed_tools: ["list_containers", "list_hosts"]`, `timeout: 30`). Per-upstream `timeout` was verified in `litellm/proxy/mcp_server/mcp_server_manager.py` (L3241, L7523; defaults to `MCP_CLIENT_TIMEOUT` = `60s` when omitted).
*   **Measured Trade-offs (`v1.115.1`, 2026-12-29):** No custom Go code to write or maintain, documented in Dozzle's MCP guide, and built-in static bearer auth without a database. However, the image is `1.19 GB` (`1,189,509,334` bytes, `USER 65532:65532`), cold startup takes `~17s`, idle RAM is `819–876 MiB` (`gc.freeze pinned 2309310 startup objects`; `890.1 MiB` under 3 concurrent 1 MB log queries), tool names are prefixed (`container_lifecycle-*`, `dozzle-*`), unauthenticated non-MCP routes (`/openapi.json`, `/ui/`, `/health/readiness`, `/.well-known/oauth-protected-resource/mcp`) return HTTP `200`, unclosed MCP sessions trigger `subscriptions.py` `Caller subscription limit reached` tracebacks, and there is no `http.NewCrossOriginProtection()`. **Rejected in Phase 0.**

#### Candidate B: Custom Thin Go MCP Aggregator Sidecar (Fallback Companion Repo Only If Candidate A Fails Phase 0)

*   **Mechanism:** If Candidate A fails any hard Phase 0 pass bar (for example, RAM ceiling, broken long-running `update_container`, stripped `ToolAnnotations`, or unacceptable restart recovery), design and build a dedicated minimal Go static binary on `gcr.io/distroless/static-debian12` in a **separate companion repository** (for example, `rocha-marcosm/mcp-gateway`) with no `/var/run/docker.sock` mount.
*   **Contract requirements if triggered (designed in companion repo):** Preserve bare unprefixed tool names, enforce `http.NewCrossOriginProtection()` + constant-time bearer auth, set per-upstream timeouts (`30s` Dozzle, `>= 360s` `container-lifecycle`) and independent per-upstream concurrency caps, configure `*http.Client.CheckRedirect` to refuse cross-host redirects, wrap upstream response bodies in a bounded `io.ReadCloser` (reading `maxBytes+1` to return an explicit `IsError: true` on overflow), register proxied tools via `(*mcp.Server).AddTool` with a defined degraded-startup `tools/list` strategy, and target `<30 MiB` idle RSS (~15 MB image).
*   **Trade-offs:** Small footprint, full control over HTTP hardening and bare tool names, and per-upstream timeout/memory bounds; adds permanent maintenance of a second Go repository, CI pipeline, and upstream Dozzle MCP compatibility.

### Phase 0 Spike Decision Matrix

Tested **Candidate A (`ghcr.io/berriai/litellm:v1.115.1`)** on 2026-12-29 against `container-lifecycle:local` and `amir20/dozzle:v11.6.7` on Linux `x86_64` (Docker `29.10.2`, published port remapped from `8080` to `127.0.0.1:18082`). Full evidence is recorded in [issue #37 comment 8172773766](https://github.com/rocha-marcosm/container-lifecycle/issues/37#issuecomment-8172773766).

| Criterion | Hard Pass Bar (Candidate A) | Measured Result (`v1.115.1`) | Verdict |
| --- | --- | --- | --- |
| **Resource footprint** | Idle RSS `<= 512 MiB` and peak RSS `<= 1 GiB` (`mem_limit: 1g`) under concurrent 5-minute log queries | **819–876 MiB idle** (80–86% of `mem_limit: 1g`), **890.1 MiB** under 3 concurrent 1 MB log queries (`1,048,660` bytes each from a 15,000-line / ~1.5 MB container). Image: **1.19 GB**. Cold startup: **17s**. (`container-lifecycle` ~7 MiB; `dozzle` ~13 MiB idle / 41 MiB under load) | **FAIL** |
| **Tool catalog, naming & annotations** | `tools/list` returns 11 tools (12 w/ `ENABLE_EXEC=true`), hides Dozzle's `list_containers` and `list_hosts`, preserves `ToolAnnotations`, and agents invoke tools on first attempt without retry loops | **11 tools** (`8` lifecycle + `3` Dozzle). `disallowed_tools` hid both tools and blocked direct calls (`isError: true`). `ToolAnnotations` preserved verbatim. **Prefixed names:** `container_lifecycle-*`, `dozzle-*`. `initialize.instructions` echoed Dozzle's instruction string | **PASS** (prefixing caveat) |
| **Cross-server ID handoff** | 12-char short ID from `container-lifecycle`'s `list_containers` succeeds directly in Dozzle's `get_container_logs` and `get_container_stats` | `46896892aee4` from `container_lifecycle-list_containers` succeeded in `dozzle-get_container_logs`, `dozzle-get_container_stats`, and `dozzle-search_container_logs` | **PASS** |
| **Long-running lifecycle calls** | A `>60s` `update_container` call completes without gateway timeout | Per-upstream `timeout` verified in `mcp_server_manager.py` (L3241, L7523; defaults to `60s`). Synthetic `slow_mock-slow_tool` (`timeout: 120`, sleep `70s`) returned `slept 70s` (`isError: false`, `Restarts=0`) | **PASS** |
| **Boot race & restart recovery** | Starting with `dozzle` stopped, or running `docker compose restart dozzle`, keeps lifecycle tools healthy and recovers Dozzle tools without restarting `container-lifecycle` or `mcp-gateway` | Cold boot w/ `dozzle` stopped returned 9 tools (lifecycle + mock), `container_lifecycle-list_containers` returned `isError: False`; starting `dozzle` exposed all 12 tools with no restart. Runtime stop returned `isError: true` (`ConnectError: [Errno -2] Name or service not known` — does not name `dozzle`); restarting `dozzle` recovered cleanly with zero gateway/CL restarts | **PASS** (minor error-message gap) |
| **Auth & secret hygiene** | Unauthenticated `/mcp` returns `401`; `GATEWAY_AUTH_TOKEN` and `LIFECYCLE_AUTH_TOKEN` never appear in gateway stdout logs or MCP error responses | Unauthenticated `POST /mcp` returned HTTP `401`. Neither token appeared in `docker logs` or outage error payloads | **PASS** |

## Alternatives Considered

### Alternative A: In-Process Dozzle MCP Proxy Inside `container-lifecycle`

*   **Pros:** Eliminates the third gateway container while delivering one `/mcp` endpoint and deduplicated `list_containers`.
*   **Cons:** Reverses `container-lifecycle`'s documented "Logs/stats" Non-Goal; forces hardcoded static schemas onto a stateless (`Stateless: true`) server to survive degraded startup (because stateless HTTP cannot push `notifications/tools/list_changed`); stores third-party credentials inside the `docker.sock` container; couples log buffering into the same process running `WriteTimeout: 0` detached `update_container` swaps; and breaks once remote hosts join centralized Dozzle.
*   **Reason for Rejection:** Violates `container-lifecycle`'s single-purpose boundary and mixes upstream protocol/credential maintenance into the privileged `docker.sock` container.

### Alternative B: Re-Implement Dozzle's Logs and Stats Natively Inside `container-lifecycle`

*   **Pros:** Removes runtime dependency on Dozzle's MCP endpoint altogether.
*   **Cons:** Duplicates Dozzle's log-level detection, JSON parsing, multi-line grouping, log search, and ~5-minute rolling stats collector while Dozzle already runs in the Compose stack for its Web UI.
*   **Reason for Rejection:** Duplicates Dozzle's core engine and ongoing maintenance while Dozzle is already deployed in the stack.

### Alternative C: L7 Reverse Proxy Stack (Option 2 — Single Host Port, Two Paths)

*   **Pros:** Lightweight reverse proxy keeps backend ports off the host, terminates TLS, and preserves separate per-path bearer tokens.
*   **Cons:** Does not merge tools into one `/mcp` endpoint or filter out Dozzle's duplicate `list_containers` and `list_hosts`.
*   **Reason for Rejection:** Adds a third container without delivering single-endpoint tool aggregation and deduplication.

### Alternative D: `agentgateway` as the Option 3 Gateway Runtime

*   **Pros:** Small, database-free Rust static binary with Streamable HTTP multiplexing and CEL `mcpAuthorization` tool filtering ([agentgateway](https://agentgateway.dev/)).
*   **Cons:** Younger standalone YAML config schema; inbound authentication centers on OAuth/JWT (`mcpAuthentication`) rather than simple static bearer tokens without an external identity provider or extra reverse proxy.
*   **Reason for Rejection:** OAuth/JWT-centric inbound auth and evolving YAML schema add unnecessary friction for a local static-token LAN Compose stack compared to LiteLLM's Dozzle-documented static `master_key` config or a thin Go sidecar.

### Alternative E: `TBXark/mcp-proxy` as the Option 3 Gateway Runtime

*   **Pros:** Lightweight Go binary supporting `streamable-http`, static bearer tokens, and `toolFilter` blocklists ([TBXark/mcp-proxy](https://github.com/TBXark/mcp-proxy)).
*   **Cons:** Exposes each upstream server on its own per-server URL path (`/<serverName>/mcp`) rather than aggregating multiple upstreams into one `/mcp` endpoint.
*   **Reason for Rejection:** Does not satisfy Option 3's single `/mcp` endpoint aggregation requirement.

*(Companion choice: [Option 1 — Side-by-Side Compose Stack](./dozzle-integration-option1-side-by-side.md) is retained as the lower-footprint alternative when two client MCP entries and separate read-only vs. mutating tokens are preferred over single-endpoint deduplication.)*

## Risks & Mitigations

| Risk | Impact | Mitigation |
| --- | --- | --- |
| **Gateway as a single point of failure (SPOF)** | Because `container-lifecycle` publishes no host ports, a gateway crash, OOM kill, or bad config reload severs agent access to both Dozzle and `container-lifecycle`. | Set `restart: unless-stopped` and an explicit `mem_limit` (`1g` LiteLLM / `128m` Go sidecar), rely on Dozzle's native 1 MB MCP answer cap, and verify degraded/restart behavior in Phase 0. Operators who cannot tolerate a gateway SPOF should use [Option 1](./dozzle-integration-option1-side-by-side.md). |
| **Gateway compromise / token-holder blast radius** | Although `mcp-gateway` mounts no `/var/run/docker.sock`, it holds `LIFECYCLE_AUTH_TOKEN`, so compromising the gateway grants access to `container-lifecycle`'s guardrailed tool surface and unredacted Dozzle logs. | Bind `mcp-gateway` strictly to `127.0.0.1:8080`, never log upstream tokens, and restrict `container-lifecycle` with `DENY_LIST: "dozzle,mcp-gateway"`. |
| **Single-token permission collapse** | Under one `GATEWAY_AUTH_TOKEN`, every gateway client receives both read-only Dozzle access and mutating lifecycle authority. | Restrict gateway access to trusted agents (matching `README.md`'s trust model). Operators needing separate read-only vs. mutating tokens should use [Option 1](./dozzle-integration-option1-side-by-side.md). |
| **Plaintext LAN exposure** | Re-binding `127.0.0.1:8080` to a LAN interface sends `GATEWAY_AUTH_TOKEN` and unredacted container logs over plaintext HTTP. | Bind `127.0.0.1:8080` by default; require an external TLS-terminating reverse proxy or SSH tunnel for remote LAN agents. |
| **Candidate A (LiteLLM) wider HTTP surface, tight headroom & missing `CrossOriginProtection`** | Measured on `v1.115.1`: `/openapi.json`, `/ui/`, `/health/readiness`, and `/.well-known/oauth-protected-resource/mcp` all return HTTP `200` unauthenticated on the MCP listener; idle RSS (`819–876 MiB`) leaves only ~134–205 MiB headroom under `mem_limit: 1g` (an incidental `docker exec` Python import hit exit `137`); unclosed sessions emit `subscriptions.py` tracebacks (`Caller subscription limit reached`). LiteLLM also does not use Go's `http.NewCrossOriginProtection()`. | Keep `127.0.0.1:8080` loopback-only (or behind a reverse proxy allowing only `/mcp` with Origin checks). Candidate A was rejected in Phase 0; use [Option 1](./dozzle-integration-option1-side-by-side.md) instead. |
| **Unreachable internal Dozzle links in MCP log responses** | Per [Dozzle's MCP guide](https://dozzle.dev/guide/mcp), Dozzle constructs log deep-links from the host header it receives (`http://dozzle:8080/...`), which browsers outside Docker cannot open. | Document that browser log deep-links from proxied MCP responses are internal Docker URLs unless the operator configures a reverse proxy forwarding `Host`/`X-Forwarded-Host` and `X-Forwarded-Proto`. |

## Non-Functional Requirements

*   **Security & Privacy:** `mcp-gateway` mounts no `/var/run/docker.sock` and binds only `127.0.0.1:8080`. `GATEWAY_AUTH_TOKEN` and `LIFECYCLE_AUTH_TOKEN` are distinct secrets, never logged or echoed in MCP errors. `DENY_LIST` on `container-lifecycle` includes `dozzle,mcp-gateway`. Because Dozzle logs are unredacted and may contain application secrets, restrict gateway access to agents trusted with host-wide log visibility.
*   **Performance, Latency & Resource Footprint:** Adds one local Docker bridge hop plus gateway JSON-RPC processing latency (to be measured in Phase 0; material for Python-based LiteLLM vs. native Go) and removes two duplicate discovery tool schemas (`list_containers`, `list_hosts`). `mcp-gateway` sets an explicit Docker `mem_limit` (`1g` for Candidate A; `128m` for Candidate B) and per-upstream request timeouts (`30s` Dozzle; `>= 360s` `container-lifecycle`).
*   **Rollout & Rollback:** `container-lifecycle` itself is unchanged. Adopting Candidate A adds Compose services and a YAML config file (adopting Candidate B additionally requires building and maintaining a separate Go companion repository). Rolling back to [Option 1](./dozzle-integration-option1-side-by-side.md) or standalone `container-lifecycle` requires removing `mcp-gateway` from Compose, re-publishing loopback host ports on `container-lifecycle` (and `dozzle` for Option 1), and updating the MCP client config, with no persistent state migration.

--------------------------------------------------------------------------------

## Additional Resources

*   [README.md](../../README.md)
*   [docs/designs/container-lifecycle.md](./container-lifecycle.md)
*   [docs/designs/dozzle-integration-option1-side-by-side.md](./dozzle-integration-option1-side-by-side.md)
*   [examples/compose-example.yaml](../../examples/compose-example.yaml)
*   [GitHub issue #37](https://github.com/rocha-marcosm/container-lifecycle/issues/37)
*   [Dozzle MCP Documentation](https://dozzle.dev/guide/mcp)
*   [LiteLLM MCP Gateway Documentation](https://docs.litellm.ai/docs/mcp)
*   [agentgateway](https://agentgateway.dev/)
*   [TBXark/mcp-proxy](https://github.com/TBXark/mcp-proxy)

## Future Improvements

*   **Multi-host Dozzle:** If remote hosts are later attached to centralized Dozzle, connect centralized Dozzle directly as a separate MCP server in the client (keeping single-host `container-lifecycle` decoupled) rather than adding multi-host tool-aliasing complexity to the gateway.
*   **Scoped read-only vs. mutating access:** If a separate read-only agent is added later, grant it direct access via [Option 1](./dozzle-integration-option1-side-by-side.md) rather than introducing a Postgres database into the gateway stack.

--------------------------------------------------------------------------------

## Detailed Implementation Plan

Option 3 requires no modifications to `container-lifecycle`'s Go source code, `go.mod`, `Dockerfile`, or existing CI workflows. Implementation starts with **Phase 0 (Live Spike)** testing Candidate A first; only after Phase 0 confirms Candidate A (or triggers Candidate B in a separate companion repo) do Phases 1 and 2 execute.

### Phase 0: Live Spike (Completed 2026-12-29 — Candidate A Failed)

Executed the throwaway local Compose spike running `container-lifecycle:local` and `amir20/dozzle:v11.6.7` behind `ghcr.io/berriai/litellm:v1.115.1` on bridge network `mcp-internal` (host port remapped to `127.0.0.1:18082:4000`). Evidence is recorded in [issue #37 comment 8172773766](https://github.com/rocha-marcosm/container-lifecycle/issues/37#issuecomment-8172773766), side-by-side comparison in [comment 8172774031](https://github.com/rocha-marcosm/container-lifecycle/issues/37#issuecomment-8172774031), and recommendation/justification in [comment 8172809652](https://github.com/rocha-marcosm/container-lifecycle/issues/37#issuecomment-8172809652).

**Decision Gate Outcome:**
*   **Candidate A (LiteLLM `v1.115.1`):** **Rejected** — failed the `<= 512 MiB` idle RSS hard pass bar (`819–876 MiB` idle, `890.1 MiB` under concurrent 1 MB log queries, `1.19 GB` image, `~17s` startup), prefixed tool names (`container_lifecycle-*`, `dozzle-*`), and served unauthenticated `/openapi.json`, `/ui/`, `/health/readiness`, and `/.well-known/oauth-protected-resource/mcp` on the MCP port.
*   **Candidate B (Companion Go repo `rocha-marcosm/mcp-gateway`):** **Deferred** — Phases 1 and 2 below are not being executed. Removing one client MCP config entry and `914` bytes (~228 tokens) of duplicate discovery schemas does not justify maintaining a second Go repository, single-token permission collapse, and a gateway SPOF. Ship [Option 1](./dozzle-integration-option1-side-by-side.md) instead, and revisit Candidate B only if a concrete single-endpoint requirement emerges.

### Phase 1: Compose Stack, Gateway Config & Live Verification (Path A — LiteLLM)

#### 1. `examples/compose-dozzle-gateway-example.yaml` (Create)

*   **Type / Scope:** Co-located Docker Compose stack with socketless external MCP gateway
*   **Proposed Changes:**
    *   Define a standard user-defined Docker bridge network (`mcp-internal`, without `internal: true` so `mcp-gateway` can publish `127.0.0.1:8080:4000` reliably while backends publish no host ports).
    *   Define `container-lifecycle`: mirrors [examples/compose-example.yaml](../../examples/compose-example.yaml) verbatim (including `restart: unless-stopped`), adding `container_name: container-lifecycle`, `AUTH_TOKEN: "${LIFECYCLE_AUTH_TOKEN:?set LIFECYCLE_AUTH_TOKEN in .env (generate: openssl rand -hex 32)}"`, `DENY_LIST: "dozzle,mcp-gateway"` (with comment to append other critical containers), `networks: [mcp-internal]`, and **no `ports:`**.
    *   Define `dozzle`: `image: amir20/dozzle:v11.6.7`, `container_name: dozzle`, `cap_drop: [ALL]`, `security_opt: [no-new-privileges:true]`, `/var/run/docker.sock:/var/run/docker.sock:ro`, `DOZZLE_ENABLE_MCP: "true"`, `restart: unless-stopped`, `networks: [mcp-internal]`, and **no `ports:`** by default (with a commented optional `127.0.0.1:8081:8080` Web UI block explaining that exposing port `8081` also exposes `/api/mcp` directly on loopback without gateway filtering, and advising `DOZZLE_AUTH_PROVIDER=simple` + `DOZZLE_MCP_TOKEN` if enabled).
    *   Define `mcp-gateway`: pinned `ghcr.io/berriai/litellm:<phase0-pinned-tag>`, `container_name: mcp-gateway`, **no `/var/run/docker.sock` mount**, `ports: ["127.0.0.1:8080:4000"]`, `mem_limit: 1g`, `command: ["--config", "/app/config.yaml"]`, read-only bind mount `./litellm-mcp-config.yaml:/app/config.yaml:ro`, `environment:` passing `GATEWAY_AUTH_TOKEN: "${GATEWAY_AUTH_TOKEN:?set GATEWAY_AUTH_TOKEN in .env (generate: echo sk-$(openssl rand -hex 32))}"` and `LIFECYCLE_AUTH_TOKEN: "${LIFECYCLE_AUTH_TOKEN:?set LIFECYCLE_AUTH_TOKEN in .env}"`, `restart: unless-stopped`, and `networks: [mcp-internal]`.

#### 2. `examples/litellm-mcp-config.yaml` (Create)

*   **Type / Scope:** LiteLLM MCP gateway configuration mounted read-only into `mcp-gateway`
*   **Proposed Changes:**
    *   Set `model_list: []`, `general_settings.master_key: os.environ/GATEWAY_AUTH_TOKEN`, `general_settings.store_model_in_db: false`, and LiteLLM telemetry/verbose-log suppression flags verified in Phase 0.
    *   Configure `mcp_servers.container_lifecycle` (`url: http://container-lifecycle:8080/mcp`, `transport: http`, `auth_type: bearer_token`, `auth_value: os.environ/LIFECYCLE_AUTH_TOKEN`, request timeout `>= 360s`).
    *   Configure `mcp_servers.dozzle` (`url: http://dozzle:8080/api/mcp`, `transport: http`, `auth_type: none`, `disallowed_tools: ["list_containers", "list_hosts"]`, request timeout `30s`).

**Phase 1 Checkpoint:** Run all Compose and Live Stack Validation checks in [Verification Plan](#verification-plan) before updating `README.md`.

### Phase 2: Operator Documentation & Final Hygiene Check

#### 3. `README.md` (Modify)

*   **Type / Scope:** Operator documentation
*   **Proposed Changes:**
    *   Add an H3 section `### Single-endpoint Compose stack (MCP gateway)` under `## Quick start` (after `### Hardened deployment`, or after `### Using alongside Dozzle` if present), linking to `examples/compose-dozzle-gateway-example.yaml` and `examples/litellm-mcp-config.yaml` (and contrasting with `examples/compose-dozzle-example.yaml` by filename rather than internal option numbers).
    *   Document `.env` generation (`DOCKER_GID` via `stat -c '%g' /var/run/docker.sock`, `LIFECYCLE_AUTH_TOKEN` via `openssl rand -hex 32`, `GATEWAY_AUTH_TOKEN` with `sk-` prefix), the single-entry MCP client JSON example (`http://127.0.0.1:8080/mcp`, `Authorization: Bearer <your-gateway-token>`), the single-token trade-off (one token grants both read-only Dozzle and mutating lifecycle access), and the loopback-only bind / external TLS proxy note.
    *   Leave `## Configuration` (7 environment variables), `## Tools` (8 default, 9 with `ENABLE_EXEC=true`), and `## Non-goals` ("Logs/stats/file tools") unchanged.

**Phase 2 Checkpoint:** Confirm `git diff --stat` modifies zero Go source files, `go.mod`, `Dockerfile`, `examples/compose-example.yaml`, or `.github/workflows/`.

### Verification Plan

*   **Compose Schema & Fail-Fast Interpolation Validation:**
    *   Run `docker compose --env-file <temp.env> -f examples/compose-dozzle-gateway-example.yaml config` and confirm exit `0` and zero `ports:` on `container-lifecycle` and `dozzle`.
    *   Confirm omitting any of `DOCKER_GID`, `GATEWAY_AUTH_TOKEN`, or `LIFECYCLE_AUTH_TOKEN` causes `docker compose config` to exit non-zero.
*   **Live Stack Validation:** Start the 3-container stack and verify:
    *   `docker ps` confirms only `127.0.0.1:8080` is published by the stack.
    *   Unauthenticated `POST http://127.0.0.1:8080/mcp` returns HTTP `401`.
    *   Authenticated `tools/list` returns 11 tools (and 12 when `ENABLE_EXEC=true` is enabled on `container-lifecycle`), with Dozzle's `list_containers` and `list_hosts` absent and `ToolAnnotations` intact.
    *   Read tool calls (`list_containers`, `get_container_logs`, `search_container_logs`, `get_container_stats` — using the tool names confirmed in Phase 0, prefixed if applicable) succeed using a 12-char short ID returned by `list_containers`.
    *   Mutating `stop_container` calls targeting `dozzle` and `mcp-gateway` both return `IsError: true` (blocked by `DENY_LIST`) and leave both containers running.
    *   Cold-boot degraded startup (`docker compose up -d container-lifecycle mcp-gateway` with `dozzle` stopped) and runtime restart (`docker compose stop dozzle` → `list_containers` succeeds and `docker exec container-lifecycle /container-lifecycle -healthcheck` exits `0` → `docker compose start dozzle` → `get_container_logs` succeeds without restarting `container-lifecycle` or `mcp-gateway`).
    *   Wide `get_container_logs` query against a noisy container stays within `mem_limit: 1g` without OOM-killing `mcp-gateway` or interrupting `container-lifecycle`.
    *   Runtime logs (`docker logs mcp-gateway`) and upstream outage MCP error payloads contain neither `GATEWAY_AUTH_TOKEN` nor `LIFECYCLE_AUTH_TOKEN`.
*   **Repository Integrity & Secret Hygiene Check:** Run `git diff --stat` in `container-lifecycle` to confirm no Go source code, `go.mod`, `Dockerfile`, `examples/compose-example.yaml`, or `.github/workflows/` files were modified, and re-read the diff to confirm no real tokens were committed (verified by CI `gitleaks`).

--------------------------------------------------------------------------------

*Drafted with EGM*
