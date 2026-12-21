# Stage 7: Critic Review (`critic_report.md`)

* **Target:** `design_draft.md` (`FeatureRange: lines 1..295`)
* **GoldfishContext:** `discussion_13.json`
* **Reviewers:** `egm-design` (`feature-spec-standard.md`), `egm-structural` (`feature-spec-standard.md`), `egm-style` (no standard)

---

## `egm-design` Findings

1. **[Blocker] Missing `Risks & Mitigations` Section**
   * **Affected Scope:** Lines 1–295 (`feature-spec-standard.md` compliance)
   * **Issue:** Required `Risks & Mitigations` section is missing. Partial update failure, daemon disconnect/restart mid-update, registry pull failures/rate limits, proxy timeouts, `docker compose up` drift, and unauthenticated non-loopback exposure are scattered or unaddressed.
   * **Remediation:** Add `## Risks & Mitigations` covering failure modes, security implications, timeout/resource limits, and `rollback_failed` recovery.

2. **[Blocker] Undefined Default `Host`/`Origin` Validation**
   * **Affected Scope:** `internal/config` and `internal/httpserver`
   * **Issue:** Default allowed `Host`/`Origin` values are unspecified when `LISTEN_ADDR` is `:8080`. Loopback-only breaks LAN agents; allowing any `Host` defeats DNS-rebinding protection. Non-loopback bind without `AUTH_TOKEN` fails open with only a warning.
   * **Remediation:** Specify default allowed `Host`/`Origin` values explicitly, and consider failing closed (or requiring explicit opt-in) on non-loopback unauthenticated binds.

3. **[Blocker] `update_container` State Machine Omits Rollback for `Create`, `NetworkConnect`, and `Start`**
   * **Affected Scope:** `### update_container State Machine`
   * **Issue:** Diagram branches to rollback only after `Start` + stability/healthcheck. Failures in `ContainerCreate`, `NetworkConnect`, or `ContainerStart` have no rollback path, risking stranded stopped/renamed containers. `<name>-backup-<unix>` can collide on retried updates.
   * **Remediation:** Route `Create`, `NetworkConnect`, and `Start` failures through rollback and use a collision-safe suffix (Unix ns or random hex).

4. **[Blocker] Concurrent Mutation Lock Race During `update_container` Recreate**
   * **Affected Scope:** `internal/lifecycle` and `### update_container State Machine`
   * **Issue:** Lock is held on the old container's 64-char ID. Once recreated under the original name, the new container gets a new 64-char ID; concurrent calls targeting `<name>` bypass the lock during stability/healthcheck wait or rollback.
   * **Remediation:** Lock both the canonical 64-char ID and normalized container name (or register the new container ID under the active lock on `ContainerCreate`), and evict idle entries.

5. **[Major] Docker Image Digest Comparison Is Underspecified**
   * **Affected Scope:** `### update_container State Machine` (`already_up_to_date`)
   * **Issue:** `ContainerInspect().Image` returns local image ID while registry manifest digests live in `RepoDigests`. Comparing mismatched fields never matches. Local-only, digest-pinned, and multi-arch images are unaddressed.
   * **Remediation:** Compare `container.Image` against pulled `ImageInspect(ref).ID`, with explicit handling for local-only/unpullable images.

6. **[Major] Docker Volume & Network Preservation Traps in `update_container`**
   * **Affected Scope:** `### update_container State Machine` ("Key preservation details during recreate")
   * **Issue:** Copying `InspectResponse.Mounts` into `HostConfig.Mounts` while leaving `HostConfig.Binds` populated causes HTTP 400 (`Duplicate mount point`). Calling `NetworkConnect` fails on `host`/`none`/`container:<id>` modes; copying `EndpointSettings` wholesale carries stale short-ID aliases and dynamic IPs/MACs.
   * **Remediation:** Deduplicate mounts by `Destination`; skip `NetworkConnect` for special network modes; strip auto-generated aliases and dynamic IPs.

7. **[Major] Deny-List Normalization, Short-ID Resolution, and Recreated Container Protection**
   * **Affected Scope:** `internal/denylist`
   * **Issue:** Docker `InspectResponse.Name` includes leading `/`; short IDs in `DENY_LIST` need resolution or prefix matching; recreated containers get new 64-char IDs so name matching must run at mutation time.
   * **Remediation:** Strip leading `/`, normalize whitespace, prefix-match IDs, and evaluate both canonical 64-char ID and current normalized name on every mutation.

8. **[Major] Synchronous Multi-Minute `update_container` Has No Keepalive or Timeout Strategy**
   * **Affected Scope:** `### Tool Interface Summary` and `## Technical Plan`
   * **Issue:** Pull + stop + 10s stability + 120s healthcheck can exceed 2–5 min; reverse proxies commonly time out at 60s. `SIGINT`/`SIGTERM` does not drain detached post-stop goroutines.
   * **Remediation:** Specify HTTP `WriteTimeout`, proxy timeout guidance (or SSE keepalives/progress notifications), graceful shutdown drain for active swaps, and startup detection for orphaned backup containers.

