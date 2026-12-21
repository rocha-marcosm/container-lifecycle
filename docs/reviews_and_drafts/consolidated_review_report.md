# Consolidated Review Report: `container-lifecycle`

* **Target Document:** [design_draft.md](file:///home/mmurilo/projects/container-lifecycle/design_draft.md) (`FeatureRange: 1..295`, `DetailedRange: 296..403`)
* **GoldfishContext:** [discussion_13.json](file:///home/mmurilo/.gemini/antigravity-cli/brain/e8adc427-175e-4b7d-874a-b656a5d8adf4/scratch/discussion_13.json)
* **Stage Reports:**
  * Stage 5: [zoom_out_report.md](file:///home/mmurilo/projects/container-lifecycle/zoom_out_report.md)
  * Stage 6: [comprehension_report.md](file:///home/mmurilo/projects/container-lifecycle/comprehension_report.md)
  * Stage 7: [critic_report.md](file:///home/mmurilo/projects/container-lifecycle/critic_report.md)
  * Stage 8: [intermediate_zoom_out_report.md](file:///home/mmurilo/projects/container-lifecycle/intermediate_zoom_out_report.md)
  * Stage 9: [implementation_readiness_report.md](file:///home/mmurilo/projects/container-lifecycle/implementation_readiness_report.md)

---

## Prioritized Action Items

### 🔴 Blockers (Must Fix Before Approval / Implementation)

* **B1. Upgrade Go toolchain target to Go 1.25+ (`go-sdk` compatibility).**
  * Citation: `design_draft.md` (`#### 1. go.mod and go.sum (Create)`: `"targeting Go 1.24+"`, `#### 15. Dockerfile and .dockerignore (Create)`: `"golang:1.24"`).
  * Action: Update `go.mod` and `Dockerfile` to Go 1.25+ so `github.com/modelcontextprotocol/go-sdk` resolves and Go 1.25's `net/http.NewCrossOriginProtection()` is available.
* **B2. Pin exact Docker/Moby Go module path and drop deprecated `WithAPIVersionNegotiation()`.**
  * Citation: `design_draft.md` (`#### 2. cmd/container-lifecycle/main.go (Create)`: `"client.WithAPIVersionNegotiation()"`; `#### 1. go.mod and go.sum (Create)`: `"official Docker/Moby Go client SDK"`).
  * Action: Explicitly choose `github.com/moby/moby/client` (or legacy `github.com/docker/docker/client`) and its version; remove `WithAPIVersionNegotiation()` if using `github.com/moby/moby/client` (where it is a deprecated no-op).
* **B3. Add `ImageInspect` to `DockerClient` and specify `ImagePull` stream draining.**
  * Citation: `design_draft.md` (`#### 7. internal/lifecycle/docker.go (Create)`: lists 11 methods, omitting `ImageInspect`).
  * Action: Add `ImageInspect` (needed to compare `container.Image` vs. pulled `ImageInspect(ref).ID` for `already_up_to_date` and return `new_image_digest`), and specify draining/closing and JSON-error checking on `ImagePull`'s `io.ReadCloser`.
* **B4. Close all `Open Questions` contradictions & remove hedging in `Detailed Implementation Plan`.**
  * Citation: `design_draft.md` (`## Open Questions` vs. `## Technical Plan (Architecture)` and `#### 9. internal/lifecycle/service.go (Create)`: `"(or pass Force if decided during implementation testing)"`).
  * Action: Resolve Q1–Q7 once in the architecture sections, delete answered/stale questions, remove `DISABLE_SELF_PROTECT`, commit to one `remove_container(force=true)` behavior (stop with timeout then remove vs. raw `Force: true`), and specify the `Dockerfile` `USER` (`root` vs. `nonroot` with `--group-add`).
* **B5. Fix `update_container` rollback paths, lock race, and shutdown drain.**
  * Citation: `design_draft.md` (`### update_container State Machine`: rollback branch only exits stability/healthcheck wait; `#### 8. internal/lifecycle/locks.go (Create)`: `"mapping canonical container IDs to mutexes"`).
  * Action:
    * Route `ContainerCreate`, `NetworkConnect`, and `ContainerStart` errors through rollback.
    * Replace `map[string]*sync.Mutex` with a single `sync.Mutex` guarding `inFlight map[string]struct{}` deleted on release; lock normalized container name + ID so a recreated container's new 64-char ID cannot bypass the lock.
    * Use a collision-safe backup suffix (`-backup-<unix-nano>` or short hex).
    * Add a `sync.WaitGroup` shutdown drain for detached post-stop swaps (without adding SSE progress tools or orphan-backup startup scanners).
    * Specify exact rules for: healthcheck `starting` at timeout, detached context timeout, `InspectResponse.Mounts` vs. `HostConfig.Binds` deduplication, skipping `NetworkConnect` on `host`/`none`/`container:<id>`, and stripping ephemeral runtime fields (`Hostname`, dynamic `IPAddress`/`MacAddress`, stale short-ID aliases).
* **B6. Add dedicated `## Risks & Mitigations` section.**
  * Citation: `design_draft.md` (`## Non-Goals` and `## Non-Functional Requirements`; no `## Risks & Mitigations` heading exists).
  * Action: Add a concise `## Risks & Mitigations` table covering `docker.sock` host-root trust model, partial update / `rollback_failed` recovery, `docker compose up` drift, registry pull failures/rate limits, proxy timeouts, and non-loopback unauthenticated exposure.
* **B7. Define default `Host`/`Origin` protection and reuse stdlib/SDK.**
  * Citation: `design_draft.md` (`internal/config`: `"ALLOWED_ORIGINS / ALLOWED_HOSTS (optional comma-separated extensions to default DNS-rebinding checks)"`; `#### 13. internal/httpserver/server.go (Create)`: `"not in defaults or ALLOWED_ORIGINS"`).
  * Action: Use Go 1.25 `http.NewCrossOriginProtection()` coordinated with `mcp.StreamableHTTPHandler`'s `DisableLocalhostProtection`, delete unused `ALLOWED_HOSTS`, and define the exact non-loopback unauthenticated bind behavior (warn vs. fail closed, without adding an extra opt-in flag).
* **B8. Partition `## Detailed Implementation Plan` into incremental buildable/testable phases.**
  * Citation: `design_draft.md` (`## Detailed Implementation Plan`: flat list of 17 files).
  * Action: Group files into 4 incremental phases, each with an explicit build/test checkpoint.

---

### 🟡 Majors (Fix to Eliminate Ambiguity, Drift, and Over-Engineering)

* **M1. Simplify package layout & self-detection.**
  * Citation: `design_draft.md` (`### Package & Component Boundaries`: 6 packages / 17 files; `internal/denylist`: 4-step `/proc/self/mountinfo` + `/proc/self/cgroup` + `os.Hostname()`).
  * Action: Collapse `denylist` and `locks` into `internal/lifecycle` (≤ 3 packages: `cmd/container-lifecycle`, `internal/lifecycle`, `internal/server`). Simplify `DetectSelfID` to `SELF_CONTAINER_ID` → `os.Hostname()` (verified via `ContainerInspect`); decide fail-open warning vs. fail-safe degraded mode explicitly.
* **M2. Shrink config surface.**
  * Citation: `design_draft.md` (`internal/config`: 11 env vars including `DISABLE_SELF_PROTECT`, `ALLOWED_HOSTS`, `MCP_PATH`, and three timeout vars).
  * Action: Drop `DISABLE_SELF_PROTECT`, `ALLOWED_HOSTS`, `MCP_PATH` (hardcode `/mcp`), and timeout env vars (or document clearly which ones are genuinely needed in v1). Reconcile `DOCKER_HOST` and `AUTH_TOKEN` whitespace rules.
* **M3. Move tool-level audit logging out of HTTP middleware.**
  * Citation: `design_draft.md` (`### High-Level Architecture`: `"Structured JSON audit log (tool, target, outcome, duration)"` inside `[HTTP Middleware]`).
  * Action: Emit tool-level audit logs inside `internal/mcpserver` or `internal/lifecycle` where tool name, raw target, resolved container ID, and outcome exist.
* **M4. Fix deny-list normalization & dynamic name matching.**
  * Citation: `design_draft.md` (`internal/denylist`: `"canonical set of protected container IDs (64-char) and raw names"`).
  * Action: Strip leading `/` on `InspectResponse.Name`, trim whitespace, prefix-match short IDs, and evaluate both canonical 64-char ID and current normalized name on every mutating call.
* **M5. Specify exact tool schemas, status enums, `list_containers` health lookup, and MCP error mapping.**
  * Citation: `design_draft.md` (`### Tool Interface Summary` and `#### 11. internal/mcpserver/server.go (Create)`).
  * Action: Define exact return structs (including `remove_container`), `status` enum values, `list_containers` field list (removing ungrounded `"compact"`), how `health` is obtained from Docker `ContainerList` vs `ContainerInspect`, `IsError` mapping, and `ToolAnnotations`.
* **M6. Commit to `Config.Env` omission only (`env_keys`) in v1.**
  * Citation: `design_draft.md` (`### Data Redaction Scope`: discusses `Cmd`, `Entrypoint`, `Labels`; `## Goals`: `"Prevent accidental secret leakage"`).
  * Action: Narrow the goal to omitting `Config.Env` values in `get_container`; note `Cmd`, `Entrypoint`, `Labels`, and `Healthcheck.Test` as a documented v1 limitation (no regex scrubbing).
* **M7. Fix structural hierarchy, broken link, and unlinked `"Rejected by author"` citations.**
  * Citation: `design_draft.md` (`### Additional Resources`, `### Future Improvements`, `./container-lifecycle.md`, `### Alternative A/B/C`).
  * Action: Promote `Additional Resources` and `Future Improvements` to H2 (`##`), fix `./container-lifecycle.md` to `./docs/designs/container-lifecycle.md` (or `./concepts_brief.md`), and either rephrase Alternatives A–C as concrete technical trade-offs or link the exact discussion recording those rejections.
* **M8. Tighten CI workflow spec & verification commands.**
  * Citation: `design_draft.md` (`#### 16. .github/workflows/ci.yml (Create)` and `### Verification Plan`: `"(and golangci-lint run if configured in CI)"`).
  * Action: Add workflow `permissions` (`contents: read`, `packages: write`), exact image tag rules (`latest`, `v*`, `sha-*`), drop conditional `golangci-lint`, note `CGO_ENABLED=1` for `go test -race`, and fix `"contains only the static Go binary on distroless/static-debian12"` wording.
* **M9. Tighten prose & calibrate claims.**
  * Citation: `design_draft.md` (`"atomic-feeling"`, `"minimal hardened container image"`, `"the smallest"`, `"native parity"`, `"sane defaults"`, `"sub-second to a few seconds"`, `"omit"` vs. `"redact"`).
  * Action: Replace subjective/ungrounded phrasing with measurable, concrete descriptions and standardize on `"omit"` and `"exactly seven"`.

---

### 🟢 Nits (Polish)

* **N1.** Add `FROM --platform=$BUILDPLATFORM` with `GOOS=$TARGETOS GOARCH=$TARGETARCH` in `Dockerfile` to avoid QEMU emulation.
* **N2.** Normalize wildcard `LISTEN_ADDR` (`:8080`, `0.0.0.0:8080`, `[::]:8080`) to `127.0.0.1:<port>` in `-healthcheck` with an explicit timeout (e.g., `2s`).
* **N3.** Define `/healthz` strictly as lightweight process liveness (do not block on Docker daemon `Ping`).
* **N4.** Move `## Open Questions` (if any remain) after `## Technical Plan` or `## Alternatives Considered`.
* **N5.** Use canonical tool names (`start_container`, etc.) in the architecture diagram.
* **N6.** Record brief scope rationale for adding `list_containers` and `get_container` beyond the five mutating actions in `discussion #13`.
* **N7.** Add unit test case for `update_container` with matching digest and `force=true`, and specify `timeout_seconds` `0`/negative behavior.
* **N8.** Remove `full_id` vs `id` duplication in `list_containers` if short ID is sufficient (or clarify why both are needed).
* **N9.** Minor style cleanups from Stage 9 `egm-style` (split dense startup sentence in `main.go`, define `"Compose drift"` in `README.md`, replace `"Dozzle-style"` shorthand and `"expected outcomes"` filler).

---

## Traceability Matrix

| Consolidated Item | Stage 5 (`zoom_out` / `inventive`) | Stage 6 (`comprehension`) | Stage 7 (`design` / `structural` / `style`) | Stage 8 (`zoom_out`) | Stage 9 (`impl_readiness` / `codebase` / `style`) |
| :--- | :--- | :--- | :--- | :--- | :--- |
| **B1** (Go 1.25+) | — | — | — | — | `codebase` #1 |
| **B2** (Docker SDK module & no-op) | — | — | — | — | `impl` #6, `codebase` #2 |
| **B3** (`ImageInspect` & `ImagePull`) | — | — | — | — | `impl` #4, `codebase` #3, #7 |
| **B4** (`Open Questions` & hedging) | `zoom_out` #1, #3 | #1, #4, #5, #6 | `design` #10, `struct` #4, `style` #4 | #5 | `impl` #2, #5, #9, `codebase` #6, `style` #1 |
| **B5** (`update_container` rollback/lock/drain) | `zoom_out` #6, #9, `inventive` #1, #2, #4, #5 | #3, #10 | `design` #3, #4, #5, #6, #8 | #1, #2 | `impl` #3, `codebase` #7 |
| **B6** (`Risks & Mitigations`) | — | — | `design` #1, `struct` #1 | #6 | — |
| **B7** (`Host`/`Origin` & stdlib reuse) | `zoom_out` #4 | #2 | `design` #2 | #3 | `impl` #8, `codebase` #4, `style` #5 |
| **B8** (Incremental phases) | — | — | — | — | `impl` #1 |
| **M1** (Package layout & self-detect) | `zoom_out` #2, #5, `inventive` #3 | — | — | Remaining | — |
| **M2** (Config surface) | `zoom_out` #3 | #4 | `design` #14 | #5 | `impl` #9, `codebase` #8 |
| **M3** (Audit log layer) | — | #2 | `design` #11 | #6 | `impl` #8 |
| **M4** (Deny-list normalization) | — | #8 | `design` #7 | — | `impl` #9 |
| **M5** (Schemas/enums/errors) | — | — | `struct` #8 | — | `impl` #7, `style` #2 |
| **M6** (`Config.Env` omission only) | `zoom_out` #7 | #7 | `design` #9, `style` #3 | #4 | — |
| **M7** (H2/link/Alternatives rule) | — | #11 | `struct` #2, #3, #5 | — | `codebase` #5 |
| **M8** (CI perms/tags/CGO) | — | — | — | — | `impl` #10, `codebase` #6, #10, `style` #3, #4 |
| **M9** (Prose & claim calibration) | — | #9 | `style` #1, #2, #5–#8 | — | `style` #6–#15 |
