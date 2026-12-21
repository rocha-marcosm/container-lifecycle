# Stage 5: Initial Zoom Out Review (`zoom_out_report.md`)

* **Target:** `design_draft.md` (lines 1–403)
* **GoldfishContext:** `discussion_13.json`
* **Reviewers:** `egm-zoom-out` (`zoom-out-standard.md`), `egm-inventive-catalyst` (`Mode: REVIEW`)

---

## `egm-zoom-out` Findings

1. **[Major] Unresolved `Open Questions` silently hardcoded in `Detailed Implementation Plan`**
   * **Affected Scope:** `## Open Questions` vs. `## Detailed Implementation Plan`
   * **Issue:** Seven open questions cover core contracts (deny-list format, `update_container` digest/timeout/rollback semantics, `remove_container` `force=true`, redaction scope, base image/user, HTTP/config surface, CI/registry), yet `Detailed Implementation Plan` assumes concrete answers while still hedging in places (e.g., `"stops gracefully then removes (validatable during implementation)"`).
   * **Recommendation:** Resolve Q1–Q7 in the architecture sections first (or explicitly adopt the simplest default and remove the open question).

2. **[Major] Over-engineered 4-step self-detection with brittle `/proc` parsing**
   * **Affected Scope:** `### Package & Component Boundaries` (`internal/denylist`); `#### 5. internal/denylist/denylist.go (Create)`
   * **Issue:** Custom parsers for both `/proc/self/mountinfo` (cgroup v2) and `/proc/self/cgroup` (cgroup v1) add brittle runtime-dependent code and fixture tests, even though the design already falls back to a warning when detection fails.
   * **Recommendation:** Simplify `DetectSelfID` to `SELF_CONTAINER_ID` → `os.Hostname()` (validated via `ContainerInspect`); add cgroup parsing only if a real deployment hits a case where neither works.

3. **[Major] Config surface sprawl and speculative `DISABLE_SELF_PROTECT` flag**
   * **Affected Scope:** `### Package & Component Boundaries` (`internal/config`); `#### 3. internal/config/config.go (Create)`
   * **Issue:** `DISABLE_SELF_PROTECT` is speculative YAGNI and contradicts `config.go` (which omits it). Exposing 10–11 env vars is excessive for a private-LAN single-binary server.
   * **Recommendation:** Delete `DISABLE_SELF_PROTECT`. Hardcode `/mcp`, `/healthz`, `10s` stop/stability, and `120s` healthcheck timeout in v1, keeping `LISTEN_ADDR`, `AUTH_TOKEN`, `DENY_LIST`, `SELF_CONTAINER_ID`, `ALLOWED_ORIGINS`, and `DOCKER_HOST`.

4. **[Major] Reinventing `Origin`/`Host` middleware & internal spec drift (`ALLOWED_HOSTS`)**
   * **Affected Scope:** `### Package & Component Boundaries` (`internal/httpserver`); `#### 13. internal/httpserver/server.go (Create)`
   * **Issue:** Hand-rolling `Origin`/`Host` validation is error-prone. Check whether `github.com/modelcontextprotocol/go-sdk/mcp` or Go stdlib `net/http.CrossOriginProtection` already covers this. Also, `ALLOWED_HOSTS` appears in `internal/config` and Q6, but is dropped from `httpserver/server.go` and its tests.
   * **Recommendation:** Reuse SDK/stdlib origin protection where possible and remove `ALLOWED_HOSTS` unless implemented and tested.

5. **[Major] Over-fragmented package structure for a small single-binary server**
   * **Affected Scope:** `### Package & Component Boundaries`; `## Detailed Implementation Plan`
   * **Issue:** Splitting ~11 Docker API calls across 6 packages and 17 files creates unnecessary indirection.
   * **Recommendation:** Collapse `denylist` and `locks` into `internal/lifecycle`, keeping at most 3 packages (`cmd/container-lifecycle`, `internal/lifecycle`, `internal/server`).

6. **[Nit] `KeyedLocker` can be simpler and leak-free**
   * **Affected Scope:** `### High-Level Architecture`; `#### 8. internal/lifecycle/locks.go (Create)`
   * **Issue:** `map[string]*sync.Mutex` retains entries forever for deleted containers.
   * **Recommendation:** Use a single `sync.Mutex` guarding `inFlight map[string]struct{}`, deleting on release.

