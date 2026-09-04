# gstop View Compatibility Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Add local-view capability discovery and transparent query routing while preserving existing `GS_*` behavior and release it as gstop v1.6.4.

**Architecture:** A pure `dbcompat` catalog selects ordered view candidates from discovered relation columns. `dbconn.DB` performs one retryable, concurrency-safe catalog probe after connection and rewrites only known SQL identifiers through the immutable selected profile.

**Tech Stack:** Go, `database/sql`, openGauss connector, table-driven Go tests, shell release scripts.

**Spec:** `docs/superpowers/specs/2026-09-04-gstop-view-compatibility-design.md`

## Global Constraints

- Keep current local-node metric semantics; do not introduce topology detection or global/summary views.
- Prefer every current `GS_*` source when it exists, is selectable, and has the required fields.
- Never probe an optional relation by selecting from it.
- Do not rewrite SQL literals, quoted identifiers, or comments.
- Do not mark the shared connection unhealthy when the compatibility catalog probe fails.
- Release gstop as `v1.6.4`; do not change the gsbench version.

---

### Task 1: Pure compatibility catalog and SQL routing

**Files:**
- Create: `internal/dbcompat/views.go`
- Create: `internal/dbcompat/views_test.go`

**Interfaces:**
- Produces: `Relation`, `ViewProfile`, `SelectViewProfile([]Relation)`, `ViewProfile.Rewrite(string)`, and `ViewProfile.Selections()`.

- [x] Write table-driven failing tests proving original-view priority, fallback selection, missing-column rejection, unresolved-source behavior, qualified/unqualified identifier rewriting, and literal/comment preservation.
- [x] Run `go test ./internal/dbcompat -run 'TestSelectViewProfile|TestViewProfileRewrite' -count=1` and confirm failure because the API is absent.
- [x] Implement the fixed six-source catalog, immutable selector, and SQL-aware identifier rewriter.
- [x] Run the focused tests and confirm success.

### Task 2: Retryable database discovery

**Files:**
- Modify: `internal/dbconn/dbconn.go`
- Create: `internal/dbconn/view_compat.go`
- Create: `internal/dbconn/view_compat_test.go`

**Interfaces:**
- Consumes: `dbcompat.SelectViewProfile` and `ViewProfile.Rewrite`.
- Produces: compatibility discovery invoked before each real query until the first successful catalog scan, then cached.

- [x] Write failing tests with a real `database/sql/driver` double proving catalog rows become bindings, concurrent calls perform one successful probe, and a failed first probe is retried without changing health.
- [x] Run `go test ./internal/dbconn -run 'TestViewCompatibility' -count=1` and confirm the expected failures.
- [x] Add the catalog SQL, scanner, retryable synchronization, one-time selection logging, and pre-query rewrite call.
- [x] Run focused dbconn tests and confirm success.

### Task 3: Normalize fragile built-in queries

**Files:**
- Modify: `internal/monitor/memory.go`
- Modify: `internal/monitor/memory_refresh_test.go`

**Interfaces:**
- Consumes: the transparent dbconn rewriter.
- Produces: explicit thread-memory columns instead of `SELECT *`, preserving the existing nine-column parser layout.

- [x] Write a failing query-contract test requiring the explicit thread-memory column order.
- [x] Run the focused monitor test and confirm failure against `SELECT *`.
- [x] Replace `SELECT *` with `threadid, tid, thrdtype, contextname, level, parent, totalsize, freesize, usedsize`.
- [x] Run `go test ./internal/monitor -count=1` and confirm success.

### Task 4: Version and release metadata

**Files:**
- Modify: `cmd/gstop/main.go`
- Modify: `cmd/gstop/main_test.go`
- Modify: `scripts/build.sh`
- Modify: `scripts/install.sh`
- Modify: `scripts/run.sh`
- Modify: `cmd/gstop/build_script_test.go`
- Modify: `cmd/gstop/install_script_test.go`
- Modify: `README.md`

**Interfaces:**
- Produces: consistent `gstop v1.6.4` metadata in CLI, packages, installer, launcher, tests, and documentation while retaining the current gsbench version.

- [x] Change version expectations in tests first and run `go test ./cmd/gstop -count=1` to confirm they fail on v1.6.3.
- [x] Update runtime and packaging metadata to v1.6.4 without altering gsbench metadata.
- [x] Run the focused command tests and confirm success.

### Task 5: Verification, package, live smoke, and delivery

**Files:**
- Generated and ignored: `dist/gstop_v1.6.4_linux_arm64_20260904.tar.gz`
- Generated and ignored: `dist/gstop_v1.6.4_linux_amd64_20260904.tar.gz`
- Create: `internal/dbconn/view_compat_live_test.go`

**Interfaces:**
- Produces: verified source commit on `main` and matching GitHub remote head.

- [x] Run `gofmt` on changed Go files.
- [x] Run `go test ./... -count=1`, `go test -race ./... -count=1`, and `go vet ./...`.
- [x] Run `./scripts/build.sh v1.6.4` and validate both packages with their `SHA256SUMS`.
- [x] Build a Darwin binary, verify `gstop --version`, and run the existing local live smoke tests against the configured openGauss 5 instance.
- [x] Inspect the final diff and confirm no distributed/global behavior or gsbench version change entered the release.
- [ ] Commit the scoped source/docs changes on `main`, push `origin main`, and verify the remote SHA equals local `HEAD`.
