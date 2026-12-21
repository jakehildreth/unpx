# Spec: unpx — V1

`unpx` is a standalone, cross-platform replacement for `npx skills` (vercel-labs/skills). It is a single Go binary with no runtime dependency: no Node, no npm, no `git` for the common path.

**Upstream reference commit:** `vercel-labs/skills` at the commit recorded in `gen/upstream/PIN`. Read upstream behavior from the vendored sources, not from memory. The upstream source is the single source of truth for flags, aliases, prompts, and on-disk layout.

---

## Objective

A user drops `npx skills` from an upstream example, types `unpx skills`, and gets the same result on disk. The only edit to any upstream example or installer is the `npx` → `unpx` prefix. Parity covers the upstream command set except the exclusions in Out of Scope.

**CLI shape:** the binary's first argument is the literal subcommand group `skills` — every command runs as `unpx skills <command>` (`unpx skills add`, `unpx skills remove`, `unpx skills find`, …). Top-level `unpx --help` / `unpx --version` mirror upstream's `skills --help` / `skills --version`. This preserves byte-level invocation parity with upstream.

The user is a developer who runs AI coding agents (Claude Code, Codex, and the 79 agents in the upstream table) and wants skill management without a Node.js toolchain. The audience is security-focused: no telemetry, attestable releases, and no writes to files the tool does not own.

Success looks like: every upstream command in scope produces the same on-disk state as upstream, verified against fixtures at the reference commit, on Windows, macOS, and Linux.

All decisions in the Decisions section are final. They came from a design interview with the owner, Jake Hildreth. Build to them. If you find a fact that breaks a decision, stop and raise it with Jake. Do not work around it.

---

## Tech Stack

- Go, latest stable, single static binary. Module name: `unpx`.
- Approved direct dependencies: `charmbracelet/huh`, `charmbracelet/bubbletea` (includes `teatest` for prompt tests), `golang.org/x/sys` (Windows junctions, lockfile), `gopkg.in/yaml.v3` (required only for upstream-compatible `skills list` frontmatter validation), `golang.org/x/text/unicode/norm` (required only for NFC `skills list` identity correlation). Post-v1: `go-git`.
- The binary itself has **no** sigstore dependency. Attestations are created by GitHub Actions and verified by users with `gh attestation verify`.
- Everything else is stdlib: `net/http` for fetching, `archive/zip` + `archive/tar` for extraction, `encoding/json` for locks.
- CI: GitHub Actions.

---

## Commands

```
Build: go build ./cmd/unpx
Test:  go test -race ./...
Lint:  golangci-lint run
Run:   go run ./cmd/unpx
```

- The race detector is on for every test run, locally and in CI. Races in lock read-modify-write and concurrent `add`/`remove` must surface during development, not after push.
- `golangci-lint` version is pinned in CI. Enabled linters: the default set (errcheck, govet, ineffassign, staticcheck, unused) plus `gofumpt` and `revive`. Config is `~10` lines in `.golangci.yml`.

---

## Project Structure

```
cmd/unpx/           → main package
internal/cli/       → command wiring, flags
internal/lock/      → unpx lock read/write/migrate + version converters
internal/uplock/    → upstream lock readers plus adoption-only raw-preserving writer
internal/source/    → source parsing (parity with upstream source-parser.ts)
internal/fetch/     → HTTP archive / well-known / direct download
internal/link/      → symlink / junction / copy / link modes
internal/agents/    → embedded agent table (generated)
internal/prompt/    → Huh pickers
internal/version/   → version check (Version Check section)
gen/                → generator scripts
gen/upstream/       → vendored upstream sources at the pinned commit + PIN file
gen/testdata/       → upstream fixtures copied at the reference commit
docs/parity.md      → the parity table (single file, one table per command)
install.sh, install.ps1
.github/workflows/  → CI, release, upstream watch
```

Package rules: singular, lowercase, single-word names. No `util`, `common`, or `base`.

---

## Code Style

Follow the Go instructions in Jake's global config (Effective Go, Go Code Review Comments, Google Go Style Guide). Key points, and where unpx deviates:

