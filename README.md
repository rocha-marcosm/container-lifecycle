# container-lifecycle

MCP server that exposes container lifecycle actions — start, stop, restart, remove, update, run, and exec — to code agents.

A multi-arch (`linux/amd64`, `linux/arm64`) Go 1.27 MCP server, single static binary (`CGO_ENABLED=0`) on `gcr.io/distroless/static-debian12`, running on a Docker host with `/var/run/docker.sock` mounted. Stateless Streamable HTTP at `/mcp` plus `/healthz`, eight guardrailed tools by default (nine with opt-in `ENABLE_EXEC=true`) for trusted LAN agents.

## ⚠️ Trust model — read this first

**`docker.sock` access is root-equivalent on the host.** Anyone who can call this server's mutating tools can start, stop, remove, create, and recreate containers (including pulling arbitrary images, which can fill host disk space via `update_container` or `run_container` with `pull: true`). This server is a **guardrailed tool surface for trusted LAN agents, not a security boundary**:

- Run it only on a private/trusted network.
- The deny list and bearer token are guardrails against accidents (and a compromised agent acting carelessly), not a sandbox. A token is **required** whenever the server binds a non-loopback address — which includes every container deployment, since the in-container bind is `:8080` even when the host port is published on loopback only. Startup refuses otherwise; token-free operation is only possible on a loopback bind (e.g. `LISTEN_ADDR=127.0.0.1:8080 go run ./cmd/container-lifecycle`).
- Never expose `/mcp` to the internet.
- `exec_container` (disabled unless `ENABLE_EXEC=true`) can read every environment variable, secret file, and credential inside any container that is not on the deny list. Enabling it removes the env-redaction guarantee of `get_container`. Even when enabled, `exec_container` refuses containers that can escape to the host (`--privileged`, `CapAdd`, host `PID`/`IPC`/`network`/`UTS`/`cgroup`/`user` namespaces, shared `container:*` namespaces, host devices, or bind mounts of `/`, `/var/run`, `/run`, `/etc`, `/run/docker*`, `/var/run/docker*`, `/var/lib/docker*`, `/run/podman*`, `/run/crio*`, or `*.sock`).

## Quick start

### docker run

```bash
docker run -d --name container-lifecycle \
  --group-add "$(stat -c '%g' /var/run/docker.sock)" \
  -v /var/run/docker.sock:/var/run/docker.sock \
  -p 127.0.0.1:8080:8080 \
  -e AUTH_TOKEN="$(openssl rand -hex 32)" \
  ghcr.io/rocha-marcosm/container-lifecycle:latest
```