9. **[Major] Secret Redaction Omits `Healthcheck.Test` and Leaves `Cmd`/`Entrypoint`/`Labels` Unresolved**
   * **Affected Scope:** `### Data Redaction Scope` and `## Open Questions` (Q4)
   * **Issue:** `Config.Healthcheck.Test` can also contain inline credentials.
   * **Remediation:** Resolve Q4 explicitly—state what is omitted (`Config.Env`) vs. exposed as a documented limitation.

10. **[Major] Internal Contradiction Between `Open Questions` and Decided Architecture**
    * **Affected Scope:** `## Open Questions` vs. `## Technical Plan` and `## Alternatives Considered`
    * **Issue:** Q5–Q7 (and parts of Q1–Q4) remain marked open despite concrete commitments downstream.
    * **Remediation:** Remove answered questions or mark downstream values as provisional defaults.

11. **[Nit] Audit Logging Placed in Wrong Layer** — HTTP middleware cannot observe MCP tool name, target, or resolved container ID; move tool audit logging into `internal/mcpserver` or `internal/lifecycle`.
12. **[Nit] `/healthz` Liveness vs. Readiness Ambiguity** — Avoid blocking `/healthz` on Docker daemon ping to prevent restarting mid-update.
13. **[Nit] Scope Rationale for Read-Only Tools** — Document why `list_containers` and `get_container` were added beyond the five mutating actions in `discussion #13`.
14. **[Nit] `DISABLE_SELF_PROTECT` Env Var Surface** — Remove from production contract or log critical warning when set.

---

## `egm-structural` Findings

1. **[Major] Missing `Risks & Mitigations` / `Risks & Limits` Section** (matches `egm-design` #1).
2. **[Major] Mis-nested H3 Headings (`### Additional Resources`, `### Future Improvements`)** — Promote both to H2 (`##`).
3. **[Major] Alternatives Rule Violation (Unlinked `"Rejected by author"`)** — Alternatives A, B, and C say `"Rejected by author: ..."` without linking the issue/discussion/PR recording those decisions (`discussion_13.json` does not record them). Rephrase as concrete technical/scope trade-offs or link the exact source.
4. **[Major] Internal Contradiction Between `Open Questions` and Downstream Sections** (matches `egm-design` #10).
5. **[Major] Broken Relative Link (`./container-lifecycle.md`)** — File resides at `docs/designs/container-lifecycle.md`, not root.
6. **[Nit] `## Open Questions` Placement** — Move after `## Technical Plan` or `## Alternatives Considered`.
7. **[Nit] Architecture Diagram Uses Shortened Tool Names** — Use canonical `start_container`, `stop_container`, `restart_container`, `remove_container`, `update_container`.
8. **[Nit] Minor Contract Consistency** — Enumerate `update_container` status values in the table; standardize `"omit"` vs. `"redact"`; clarify `DISABLE_SELF_PROTECT`.

---

## `egm-style` Findings

1. **[Major] `"atomic-feeling"` (`## The Problem`)** — Subjective/inaccurate; the update workflow has downtime and rollback can fail. Use `"pull-recreate-verify-rollback workflow"`.
2. **[Major] `"minimal hardened container image"` (`## Goals`)** — Ungrounded adjectives; replace with concrete properties (static binary, no shell or package manager).
3. **[Major] `"Prevent accidental secret leakage"` (`## Goals`)** — Overstates scope since only `Config.Env` values are omitted. Narrow to `"Omit Config.Env values by default in get_container."`
4. **[Major] `## Open Questions` vs. Downstream Sections** (matches `egm-design` #10).
5. **[Major] `"the smallest hardened multi-arch image and native parity"` (`Alternative A`)** — Unprovable superlative and jargon; rewrite as `"Go produces a smaller multi-arch image without a runtime interpreter and matches Dozzle's Go Docker SDK usage."`
6. **[Nit] `"narrow"`, `"accident-prevention guardrails built in"`, `"minimal"` (`## The Problem`)** — Replace with concrete terms.
7. **[Nit] `"strictly seven"` vs. `"exactly seven"` (`## Goals`)** — Use `"exactly"` consistently.
8. **[Nit] `"Prevent accidental self-destruction"` (`## Goals`)** — Prefer `"Block mutating calls against the server's own container by default via the deny list."`
9. **[Nit] `"sane defaults"` & `DISABLE_SELF_PROTECT` wording (`internal/config`)** — Use `"default values"` and clarify or remove `DISABLE_SELF_PROTECT`.
10. **[Nit] `"prominent warning"` / `"silently pretending"` (`internal/denylist`)** — Specify concrete `WARN`/`ERROR` log behavior.
11. **[Nit] `"omit"` vs. `"redact"` inconsistency** — Standardize on `"omit"`.
12. **[Nit] `"(validatable during implementation)"` hedging** — State v1 behavior directly.
13. **[Nit] `"sub-second to a few seconds"` (`Non-Functional Requirements`)** — Uncalibrated; state single Docker API round-trip and `STOP_TIMEOUT_SECONDS` (default 10s).