- `gofumpt` is the format gate (stricter superset of `gofmt`), enforced via golangci-lint.
- Wrap errors with `fmt.Errorf("context: %w", err)` at package boundaries. Sentinel errors (`errors.Is`/`errors.As`) for cases callers must branch on, e.g. ownership-check refusal. Error messages lowercase, no trailing punctuation.
- Document all exported symbols. Keep the happy path left-aligned; return early.
- Stdlib first. Keep dependencies minimal; the approved list is in Tech Stack.
- Tests use the standard `testing` package only: table-driven, `t.Helper()`, `t.Cleanup()`. No testify or other assertion libraries by default; adding one needs a reason in the PR.
- No emoji in code, comments, or docs. Use `[x]`, `[+]`, `[!]`, `[i]`, `[?]`, `[>]`.

---

## Testing Strategy

- Framework: standard `testing` package, table-driven tests. Prompt tests use `teatest`.
- Test files live next to the code they test, same package (white-box) by default.
- Tests first for every change (red, green, refactor). For any bug fix, add a test that fails without the fix.
- Fixtures for upstream lock readers and the agent table come from `gen/testdata/`, copied from the reference commit.
- Tests never call skills.sh, GitHub, or any network service. Use a fake HTTP server (`httptest`).
- Windows junction tests run on the Windows CI runner. The M4 move-and-repair test must pass there.
- No numeric coverage bar; the gate is the per-milestone "Done when" criteria, each of which names its tests.
- Every test invocation is `go test -race ./...` (see Commands).

---

## Boundaries

**Always:**
- Run `go test -race ./...` and `golangci-lint run` before every commit.
- Write tests first.
- Keep `docs/parity.md` current with every command, flag, and alias implemented or excluded.
- Update this spec when a decision changes.
- Follow the ownership check (section 4.5 equivalent, below) before any write.

**Ask first:**
- Adding any Go dependency beyond the approved list.
- Changing CI workflows.
- Changing the unpx lock schema version.
- Bumping the pinned upstream commit.
- Adding a command or flag not in upstream.

**Never:**
- Write to any upstream file (`.skill-lock.json`, `skills-lock.json`) outside `adopt`'s validated ownership transfer and rollback.
- Commit secrets or tokens. Log tokens. Put tokens in URLs.
- Skip the ownership check.
- Wipe or silently discard any lock file.
- Merge without a PR. Merge PRs with a merge commit, never squash or rebase.
- Add AI attribution lines (`Co-authored-by`, "Generated with") to commits or PRs.
- Rewrite this spec's history to hide decisions. The spec is committed and evolves via edits and delta specs.

---

## unpx Lock Schema

Both locks are `{ "version": <int>, "skills": { "<name>": { ... } } }`. Keys are sorted alphabetically on write. Unknown fields are ignored on read (forward-compatible). Unknown **versions** are handled by the migration policy below.

### Project lock: `unpx-lock.json` (project root, meant to be committed)

Copies upstream's minimal, timestamp-free shape to minimize merge conflicts, minus npm-specific fields (`version`, `via`), plus two unpx-required fields.

```json
{
  "version": 2,
  "skills": {
    "frontend-design": {
      "source": "vercel-labs/skills",
      "sourceUrl": "https://github.com/vercel-labs/skills",
      "sourceType": "github",
      "ref": "main",
      "commit": "57217cf...",
      "skillPath": "skills/frontend-design/SKILL.md",
      "skillName": "frontend-design-original",
      "computedHash": "sha256-of-installed-files",
      "remoteHash": "sha256-of-fetched-remote-files",
      "agents": ["claude-code", "codex"],
      "mode": "symlink"
    }
  }
}
```

