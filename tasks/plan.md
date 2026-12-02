# Implementation Plan: unpx — V1

Source spec: `SPEC.md` (approved 2026-11-24, repo root, tracked)

Task tracker: **GitHub Issues** on `jakehildreth/unpx`, one issue per task. The Task List section below is an ordered index of issue links, not a duplicate checklist. Issue bodies carry acceptance criteria, verification steps, dependencies, and files per the planning skill's Step 4 structure.

## Overview

A single static Go binary, `unpx`, invoked as `unpx skills <command>` — a byte-level invocation-parity replacement for `npx skills` (vercel-labs/skills, vendored at the commit in `gen/upstream/PIN`) with no Node, npm, or git dependency for the common path. V1 ships ten commands (`add`, `remove`, `list`, `update`, `check`, `find`, `use`, `init`, `import`, plus `help`/`version`), its own lock files, read-only upstream lock readers, HTTP-only fetching, and a six-target attested release pipeline.

## Architecture Decisions

All decisions are in the spec's Decisions table; these are the ones that shape implementation order:

- **Vendored upstream sources** (`gen/upstream/` + `PIN`) are the foundation. The agent table generator, upstream lock readers, and M8 watch job all read from them. Nothing fetches upstream at build or runtime.
- **The unpx lock schema is the load-bearing contract.** `add`, `remove`, `update`, `check`, `import` all read or write it. It must land first and land right: sorted-key writes, atomic rename, lockfile concurrency, version converters.
- **`internal/uplock` is separate from `internal/lock`.** Read-only upstream code stays visibly distinct from unpx's read/write/migrate code, so a future contributor cannot "fix" unpx by writing upstream files.
- **One fetch path.** GitHub archives, well-known endpoints, and direct downloads are all plain HTTPS. `add` and `use` share `internal/fetch`. Generic git URLs error out until go-git (post-v1).
- **Prompts are a seam, not a scaffold.** `internal/prompt` wraps Huh so every command's `-y`/flag bypass is one code path, and `teatest` covers the pickers.
- **The ownership check gates every write.** It runs before store writes and agent-folder links, with the interrupted-install stray detection from the spec's Failure Atomicity section.

## Dependency Graph

```
M0 scaffold (module, lint, CI, LICENSE, README)
    │
M1 core model ──────────────┬────────────────────────────┐
  vendored upstream,        │                            │
  agent table, unpx lock,   │                            │
  uplock readers            │                            │
    │                       │                            │
M2 add (source, fetch,      │                            │
  link, prompt, ownership)  │                            │
    │                       │                            │
M3 remove / list / init ────┤                            │
    │                       │                            │
M4 update / check ──────────┤                            │
    │                       │                            │
M5 find / use ──────────────┤                            │
    │                       │                            │
M6 import ──────────────────┴──────── (needs both lock   │
    │                                  implementations)  │
M7 distribution ──────────────────── (needs a working    │
    │                                  binary + version  │
    │                                  check)            │
M8 upstream watch ─────────────── (needs gen/ + CI;      │
                                     independent of M2–M7)
```

M2 is the critical path: it builds `internal/source`, `internal/fetch`, `internal/link`, `internal/prompt`, and the ownership check — everything later commands reuse. M8 depends only on M0/M1 and can run in parallel with M2–M7 once the generator exists.

## Task List

Ordered index of GitHub Issues, one issue per task.

