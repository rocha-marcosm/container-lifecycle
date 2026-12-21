# Stage 6: Comprehension Test (`comprehension_report.md`)

* **Target:** `design_draft.md` (`FeatureRange: 1..295`, `DetailedRange: 296..403`)
* **Reviewer:** `egm-comprehension` (no document standard, no `GoldfishContext`)

---

## Paraphrase of Feature Specification (lines 1..295)

**What this proposes:**
`container-lifecycle` is a single static Go binary shipped as a minimal multi-arch (`linux/amd64`, `linux/arm64`) container image based on `gcr.io/distroless/static-debian12`. It runs on a Docker host with `/var/run/docker.sock` mounted and serves a stateless Streamable HTTP MCP endpoint (`/mcp`) plus `/healthz` for trusted local AI agents on a private network. It exposes strictly seven tools: two read-only (`list_containers`, `get_container`) and five mutating (`start_container`, `stop_container`, `restart_container`, `remove_container`, `update_container`). `remove_container` leaves volumes untouched and refuses running containers unless `force=true`; `update_container` synchronously pulls the image, stops and renames the old container, recreates it preserving config, mounts, anonymous volumes, and secondary networks, verifies stability (10s) plus healthcheck, and rolls back on failure. Safety guardrails include env-var redaction (`env_keys` only) in `get_container`, a deny list defaulting to the server's own container ID, optional constant-time Bearer token auth, and default `Origin`/`Host` validation.

**How the existing system works, per this document:**
This is a greenfield server designed to replace unsafe or poorly fitting alternatives (raw Docker CLI/unrestricted MCP servers, human-oriented Dozzle web UI, scheduled Watchtower auto-updaters, and HTTP-path-only Docker socket proxies). It reuses the behavioral model of Dozzle container actions and connects directly to the host Docker Engine via `/var/run/docker.sock` (or `DOCKER_HOST`). No prior project codebase or existing server implementation is described.

## Paraphrase of Detailed Implementation Plan (lines 296..403)

**What this proposes:**
The plan creates a Go 1.24+ module (`github.com/rocha-marcosm/container-lifecycle`) with a binary entrypoint (`cmd/container-lifecycle/main.go`, supporting `-healthcheck`), five internal packages (`config`, `denylist`, `lifecycle` split into `docker.go`/`locks.go`/`service.go`, `mcpserver`, `httpserver`), paired unit test files using a fake `DockerClient`, a multi-stage `Dockerfile` + `.dockerignore`, a GitHub Actions CI/CD workflow publishing multi-arch images to GHCR, and an updated `README.md`. Verification covers `go build`, `docker buildx build`, `go test -race -cover ./...`, `go vet`, image inspection, and a manual local E2E run where an MCP-capable agent exercises all seven tools against disposable containers.

**How the existing system works, per this document:**
Only a bootstrap `README.md` placeholder (and referenced docs `concepts_brief.md` / `design_draft.md`) exists prior to these changes; all Go packages, tests, `Dockerfile`, and CI workflow are net-new files.

---

### Findings

1. **Severity**: Blocker
   **Affected Scope**: `Open Questions` (lines 59–67) vs. `Technical Plan` (lines 101–215) & `Detailed Implementation Plan` (lines 296–403)
   **Discrepancy Description & Rationale**: `Open Questions` lists 7 unresolved decisions (deny-list contract, `update_container` edge cases, `remove_container` `force=true` behavior, `get_container` redaction scope, base image & runtime user, HTTP/Config surface, CI & Registry). However, the later sections silently commit to concrete choices for most of them (`DENY_LIST`, `AUTH_TOKEN`, `LISTEN_ADDR`, `MCP_PATH`, `ALLOWED_ORIGINS`, `ALLOWED_HOSTS`, `already_up_to_date`, `UPDATE_HEALTH_TIMEOUT_SECONDS=120`, `gcr.io/distroless/static-debian12`, `ghcr.io/rocha-marcosm/container-lifecycle`, `env_keys`), while leaving others genuinely undecided (`remove_container` `force=true` graceful stop vs. `SIGKILL`, `Cmd`/`Entrypoint`/`Labels` redaction, healthcheck still `starting` at timeout, runtime `USER`). A fresh reader cannot tell which questions are actually open versus stale leftovers from an earlier draft.

