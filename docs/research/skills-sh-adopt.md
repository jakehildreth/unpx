# Skills.sh search and source-resolution metadata for adopt

Ticket: <https://github.com/jakehildreth/unpx/issues/102> (map: <https://github.com/jakehildreth/unpx/issues/97>)

Research date: 2026-12-20. Upstream CLI evidence is pinned to `vercel-labs/skills@97dc068369c333513f644050f39315cb745d73d4`; unpx evidence is pinned to `jakehildreth/unpx@1d90fb5a606e9331ef85e949fa05a7fdddb1d5da`. API observations are point-in-time observations, not a stability commitment.

## Verdict

Use `/api/search` for discovery only. Filter fuzzy hits to exact names, retain `source` and `id` so same-named skills in different repositories stay distinct, and resolve a GitHub hit by fetching the repository and discovering the skill on disk. Search results do **not** contain a repository path, ref/commit, or content hash.

Current unpx code can fetch a normal GitHub candidate and hash both the remote skill folder and the local untracked folder with the same function. The reusable path is `fetchSource` -> `discoverSkillDirs` / `discoverSkillDirsWithFullDepth` -> `selectSkillsToInstall` -> `computeHash`. It needs a duplicate-preserving selection layer before it can safely resolve duplicate exact names within one repository. A hash match proves equality with the fetched current content under unpx's hash algorithm, not historical provenance.

## 1. Search fields and available metadata

