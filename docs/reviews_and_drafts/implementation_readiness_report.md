# Stage 9: Implementation Readiness Test (`implementation_readiness_report.md`)

* **Target:** `design_draft.md` (`DetailedRange: lines 296..403`)
* **GoldfishContext:** `discussion_13.json`
* **Reviewers:** `egm-implementation-readiness` (`implementation-readiness-standard.md`), `egm-codebase-details` (`implementation-readiness-standard.md`), `egm-style` (no standard)

---

## `egm-implementation-readiness` Findings

1. **[Blocker] Missing Incremental Phasing and Checkpoints** — `## Detailed Implementation Plan` is a flat list of 17 files with no buildable/testable phases.
2. **[Blocker] `remove_container` `force=true` Semantics Explicitly Deferred** — `9. internal/lifecycle/service.go` leaves graceful stop-then-remove vs. Docker `Force: true` undecided.
3. **[Blocker] `update_container` State Machine Leaves Core Edge Cases Unspecified** — Healthcheck `starting` at timeout, stability window order & polling interval, detached context timeout, anonymous volume dedup (`Mounts` vs `Binds`), primary network selection & `NetworkConnect` fields, digest comparison source (`ImageInspect.ID` vs `RepoDigests`), `ImagePull` stream draining, and backup name collision handling.
4. **[Blocker] Missing `ImageInspect` Method on `DockerClient` Interface** — `7. internal/lifecycle/docker.go` omits `ImageInspect`, which `update_container` needs to compare post-pull image IDs/digests.
5. **[Blocker] Unspecified `Dockerfile` Runtime User and Base Image Pinning** — `15. Dockerfile` omits `USER` (`root` vs `nonroot` 65532 + `--group-add` guidance), exact builder tag, and `HEALTHCHECK` timing flags.
6. **[Major] Unpinned Dependency Module Paths and Versions** — `1. go.mod` does not commit to exact Go version, `go-sdk` version, or `github.com/moby/moby/client` vs `github.com/docker/docker/client`.
7. **[Major] Exact Tool Input/Output Schemas, Status Enums, and Error Semantics Missing** — Missing `status` literals, `remove_container` return schema, `list_containers` `health` lookup strategy, MCP `IsError` mapping, and `ToolAnnotations`.
8. **[Major] HTTP Middleware, `/healthz`, and Audit Logging Contracts Are Ambiguous** — `/healthz` ping vs. static liveness, default `Host`/`Origin` rules, `Bearer` parsing/headers, and audit logging placed in HTTP middleware instead of MCP/lifecycle layer.
9. **[Major] Config / Deny-List Contract Drift and Unspecified Edge Cases** — `DISABLE_SELF_PROTECT` missing in `config.go`; `AUTH_TOKEN` whitespace behavior; `ALLOWED_ORIGINS`/`ALLOWED_HOSTS` format; non-loopback unauthenticated startup behavior; `DENY_LIST` normalization/prefix matching.
10. **[Major] CI Tagging Strategy and Permissions Omitted** — `16. .github/workflows/ci.yml` omits `permissions` (`contents: read`, `packages: write`), exact tag rules, and linter decision.
11. **[Nit] `-healthcheck` URL Resolution and Timeout Unspecified** — Wildcard `LISTEN_ADDR` (`:8080`, `0.0.0.0:8080`, `[::]:8080`) normalization and shutdown timeout.
12. **[Nit] `--platform=$BUILDPLATFORM` Not Noted for Cross-Compilation**.
13. **[Nit] Negative/Zero `timeout_seconds` Handling on Stop/Restart**.
14. **[Nit] `service_test.go` Missing `update_container` Force Case** (matching digest with `force=true`).

---

## `egm-codebase-details` Findings