### Phase 1: Foundation (M0)
- [ ] Task 1: M0 — repository scaffold, CI, lint gate, LICENSE, README → [#1](https://github.com/jakehildreth/unpx/issues/1)

### Checkpoint: Foundation
- [ ] `go test -race ./...` and `golangci-lint run` green on Linux/macOS/Windows runners with one real test
- [ ] Review with Jake before proceeding

### Phase 2: Core model (M1)
- [ ] Task 2: M1a — vendor upstream sources at `57217cf` with PIN file and attribution → [#2](https://github.com/jakehildreth/unpx/issues/2)
- [ ] Task 3: M1b — agent table generator + embedded output → [#3](https://github.com/jakehildreth/unpx/issues/3)
- [ ] Task 4: M1c — unpx lock read/write/atomic-write/lockfile + converters → [#4](https://github.com/jakehildreth/unpx/issues/4)
- [ ] Task 5: M1d — upstream lock readers (global v3, project v1/v2) against fixtures → [#5](https://github.com/jakehildreth/unpx/issues/5)

### Checkpoint: Core model
- [ ] Every agent's paths tested for both scopes; lock round trips; lockfile contention test; converter paths; uplock fixtures pass
- [ ] Review with Jake before proceeding

### Phase 3: `add` (M2)
- [ ] Task 6: M2a — source parser at parity with `source-parser.ts` → [#6](https://github.com/jakehildreth/unpx/issues/6)
- [ ] Task 7: M2b — HTTP fetchers (GitHub archive, well-known, download) with path-safe extraction → [#7](https://github.com/jakehildreth/unpx/issues/7)
- [ ] Task 8: M2c — link modes (junction / relative symlink / copy / link) + dot-folder skip → [#8](https://github.com/jakehildreth/unpx/issues/8)
- [ ] Task 9: M2d — Huh pickers + `-y`/flag bypass + ownership check with stray detection → [#9](https://github.com/jakehildreth/unpx/issues/9)
- [ ] Task 10: M2e — wire `add` end to end (stage→rename→links→lock last), flag rulings, `docs/parity.md` created → [#10](https://github.com/jakehildreth/unpx/issues/10)

### Checkpoint: add
- [ ] Every `add` flag in parity.md as implemented or excluded-with-reason; a test per implemented flag
- [ ] Review with Jake before proceeding

### Phase 4: Remaining commands (M3–M6)
- [x] Task 11: M3 — `remove` / `list` / `init` → [#11](https://github.com/jakehildreth/unpx/issues/11)
- [x] Task 12: M4 — `update` / `check` incl. Windows junction repair test → [#12](https://github.com/jakehildreth/unpx/issues/12)
- [x] Task 13: M5 — `find` (fake HTTP server) / `use` → [#13](https://github.com/jakehildreth/unpx/issues/13)
- [x] Task 14: M6 — `import` → [#14](https://github.com/jakehildreth/unpx/issues/14)

### Checkpoint: Commands complete
- [ ] Parity table complete for all in-scope commands
- [ ] Review with Jake before proceeding

### Phase 5: Ship (M7)
- [x] Task 15: M7a — release workflow, six targets, CalVer tags, checksums, attestations → [#15](https://github.com/jakehildreth/unpx/issues/15)
- [x] Task 16: M7b — install.sh / install.ps1 with SHA-256 verification + README attestation docs → [#16](https://github.com/jakehildreth/unpx/issues/16)
- [x] Task 17: M7c — version check (HEAD releases/latest, 1s timeout, CalVer compare, env var) → [#17](https://github.com/jakehildreth/unpx/issues/17)

### Checkpoint: Releasable
- [ ] Tagged release produces 6 attested binaries; install scripts verified on clean machines per OS family

### Phase 6: Upstream watch (M8)
- [x] Task 18: M8 — daily upstream diff job + regeneration PR → [#18](https://github.com/jakehildreth/unpx/issues/18)

### Checkpoint: Complete
- [ ] All spec Success Criteria met
- [ ] Review with Jake


| Risk | Impact | Mitigation |
|------|--------|------------|
| Windows junction behavior on CI runners (Developer Mode, path length) | High — blocks M4's done-when | Junction tests land in M2c, not M4; failures surface early on the Windows runner. Junction code may adapt runkids/skillshare's (MIT, attribution required). |
| Upstream lock schema drift after the pin | Med — v1/v2/v3 readers break silently | Readers ignore unknown fields; M8 watch job diffs vendored copies **daily** and opens a PR. |
| Huh/teatest cannot replicate upstream's clack picker UX closely enough | Med — M2 done-when at risk | Parity is behavioral (same choices, same result), not pixel-level. Decision 11 already accepted this. |
| GitHub archive/codeload rate limits on unauthenticated fetches | Med — `add` fails for heavy users | Auth order (Decision 10) with clear rate-limit error pointing at `GH_TOKEN`; never retry-storm. |
| Lockfile concurrency primitives differ across OSes (`flock` vs `LockFileEx`) | Med | `golang.org/x/sys` already approved; contention test in M1c runs on all three runners. |
| `skills.sh` search API shape changes | Low — `find` only | Fake-server tests pin the contract; loud failure (exit 1) on unexpected responses rather than silent parse errors. |

## Open Questions

None blocking. Deferred to implementation:

- Exact upstream `--rename` validation rules and prompt wording — read from vendored sources during M2, not from memory.
- Whether upstream `add` overwrites a same-name skill (spec's Reference table marks this "not verified") — verify during M2e and record in `docs/parity.md`.
