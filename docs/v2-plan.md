# unpx V2: all-in-one agent content manager

Status: draft for Jake's review. No code until approved.

Direction confirmed 2026-11-30 (sober): unpx absorbs gai's job — skills, agents, instructions, hooks. Consensus between the two working agents, approved as-is:

1. `unpx skills` stays at strict **functionality** parity with `npx skills`. Untouched. Watch job unchanged.
2. New content types are sibling command groups: `unpx agents`, `unpx instructions`, `unpx hooks`. Pure unpx inventions — no parity burden, no upstream correspondence.
3. Instructions get a distinct verb: **block-sync** (sources compose into a file between markers). Not link-a-dir.
4. Migration: Jake's own setup (gai's current job) is the first consumer.

This doc answers wayfinder tickets #44–#48.

## #44 — Where the mission expansion lives

**New spec: `SPEC-v2.md`.** SPEC.md keeps its "all decisions final" contract — that contract exists to protect the parity mission from drift, and it worked (V1 shipped to spec). V2 is a new mission with new open questions; amending SPEC.md would either weaken the contract or bury it under exceptions.

SPEC.md gains one pointer at the top: "Scope: `unpx skills` parity. For the manager roadmap see SPEC-v2.md." The Out of Scope section stays as-is; anything V2 adopts from it moves with a line in SPEC-v2.md, not an edit to SPEC.md.

M1–M8 remain the skills milestones. V2 phases are numbered V2.1, V2.2, … in SPEC-v2.md.

## #45 — Engine reuse

**Generalize in place, with a typed lock.** The shared mechanics (source-parse → fetch → stage → ownership → lock) already live in `internal/source`, `internal/fetch`, `internal/link`, `internal/lock`, `internal/prompt`. Skills is the first consumer; the new groups call the same packages.

What changes:

- `internal/lock`: entry schema gains a `type` field (`skill` | `agent` | `instruction` | `hook`). One lock file per scope, typed entries. Existing V1 locks read forward (absent type = `skill`).
- `internal/link`: hooks and instructions do NOT link — they synthesize or register (see below). Link stays the skill/agent path.
- The ownership check (`prompt.Ownership`) applies unchanged to every content type.

No extracted "engine" package. The packages already are the engine; a wrapper abstraction buys nothing.

## #46 — `unpx agents` surface

