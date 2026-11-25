# Parity with `npx skills` @ 57217cf

One table per command. Each flag/alias is **implemented** or **excluded**
with a reason. New upstream flags after the pin are parity gaps and are
tracked here when the M8 watch job reports them.

Upstream reference: `gen/upstream/` at the pinned commit `57217cf`.

## Invocation

| Upstream | unpx | Status |
|---|---|---|
| `npx skills <command>` | `unpx skills <command>` | implemented |
| `skills --help` | `unpx --help`, `unpx skills --help` | implemented |
| `skills --version` | `unpx --version`, `unpx skills --version` | implemented |

## add (aliases `a`, `install`, `i`)

| Flag | Status | Notes |
|---|---|---|
| `-g` / `--global` | implemented | global store `~/.agents/skills` |
| `-y` / `--yes` | implemented | skips every prompt |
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

## remove / list / init

Pending M3.

## update / check

Pending M4.

## find / use

Pending M5.

## import

Pending M6.
