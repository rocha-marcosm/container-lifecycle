# ADR 0001: Add Guardrailed `run_container` and Opt-In `exec_container` Tools

- **Status:** Accepted
- **Date:** 2026-12-24
- **Context:** Issue #10 ("add tools for `run` and `exec`")

## Context

The initial v0.0.1 design (`docs/designs/container-lifecycle.md`) scoped `container-lifecycle` to seven tools and listed `exec` and container creation under Non-Goals because unrestricted `docker run` and `docker exec` expose secret inspection, host-escape vectors, and resource exhaustion.

In practice, trusted LAN agents managing a Docker host need to launch disposable/service containers (`run_container`) and, when an operator explicitly allows it, run diagnostic or maintenance commands inside running containers (`exec_container`).

## Decision

Expand the MCP tool surface from seven tools to **eight tools by default** (adding `run_container`) and **nine tools when `ENABLE_EXEC=true`** (adding `exec_container`), with explicit guardrails on both tools.

### Guardrails

1. **Opt-in `exec_container` (S1):** Disabled by default (`ENABLE_EXEC=false`). The tool is only registered on the MCP server when `ENABLE_EXEC=true`.
2. **Host-escape refusal on `exec_container` (S2):** Even when enabled, `exec_container` inspects the target container and refuses with `ErrContainerDenied` if it is `--privileged`, has any `CapAdd`, shares host `PID`/`IPC`/`network`/`UTS`/`cgroup`/`user` namespaces, shares another container's `PID`/`IPC`/`network` namespace (`container:<other>`), exposes host `Devices` or `DeviceRequests`, or has a bind mount of `/`, `/var/run`, `/run`, `/etc`, `/run/docker*`, `/var/run/docker*`, `/var/lib/docker*`, `/run/podman*`, `/run/crio*`, or any `*.sock` path. (Named volumes under `/var/lib/docker/volumes/...` and ordinary app bind mounts such as `/srv/app` remain allowed.)
3. **Hardened `run_container` defaults (S5, S6, S7):**
   - Never exposes `--privileged`, host bind mounts, capabilities, or host namespaces.
   - Sets `SecurityOpt: ["no-new-privileges:true"]`, `PidsLimit: 1024`, `Memory: 2 GiB`, `NanoCPUs: 2_000_000_000` (2 CPUs), and `LogConfig: json-file` (`max-size=10m`, `max-file=3`).
   - Bounds aggregate concurrent `run_container` calls via an in-flight semaphore (max 4 concurrent creations, returning `ErrContainerBusy` when full).
   - Port mappings default host IP to `127.0.0.1`; exposing wider interfaces requires an explicit IP (e.g. `0.0.0.0:8080:80`).
   - Tags created containers with `io.github.rocha-marcosm.container-lifecycle.created-by=run_container`.
   - Enforces the deny list (including `DeniedCreationName` to block `>=12`-char hex names shadowing a denied/self container ID) and in-flight lock on `name`, and cleans up the container with an uncanceled context if `ContainerStart` fails.
4. **Exec bounds & auditability (S3, S4, S9):**
   - Non-TTY, not `--privileged` (runs as the container's default user).
   - Output capped at `64 KiB` per stream (`stdout` and `stderr` separately) with `stdout_truncated` / `stderr_truncated` indicators.
   - Timeout bounded to `1–300s` (default `30s`), returning `status: "timed_out"`, `timed_out: true`, `exit_code: -1`, and partial output when exceeded.
   - Audit logs record `cmd` (truncated) for `exec_container` and `image` (truncated) for `run_container`, never `env` values.

## Accepted Risks

- **Secret exposure when `ENABLE_EXEC=true`:** `exec_container` can read environment variables (`env`) and secret files inside any non-denied, non-host-escape container, which supersedes `get_container`'s env-value redaction. Mitigated by keeping `ENABLE_EXEC=false` by default and documenting the trade-off in the README trust model.
- **Exec timeout detaches rather than kills:** The Docker Engine API has no direct kill-exec endpoint. On timeout, `container-lifecycle` closes the attach stream and returns partial output, but the in-container process may continue running. Wrapping commands in `timeout -s KILL` was rejected because minimal/distroless/BusyBox images either lack `timeout` or use incompatible flags.
- **Arbitrary image pulls (`pull: true`):** Pulling large images can consume host disk space. This matches `update_container` and is accepted under the trusted-LAN threat model.
- **Lock duration during exec:** `exec_container` holds the per-container lock for up to `300s`, blocking concurrent `stop`/`restart`/`update`/`remove` calls on that container until the exec completes or times out.