2. **Severity**: Major
   **Affected Scope**: `Technical Plan` > `internal/httpserver` (line 160), Architecture diagram (line 134), and `Detailed Implementation Plan` > `13. internal/httpserver/server.go` (lines 362–364)
   **Discrepancy Description & Rationale**:
   * **Default `Host`/`Origin` rules are undefined**: The doc says `Origin`/`Host` middleware rejects headers "not in defaults or `ALLOWED_ORIGINS`" and mentions "default DNS-rebinding checks", but never defines what the *default* allowed `Host` or `Origin` values are (e.g., loopback only vs. private LAN IPs vs. matching the request's `Host`).
   * **Audit logging layer mismatch**: The architecture diagram and `internal/httpserver` place structured logging of `tool name, raw target, resolved container ID, outcome, and duration` inside HTTP middleware. Because MCP tool calls arrive as JSON-RPC payloads over `POST /mcp`, HTTP middleware cannot observe `tool name`, `raw target`, or `resolved container ID` (resolved in `internal/lifecycle`).

3. **Severity**: Major
   **Affected Scope**: `Technical Plan` > `update_container` State Machine (lines 185–215) & `9. internal/lifecycle/service.go` (line 346)
   **Discrepancy Description & Rationale**: Multiple concrete implementation details required for correctness are unstated:
   * **Healthcheck still `starting` at timeout**: Raised in Open Question 2 but never answered—is `starting` at timeout treated as failure (rollback) or pass?
   * **Which digest is compared for `already_up_to_date`**: Does not define whether this compares `RepoDigests` or local image ID/config digests (critical for multi-arch tags and locally built images).
   * **Failures between stop/rename and healthcheck wait**: Diagram only branches to rollback from the stability/healthcheck wait; does not specify rollback for `ContainerCreate`, `NetworkConnect`, or `ContainerStart` failures.
   * **Backup container naming & collision**: Uses `<name>-backup-<unix>` without specifying seconds vs. milliseconds or handling collisions.
   * **Detached context timeout**: Says "internal safety timeout" without specifying the timeout value or formula.

4. **Severity**: Major
   **Affected Scope**: `Technical Plan` > `internal/config` (line 154) vs. `Detailed Implementation Plan` > `3. internal/config/config.go` (line 314)
   **Discrepancy Description & Rationale**: `DISABLE_SELF_PROTECT` appears in `Technical Plan` but is completely missing from `3. internal/config/config.go`, `4. internal/config/config_test.go`, and `5. internal/denylist/denylist.go`. It is also undefined whether it skips self-detection altogether or only omits the self ID from the deny list.

5. **Severity**: Major
   **Affected Scope**: `Open Questions` > Question 5 (line 64) & `Detailed Implementation Plan` > `15. Dockerfile` (line 371)
   **Discrepancy Description & Rationale**: Neither `Technical Plan` nor `15. Dockerfile` specifies a `USER` directive (root vs. `nonroot` variant of `gcr.io/distroless/static-debian12`).

6. **Severity**: Major
   **Affected Scope**: `Tool Interface Summary` (line 180) & `9. internal/lifecycle/service.go` (line 345)
   **Discrepancy Description & Rationale**: `remove_container` with `force=true` is hedged in both sections (graceful stop then remove vs. Docker `Force: true` `SIGKILL`), which are materially different contracts.

7. **Severity**: Major
   **Affected Scope**: `Tool Interface Summary` (line 176) & `Data Redaction Scope` (line 221)
   **Discrepancy Description & Rationale**: `Data Redaction Scope` discusses `Config.Cmd`, `Config.Entrypoint`, and `Config.Labels`, yet `get_container` does not list them among its returned fields.

8. **Severity**: Nit
   **Affected Scope**: `internal/denylist` (lines 163–168) & `5. internal/denylist/denylist.go` (line 324)
   **Discrepancy Description & Rationale**: Unstated whether `DENY_LIST` names/prefixes are resolved once at startup (risking stale IDs) or matched dynamically on each mutating call.

9. **Severity**: Nit
   **Affected Scope**: `Overview`, `CUJ 2`, `update_container` diagram, `Non-Functional Requirements`
   **Discrepancy Description & Rationale**: Prose and diagram hardcode "10 seconds" while `internal/config` makes it configurable via `UPDATE_STABILITY_SECONDS (default 10)`.

10. **Severity**: Nit
    **Affected Scope**: `High-Level Architecture` & `8. internal/lifecycle/locks.go`
    **Discrepancy Description & Rationale**: Does not state whether mutex map entries for removed containers are evicted or retained.

11. **Severity**: Nit
    **Affected Scope**: `Additional Resources`
    **Discrepancy Description & Rationale**: Links to `[Brainstorm concepts brief](./container-lifecycle.md)` (note: file resides at `docs/designs/container-lifecycle.md`).
