# Parity with `npx skills` at the pinned commit (see `gen/upstream/PIN`)

One table per command. Each flag/alias is **implemented** or **excluded**
with a reason. New upstream flags after the pin are parity gaps and are
tracked here when the M8 watch job reports them.

Upstream reference: `gen/upstream/` at the commit in `gen/upstream/PIN`.

## Invocation

| Upstream | unpx | Status |
|---|---|---|
| `npx skills <command>` | `unpx skills <command>` | implemented |
| `npx skills@latest <command>` | `unpx skills@latest <command>` | implemented | `@latest` accepted and ignored (npx strips it before the binary sees it; unpx matches the user-visible result). Any other `skills@<tag>` is rejected with exit 2. |
| `skills --help` | `unpx --help`, `unpx skills --help` | implemented |
| `skills --version` | `unpx --version`, `unpx skills --version` | implemented |

## add (aliases `a`, `install`, `i`)

| Flag | Status | Notes |
|---|---|---|
| `-g` / `--global` | implemented | global store `~/.agents/skills` |
| `-y` / `--yes` | implemented | skips installation prompts; mandatory interactive archive-safety confirmation still applies |
| `-l` / `--list` | excluded (v1) | lists skills in a source without installing; planned for M3 |
| `--all` | implemented | installs to every agent in the table |
| `-a` / `--agent` | implemented | repeatable, comma-separated; skips the agent picker |
| `-s` / `--skill` | implemented (parse) | selects a skill; multi-skill sources land with `add` wiring |
| `--metadata` | excluded | rejected: "unpx has no telemetry; `--metadata` is not supported", exit 2 (SPEC.md ruling) |
| `--full-depth` | accepted as no-op | HTTP fetch never clones; one-line stderr notice (SPEC.md ruling) |
| `--json` | implemented (parse) | JSON output lands with `add` wiring |
| `--copy` | implemented | real copy instead of link; recorded in the lock |
| `--subagent` | excluded | Eve-subagent machinery, one agent's feature (SPEC.md ruling) |
| `--rename` | implemented | installs under the new name; lock records `skillName` |

Behavior notes:

- **Large archives:** archives are measured before extraction. An interactive
  user whose archive exceeds configured limits sees its entry count and
  uncompressed size and must explicitly approve extraction; the default is
  cancellation. Approval extracts within exactly those measured bounds.
  Noninteractive execution rejects the archive, including with `-y`.
- **Discovery:** source-root, standard skill, and agent project directories
  use upstream's priority order and container depths. Recursive fallback runs
  when priority searches find no skills or explicit `-s` selection needs
  full-depth retry; hidden agent directories remain searchable. Source roots
  resolve before discovery and installation. Priority path segments resolve
  case-insensitively to their on-disk casing. Priority directories and SKILL.md
  files must resolve inside the real source root; rejected skills remain leaves.
- **Same-name overwrite:** upstream checks `isSkillInstalled` per agent and
  shows an "overwrites:" line in the summary, then proceeds (add.ts @
  57217cf, overwrite summary flow). unpx matches: a lock-owned path passes
  the ownership check and is rewritten. Verified by
  `TestAddSameNameOverwrite`.
- **Atomicity:** stage to a temp dir inside the store, rename into place,
  create links, write the lock entry last. No rollback machinery; `check`
  removes unpx-made strays (SPEC.md Failure Atomicity).
- **Generic git URLs** (GitLab, self-hosted, `git@`, `.git` suffix): clear
  "not yet supported" error until the go-git fallback (post-v1).

## remove (aliases `rm`, `r`)

| Flag | Status | Notes |
|---|---|---|
| `-g` / `--global` | implemented | |
| `-y` / `--yes` | implemented | skips the confirm prompt |
| `--all` | implemented | removes only unpx-lock entries; upstream-managed and user-authored skills survive |
| `-s` / `--skill` | implemented | name selection; `*` is the documented synonym for `--all` |
| `-a` / `--agent` | implemented | restricts removal to the listed agents' dirs; store copy and lock entry go only when no other agent still links the skill |

Behavior notes:

- **Ownership:** remove deletes only what unpx owns. Disk targets come from the
  unpx lock entry (store dir + listed agent dirs), never from a disk scan, so
  upstream-installed skills are untouchable. Verified by `TestRemoveOwnedSkill`
  and `TestRemoveAll`.