The CLI calls unauthenticated `GET https://skills.sh/api/search?q=<query>[&owner=<owner>]`. Its result type and mapping establish the meanings below. [`fetchSearchMatches`](https://github.com/vercel-labs/skills/blob/97dc068369c333513f644050f39315cb745d73d4/src/sources/search.ts) maps `id` to `slug`; [`runFind`](https://github.com/vercel-labs/skills/blob/97dc068369c333513f644050f39315cb745d73d4/src/commands/find.ts) renders and installs selected hits.

| Field | Evidence-backed meaning | Adopt implication |
| --- | --- | --- |
| `name` | The display/selection name. Upstream prints it and passes it as `--skill <name>` after interactive selection. | Compare this with the local skill display name (frontmatter `name`, with directory basename as unpx's fallback). It is not a repository path. |
| `id` | The skills.sh slug. Upstream uses it to deduplicate merged search results and to form `https://skills.sh/<id>`. | Use it as catalog identity and for the detail link. Do not split it into a physical repo path. |
| `source` | The install package/source displayed by upstream and passed to `skills add`; normally `owner/repo` for GitHub hits. | This is the repository candidate to parse and fetch. Keep it alongside `name`; name alone is not unique. Some observed hits are not GitHub `owner/repo` sources. |
| `installs` | A service-reported numeric install counter, displayed as an installs badge. Upstream also uses it only as the final tie-break when ranking **partial** multi-term fallback hits. | A popularity/display signal, not identity, trust, canonical ownership, or proof of origin. Exact search results are not re-sorted by this field. |

The CLI emits anonymous `install` telemetry containing source and skill identifiers for eligible public sources ([telemetry payload](https://github.com/vercel-labs/skills/blob/97dc068369c333513f644050f39315cb745d73d4/src/utils/telemetry.ts), [install reporting](https://github.com/vercel-labs/skills/blob/97dc068369c333513f644050f39315cb745d73d4/src/commands/add/pipeline.ts), [telemetry documentation](https://github.com/vercel-labs/skills/blob/97dc068369c333513f644050f39315cb745d73d4/docs/troubleshooting.md#telemetry)). The examined official sources do not define how the service aggregates those events into `installs` (unique users, retries, time window, or deduplication), so no stronger meaning is supportable.

### Observed envelope and extra fields

Observed responses to [`q=pdf&owner=anthropics`](https://skills.sh/api/search?q=pdf&owner=anthropics) contained top-level `query`, `searchType: "fuzzy"`, `searchVersion: "algolia"`, `skills`, `count`, duration/timing fields, and hits with `skillId` in addition to the four fields consumed by the CLI. Two hits also had `isDuplicate: true`, including `anthropics/claude-agent-sdk-demos/pdf`. The unfiltered [`q=pdf`](https://skills.sh/api/search?q=pdf) response included non-GitHub sources such as `claude-agent-kit.surge.sh`.

`skillId` and `isDuplicate` have no consumer or semantics definition in the pinned CLI search code; unpx's [`searchSkill`](https://github.com/jakehildreth/unpx/blob/1d90fb5a606e9331ef85e949fa05a7fdddb1d5da/internal/cli/find.go#L75-L82) also discards them. Treat both as undocumented optional metadata. In particular, `isDuplicate` must not silently eliminate a candidate.

**Not supplied in the observed search hits:** description, repo-relative skill directory, default branch/ref/commit, remote content hash, file manifest, license, update timestamp, or a canonical/official-source assertion. The skills.sh detail page can expose more presentation data, but that is not part of the search result contract (example: [`anthropics/skills/pdf`](https://skills.sh/anthropics/skills/pdf)).

## 2. Resolving a hit to one physical GitHub skill

1. **Retain the tuple `(id, source, name)`.** Same-named hits in different repositories are different candidates. For example, the owner-filtered response contains both `anthropics/skills/pdf` and `anthropics/claude-agent-sdk-demos/pdf` with `name: "pdf"` ([search response](https://skills.sh/api/search?q=pdf&owner=anthropics)).
2. **Parse and fetch `source`, not `id`.** For a GitHub `owner/repo`, unpx parses shorthand in [`source.Parse`](https://github.com/jakehildreth/unpx/blob/1d90fb5a606e9331ef85e949fa05a7fdddb1d5da/internal/source/parse.go#L530-L556), and [`fetch.GitHubArchive`](https://github.com/jakehildreth/unpx/blob/1d90fb5a606e9331ef85e949fa05a7fdddb1d5da/internal/fetch/github.go#L59-L69) downloads `codeload.github.com/<owner>/<repo>/tar.gz/HEAD` when no ref is known.
3. **Discover skills inside the extracted repository and match the display name.** A multi-skill repository cannot be resolved from the slug alone. Use normal priority discovery, then unpx's full-depth retry when the requested name is absent, exactly as [`runAddFlow`](https://github.com/jakehildreth/unpx/blob/1d90fb5a606e9331ef85e949fa05a7fdddb1d5da/internal/cli/add.go#L380-L405) does.
4. **Use the discovered repo-relative directory as physical identity.** The two live `pdf` examples resolve to different layouts: [`skills/pdf/SKILL.md`](https://github.com/anthropics/skills/blob/c82f95bc9d46711013adb11f692bcd915f559ce0/skills/pdf/SKILL.md) and [`research-agent/.claude/skills/pdf/SKILL.md`](https://github.com/anthropics/claude-agent-sdk-demos/blob/826b268506a5f3707623c9e6140b200befcbebae/research-agent/.claude/skills/pdf/SKILL.md). Their search `id` exposes only the final `pdf` component, not either path.

### Duplicate exact names

- **Across repositories:** supportable with existing metadata; `source` and `id` keep the candidates distinct. Fetch and compare each independently.
- **Within one repository:** search metadata is insufficient. Current unpx discovery deduplicates equal frontmatter names on a first-seen basis (`seenNames` in [`discoverSkillDirsWithFullDepth`](https://github.com/jakehildreth/unpx/blob/1d90fb5a606e9331ef85e949fa05a7fdddb1d5da/internal/cli/add.go#L474-L526)), and [`selectSkillsToInstall`](https://github.com/jakehildreth/unpx/blob/1d90fb5a606e9331ef85e949fa05a7fdddb1d5da/internal/cli/add.go#L748-L790) keys selection by name. It therefore cannot expose two same-named physical directories for disambiguation.
- The current upstream programmatic API demonstrates the missing information model: it fetches with `includeDuplicateNames: true`, exposes each primary skill's repo-relative `path`, and puts additional same-name paths in `duplicates` ([`resolveSource`](https://github.com/vercel-labs/skills/blob/97dc068369c333513f644050f39315cb745d73d4/src/api/resolve.ts), [API contract](https://github.com/vercel-labs/skills/blob/97dc068369c333513f644050f39315cb745d73d4/docs/api.md#functions)). Adopt needs equivalent duplicate-preserving discovery before name collapsing. Hash every same-named directory; if content still ties or any candidate remains unresolved, present repo-relative paths for user selection rather than guessing.

## 3. Reusing unpx fetch and hash code for content matching

For an adopt implementation in `internal/cli`, the existing read-only comparison path is:

```text
searchSkillsAPI(localName, optionalOwner)
  -> exact-name filter on searchSkill.Name
  -> fetchSource(hit.Source)
       -> source.Parse
       -> fetch.GitHubArchive(owner/repo, ref="HEAD") for GitHub
  -> discoverSkillDirs(root)
       -> discoverSkillDirsWithFullDepth(root, true) if the name is absent
  -> selectSkillsToInstall(dirs, addOptions{skills: []string{hit.Name}})
  -> computeHash(remoteSkillDir) and computeHash(localCanonicalDir)
  -> remove fetch.Result.TempDir
```

Evidence: [`searchSkillsAPI`](https://github.com/jakehildreth/unpx/blob/1d90fb5a606e9331ef85e949fa05a7fdddb1d5da/internal/cli/find.go#L84-L114), [`fetchSource`](https://github.com/jakehildreth/unpx/blob/1d90fb5a606e9331ef85e949fa05a7fdddb1d5da/internal/cli/add.go#L222-L260), discovery/selection above, and [`computeHash`](https://github.com/jakehildreth/unpx/blob/1d90fb5a606e9331ef85e949fa05a7fdddb1d5da/internal/cli/add.go#L333-L364). `computeHash` SHA-256-hashes sorted relative file paths followed by their bytes. Applying this same function to both folders gives a consistent whole-folder comparison; hashing the repository root instead of the selected skill folder would be incorrect.

This path fetches and extracts into a temporary directory; it does not require running `runAddFlow` or writing an installation/lock entry. The functions are unexported, so direct reuse is confined to package `cli` unless an implementation deliberately extracts a shared read-only resolver.

### Metadata and implementation gaps

- Search has no ref or commit, and `fetch.Result` carries only root/temp directories and kind. The comparison is against whatever `HEAD` serves at fetch time; it cannot establish the revision from which the local copy came.
- Equal hashes support an **exact current-content match**. Different hashes mean only that local content differs from current remote content; the local copy could be older or intentionally modified. Fetch failure is unknown, not a mismatch.
- Same-name duplicates are collapsed by current discovery, as described above. Content matching cannot safely repair this after the collapse.
- Non-GitHub `source` values are observable, while `fetchSource` currently supports only GitHub, direct download, and local sources. Such candidates cannot use this GitHub path.
- The search response supplies no remote hash to avoid a repository fetch. Separately, the observed [`/api/download/<id>`](https://skills.sh/api/download/anthropics/skills/pdf) response includes files and a `hash`, but the examined official sources do not establish that value as an unpx-compatible `computedHash`. Do not compare them directly; that endpoint would require a separate, validated materialization/comparison path.

## 4. Errors, timeout, rate limits, empty results, and ordering

| Behavior | Observable/documented fact |
| --- | --- |
| Query validation | Both a missing `q` and `q=a` returned HTTP 400 with `{"error":"Query must be at least 2 characters"}` on 2026-12-20 ([short-query endpoint](https://skills.sh/api/search?q=a)). |
| Empty result | A no-match query returned HTTP 200, `skills: []`, and `count: 0` ([observed query](https://skills.sh/api/search?q=unpx-no-such-skill-7f43f469d94a)). unpx prints `no skills found` and exits 0; this is explicit in [`SPEC.md`](https://github.com/jakehildreth/unpx/blob/1d90fb5a606e9331ef85e949fa05a7fdddb1d5da/SPEC.md#find-failure-behavior). |
| Network/HTTP/JSON errors | unpx uses a 10-second HTTP client timeout and returns a loud error for network failure, any non-200 status, or invalid JSON ([`find.go`](https://github.com/jakehildreth/unpx/blob/1d90fb5a606e9331ef85e949fa05a7fdddb1d5da/internal/cli/find.go#L41-L43)). It has no retry or special 429 branch. |
| Upstream differences | Upstream's programmatic `searchSkills` throws `SKILLS_SEARCH_FAILED` for request/non-OK failures and accepts an `AbortSignal`, but defines no explicit search timeout ([`api/search.ts`](https://github.com/vercel-labs/skills/blob/97dc068369c333513f644050f39315cb745d73d4/src/api/search.ts)). The CLI wrapper catches search failures and converts them to an empty list ([`commands/find.ts`](https://github.com/vercel-labs/skills/blob/97dc068369c333513f644050f39315cb745d73d4/src/commands/find.ts)); adopt should reuse unpx's loud behavior instead. |
| Rate limits | **Unknown.** A successful response had a `rate_limit` server-timing phase but no quota information. No 429 was induced. Neither examined client implements `Retry-After` handling or backoff; unpx would surface HTTP 429 as an error, while the upstream CLI would collapse it to no results. |
| Result ordering | The API is fuzzy and observed order is not install-count order. unpx preserves response order. Upstream also preserves the primary result order; only appended partial multi-term results are sorted by number of subquery hits, best subquery rank, then installs ([`searchRankedSkills`](https://github.com/vercel-labs/skills/blob/97dc068369c333513f644050f39315cb745d73d4/src/sources/search.ts)). No stable ordering guarantee was found. |
| Result limit | `limit=1` was observed to return one hit ([probe](https://skills.sh/api/search?q=pdf&limit=1)), but the CLI does not send it and the examined official docs do not define it as a stable `/api/search` contract. The programmatic API applies its own default limit of 10 after retrieval. |

The endpoint's schema, ordering, limit semantics, and rate-limit policy remain undocumented in the examined first-party CLI/docs. The open upstream request to document this exact unauthenticated endpoint corroborates that integrators cannot assume a stable public contract: [vercel-labs/skills#1825](https://github.com/vercel-labs/skills/issues/1825).

## 5. Candidate-selection rules supported by the facts

1. **Exact-name filtering: yes, and required.** Search is fuzzy, so filter to `hit.Name == localDisplayName` before adoption. Byte-exact matching avoids inventing identity through case, whitespace, underscore, or punctuation normalization. No exact hits means no automatic remote candidate.
2. **Owner filtering: yes, only as a real constraint.** `--owner` is validated and sent by both upstream and unpx. It is appropriate when the user supplies/confirms an owner or prior provenance records one; an owner cannot be inferred from a local folder name. Owner filtering still leaves fuzzy and duplicate-name hits, so it does not replace exact filtering or selection.
3. **Install-count ranking: presentation only.** It is reasonable to display counts or use them as an explicit presentation tie-break. Highest installs is not a supportable automatic canonical-source rule: the API does not order exact hits that way, and count aggregation/trust semantics are undefined.
4. **Content matching: strongest technical discriminator, with limits.** Fetch each viable GitHub candidate and compare whole-folder hashes before collapsing duplicate paths. One conclusively unique hash match can select the exact-content candidate; multiple matches require source selection. A mismatch must leave remote-replacement and preserved-local choices available, as decided in [#101](https://github.com/jakehildreth/unpx/issues/101), not declare the candidate unrelated.
5. **User selection: required for residual ambiguity.** Show `name`, `source`, skills.sh `id` URL, installs, and—after discovery—repo-relative path. Ask when exact names tie, content matches tie, duplicate paths remain, a candidate cannot be fetched, or no content match exists. Never silently choose by API order, install count, owner popularity, `skillId`, or `isDuplicate`.

### Explicit unknowns that implementation must not guess

- Whether `/api/search` is a stable public schema and what its rate limits/backoff requirements are.
- The precise aggregation meaning of `installs` and the semantics of `skillId` / `isDuplicate`.
- A durable relevance/order guarantee or a guarantee that all indexed skills remain fetchable from their advertised source.
- The repo-relative path and revision for a search hit without fetching/resolving the repository.
- Historical provenance from a current-HEAD hash match, and any provenance at all from a name or install-count match.