- `skillName` is present only when installed under `--rename` (the key is the installed name).
- `agents`: which agent folders received links. Required so `remove` deletes exactly what was installed and `check` knows what to repair.
- `mode`: what was done on disk — `symlink`, `junction`, or `copy`. Required so `update` keeps copies as copies and `check` can repair junctions after a project move.
- `computedHash`: whole-folder SHA-256 of canonical content, used as the local content baseline.
- `remoteHash`: whole-folder SHA-256 of fetched remote content. Required for new remote-backed records and omitted for local sources and unresolved legacy entries.
- `agentHashes`: whole-folder SHA-256 baselines for independent agent-specific copies. Links and junctions have no entries; omit the object when no independent copies exist.
- `pendingAgentCopies`: agent names whose approved clean-copy refresh failed before completion. The next update retries them automatically while the copy still matches its expected pre-refresh baseline; changed bytes require the normal content decision. Omit the array when no refresh is pending.
- `pendingAgentLinks`: agent names whose owned link or junction restoration failed. The next update retries restoration without another canonical replacement; omit the array when no repair is pending.

### Global lock: `$XDG_STATE_HOME/unpx/.unpx-lock.json`, else `~/.agents/.unpx-lock.json`

Copies upstream's richer global shape, plus the same `agents` and `mode` fields:

```json
{
  "version": 2,
  "skills": {
    "frontend-design": {
      "source": "vercel-labs/skills",
      "sourceType": "github",
      "sourceUrl": "https://github.com/vercel-labs/skills",
      "ref": "main",
      "commit": "57217cf...",
      "skillPath": "skills/frontend-design/SKILL.md",
      "skillName": "frontend-design-original",
      "skillFolderHash": "github-tree-sha",
      "computedHash": "sha256-of-installed-files",
      "remoteHash": "sha256-of-fetched-remote-files",
      "agentHashes": {"claude-code": "sha256-of-independent-copy"},
      "installedAt": "2026-11-24T10:00:00Z",
      "updatedAt": "2026-11-24T10:00:00Z",
      "installMode": "copy",
      "agents": ["claude-code"],
      "mode": "copy"
    }
  }
}
```

- `skillFolderHash` is retained upstream metadata; schema v2 drift decisions use `computedHash` and `remoteHash`, never the incompatible GitHub tree SHA.
- `installMode: "copy"` is kept for upstream-field parity; `mode` is the authoritative record of what is on disk.
- For local sources: `source` holds the original path, `skillPath` and `remoteHash` are omitted, and `mode: "link"` records that the store entry links back to the original folder.

### Migration policy (interactive, with converters)

- **Known older version:** migrate v1 in memory. Retain a nonempty 64-lowercase-hex whole-folder hash and seed applicable remote and independent-copy baselines; leave incompatible evidence unresolved. Emit v2 on the next write without unrelated fetching or hashing.
- **Unknown newer version** (e.g. lock v3, binary understands v2): prompt interactively — upgrade unpx / abort / downgrade via converter if one exists. With `-y` or non-TTY, exit 1 with a clear message. Pre-v2 binaries likewise reject v2.
- **Never wipe silently.** This is the opposite of upstream's global-lock behavior, by design (see Decision 3).

### Concurrency

Every mutating command acquires a lockfile (`<lock>.lock`) with a **non-blocking** OS-level lock (`flock` / `LockFileEx` via `golang.org/x/sys`) before reading the lock, and holds it until the atomic write completes. If the lock is held, print "another unpx process is running" and exit 1. No waiting, no staleness logic. Adoption additionally acquires upstream's exclusive-create mutex in fixed unpx-then-npx order, re-reads both locks, writes unpx first, and removes npx ownership second.

---

## Exit Codes

| Code | Meaning |
|---|---|
| 0 | success |
| 1 | runtime failure: fetch failed, skills.sh down, ownership refusal under `-y`, unknown lock version, another process holds the lock, any I/O error |
| 2 | usage error: bad flags, unknown command, bad source string, unsupported flags (`--metadata`) |

---

## Failure Atomicity (`add`)

`add` performs: fetch → extract to a temp dir inside the store → **rename into place** (the store folder never exists half-extracted) → create links → **write the lock entry last**.