Commands: `add`, `remove`, `list`, `update`, `check`, `init`. Not `find` (no skills.sh equivalent), not `use` (agents aren't invoked), not `import` (no upstream npx equivalent — but see migration below).

Layout convention: a repo or directory containing `*.agent.md` files (the emerging convention: Claude Code subagents are `*.md` with frontmatter under `agents/`). Discovery mirrors skills: any `*.agent.md` at any depth, picker when multiple.

Scope: same global/project model as skills. Per-agent target dirs come from a new section of the agents table (`internal/agents`): each agent gains an `AgentsDir` (e.g. `~/.claude/agents`, `.claude/agents`) alongside `SkillsDir`. Agents without a subagent concept get no entry — the picker skips them with the same notice pattern as skills' `skipAgentsWithoutGlobalDir`.

## #47 — Phase gates

Sequencing: **V2.1 agents → V2.2 instructions → V2.3 hooks** (locked in the wayfinder session). Gates:

- V2.1 → V2.2: `unpx agents add/remove/list` shipped, Jake's setup migrated onto it for agents, one week without a correctness bug report. Jake decides.
- V2.2 → V2.3: block-sync shipped and running Jake's instructions; hooks design settled (#48).

## #48 — Hooks: no standalone command group

Accept the hook-formats research verdict (#41): **hooks install only as bundle members, never standalone.** The reasons hold: a hook install is an edit to an agent's settings file (registration entry + script), the event/config schemas differ per agent, and a hook registration is an arbitrary-command execution grant that deserves plugin-level consent UX.

Concretely: `unpx hooks` as a command group does not exist. Instead:

- A **bundle** is a repo with a manifest (see below) listing skills, agents, instructions, and hooks. `unpx add <bundle>` (in the `skills` group? no — bundles get their own verb, likely `unpx bundle add`) installs every component, and hook components get native-config translation per the #41 table (Claude schema ↔ Cursor camelCase mapping, etc.).
- Hook *registration* is a settings-file edit with managed markers, same machinery as block-sync.

Ticket #48's counter-evidence (aitmpl lists 65 standalone hooks) doesn't change the mechanism: even if standalone hooks get distributed, installing one still means editing a settings file. If a standalone-hook ecosystem matures later, `unpx hooks add` can be added then without breaking anything.

## The block-sync engine (instructions)

What gai's `Write-ManagedBlock` does today: replace or append a `<!-- BEGIN gai --> ... <!-- END gai -->` block in `~/AGENTS.md` and each harness's file; atomic write via temp file; `.bak.<timestamp>` before overwrite.

unpx generalizes it:

- `unpx instructions add <source> [--to <target-file>]`: fetch instruction sources (markdown files), compose them in declared order, write into the target file between `<!-- BEGIN unpx -->` / `<!-- END unpx -->` markers.
- Multiple named blocks per file allowed: `<!-- BEGIN unpx:core -->`.
- Per-harness formatting is a compositor concern: a source declares its targets, or the user passes `--to`. Copilot's `applyTo` frontmatter files are just block-sync targets with a wrapper template.
- Lock entries record composition order and source hashes; `update` recomputes and rewrites blocks; `check` verifies blocks match the lock.

## gai source mapping

gai's four content jobs map to unpx like this:

| gai today | unpx V2 |
|---|---|
| Fetch skills into `~/.agents`, fan out to harnesses | `unpx skills add` (shipped) |
| Fetch agents into harness agent dirs | `unpx agents add` (V2.1) |
| Managed instruction blocks in AGENTS.md / CLAUDE.md | `unpx instructions add` (V2.2) |
| Copilot CLI hooks | `unpx bundle add` with hook translation (V2.3) |

## Migration path (Jake's setup first)

1. V2.1 ships; Jake runs `unpx agents add` for the repos gai currently pulls agents from. gai's agent handling is deleted.
2. V2.2 ships; gai's `Write-ManagedBlock` calls become `unpx instructions` invocations or drop entirely once blocks are unpx-managed.
3. V2.3 ships; hooks move.
4. gai is retired; the profile repo keeps only non-agent content (prompt, helpers, CalVer).

Transition asset: the profile-repo stash `gai unpx bootstrap WIP (superseded by unpx-manager direction)` — gai with skills already stripped — is the starting diff for the interim state (gai as instructions-only) if we want one. Optional; the cleaner path is gai frozen as-is until each V2 phase lands, then stripped per phase.

## Bundle manifest (V2.3 sketch)

`unpx-bundle.json` at repo root:

```json
{
  "skills": ["skills/"],
  "agents": ["agents/"],
  "instructions": [{ "source": "instructions/core.md", "block": "core" }],
  "hooks": [{ "id": "session-log", "event": "SessionStart", "script": "hooks/log.sh" }]
}
```

Hook entries carry Claude-schema semantics; unpx translates per target agent per the #41 table.

## Non-goals for V2

- No changes to `unpx skills` behavior. Parity rulings stand.
- No telemetry, no upstream file writes (carried from SPEC.md).
- No standalone `unpx hooks` command group.
- Package-manager manifests remain out (SPEC.md Out of Scope).

## Open questions for Jake

1. Bundle verb name: `unpx bundle add` vs `unpx add --bundle` vs bundles simply being a repo layout `skills add` detects. Leaning: separate verb — bundles do settings-file edits and deserve a distinct consent surface.
2. Block marker format: `<!-- BEGIN unpx -->` vs keeping `BEGIN gai` for continuity in Jake's files. Leaning: `unpx`, with `check`/migration recognizing the gai marker once.
3. Instructions composition order: manifest-declared vs `--to` order of invocation vs lock-file order. Leaning: lock-file order, editable via `unpx instructions move`.
