# Code Reviewer Instructions (`container-lifecycle`)

Focus on correctness, security boundaries, and maintainability. Keep findings concise and grounded in this repository's actual behavior.

## Repository Conventions

- **Go toolchain:** Go 1.27 (`go.mod`, `Dockerfile` builder image, and CI). Keep code `gofmt`-clean, pass `go vet ./...`, and pass `go test -race ./...` with `CGO_ENABLED=1`.
- **Container image:** Multi-stage static binary (`CGO_ENABLED=0`) on `gcr.io/distroless/static-debian12`, running as non-root `USER 1001:1001`, exposing `8080`, with `-healthcheck` for container health probes. Do not assume a shell or extra binaries exist in the runtime image.
- **MCP & HTTP surface:**
  - `const version` in `internal/server/server.go` must match the release tag and the `initialize` response's `serverInfo.version`.
  - `GET /healthz` is unauthenticated and returns HTTP 200 `ok\n`.
  - `/mcp` enforces `http.NewCrossOriginProtection()` outside constant-time bearer auth (`AUTH_TOKEN`).
- **Configuration & security invariants:**
  - `AUTH_TOKEN` is required (fail-fast exit) when `LISTEN_ADDR` is non-loopback; empty-after-trim `AUTH_TOKEN` is invalid.
  - `ENABLE_EXEC` defaults to `false`; `exec_container` is only registered when explicitly enabled.
  - Never log environment variable values or secrets (audit logs truncate `cmd`/`image` only).
  - Preserve the `run_container` hardened defaults and `exec_container` host-escape refusal rules recorded in `docs/adr/0001-add-run-and-exec-tools.md`.
- **Local validation & ADRs:** Follow the Docker-based validation steps in `AGENTS.md` (do not assume a host Go toolchain). Flag architectural changes that contradict or bypass an accepted ADR in `docs/adr/`.
- **GitHub Actions:** Keep third-party actions pinned by full commit SHA with a `# vX.Y.Z` comment so Dependabot can manage updates. Do not use `pull_request_target` with untrusted PR code.