7. **[Nit] Minor YAGNI / redundancy in tool contract**
   * **Affected Scope:** `### Tool Interface Summary`; `### Data Redaction Scope`
   * **Issue:** `remove_container(force=true)` duplicating `stop_container` + `remove_container`; `list_containers` returning both `id` and `full_id`; Q4 still open despite committing to `env_keys`.
   * **Recommendation:** Reuse `stop` helper or pass Docker `Force: true` directly, simplify ID fields if appropriate, and commit to `env_keys` only for v1.

8. **[Nit] In-binary `-healthcheck` flag & `LISTEN_ADDR` parsing edge case**
   * **Affected Scope:** `#### 2. cmd/container-lifecycle/main.go (Create)`; `#### 15. Dockerfile and .dockerignore (Create)`
   * **Issue:** `LISTEN_ADDR=":8080"` cannot be dialed directly by `http.Get` without normalizing empty host to `127.0.0.1`.

9. **[Nit] `update_container` recreate detail**
   * **Affected Scope:** `### update_container State Machine`
   * **Issue:** Copying `Config`/`HostConfig` must explicitly exclude ephemeral runtime fields (auto-generated `Hostname`, dynamic bridge `IPAddress`, `MacAddress`).

---

## `egm-inventive-catalyst` Findings (`Mode: REVIEW`)

1. **[Major] Detached `update_container` context creates unobserved async execution**
   * **Affected Scope:** `### update_container State Machine`, `### Alternative B`, `#### 2. cmd/container-lifecycle/main.go`
   * **False Compromise:** Detaching the context on disconnect already runs the swap asynchronously while discarding the only channel to observe its outcome. `main.go` mentions graceful shutdown without draining detached updates, and `rollback_failed` only logs and leaves `<name>-backup-<unix>` behind.
   * **Proposed Resolution:** Track in-flight detached updates with a shutdown `WaitGroup` so `SIGTERM` drains active swaps. Tag backup containers with a deterministic label (`container-lifecycle.backup-for=<original-id>`) and surface lingering backup metadata inside `list_containers`/`get_container`.

2. **[Major] Stopping the old container before creating the new one extends downtime & omits pre-start rollback**
   * **Affected Scope:** `### update_container State Machine`
   * **False Compromise:** The state machine stops and renames the old container *before* calling `ContainerCreate` and `NetworkConnect`. Pre-start create errors unnecessarily cause downtime and have no explicit rollback transition in the diagram.
   * **Proposed Resolution:** Pre-create `<name>-new-<unix>` while the old container keeps running (Docker binds host ports on `Start`, not `Create`), then stop/rename old, connect conflicting static-IP networks, rename new into place, and start. Route `Create`, `NetworkConnect`, and `Start` failures through explicit rollback.

3. **[Major] Passive warning on self-detection failure weakens default self-protection**
   * **Affected Scope:** `### Package & Component Boundaries` (`internal/denylist`), `## Open Questions` (`Question 1`)
   * **False Compromise:** Logging a warning and continuing lets mutating tools run with self-protection silently disabled.
   * **Proposed Resolution:** Enter a fail-safe degraded mode when self-detection fails: keep read-only discovery tools active while refusing mutating tools until `SELF_CONTAINER_ID` (or explicit opt-out) is set.

4. **[Nit] Static global timers for `update_container` health verification**
   * **Affected Scope:** `### Package & Component Boundaries` (`internal/config`), `### update_container State Machine`, `## Open Questions` (`Question 2`)
   * **False Compromise:** Global `10s` / `120s` timers wait too long on fast failures or cut off containers with long `StartPeriod`.
   * **Proposed Resolution:** Derive default healthcheck ceiling from `Config.Healthcheck` (`StartPeriod + Interval * Retries`, capped by upper bound) and abort immediately on exit/OOM/`unhealthy`.

5. **[Nit] Retained `map[string]*sync.Mutex` leaks memory**
   * **Affected Scope:** `### High-Level Architecture`, `#### 8. internal/lifecycle/locks.go (Create)`
   * **Proposed Resolution:** Replace with a single mutex guarding `map[string]struct{}`, deleting entries on `unlock()`. (Matches `egm-zoom-out` finding 6.)