- **`--all` + names** is refused (upstream footgun guard, #604).
- Lock keys are matched by sanitized name or exact source (upstream
  `resolveSkillsToRemove`).

## list (alias `ls`)

| Flag | Status | Notes |
|---|---|---|
| `-g` / `--global` | implemented | |
| `--json` | implemented | shape mirrors upstream list.ts plus `managedBy` |
| `-a` / `--agent` | implemented | filters canonical and agent-specific discovery before deduplication; selected paths and associations win, and missing entries are suppressed |

Behavior notes:

- Discovery starts with valid skills in the canonical on-disk store and every
  known agent-specific directory, whether or not the agent is detected. Copies
  and symlinks deduplicate by normalized identity; canonical paths win, then the
  first agent path in deterministic order. Global environment defaults anchor at
  home, OpenClaw uses upstream pick-existing paths, and Universal filtering reads
  the canonical directory. JSON retains discovered agent associations.
- Independent correlation with the unpx and upstream locks produces Tracked,
  Missing, and Untracked text groups. Dual-tracked skills repeat under the `unpx`
  and `npx` subsections. JSON emits one row per tracking relationship and includes
  the `managedBy` field; untracked rows use null lock metadata.
- `status: missing` identifies lock entries absent from disk. Installed rows
  omit `status`; tracked/untracked/modified status values are not implemented.

## init

| Flag | Status | Notes |
|---|---|---|
| `[name]` positional | implemented | scaffolds `<name>/SKILL.md`; bare `init` uses the cwd name |

Behavior notes:

- Template is byte-compatible with upstream `runInit` (cli.ts @ 57217cf).
- Existing `SKILL.md` is never overwritten.

## update (alias `upgrade`) / check

| Flag | Status | Notes |
|---|---|---|
| `-g` / `--global` | implemented | |
| `-p` / `--project` | implemented | both flags → both scopes |
| `-y` / `--yes` | implemented | non-interactive scope auto-detect (upstream: project if project skills exist, else global); never supplies a content decision |
| `[skills...]` positional | implemented | case-insensitive substring filter (upstream matchesSkillFilter) |
| `--content <skill>=<replace\|preserve>` | implemented (update only) | canonical content; repeatable; `global:` or `project:` qualifies duplicate names; unknown, duplicate, and inapplicable keys fail before mutation |
| `--content <skill>@<agent>=<replace\|preserve>` | implemented (update only) | independent agent copy; repeatable with the same scope qualification and validation |

Behavior notes:

- **Detection:** current canonical and fetched remote content are hashed and
  compared independently with `computedHash` and `remoteHash`. Check reports
  remote update, local drift, content conflict, and unresolved baseline states
  and exits nonzero for every actionable state or per-skill failure. Local
  sources use local-drift semantics without inventing a remote update.
- **Content resolution:** routine update installs remote updates only when
  canonical content matches its local baseline. Preserved-local remote updates
  and local drift require interactive or keyed replace/preserve decisions.
  Replace installs fetched remote content and converges both baselines;
  preserve leaves canonical bytes unchanged and acknowledges current local
  and fetched remote hashes. Ordinary `-y` supplies no decision. Canonical
  content is rehashed and reclassified before acknowledgment and again after
  staging immediately before deletion; concurrent edits block replacement,
  and preserve uses the fresh hash. Explicit replace restores an initially
  missing remote-backed canonical skill only while its path remains
  physically absent; reappearance, including a dangling canonical or nested
  symlink, requires a fresh decision.
- **Legacy reconciliation:** selected unresolved entries establish baselines
  automatically only when current canonical and remote content match.
  Differences require resolution; unavailable content fails loudly. Check may
  write baseline metadata but never changes canonical content. File and
  directory `skillPath` values hash the same skill folder without rewriting
  source metadata. Both forms resolve inside the real fetched root; traversal
  and symlink escapes fail before hashing or replacement.
- **Independent agent copies:** physical copies have `agentHashes`; links and
  junctions do not. Check reports agent-copy drift separately from canonical
  drift and never changes copy content. Approved canonical replacement
  refreshes only copies that still match their baselines. Drifted copies
  require interactive or agent-qualified replace/preserve decisions. Replace
  writes current canonical content and resets that copy baseline; preserve
  leaves bytes unchanged and acknowledges current content. Unresolved legacy
  copy baselines reconcile automatically only when copy content matches
  canonical content; differences require resolution and unavailable content
  fails loudly. Regression tests include `TestUpdateCopyStaysCopy`,
  `TestCheckReportsIndependentAgentCopyDrift`,
  `TestUpdateAgentCopyResolutions`, and
  `TestUpdateUnresolvedAgentCopyBaselines`.
- **check repairs:** broken agent symlinks/junctions whose target is missing
  are re-linked from the store (verified by `TestCheckRepairsBrokenLink`;
  the Windows junction case shares `link.Install`).
- **Stray removal:** staging copies carry a sibling unpx marker until copying
  completes, outside the copied skill namespace. Check deletes a `.staging-*`
  directory only when that exact marker proves an interrupted unpx copy and
  no valid skill exists. Valid
  skills, upstream-owned entries, and unmarked user directories with staging
  names survive. Safe link/junction repair is unchanged. Regression tests:
  `TestCheckKeepsCanonicalUntrackedSkill`,
  `TestCheckKeepsUpstreamManagedSkills`, and
  `TestCheckStagingOwnershipAndCompleteness`.
- **Scope picker:** upstream prompts interactively when no flag and TTY;
  unpx currently follows the non-interactive auto-detect path
  unconditionally. Interactive picker tracked as a gap.

## find (aliases `search`, `f`, `s`)

| Flag | Status | Notes |
|---|---|---|
| `[query...]` positional | implemented | positionals join with spaces into the query |
| `--owner` | implemented | lowercased, validated against GitHub owner pattern |

Behavior notes:

- Calls `GET <base>/api/search?q=...` where base is `SKILLS_API_URL` else
  `https://skills.sh` (upstream SEARCH_API_BASE). 10s timeout (SPEC.md).
- Failure behavior per SPEC.md: unreachable / 5xx / invalid JSON → clear
  error, exit 1. Upstream swallows these into an empty list; unpx fails
  loudly so "no skills found" is never a lie.
- HTTP 200 with zero results → "no skills found", exit 0.
- Upstream's partial-match fallback (retry with dropped terms) is not yet
  implemented; tracked as a gap.

## use

| Flag | Status | Notes |
|---|---|---|
| `<source>` positional | implemented | GitHub, well-known, download, local paths |
| `-h` | implemented | use-specific help |
| `--full-depth` | accepted | recursive skill discovery is default in the local/download path; the GitHub archive path fetches the whole tree |
| `-s` / `--skill` | implemented | selects one skill; `#ref@skill` fragment also works |
| `-a` / `--agent` | implemented | claude-code, codex, sarvam-code only (upstream USE_AGENT_CONFIGS) |

Behavior notes:

- Fetches via the shared HTTP fetchers to a temp dir (upstream clones with
  git; identical on-disk result, Decision 6).
- Prompt is byte-compatible with upstream `buildUsePrompt`; fixture test
  `TestBuildUsePrompt` pins both the plain and support-files forms.
- With no `--agent` the prompt goes to stdout (upstream
  `process.stdout.write(prompt)`), so `unpx skills use … \| claude` works.
- The agent launches interactively with the prompt as an argument; the
  agent's exit code propagates (stub-binary test exits 42).
- Missing agent binary → "not found" error naming the binary, exit 1.
- Temp dir cleanup on success, error, and SIGINT (signal handler).

## adopt (compatibility alias `import`)

| Flag | Status | Notes |
|---|---|---|
| `[skills...]` positional | implemented | bare installed names or `<scope>:<origin>:<name>` selectors |
| `-g` / `--global` | implemented | selects global scope; combine with `-p` for both |
| `-p` / `--project` | implemented | selects project scope; combine with `-g` for both |
| `--all` | implemented | selects every actionable discovered candidate; mutually exclusive with names |
| `--source <skill>=<owner/repo>` | implemented | repeatable manual GitHub source or residual-source decision; qualified keys required for same-named candidates |
| `--path <skill>=<repo/path>` | implemented | repeatable repository-path decision; qualified keys required for same-named candidates |
| `--content <skill>=<replace\|preserve>` | implemented | repeatable remote-mismatch decision; qualified keys required for same-named candidates; never supplied by `-y` |
| `-y` / `--yes` | implemented | supplies only final confirmation outside an interactive terminal |
| `--json` | implemented | one version-1 `adopt` envelope for success, usage errors, and runtime failures |

Behavior notes:

- `adopt` is the primary command; `import` is a compatibility alias through
  the same flow. Discovery preserves physical `(scope, origin, installed
  name)` identity for npx and canonical untracked candidates.
- Interactive runs provide scope choice, multi-select, source/path decisions
  for residual ambiguity, manual GitHub input, replace/preserve content
  decisions, a labeled plan, and final confirmation. Noninteractive runs
  require explicit selection, scope, and `-y`; keyed source/path/content
  inputs resolve residual ambiguity. Cancellation,
  declining, interactive source skips, and no-candidate runs make no changes.
- Untracked source resolution filters fuzzy skills.sh results to byte-exact
  display names, fetches every viable GitHub candidate at current `HEAD`,
  preserves duplicate physical repository paths, and compares whole-folder
  hashes. Exactly one match with no unresolved alternate adopts automatically.
  A lone name hit, catalog order, install count, and popularity never select a
  source. Exact-content adoption records equal baselines without changing
  canonical bytes. Remote mismatches require an explicit replace/preserve
  decision. Replacement stages a complete tree, retains a deterministic
  backup, and applies canonical content before recording ownership. Preserve
  records distinct local and observed-remote baselines. Interrupted backups,
  dual tracking, rollback failures, and final verification are recoverable on
  retry. Agent-specific installations are never rewritten.
- Npx adoption validates canonical content, writes the unpx record first,
  then removes only the selected npx record with an upstream-compatible
  mutex and raw-preserving writer. Unrelated records and unknown fields
  survive. Unpx-only retries skip, dual tracking removes only npx, and
  invalid canonical skills fail without ownership loss.
- Both unpx locks use schema v2. `computedHash` and `remoteHash` are
  independent whole-folder SHA-256 baselines; `agentHashes` records
  independent agent copies. V1 locks convert in memory and emit v2 on the
  next write without unrelated fetching or hashing.
- Npx hashes are never copied. Adoption recomputes canonical and fetched
  remote content with unpx's hash algorithm and accepts file or directory
  `skillPath` values without rewriting source metadata. Local sources omit
  `remoteHash`. Agent-specific installations remain untouched.
- `UNPX_GITHUB_ARCHIVE_BASE_URL` can redirect GitHub archive fetches for
  isolated execution. Credentials are never sent to non-GitHub hosts.
- Unknown upstream or unpx schema versions fail loudly; locks are never
  silently discarded.