- No rollback machinery. The lock is the source of truth for owned installations.
- `check` removes only `.staging-*` artifacts with unpx's sibling interrupted-copy marker and no valid skill, then repairs owned links and junctions. Metadata stays outside the copied skill namespace. Valid, upstream-owned, and unmarked staging-named content is preserved. Valid Canonical Untracked Skills are adoptable user content, never strays.
- The ownership prompt detects folders that look unpx-made and says "possibly left by an interrupted unpx install. Delete it?"

---

## Source Coverage (v1)

| Parser type | v1 behavior |
|---|---|
| GitHub (shorthand, URLs, refs, subpaths) | HTTP archive download |
| `well-known` | GET `/.well-known/agent-skills/index.json` (or legacy `/skills/index.json`) |
| `download` (raw SKILL.md, archives, release assets) | plain HTTPS GET + extract |
| Local paths | mode `link` by default (store entry links back to the original folder); `--copy` copies into the store. If the source is already inside the store, skip the copy — never rewrite the user's own copy. |
| Generic `git` URLs (GitLab, self-hosted, `git@`, `.git` suffix) | clear "not yet supported" error until the go-git fallback lands (post-v1) |

Fetch mechanics parity note: `use` fetches via the same HTTP archive path as `add`, even though upstream clones. The user-visible result is identical; the no-`git` premise (Decision 6) takes precedence.

---

## Flag Parity Rulings

Flags and aliases match upstream exactly (verified against the vendored sources), with three rulings:

