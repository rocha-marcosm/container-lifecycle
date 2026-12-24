## Agent skills

### Issue tracker

Issues and specs live as GitHub issues in `rocha-marcosm/container-lifecycle` (via `gh`). See `docs/agents/issue-tracker.md`.

### Triage labels

Default canonical labels: `needs-triage`, `needs-info`, `ready-for-agent`, `ready-for-human`, `wontfix`. See `docs/agents/triage-labels.md`.

### Domain docs

Single-context: `GLOSSARY.md` + `docs/adr/` at repo root. See `docs/agents/domain.md`.

## Local validation (required before pushing)

Never push — branch, `main`, or tag — until the exact tree being pushed passes local validation. CI green is not a substitute for local validation, and a passing run on an earlier version of the tree does not count: re-run the affected steps after any fix or review-comment change.

Do not assume a host Go or linter toolchain exists. Validate with the same builder image the `Dockerfile` uses: take the `golang:` ref (tag + digest) from line 1 of `Dockerfile` at run time — do not hardcode a digest here, it will rot on the next Dependabot bump.

1. Format, vet, and race-test (mirrors `gofmt` from `lint` and the CI `test` job):

   ```sh
   docker run --rm -v "$PWD:/src" -w /src -e CGO_ENABLED=1 <builder-image> sh -c \
     'test -z "$(gofmt -l .)" && go vet ./... && go test -race ./...'
   ```

   `gofmt -l .` must print nothing. If `go.mod`/`go.sum` changed, also run `go mod tidy` in the same container and confirm the resulting diff is only the expected version/`toolchain` changes.

2. Lint Go and `Dockerfile` (mirrors the CI `lint` and `docker-lint` jobs):

   ```sh
   docker run --rm -v "$PWD:/src" -w /src golangci/golangci-lint:v2.16.0 \
     golangci-lint run
   docker run --rm -i ghcr.io/hadolint/hadolint:v2.15.1 \
     hadolint --failure-threshold warning - < Dockerfile
   ```

3. Build the image for both target platforms:

   ```sh
   docker buildx build --platform linux/amd64,linux/arm64 -t container-lifecycle:local --load .
   ```

4. Smoke-test the built image. `AUTH_TOKEN` is required because the default `LISTEN_ADDR` (`:8080`) is non-loopback inside the container:

   ```sh
   docker run -d --rm --name cl-smoke -e AUTH_TOKEN=smoke-test-token -p 127.0.0.1:18080:8080 container-lifecycle:local
   curl -s http://127.0.0.1:18080/healthz   # expect: ok (HTTP 200)
   curl -s -X POST http://127.0.0.1:18080/mcp \
     -H 'Content-Type: application/json' -H 'Accept: application/json, text/event-stream' \
     -H 'Authorization: Bearer smoke-test-token' \
     -d '{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"smoke","version":"0"}}}'
   docker stop cl-smoke
   ```

   The `initialize` result's `serverInfo.version` must match `const version` in `internal/server/server.go` — this catches a forgotten version bump before tagging a release.

Steps 3–4 are required whenever application code, `go.mod`/`go.sum`, the `Dockerfile`, or CI changed. For docs-only changes, re-read the final diff instead. If Docker is unavailable or any step fails, fix locally and re-run; if you cannot validate, stop and report that instead of pushing.
