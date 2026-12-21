# Stage 8: Intermediate Zoom Out Review (`intermediate_zoom_out_report.md`)

* **Target:** `design_draft.md` (full file, lines 1–403)
* **GoldfishContext:** `discussion_13.json`, `zoom_out_report.md`, `comprehension_report.md`, `critic_report.md`
* **Reviewer:** `egm-zoom-out` (`zoom-out-standard.md`)

---

## Core Assessment

Stages 6–7 (`comprehension_report.md`, `critic_report.md`) caught real correctness bugs and spec contradictions, but several implied fixes risk reversing Stage 5 (`zoom_out_report.md`) minimalism. Meanwhile, Stage 5's biggest structural over-engineering items (6-package layout, config sprawl, `/proc` parsers) remain unaddressed.

## Prioritized Simplicity Guardrails

1. **[Blocker] Keep `update_container` purely synchronous—reject SSE keepalives, progress notifications, and orphan-backup scanners**
   * **Affected Scope:** `### Tool Interface Summary`, `### update_container State Machine`, `### Alternative B`, `## Non-Goals`
   * **Guardrail:** Add only a `sync.WaitGroup` shutdown drain for active post-stop swaps, document HTTP `WriteTimeout`/proxy timeout config, and skip SSE keepalives, progress notifications, and startup orphan scanning.

2. **[Blocker] Fix the `update_container` lock race and rollback gaps without building a new abstraction**
   * **Affected Scope:** `### High-Level Architecture`, `### update_container State Machine`, `#### 8. internal/lifecycle/locks.go`
   * **Guardrail:** Replace `map[string]*sync.Mutex` with a single `sync.Mutex` guarding `inFlight map[string]struct{}` with delete-on-unlock, storing the normalized container name (and/or ID) in the same set. Route `Create`/`NetworkConnect`/`Start` failures through rollback and use a collision-safe suffix (`-backup-<unix-nano>` or short hex). Avoid pre-create/dual-rename choreography unless real downtime testing proves it necessary.

3. **[Major] Reuse stdlib/SDK origin protection; do not expand `Host`/`Origin` middleware or add unauthenticated opt-in flags**
   * **Affected Scope:** `### Package & Component Boundaries` (`internal/config`, `internal/httpserver`), `#### 13. internal/httpserver/server.go`
   * **Guardrail:** Reuse Go stdlib `net/http.CrossOriginProtection` (or `go-sdk/mcp` origin checks) and delete `ALLOWED_HOSTS`. Pick one non-loopback unauthenticated behavior with no extra env var.

4. **[Major] Keep `get_container` redaction strictly to `Config.Env` values—no pattern-based scrubbing**
   * **Affected Scope:** `### Data Redaction Scope`, `### Future Improvements`, `## Open Questions` (Q4)
   * **Guardrail:** Omit `Config.Env` values only (`env_keys`) in v1 and document the remaining fields as a known limitation. Do not add regex/heuristic secret scrubbing.

5. **[Major] Resolve `Open Questions` (Q1–Q7) by deleting speculative config, not codifying it**
   * **Affected Scope:** `## Open Questions`, `### Package & Component Boundaries` (`internal/config`), `#### 3. internal/config/config.go`
   * **Guardrail:** Remove `DISABLE_SELF_PROTECT`, `ALLOWED_HOSTS`, `MCP_PATH` (hardcode `/mcp`), and timeout env vars (`10s` stop/stability, `120s` health timeout) for v1. Pick one `remove_container(force=true)` behavior and one Dockerfile `USER`.

6. **[Nit] Keep `## Risks & Mitigations` brief and accept moving audit logging inward**
   * **Affected Scope:** `### High-Level Architecture`, `### Package & Component Boundaries` (`internal/httpserver`), `#### 13. internal/httpserver/server.go`
   * **Guardrail:** Keep `## Risks & Mitigations` to a short table covering concrete failure modes. Moving tool audit logging out of HTTP middleware into `internal/lifecycle`/`internal/mcpserver` reduces complexity.

## Remaining Over-Engineering Risks from Stage 5

* **[Major] Over-fragmented package layout:** Collapse `denylist` and `locks` into `internal/lifecycle` (≤ 3 packages: `cmd/container-lifecycle`, `internal/lifecycle`, `internal/server`).
* **[Major] Brittle `/proc` self-detection parsers:** Simplify to `SELF_CONTAINER_ID` → `os.Hostname()` (validated via `ContainerInspect`) until a real deployment needs more.
* **[Nit] Minor contract/build friction:** `list_containers` returning both `id` and `full_id`; `-healthcheck` needs empty-host normalization for `:8080`; deduplicate mounts by `Destination`, skip `NetworkConnect` on `host`/`none`/`container:<id>`, and strip ephemeral fields (`Hostname`, dynamic `IPAddress`/`MacAddress`).