| Flag | Ruling |
|---|---|
| `--full-depth` (`add`, `use`) | Accepted, no-op under HTTP fetch. One-line stderr notice when used. Marked in parity.md. |
| `--metadata` (`add`) | Rejected: "unpx has no telemetry; `--metadata` is not supported", exit 2. Silently dropping data a script intended to record is worse than a loud error. |
| `--subagent` (`add`) | Deferred: excluded-with-reason in parity.md (Eve-subagent machinery, one agent's feature). |

Full per-command flag inventory (upstream at the pinned commit):

- `add`: `-g/--global`, `-y/--yes`, `-l/--list`, `--all`, `-a/--agent`, `-s/--skill`, `--metadata`, `--full-depth`, `--json`, `--copy`, `--subagent`, `--rename`
- `remove`: `-g`, `-y`, `--all`, `-s/--skill`, `-a/--agent`
- `update` / `check`: `-g`, `-p/--project`, `-y`; `update` also accepts repeatable `--content <skill>=<replace|preserve>` for canonical content or `--content <skill>@<agent>=<replace|preserve>` for independent agent copies, with optional `global:` or `project:` key qualification
- `find`: `--owner`
- `list`: `-g`, `--json`, `-a/--agent`
- `use`: `-h`, `--full-depth`, `-s/--skill`, `-a/--agent`

New upstream flags after the pin are parity gaps, tracked in `docs/parity.md`.

---

## `use` Command

At parity with upstream `src/use.ts` at the pinned commit:

1. Fetch the source to a temp dir (`<os-tmp>/skills-use-*`), via the v1 HTTP fetchers.
2. Select one skill via `-s/--skill` or the `#ref@skill` fragment.
3. Build the prompt byte-compatible with upstream: SKILL.md wrapped in `<SKILL.md>` tags, plus a support-files directory note when the skill has extra files.
4. Launch the agent CLI interactively with the prompt as an argument: `claude`, `codex`, `sarvam-code` only. Unsupported agent → error listing supported ones. Missing agent binary → clear "command not found" error.
5. Best-effort temp cleanup on exit, including Ctrl-C via a signal handler.
6. Exit code: propagate the agent's exit code.

The supported-agent table is generated from the vendored upstream source, like the M1 agent table.

---

## Version Check

- `HEAD https://github.com/jakehildreth/unpx/releases/latest` without following redirects; read the tag from the `Location` header. Does not count against the GitHub API rate limit.
- Timeout: 1 second. On any failure, skip silently.
- CalVer comparison: split `yyyy.M.dHHmm` on `.`, compare numerically left to right (string compare breaks on `2026.9` vs `2026.11`).
- Newer tag → one line to stderr with the install command for the current OS.
- Runs on **every** invocation including CI and non-TTY sessions, except when no command executes: `unpx --version` / `-v`, `unpx --help` / `-h`, and any `unpx skills <command> --help` (upstream short-circuits subcommand `--help` before dispatch; unpx matches this).
- `UNPX_NO_UPDATE_CHECK=1` turns it off. Tests set it. The README documents that the check contacts GitHub and shows the env var in a CI section.

## `find` Failure Behavior

- skills.sh unreachable, 5xx, or timeout (10s — user-facing interactive search, unlike the 1s version check): clear error, exit 1.
- HTTP 200 with zero results: not an error. Print "no skills found", exit 0.

---

## Decisions

| # | Topic | Decision | Reason |
|---|---|---|---|
| 1 | Name | `unpx` | "npx without npm". `skills` conflicts with the Homebrew `skills` formula. Verified free on winget, Scoop, and GitHub (2026-11-24). Note: the GitHub **org** `unpx` exists; the repo is `jakehildreth/unpx`, never transferable to an `unpx` org. |
| 2 | Language | Go, single static binary | No runtime. Cross-compiles from one runner. Charm TUI and go-git are available. |
| 3 | Compatibility | Same CLI syntax as upstream. unpx keeps its own lock files and reads upstream locks. Only `adopt` writes them, using a raw-preserving writer and recoverable unpx-before-npx ownership transfer. | Upstream silently clears its global lock when it finds an invalid or old format. Adoption must retain unrelated records and unknown fields and never lose the last owner. |
| 4 | Commands | `add`, `remove`, `list`, `update`, `check`, `find`, `use`, `init`, `adopt`, `help`, `version`, with upstream aliases and `import` as the adoption compatibility alias | `sync` and `experimental_install` are excluded. |
| 5 | Agent paths | Table generated at build time and embedded, plus the M8 watch job | Offline and deterministic. Upstream `agents.ts` gets 3 to 10 commits per month. |
| 6 | Fetching | HTTP archives, well-known, and direct downloads first. go-git fallback later. | No `git` needed for GitHub or plain-HTTP sources. The fallback adds onto the HTTP path with no rework. |
| 7 | Linking | Same as upstream: Windows junction (absolute target), otherwise a relative symlink. `--copy` flag. `check` repairs broken links. | Parity, and no admin rights needed on Windows. |
| 8 | Store | `.agents/skills`, shared with upstream | Universal agents (Codex, Pi, and others) read it directly. |
| 9 | Lock location | Same rule as upstream (per-lock paths in Lock Schema) | Parity. |
| 10 | Auth | `GH_TOKEN` or `GITHUB_TOKEN`, then `gh auth token` if `gh` is on PATH | No setup for `gh` users. Works in CI. |
| 11 | Prompts | Charm Huh pickers plus flags and `-y` | Parity. Huh's accessible mode and `teatest` keep the prompts testable. |
| 12 | Distribution | GitHub Releases plus install scripts | Simplest. Package managers can come later. |
| 13 | Version check | Every run, 1-second timeout, skipped silently on failure; runs in CI and non-TTY sessions | Jake wants users told about new versions right away. |
| 14 | Signing | Attestation plus SHA-256 check in the install scripts. The binary itself has no sigstore dependency. | Proof of origin at almost no cost. The tool writes into agent instruction folders, so a tampered release is a high-impact risk. |
| 15 | Telemetry | None | Trust with a security-focused audience. |
| 16 | Upstream sources | Vendored in `gen/upstream/` with a `PIN` file holding the commit SHA; MIT attribution note | Offline builds, trivial M8 diff, fixtures from the same copies. |

---

## Build Order

Work through the milestones in order. Each milestone ends on its completion criterion. Write tests first for every milestone (red, green, refactor).

### M0. Repository scaffold
- Go module `unpx`. Layout per Project Structure.
- `LICENSE`: MIT with Commons Clause, `Software: unpx`, using Jake's standard text.
- `README.md`: install, quick start, examples. End with Jake's standard License and "Made with" footer.
- `.golangci.yml` per Commands.
- CI: `go test -race ./...` and `golangci-lint run` on Linux, macOS, and Windows runners.

**Done when:** CI is green on all three OS runners with at least one real test.

### M1. Core model
- **Agent table.** Generate a Go source file from the vendored `gen/upstream/agents.ts` (79 agents: name, project skills dir, global skills dir, detection rule, universal flag). Commit both the generator script and its output. The binary embeds the table, and nothing is fetched at runtime.
- **unpx lock files** per Lock Schema: read, write, atomic write, lockfile concurrency, version converters.
- **Upstream lock readers and adoption-only writer** (`internal/uplock`):
  - Global `~/.agents/.skill-lock.json` (or `$XDG_STATE_HOME/skills/.skill-lock.json`), schema v3.
  - Project `skills-lock.json`, schema v1 and v2.

**Done when:** tests cover every agent's paths for both scopes, lock round trips, lockfile contention, converter paths, and the upstream readers against fixtures in `gen/testdata/`.

### M2. `add` (aliases `a`, `install`, `i`)
- Source parsing at parity with upstream `src/source-parser.ts`: GitHub shorthand, URLs, refs, subpaths, local paths, well-known, download. Generic git URLs return a clear "not yet supported" error.
- Fetching per Source Coverage. Auth per Decision 10. Use the token only where upstream uses it; never log it, never put it in a URL.
- Linking: junction / relative symlink / `--copy` / `link` for local sources. Skip dot-folders in agent directories.
- Ownership check: before writing `<store>/<name>` or an agent-folder entry — if the path exists and the unpx lock does not list it, stop. With prompts on, ask (including the interrupted-install message from Failure Atomicity). With `-y` and no `--force`, exit 1. With `--force`, overwrite.
- Failure atomicity per its section.
- Prompts: Charm Huh pickers for agents and skills. `-y` and explicit flags skip every prompt.
- Flag rulings per their section.

**Done when:** every `add` flag appears in `docs/parity.md` as implemented or excluded with a reason, and a test covers each implemented flag.

### M3. `remove` (`rm`, `r`), `list` (`ls`), `init`
- `remove` deletes only what unpx owns. `remove --all` removes only entries in the unpx lock.
- `list` shows unpx skills, plus skills from the upstream locks marked as managed by `npx skills`. `--json` at parity.
- `init` scaffolds a `SKILL.md` at parity.

**Done when:** the parity table is complete for these commands and tested.

### M4. `update` (`upgrade`), `check`
- Update detection compares current canonical and fetched remote content with independent `computedHash` and `remoteHash` baselines. It distinguishes current, remote-update, local-drift, content-conflict, and unresolved-baseline states. Local sources use local-drift semantics without a remote update.
- Routine update installs remote updates only when canonical content matches its local baseline. Preserved-local remote updates and local drift require explicit keyed or interactive replace/preserve resolutions; ordinary `-y` supplies no content decision. Replacement converges both baselines on remote content; preservation acknowledges current local and fetched remote hashes without changing canonical files. Canonical content is rehashed and reclassified before acknowledgment and again after staging immediately before deletion; concurrent edits block replacement, while preservation acknowledges the fresh hash. Explicit replace restores an initially missing remote-backed canonical skill only while its path remains physically absent; reappearance, including a dangling canonical or nested symlink, requires a fresh decision.
- Unresolved legacy baselines reconcile lazily only for selected update/check entries. Equal current canonical and remote content establishes both baselines; differences require resolution; unavailable content fails loudly. Check may write reconciled metadata but never changes canonical content.
- Independent physical agent-specific copies use `agentHashes`; links and junctions have no entries. Check reports agent-copy drift separately without changing copy content. Approved canonical replacement refreshes only clean independent copies. Drifted copies require interactive or agent-qualified replace/preserve decisions; replace writes current canonical content and resets that copy baseline, while preserve leaves bytes unchanged and acknowledges current content. Unresolved copy baselines reconcile only from matching current evidence.
- `check` finds broken links (junctions or symlinks whose target is missing) and repairs them. It removes only staging artifacts with positive unpx ownership evidence and verified incomplete state; valid, upstream-owned, and unmarked staging-named content survives. Every valid Canonical Untracked Skill is preserved. The project-scope case matters most: a moved project folder breaks absolute Windows junctions.

**Done when:** the parity table is complete, and a test moves a project folder and shows that `check` repairs the links (must pass on the Windows runner).

### M5. `find` (`search`, `f`, `s`), `use`
- `find` calls the hosted skills.sh search API. Failure behavior per its section.
- `use` per its section.

**Done when:** the parity table is complete for these commands and tested. Use a fake HTTP server; tests never call skills.sh.

### M6. `adopt` (compatibility alias `import`)
- Discovers npx-tracked and canonical untracked candidates with physical `(scope, origin, installed name)` identity. `import` routes through the same flow.
- Transfers npx ownership with staged validation, fixed mutex order, unpx-first writes, npx removal second, and observed-state rollback. Does not rewrite canonical content or agent-specific installations during npx adoption.
- Resolves canonical untracked skills through byte-exact skills.sh display names or manual GitHub sources. Fetches every viable current-HEAD candidate, preserves duplicate repository paths, and compares whole-folder hashes. Automatically adopts only one exact physical match with no unresolved alternate.
- Supports interactive source/path selection and repeatable keyed `--source` / `--path` assignments for residual ambiguity. Exact-content adoption records equal local and remote baselines without changing canonical files or agent-specific installations.
- Resolves remote mismatches through interactive replace/preserve choices or repeatable keyed `--content` assignments. Replacement stages a complete remote tree, retains a deterministic backup, applies canonical content before ownership recording, and never modifies agent-specific installations. Preservation leaves canonical bytes unchanged and records distinct local and observed-remote baselines.
- Recovers content and ownership failures from observed state with reverse-order rollback, dual-track reconciliation, interrupted-backup restoration, final verification, and backup cleanup. One candidate's failure does not revert other successful candidates.
- Emits schema v2 local, remote, and independent-copy baselines. Recomputes hashes with unpx's whole-folder algorithm instead of copying npx hashes.
- An unknown upstream schema version is an error with a clear message. Never fails silently.

**Done when:** tests cover global v3 and project v1/v2 adoption, idempotent retry, dual-track reconciliation, invalid canonical failure, rollback, exact-name filtering, duplicate paths, unique-hash automation, unresolved alternates, manual sources, keyed validation, source failure continuation, replace/preserve decisions, staged/application failures, lock failures, interrupted recovery, final verification, partial success, and exact text/JSON output.

### M7. Distribution
- Release workflow builds six targets: windows, darwin, linux × amd64, arm64.
- Version tags use CalVer `yyyy.M.dHHmm`.
- Publish `checksums.txt` (SHA-256) and a GitHub artifact attestation (`actions/attest-build-provenance`) for each binary.
- `install.sh` and `install.ps1` download the right binary, verify its SHA-256 with built-in tools (`shasum` / `sha256sum` / `Get-FileHash`), and install it.
- The README documents `gh attestation verify <file> --repo jakehildreth/unpx`.
- Version check per its section.

**Done when:** a tagged release produces 6 binaries, checksums, and attestations, and both install scripts install and verify a binary on a clean machine of each OS family.

### M8. Upstream watch job
- A CI job runs **daily** (cron) and diffs the vendored `gen/upstream/` files against upstream's newest `main`. On a change, it regenerates the agent table, updates the `PIN` file, and opens a PR. The pin moves only through that reviewed PR — never silently at build time.

**Done when:** the job opens a PR in a dry run against a simulated upstream change.

---

## Success Criteria

1. On Windows, macOS, and Linux: a user runs the upstream `npx skills` examples with `unpx` substituted, and the on-disk result matches upstream's at the reference commit (modulo the exclusions below).
2. `docs/parity.md` covers every in-scope command, flag, and alias as implemented or excluded-with-reason.
3. CI green on all three OS runners, race detector on.
4. A tagged release produces 6 attested binaries; install scripts verify SHA-256 on a clean machine per OS family.
5. Outside adoption's recoverable ownership transfer, `unpx` never writes upstream files. It never wipes a lock or sends telemetry.

## Out of Scope (Deferred)

- `sync` / `experimental_sync`: reads `package.json` and `node_modules`, tied to npm.
- `experimental_install` / `--frozen-lockfile`: experimental upstream, lock format changed 2026-11-11.
- Telemetry of any kind.
- Writes to upstream files outside adoption's validated ownership transfer and rollback.
- Package-manager manifests (winget, Homebrew, Scoop) in v1.
- go-git fallback for generic git URLs and self-hosted servers (GitLab, Gitea, Azure DevOps).
- `--subagent` flag (Eve subagent machinery).
- (Removed: an earlier draft kept this spec machine-local. Jake reversed that decision on 2026-11-24; the spec is tracked.)

## Open Questions

None. Section 5 of the previous draft (assumptions) is fully resolved: flags/aliases match upstream exactly (with the three rulings above), `find` fails loudly, the version check runs everywhere, and the name `unpx` is verified free on winget, Scoop, and GitHub.

---

## Reference

### Upstream behavior that shapes unpx (verified against the pinned commit)

| Upstream command | Reads | Effect on skills that unpx installed |
|---|---|---|
| `update` | Its lock only (`src/update.ts`, `updateGlobalSkills`) | Ignores them. |
| `list` | Disk scan: any folder with a `SKILL.md` | Shows them. |
| `remove <name>` or the picker | Disk scan (`scanInstalledSkillNames` in `src/remove.ts`) | Deletes them if the user names or picks them. |
| `remove --all` | Its lock only | Ignores them. |
| `add` with the same name | Not verified | Probably overwrites. Verify this, and record the result in `docs/parity.md`. |

### Upstream lock files (adoption-only writes)

- **Global:** `src/skill-lock.ts`. `$XDG_STATE_HOME/skills/.skill-lock.json`, else `~/.agents/.skill-lock.json`. `CURRENT_VERSION = 3`. New optional entry fields still arrive (`installMode`, `commit`, rename). Parse unknown fields without failing.
- **Project:** `src/local-lock.ts`. `skills-lock.json` in the project root. v2 since 2026-11-11; v1 is migrated. Most volatile upstream file (~450 lines changed since September).
- Upstream clears the global lock on invalid JSON or an old version. Adoption therefore writes only through the raw-preserving, upstream-mutex-compatible ownership transaction; every other command remains read-only.

### Fetching

- GitHub: archive over HTTPS. Upstream moved from full clone to snapshot download in `eb33656` — read it for URL and ref handling.
- Well-known: RFC 8615 discovery at `/.well-known/agent-skills/index.json`, legacy fallback `/.well-known/skills/index.json`.
- Download: raw SKILL.md, zip, tar. Extraction must validate paths stay inside the extract dir (upstream `isPathSafe` equivalent).
- Auth order: `GH_TOKEN`, `GITHUB_TOKEN`, then `gh auth token`. Use the token only where upstream uses it (private repos, rate-limit fallback). Never log it, never put it in a URL.

### Linking

- Windows: directory junction pointing to the absolute target. No admin rights, no Developer Mode.
- macOS and Linux: relative symlink.
- `--copy`: real copy, recorded per Lock Schema so `update` keeps copies as copies (upstream fix `34a28bf`).
- Local sources default to `link` mode (upstream `InstallMode` `'link'`): the store entry symlinks to the original folder.
- Skip dot-folders in agent directories (e.g. Codex's `.system`).

### Prior art

`runkids/skillshare` (MIT, Go): declarative sync tool, not a parity replacement. Reusable with copyright notice: its 80-target agent table (cross-check `agents.ts`) and its Windows junction code. Its architecture and CLI syntax do not fit unpx.

---

## Working Rules

- Test first for every change. Standard `testing` package. For any bug fix, add a test that fails without the fix.
- Commit to a feature branch. Merge to `main` only through a PR, merge commit.
- Conventional commits (`type(scope): message`) with short bullet points (max 5).
- No AI attribution lines in commits or PRs.
- Show Jake each commit message before committing or pushing.