1. **[Blocker] Go version mismatch with `github.com/modelcontextprotocol/go-sdk`** — Plan specifies Go 1.24+, but `go-sdk` requires **`go 1.25.0`** (and recommends Go 1.25's `net/http.NewCrossOriginProtection()`). Update `go.mod` and `Dockerfile` to Go 1.25+.
2. **[Blocker] Deprecated/no-op Docker SDK option & ambiguous module path** — Commit to `github.com/moby/moby/client` vs `github.com/docker/docker/client` (different APIs). In `moby/moby/client`, `client.WithAPIVersionNegotiation()` is deprecated/no-op because negotiation is enabled by default.
3. **[Blocker] `DockerClient` interface omits `ImageInspect`** — Required for post-pull digest comparison (`already_up_to_date`). Also specify draining/checking errors on `ImagePull`'s `io.ReadCloser`.
4. **[Major] Custom `Origin`/`Host` middleware duplicates/conflicts with SDK & stdlib protection** — `mcp.StreamableHTTPHandler` already enables DNS rebinding protection (`DisableLocalhostProtection: false`), and `go-sdk` recommends Go 1.25's stdlib `http.NewCrossOriginProtection()`. Also notes `StreamKeepAlive` and `MaxRequestBodyBytes` options exist on `StreamableHTTPOptions`.
5. **[Major] Non-existent file reference in Additional Resources** — `./container-lifecycle.md` does not exist; file is `docs/designs/container-lifecycle.md` (and `concepts_brief.md` sits in root).
6. **[Major] Open design decisions violate Zero-Decision Rule** — `remove_container` `force=true`, CI `permissions`/tagging, and `golangci-lint` conditional.
7. **[Major] Missing edge cases in `update_container` network & container recreation** — `ImagePull` stream handling, special `NetworkMode` values (`host`, `none`, `container:<id>`), and stripping stale ID aliases.
8. **[Major] Config drift between Technical Plan and Detailed Implementation Plan** — `DISABLE_SELF_PROTECT` and `DOCKER_HOST` omitted from `config.go`; `-healthcheck` wildcard address normalization.
9. **[Nit] Multi-arch `Dockerfile` cross-compilation directive missing** — Add `FROM --platform=$BUILDPLATFORM golang:1.25 AS builder`.
10. **[Nit] Note CGO requirement for `go test -race` vs. static binary build** — `go test -race ./...` needs `CGO_ENABLED=1` while `Dockerfile` uses `CGO_ENABLED=0`.

---

## `egm-style` Findings

1. **[Major] `9. internal/lifecycle/service.go` — `"stop gracefully ... (or pass Force if decided during implementation testing)"`** — Deferred contract and vague stop phrasing.
2. **[Major] `9. internal/lifecycle/service.go` — `"return compact summaries with denied flag"`** — Ungrounded `"compact"`; enumerate fields or point to schema.
3. **[Major] `Verification Plan` — `"(and golangci-lint run if configured in CI)"`** — Conditional caveat not present in `ci.yml`.
4. **[Major] `Verification Plan` — `"contains only the static Go binary on distroless/static-debian12"`** — Overstates contents; say `"adds only the static Go binary on top of distroless/static-debian12"` and state check method.
5. **[Major] `13. internal/httpserver/server.go` — `"rejecting mismatched cross-site Origin headers not in defaults or ALLOWED_ORIGINS"`** — Stacked qualifiers and undefined `"defaults"`.
6. **[Nit] `1. go.mod`** — `"minimal"` / `"supply-chain surface"` -> `"Add no other direct dependencies."`
7. **[Nit] `2. cmd/container-lifecycle/main.go`** — Split dense startup sentence; specify shutdown draining.
8. **[Nit] `7. internal/lifecycle/docker.go`** — `"minimal"` + `"only the calls required"` redundant; `"business logic"` -> `"lifecycle logic"`.
9. **[Nit] `8. internal/lifecycle/locks.go`** — Name the conflict error type; drop redundant `"immediately"`.
10. **[Nit] `9/11/12` — `"structured result/JSON responses"`** — Replace filler with typed struct names.
11. **[Nit] `9. internal/lifecycle/service.go`** — Run-on `UpdateContainer` bullet; replace `"Dozzle-style"` shorthand and telegraphic `"wait stability window + healthcheck"`.
12. **[Nit] `11. internal/mcpserver/server.go`** — Drop subjective `"clear"` and standardize `"strictly"` -> `"exactly"`.
13. **[Nit] `15. Dockerfile`** — Remove `"or matching pinned version"` hedge.
14. **[Nit] `17. README.md`** — Drop `"concise"`; briefly define `"Compose drift"`.
15. **[Nit] `Verification Plan`** — Replace `"verify expected outcomes"` with concrete assertions.