The image runs as non-root `1001:1001` by default (`USER 1001:1001` in `Dockerfile`). Pass `--group-add` with the numeric group ID of `/var/run/docker.sock` so the container can open the socket. For a Compose setup with a read-only root filesystem and dropped Linux capabilities, see [Hardened deployment](#hardened-deployment).

### compose.yaml

```yaml
services:
  container-lifecycle:
    image: ghcr.io/rocha-marcosm/container-lifecycle:latest
    group_add:
      - "${DOCKER_GID:?set DOCKER_GID in .env — from: stat -c '%g' /var/run/docker.sock}"
    volumes:
      - /var/run/docker.sock:/var/run/docker.sock
    ports:
      - "127.0.0.1:8080:8080"
    environment:
      AUTH_TOKEN: "${AUTH_TOKEN:?set AUTH_TOKEN in .env — generate: openssl rand -hex 32}"
      DENY_LIST: ""             # strongly recommended: comma-separated critical infra names/IDs (e.g. reverse proxy, DB, VPN, log viewer)
    restart: unless-stopped
```

Endpoints:

- `POST /mcp` — Streamable HTTP MCP endpoint (stateless)
- `GET /healthz` — process liveness, always `200 OK` (never pings Docker)

### Hardened deployment

Use [`examples/compose-example.yaml`](examples/compose-example.yaml) to reduce the blast radius inside the container:

- The image sets `USER 1001:1001` so the process runs as a non-root user and group without extra Compose fields.
- `group_add` grants access to `/var/run/docker.sock` through the host `docker` group ID.
- `read_only: true` mounts the container root filesystem read-only.
- `cap_drop: [ALL]` removes all Linux capabilities from the container process.
- `security_opt: [no-new-privileges:true]` blocks privilege escalation inside the container.
- `/var/run/docker.sock:/var/run/docker.sock:ro` prevents modifying or unlinking the socket node inside the container; Docker API calls remain read-write.

Linux checks numeric group ownership on the host socket file (`/var/run/docker.sock`). A fixed container GID such as `1001` cannot open the socket unless the host socket group matches that GID or you add the host `docker` group ID with `group_add`.

Access to `/var/run/docker.sock` remains root-equivalent on the host even when the container runs as UID `1001`. These settings limit what an attacker can modify inside the container process.

To deploy the hardened Compose file on a Docker host:

1. Find the numeric group ID of `/var/run/docker.sock`:

   ```bash
   stat -c '%g' /var/run/docker.sock
   ```

2. Set `DOCKER_GID` and `AUTH_TOKEN` in a `.env` file next to `compose.yaml`:

   ```bash
   DOCKER_GID=<gid-from-step-1>
   AUTH_TOKEN=<output-of-openssl-rand-hex-32>
   ```

3. Copy [`examples/compose-example.yaml`](examples/compose-example.yaml) to `compose.yaml`, set `DENY_LIST` for critical containers, and start the stack:

   ```bash
   docker compose up -d
   ```

On hosts where `/var/run/docker.sock` is owned by `0:0` with mode `660` (for example some NAS appliances without a `docker` group), set `DOCKER_GID=0`.

### Using alongside Dozzle

Use [`examples/compose-dozzle-example.yaml`](examples/compose-dozzle-example.yaml) to run `container-lifecycle` side by side with [Dozzle](https://github.com/amir20/dozzle) for read-only container logs and stats over Dozzle's native MCP endpoint (`/api/mcp`).

1. Create a `.env` file next to your `compose.yaml`:

   ```bash
   cat <<EOF > .env
   DOCKER_GID=$(stat -c '%g' /var/run/docker.sock)
   AUTH_TOKEN=$(openssl rand -hex 32)
   EOF
   ```

2. Copy [`examples/compose-dozzle-example.yaml`](examples/compose-dozzle-example.yaml) to `compose.yaml`, append any other critical containers (databases, reverse proxies, VPNs) to `DENY_LIST`, and start the stack:

   ```bash
   docker compose up -d
   ```

The two services stay decoupled on non-colliding loopback ports:

- `http://127.0.0.1:8080/mcp` — `container-lifecycle` (`Authorization: Bearer <AUTH_TOKEN>`)
- `http://127.0.0.1:8081/` and `http://127.0.0.1:8081/api/mcp` — Dozzle Web UI and stateless Streamable HTTP MCP endpoint

> **Security note:** With `DOZZLE_AUTH_PROVIDER` unset (`none`, Dozzle's default), Dozzle ignores `DOZZLE_MCP_TOKEN` and serves both the Web UI and `/api/mcp` without authentication. Loopback binding (`127.0.0.1:8081`) is the access boundary in the example file. Do not bind port `8081` to a LAN interface without enabling `DOZZLE_AUTH_PROVIDER` (`simple` or `oidc`) and TLS — see the [Dozzle MCP documentation](https://dozzle.dev/guide/mcp).

Configure both servers in your MCP client:

```json
{
  "mcpServers": {
    "container-lifecycle": {
      "type": "streamable-http",
      "url": "http://127.0.0.1:8080/mcp",
      "headers": {
        "Authorization": "Bearer <your-auth-token>"
      }
    },
    "dozzle": {
      "type": "streamable-http",
      "url": "http://127.0.0.1:8081/api/mcp"
    }
  }
}
```

If you enable `DOZZLE_AUTH_PROVIDER` (`simple` or `oidc`) with `DOZZLE_MCP_TOKEN`, add `"headers": { "Authorization": "Bearer <your-dozzle-mcp-token>" }` to the `dozzle` entry.

- **Read-only agents:** Configure only the `dozzle` entry so triage agents never receive `container-lifecycle`'s `AUTH_TOKEN`. Because Dozzle logs are unredacted and may contain secrets printed to stdout/stderr, grant access only to agents trusted with host-wide log visibility.
- **Verify protection:** Keep `container_name: dozzle` so `DENY_LIST: "dozzle"` matches regardless of the Compose project name. After startup, call `list_containers` on `container-lifecycle` and confirm `dozzle` reports `denied: true`.
- **Multi-host caution:** If you later attach remote hosts to Dozzle, mutating agents should resolve mutation targets through `container-lifecycle`'s `list_containers` so a remote container name is not confused with a local one.

## Configuration

All configuration is via environment variables (7 total):

| Variable | Default | Description |
|---|---|---|
| `LISTEN_ADDR` | `:8080` | Listen address, e.g. `127.0.0.1:8080` or `:8080` |
| `AUTH_TOKEN` | *(unset)* | Bearer token for `/mcp`. **Required** whenever `LISTEN_ADDR` is not loopback (including the default `:8080` inside Docker): startup refuses without it. Whitespace-only values fail startup. The token is never logged. Token-free operation is only allowed on loopback binds. |
| `DENY_LIST` | *(unset)* | Comma-separated container names or IDs (full or ≥12-char prefix) that mutating tools must refuse. Evaluated on every call, so recreated containers with a denied name stay blocked. |
| `SELF_CONTAINER_ID` | *(auto-detected)* | Explicit override for self-detection. Auto-detection uses the container hostname; if neither resolves, self-protection is inactive (startup `WARN`). An explicit value that cannot be inspected fails startup. |
| `ALLOWED_ORIGINS` | *(unset)* | Comma-separated trusted `Origin` values (exact, scheme required, e.g. `https://example.com`). |
| `ENABLE_EXEC` | `false` | Set to `true` to register the opt-in `exec_container` tool. Invalid non-boolean values fail startup. See [Trust model](#️-trust-model--read-this-first). |
| `DOCKER_HOST` | `unix:///var/run/docker.sock` | Standard Docker SDK env var. |

The server's own container is deny-listed by default (self-protection): mutating calls against it — by name, short ID, or full ID — are refused.

Hardcoded defaults (not configurable): MCP path `/mcp`, liveness path `/healthz`, default stop timeout `10s`, update stability window `10s`, update healthcheck timeout `120s`, `run_container` defaults (`no-new-privileges:true`, `PidsLimit: 1024`, `Memory: 2 GiB`, `NanoCPUs: 2 CPUs`, `json-file` log cap `10m × 3`, max 4 concurrent creations, loopback `127.0.0.1` port bind), exec default/max timeout `30s`/`300s`, exec output cap `64 KiB` per stream.

## Tools (8 default, 9 with `ENABLE_EXEC=true`)

Every tool call emits a structured JSON audit record (`tool`, `target`, `resolved_id`, `outcome`, `duration_ms`; `run_container` also logs `image` and `exec_container` logs `cmd`; oversized fields are truncated; `env` values are never logged). Mutating tools additionally check the deny list and an in-flight lock.

| Tool | Inputs | Behavior |
|---|---|---|
| `list_containers` | `include_stopped` (bool, default `true`) | Lists containers: short ID, name, image, state, status, health (parsed from Docker's status string), ports, created, `denied` flag. |
| `get_container` | `container` (ID or name) | Inspects one container. Returns `env_keys` — environment variable **names only, never values**. (v1 limitation: `Cmd`/`Entrypoint`/`Labels`/`Healthcheck.Test` are not returned.) |
| `start_container` | `container` | Starts the container → `{status: "started", id, name}` |
| `stop_container` | `container`, `timeout_seconds` (optional; omitted → 10, `0` allowed, negative rejected) | → `{status: "stopped", ...}` |
| `restart_container` | `container`, `timeout_seconds` (optional, same rules) | → `{status: "restarted", ...}` |
| `remove_container` | `container`, `force` (bool, default `false`) | Refuses running containers without `force=true`. With force: stop (10s) then remove, **volumes always left untouched** → `{status: "removed", ...}` |
| `update_container` | `container`, `force` (bool, default `false`) | Synchronous pull → stop/rename backup → recreate preserving config, bind mounts, anonymous volumes and networks → 10s stability + healthcheck → `{status: "updated" \| "already_up_to_date" \| "rolled_back" \| "rollback_failed", id, name, previous_image_id, new_image_id, reason?}`. On failure the backup is renamed back and restarted (`rolled_back`); if that restart fails, `rollback_failed` leaves the backup container intact under its backup name. |
| `run_container` | `image`, optional `name`, `cmd`, `env`, `ports`, `working_dir`, `restart_policy`, `pull` | Creates and starts a new container with guardrailed defaults (`no-new-privileges:true`, `PidsLimit: 1024`, `Memory: 2 GiB`, `NanoCPUs: 2 CPUs`, `json-file` log cap `10m × 3`, max 4 concurrent creations, no privileged mode/host binds/host namespaces, ownership label `io.github.rocha-marcosm.container-lifecycle.created-by=run_container`). Port mappings default host IP to `127.0.0.1` (pass `0.0.0.0:...` explicitly to expose; `127.0.0.1::80` assigns an ephemeral host port). Rejects deny-listed names (including `>=12`-char hex ID prefixes) and cleans up on start failure → `{status: "running", id, name, image}`. |
| `exec_container` *(opt-in: `ENABLE_EXEC=true`)* | `container`, `cmd`, optional `working_dir`, `timeout_seconds` (1–300, default 30) | Runs a non-TTY exec (not `--privileged`; runs as the container's default user) inside a running container. Enforces deny list, host-escape refusal, and in-flight lock (holding the lock for up to 300s, which blocks concurrent stop/restart/update/remove on that container). Caps stdout/stderr at 64 KiB each. On timeout the command is detached, not killed; it may continue running inside the container → `{status: "exited" \| "timed_out", id, name, exit_code, timed_out?, stdout, stderr, stdout_truncated?, stderr_truncated?}`. |

Tool failures (deny-list rejection, busy container, running container without `force`, invalid arguments, Docker API errors) return MCP tool errors (`IsError: true`) with an actionable message.

HTTP hardening on `/mcp`: cross-origin protection (browser requests with untrusted `Origin` get `403`; non-browser clients without `Origin` are allowed), constant-time bearer auth (required on non-loopback binds; `401` + `WWW-Authenticate: Bearer`).

### ⚠️ `update_container` vs. compose files

`update_container` changes the **running** container only. It never modifies `docker-compose.yml` / `compose.yaml` on disk — a subsequent `docker compose up` will revert the container to the version declared in the compose file. This is intentional (see Non-goals).

## Local development

```bash
go build -o container-lifecycle ./cmd/container-lifecycle
go vet ./...
CGO_ENABLED=1 go test -race ./...   # race detector needs CGO; the shipped binary is CGO_ENABLED=0
docker buildx build --platform linux/amd64,linux/arm64 .
```

Run locally against the host socket (loopback bind):

```bash
LISTEN_ADDR=127.0.0.1:8080 go run ./cmd/container-lifecycle
```

Liveness probe (also the image `HEALTHCHECK`):

```bash
./container-lifecycle -healthcheck   # exits 0/1 against LISTEN_ADDR /healthz
```

## CI

Pull requests, pushes to `main`, `v*` tags, and manual `workflow_dispatch` runs execute the following GitHub Actions checks (`.github/workflows/ci.yml`):

| Job | Scope | Purpose |
|---|---|---|
| `test` | All events | `go vet ./...` and `CGO_ENABLED=1 go test -race ./...` |
| `lint` | All events | `gofmt -l .` and `golangci-lint` (`v2.16.0`) |
| `docker-lint` | All events | `hadolint` on `Dockerfile` (`failure-threshold: warning`) |
| `gitleaks` | Non-fork PRs, `main`, tags, manual | Secret scanning via `gitleaks-action` v3 (skipped on external fork PRs) |
| `smoke-test` | All events | Native `linux/amd64` build (`scope=amd64` BuildKit GHA cache) verifying missing-`AUTH_TOKEN` fail-fast, user `1001:1001`, `/healthz` `200 ok`, `-healthcheck` exit `0`, unauthenticated `/mcp` `401`, and `initialize` `serverInfo.version` matching `internal/server/server.go` |
| `build-check` | Pull requests only | Multi-arch (`linux/amd64,linux/arm64`) build with `push: false` (`scope=multi-arch` cache, read-only), gated on all check jobs (still runs on fork PRs when `gitleaks` is skipped) |
| `publish` | `main`, `v*` tags, manual | Multi-arch build and push to GHCR (`scope=multi-arch` cache with `mode=max` write), gated on all check jobs |

Superseded PR CI runs are cancelled automatically; `main`, `v*` tag, and `workflow_dispatch` runs are never cancelled. BuildKit GHA caches are read-only on PRs and written (`mode=max`) only on `main`, `v*` tags, and `workflow_dispatch`.

In addition, `.github/workflows/robin.yml` runs [Robin](https://github.com/antongulin/robin) AI PR review in advisor-only, diff-only comment mode (`agent-mode: "off"`, `request-changes: false`, `fail-on-high: false`) on non-fork PRs and on `/review`, `/robin`, `/summary`, or `/help` comments from repository maintainers/collaborators. Bot PRs are skipped automatically (`bot-review-policy: none`).

### Required organization secrets

Configure these secrets at the repository or organization level:

- `OPENROUTER_API_KEY` — API key for Robin AI PR review (`.github/workflows/robin.yml`, calling OpenRouter with `model: openrouter/free`).
- `GITLEAKS_LICENSE` — License key for `gitleaks/gitleaks-action` on organization repositories (`.github/workflows/ci.yml`). Not required for personal accounts.

## Non-goals

Logs/stats/file tools; image/volume/network management; modifying compose files on disk; scheduled updates, webhooks, SSE progress, rollback-history DB, orphan-backup scanners, multi-host/Swarm.

## Background

Created from [discussion #13](https://github.com/rocha-marcosm/projects/discussions/13) in `rocha-marcosm/projects`. Design: [`docs/designs/container-lifecycle.md`](docs/designs/container-lifecycle.md).
