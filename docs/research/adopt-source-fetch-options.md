# Adopt source fetch options: skills.sh snapshots and GitHub sparse directories

Related research: [#102](https://github.com/jakehildreth/unpx/issues/102). Research date: 2026-12-22. First-party CLI evidence is pinned to `vercel-labs/skills@248fea646fa7fdc2ebee05b7c083550047bc884b`; unpx evidence is from worktree revision `945bda1`. Live endpoint observations are point-in-time evidence, not stability guarantees.

## Recommendation

Use **GitHub tree metadata plus commit-pinned raw/blob downloads as the default sparse path**. Resolve the repository's default branch to one commit SHA, discover every physical skill without downloading file contents, then download only the files in exact-name candidate directories. Materialize those files in a temporary source root and run the existing duplicate-preserving discovery and `computeHash` unchanged. This avoids the full `awesome-copilot` archive while preserving current-HEAD comparison, duplicate paths, and residual-ambiguity behavior.

Treat skills.sh file snapshots as an **optional verified optimization, not the source of truth for current HEAD**. The legacy download endpoint is unauthenticated and already used by the first-party CLI, but it is not ref-bound; the documented v1 detail endpoint supports an exact commit SHA but requires Vercel OIDC authentication. Do not treat either service hash as an unpx `computedHash`. A snapshot must be checked against the pinned GitHub tree (or requested with v1's `sha` parameter) before it can participate in an **Exact-Content Match**.

Keep codeload as the correctness fallback for cases the sparse adapter cannot represent safely, especially Git LFS archive substitution and excessive tree truncation/request cost. An unresolved alternate must remain unresolved; it must not disappear merely because a sparse or snapshot fast path failed.

## 1. Current unpx behavior that the optimization must preserve

- `resolveAdoptUntracked` exact-filters fuzzy skills.sh results by display name, groups them by `source`, fetches every source, and auto-adopts only one hash match when there are no unresolved failures (`internal/cli/adopt_source.go:90-236`). A sparse path must still resolve every source and every same-named physical directory before collapsing ambiguity.
- `fetchAdoptRemoteSource` currently accepts GitHub sources, downloads and extracts the repository at `HEAD`, runs `discoverSkillDirsForAdoption`, and hashes each matching directory (`internal/cli/adopt_source.go:471-535`). Manual `--source` validation still accepts only `owner/repo`, with no ref, subpath, URL, or local path (`internal/cli/adopt_source.go:47-66`).
- `computeHash` walks every non-directory entry, sorts relative paths, and SHA-256-hashes each path followed immediately by its file bytes. It has no length framing, line-ending normalization, file-mode input, or empty-directory input (`internal/cli/add.go:346-375`). Materializing ordinary files and calling this function is safer than reimplementing it over a remote manifest.
- `fetch.Result` exposes only `RootDir`, `TempDir`, and `Kind`; callers remove `TempDir` (`internal/fetch/fetch.go:29-36`). The existing archive adapter enforces download/extraction byte and file limits and rejects unsafe archive paths (`internal/fetch/fetch.go:38-62`, `internal/fetch/fetch.go:475-590`). Sparse downloads need equivalent aggregate limits and path checks even though they do not extract an archive.
- Current tar extraction writes regular files but has no symlink, hard-link, submodule, or executable-mode case (`internal/fetch/fetch.go:540-590`). Thus executable bits do not affect the current remote hash, and archive symlink entries are absent from it. A sparse adapter must not accidentally follow a symlink or pull submodule content and thereby invent a different remote folder.
- Fetching and temporary materialization already happen before final adoption confirmation. The sparse module must confine writes to its temporary directory and leave canonical content, locks, and ownership untouched until the existing final adoption step.

A root-level `SKILL.md` is an important limiting case: unpx treats the repository root as the skill directory, so preserving its whole-folder hash requires the whole repository's regular files. The first-party CLI's optimization of installing only root `SKILL.md` is therefore **not** compatible with unpx adoption ([upstream root filtering](https://github.com/vercel-labs/skills/blob/248fea646fa7fdc2ebee05b7c083550047bc884b/src/sources/blob.ts#L790-L797)).

## 2. What skills.sh can provide before an archive download

### 2.1 Legacy unauthenticated endpoints used by the first-party CLI

| Endpoint | Evidence-backed data | Adoption value and limits |
| --- | --- | --- |
| `GET /api/search?q=...&owner=...` | The first-party client consumes `id`, `name`, `source`, and `installs`; it maps `id` to the slug and preserves the source separately ([search client](https://github.com/vercel-labs/skills/blob/248fea646fa7fdc2ebee05b7c083550047bc884b/src/sources/search.ts#L35-L57)). | This is sufficient for fuzzy discovery, exact-name filtering, catalog identity, source grouping, and display ranking. It supplies no repo-relative path, commit/ref, file manifest, or remote content hash. |
| `GET /api/download/{owner}/{repo}/{slug}` | The first-party snapshot adapter expects `{files: [{path, contents}], hash}` and constructs this URL for skills.sh-hosted snapshots ([response type](https://github.com/vercel-labs/skills/blob/248fea646fa7fdc2ebee05b7c083550047bc884b/src/sources/blob.ts#L24-L29), [download construction](https://github.com/vercel-labs/skills/blob/248fea646fa7fdc2ebee05b7c083550047bc884b/src/sources/blob.ts#L654-L668)). A live [`anthropics/skills/pdf` response](https://skills.sh/api/download/anthropics/skills/pdf) contained that shape on the research date. | This can download one catalog skill rather than its repository. It does not expose the physical repo path or a commit. Snapshot availability, freshness, binary fidelity, file limits, and legacy rate limits are not documented in the examined first-party docs. |

The first-party CLI does **not** blindly trust this snapshot. Its blob path refuses pinned refs because snapshots are not ref-bound, fetches a GitHub tree, downloads `SKILL.md` content for discovery, verifies snapshot files against Git blob SHAs in that tree, recomputes the local folder hash, and falls back to clone on any failed or stale download ([ref guard](https://github.com/vercel-labs/skills/blob/248fea646fa7fdc2ebee05b7c083550047bc884b/src/sources/blob.ts#L716-L723), [snapshot verification](https://github.com/vercel-labs/skills/blob/248fea646fa7fdc2ebee05b7c083550047bc884b/src/sources/blob.ts#L679-L713), [fallback and local hashing](https://github.com/vercel-labs/skills/blob/248fea646fa7fdc2ebee05b7c083550047bc884b/src/sources/blob.ts#L773-L872)). Its normal add flow enables this fast path only for a small owner allowlist plus explicitly configured self-hosted repositories ([allowlist and gate](https://github.com/vercel-labs/skills/blob/248fea646fa7fdc2ebee05b7c083550047bc884b/src/commands/add/pipeline.ts#L294-L295), [integration](https://github.com/vercel-labs/skills/blob/248fea646fa7fdc2ebee05b7c083550047bc884b/src/commands/add/pipeline.ts#L466-L513)). The live endpoint's existence for other owners does not establish a general freshness or availability contract.

### 2.2 Documented `/api/v1` endpoints

The official API reference documents authenticated search/list/detail endpoints. Authentication is a Vercel project OIDC bearer token, and the authenticated tier is 600 requests/minute per team/project with rate headers and `429`/`Retry-After` behavior ([authentication and rate limits](https://skills.sh/docs/api#authentication)). Unauthenticated probes of both [`/api/v1/skills/search?q=pdf&owner=anthropics`](https://skills.sh/api/v1/skills/search?q=pdf&owner=anthropics) and [`/api/v1/skills/anthropics/skills/pdf`](https://skills.sh/api/v1/skills/anthropics/skills/pdf) returned HTTP 401 on the research date. This makes v1 unsuitable as the default path for an ordinary local unpx invocation unless a supported non-Vercel authentication option appears.

- **Search/list metadata:** v1 adds stable `id`, `slug`, `sourceType`, `installUrl`, `url`, and optional `isDuplicate` to `name`, `source`, and `installs`. Repository-scoped listing supports `source=owner/repo`; search supports `owner` and a result limit ([skill object](https://skills.sh/docs/api#skill-object), [listing](https://skills.sh/docs/api#get-apiv1skills), [search](https://skills.sh/docs/api#get-apiv1skillssearch)). These fields improve catalog selection but still do not identify a physical repo directory or revision. `isDuplicate` is a catalog fork/copy flag, not evidence that a physical candidate can be discarded during adoption.
- **Direct detail/content:** `GET /api/v1/skills/{id}` returns `files` with relative `path` and full-text `contents`, plus a nullable `hash`; `files` and `hash` are null when no snapshot exists. A `sha` query parameter accepts a full 40-character GitHub commit SHA and the response includes that SHA when requested ([detail endpoint](https://skills.sh/docs/api#get-apiv1skillssourceskill)). This is the only examined skills.sh contract that explicitly binds file content to an exact commit.
- **Caching:** the documented detail response is cached for five minutes, so even a current-looking unqualified detail response should not be treated as an atomic view of a moving default branch ([caching guidance](https://skills.sh/docs/api#caching)).

### 2.3 The skills.sh hash is not an adoption shortcut

The v1 contract describes `hash` only as a SHA-256 hash of skill file contents for cache invalidation/change detection; it does not specify path framing, sorting, line endings, exclusions, or modes ([detail response fields](https://skills.sh/docs/api#get-apiv1skillssourceskill)). The legacy first-party type labels it `skillsComputedHash`, and the current CLI deliberately recomputes `snapshotHash` with its own `hashSkillFiles` instead of using the downloaded value ([legacy type](https://github.com/vercel-labs/skills/blob/248fea646fa7fdc2ebee05b7c083550047bc884b/src/sources/blob.ts#L24-L29), [recompute](https://github.com/vercel-labs/skills/blob/248fea646fa7fdc2ebee05b7c083550047bc884b/src/sources/blob.ts#L805-L814)). Upstream's algorithm uses path/NUL/length/NUL/content framing and CRLF normalization, which is already different from unpx's path-plus-bytes algorithm ([upstream hash](https://github.com/vercel-labs/skills/blob/248fea646fa7fdc2ebee05b7c083550047bc884b/src/skills/hash.ts#L29-L56)).

A live `pdf` probe also produced different service and unpx-framed values on the research date ([legacy payload](https://skills.sh/api/download/anthropics/skills/pdf)). Therefore neither hash can directly establish an unpx **Exact-Content Match**. Compute the unpx hash over materialized files. A service hash may still be useful as a cache key for the snapshot adapter itself.

### 2.4 Candidate-selection conclusion

Before any repository download, skills.sh can select by exact display `name`, retain `id` and `source`, reject unsupported `sourceType`, optionally constrain owner/source, and display installs/duplicate status. It cannot prove that all same-named physical paths in a repository are represented, map an `id` to a repo path, or establish current-HEAD content from search/list metadata. Those gaps require GitHub tree discovery or an explicit residual-ambiguity result.

## 3. Fetching one GitHub skill directory without codeload

Yes. GitHub's Git Data endpoints expose the tree hierarchy and blob contents, and repository contents/raw media provide another file-download route.

### 3.1 Pin current HEAD once

Use this documented sequence per source:

1. `GET /repos/{owner}/{repo}` to obtain `default_branch` ([repository endpoint/schema](https://docs.github.com/en/rest/repos/repos#get-a-repository)).
2. `GET /repos/{owner}/{repo}/branches/{branch}` to obtain both `commit.sha` and `commit.commit.tree.sha` ([branch endpoint/schema](https://docs.github.com/en/rest/branches/branches#get-a-branch)).
3. Use the commit SHA in every subsequent `ref` or raw URL and the root tree SHA in every tree request. This gives one internally consistent snapshot of current HEAD even if the branch moves during adoption. It does not establish historical provenance for the local copy.

This costs two REST requests before tree discovery. The first-party CLI has a lighter `HEAD`/tree/list-commits sequence, but the branch response above avoids depending on its observation that a branch-valued tree response can return a commit SHA ([upstream sequence](https://github.com/vercel-labs/skills/blob/248fea646fa7fdc2ebee05b7c083550047bc884b/src/sources/blob.ts#L274-L320)).

### 3.2 Discover paths with Git trees

`GET /repos/{owner}/{repo}/git/trees/{tree_sha}?recursive=1` returns entries containing repo-relative `path`, `mode`, `type`, `sha`, and optional `size`. Omitting `recursive` returns one tree level ([tree endpoint/schema](https://docs.github.com/en/rest/git/trees#get-a-tree)).

- **Unknown skill path:** fetch the root recursively, find all candidate `SKILL.md` entries using unpx's adoption discovery rules, and read only those definition files to exact-filter frontmatter names. Preserve every physical path; do not deduplicate by name. Then select tree entries below each exact-name directory and download only their blobs. This transfers repository-wide metadata, not repository-wide file content.
- **Known `--path`:** walk non-recursive trees along the path components, then request the skill subtree recursively. This can fetch exactly one directory's manifest without a repository-wide recursive tree.
- **Truncation:** recursive responses are limited to 100,000 entries and 7 MB. If `truncated` is true, GitHub instructs clients to fetch non-recursive subtrees one at a time ([tree limits](https://docs.github.com/en/rest/git/trees#get-a-tree)). That preserves correctness but can require many requests; apply a request budget and use authenticated requests or the archive fallback rather than looping into the rate limit.
- **Discovery parity:** do not substitute upstream's depth-limited `findSkillMdPaths` blindly. unpx adoption deliberately performs unrestricted full-depth discovery and retains duplicate names (`internal/cli/add.go:521-526`, `internal/cli/add.go:570-596`). The tree-backed module must reproduce unpx's priority, skip, case-resolution, and full-depth behavior.

The Contents endpoint can also list a directory at `?ref={commit}`, but it is capped at 1,000 files per directory and GitHub directs larger listings to Git Trees ([contents limits](https://docs.github.com/en/rest/repos/contents#get-repository-content)). It is convenient for a known small directory, not a universal recursive discovery mechanism.

### 3.3 Download file bytes

Two useful routes are:

1. **Anonymous public raw:** `https://raw.githubusercontent.com/{owner}/{repo}/{commit_sha}/{path}`. The first-party CLI uses this route for public frontmatter, checks the returned content's Git blob SHA against the tree, and falls back to authenticated Git blob reads for private repositories ([raw construction and verification](https://github.com/vercel-labs/skills/blob/248fea646fa7fdc2ebee05b7c083550047bc884b/src/sources/blob.ts#L397-L427), [authenticated fallback](https://github.com/vercel-labs/skills/blob/248fea646fa7fdc2ebee05b7c083550047bc884b/src/sources/blob.ts#L429-L542)). Its implementation treats anonymous raw as outside REST quota; the examined GitHub documentation specifies REST limits but no raw-host quota, so raw-host throttling remains an explicit unknown.
2. **Documented REST raw/blob:** `GET /repos/{owner}/{repo}/git/blobs/{file_sha}` with `Accept: application/vnd.github.raw+json` returns raw blob data and supports blobs up to 100 MB ([blob endpoint](https://docs.github.com/en/rest/git/blobs#get-a-blob)). Alternatively, `GET /repos/{owner}/{repo}/contents/{path}?ref={commit_sha}` with the raw media type returns raw file contents ([contents endpoint](https://docs.github.com/en/rest/repos/contents#get-repository-content)). These routes consume REST quota but have documented authentication and size behavior.

For Contents responses, `download_url` values expire and are intended for one use; obtain a fresh URL for each download rather than caching it ([contents download URL note](https://docs.github.com/en/rest/repos/contents#get-repository-content)). A commit-pinned raw/blob adapter avoids that mutable URL state.

Verify each downloaded byte sequence against the tree entry's blob SHA before hashing or installation. The first-party implementation computes SHA-1 over `blob <byte-length>\0<contents>` for this check ([blob SHA implementation](https://github.com/vercel-labs/skills/blob/248fea646fa7fdc2ebee05b7c083550047bc884b/src/sources/blob.ts#L674-L680), [snapshot comparison](https://github.com/vercel-labs/skills/blob/248fea646fa7fdc2ebee05b7c083550047bc884b/src/sources/blob.ts#L682-L713)). This detects stale skills.sh snapshots and accidental content mismatches.

## 4. Compatibility and safety constraints

| Concern | Required behavior |
| --- | --- |
| Ordinary regular files (`100644`, `100755`) | Raw blob bytes plus the same repo-relative paths preserve `computeHash`. Executable mode is not a hash input. Restore `100755` only as a separately reviewed installation behavior; it is unnecessary for hash equality. Git tree modes distinguish regular, executable, symlink, and submodule entries ([mode definitions](https://docs.github.com/en/rest/git/trees#create-a-tree)). |
| Symlinks (`120000`) | A symlink is a blob containing its target path. Contents may instead dereference a symlink whose target is a normal repository file ([contents symlink behavior](https://docs.github.com/en/rest/repos/contents#get-repository-content)). Do not use that dereferencing behavior for hash parity or write unchecked links into `TempDir`. To match current remote tar extraction, skip symlink entries; if future support materializes them, constrain targets to the source root and specify hash semantics explicitly. |
| Submodules (`160000`, type `commit`) | The tree entry identifies a commit, not a blob; Contents exposes `submodule_git_url` and the commit SHA ([contents submodule behavior](https://docs.github.com/en/rest/repos/contents#get-repository-content)). Do not fetch the submodule for the current whole-folder comparison. Current extraction has no submodule-content behavior, and empty directories do not affect `computeHash`. |
| Large files | Tree `size` permits preflight before download. Git Blobs supports up to 100 MB. Contents supports all features at <=1 MB, only raw/object for 1-100 MB, and no files >100 MB ([Contents size rules](https://docs.github.com/en/rest/repos/contents#get-repository-content)). GitHub also blocks regular Git files larger than 100 MiB ([repository file limits](https://docs.github.com/en/repositories/working-with-files/managing-large-files/about-large-files-on-github#file-size-limits)). Enforce unpx's configured aggregate byte/file limits across all selected files, not just per HTTP response. |
| Git LFS | Git source archives contain LFS pointer files by default, but a repository setting can substitute actual LFS objects into archives ([Git LFS archive behavior](https://docs.github.com/en/repositories/managing-your-repositorys-settings-and-features/managing-repository-settings/managing-git-lfs-objects-in-archives-of-your-repository)). Git blob/raw downloads do not provide a documented way in the examined sources to reproduce that archive setting. Fall back to codeload when a candidate involves LFS rather than claiming universal hash equivalence. |
| Path/extraction safety | Apply the existing absolute/drive/`..` rejection and containment checks to every remote path before joining it to `TempDir`; create only regular files and directories, cap bytes/files, and clean up on every error. Tree metadata is external input even though it is not an archive. |
| Snapshot text/binary fidelity | The skills.sh v1 contract calls `contents` “full text,” and neither examined snapshot contract documents arbitrary binary-byte encoding ([v1 files](https://skills.sh/docs/api#get-apiv1skillssourceskill)). Use Git blob SHA verification to reject altered content and fall back to raw/blob downloads; do not assume a JSON string round-trip preserves every binary file. |
| No mutation before confirmation | Network reads and temporary files are part of source resolution. Do not replace canonical files, write locks, or transfer ownership until the existing adoption plan receives its final confirmation. |

## 5. Requests, authentication, and rate limits

For a normal non-truncated source with an unknown skill path, the documented sparse sequence is approximately:

```text
2 REST requests                 repository + default branch commit/tree
1 REST request                  recursive root tree
N raw/blob requests             candidate SKILL.md definitions
M raw/blob requests             regular files in exact-name candidate folders
```

`N` can be large in a monorepo, but raw public downloads avoid spending one REST request per definition in the first-party design. `M` is proportional to candidate skill size rather than repository archive size. A known `--path` avoids the recursive root tree and can instead use one non-recursive request per path component plus the skill subtree.

GitHub's primary REST limit is 60 requests/hour per originating IP for unauthenticated requests and normally 5,000 requests/hour for authenticated user requests ([primary limits](https://docs.github.com/en/rest/using-the-rest-api/rate-limits-for-the-rest-api#about-primary-rate-limits)). Secondary limits include concurrency, per-minute points, and compute constraints; most REST GETs cost one point, with a published 900-point/minute ceiling, and GitHub recommends serial requests to avoid secondary limiting ([secondary limits](https://docs.github.com/en/rest/using-the-rest-api/rate-limits-for-the-rest-api#about-secondary-rate-limits), [request best practices](https://docs.github.com/en/rest/using-the-rest-api/best-practices-for-using-the-rest-api#avoid-concurrent-requests)). Honor `retry-after` and `x-ratelimit-reset`, and stop/back off on `403`/`429` as GitHub specifies ([rate-limit handling](https://docs.github.com/en/rest/using-the-rest-api/rate-limits-for-the-rest-api#exceeding-the-rate-limit)).

Reuse unpx's existing token order (`GITHUB_TOKEN`, `GH_TOKEN`, then `gh auth token`) and GitHub-host allowlist (`internal/fetch/github.go`). Send GitHub credentials only to approved GitHub hosts, never to skills.sh. Use anonymous raw only for public content and authenticated REST blobs/Contents for private content. Do not send a private manual source's owner/repo to a skills.sh snapshot endpoint: the first-party CLI similarly reads public raw frontmatter before contacting skills.sh so private identifiers are not leaked ([privacy ordering](https://github.com/vercel-labs/skills/blob/248fea646fa7fdc2ebee05b7c083550047bc884b/src/sources/blob.ts#L748-L758)). Vercel OIDC for v1 is a separate credential and must not be confused with a GitHub token.

## 6. Module/seam implication and decision

The clean design is a **sparse source-resolution module** with production GitHub/skills.sh HTTP adapters and mock adapters behind the existing source-fetch **seam**. Its **implementation** should hide HEAD pinning, tree traversal, snapshot verification, raw-versus-REST selection, request budgets, path safety, temporary materialization, and cleanup. Its **interface** should let adoption supply the existing display-name/path constraints while returning the same filesystem-oriented result expected by duplicate-preserving discovery and `computeHash`; callers should not learn GitHub tree or snapshot schemas. This keeps the module deep and preserves locality for parity tests.

Recommended decision order:

1. Keep legacy skills.sh search for discovery and exact-name/source candidate selection.
2. For each GitHub source, pin default HEAD and use tree-backed duplicate-preserving discovery.
3. Download exact-name candidate folders through commit-pinned raw public files or authenticated REST blobs.
4. Optionally substitute a skills.sh snapshot only after tree verification, or use authenticated v1 `?sha=<commit>` with equivalent file/mode validation.
5. Materialize safely, call the unchanged `computeHash`, and retain every failure/alternate in the existing ambiguity decision.
6. Fall back to codeload for LFS or unsupported representations; for severe truncation/request exhaustion, prefer an explicit authenticated/fallback path over silently spending unbounded REST quota.

## Explicit unknowns

- Legacy `/api/search` and `/api/download` schema stability, snapshot freshness/lag, availability coverage, binary encoding, size caps, and rate-limit/backoff policy are not documented in the examined first-party sources.
- The v1 detail contract does not define binary-file fidelity, executable/symlink/submodule representation, file/size caps, or a precise hash framing algorithm. It also does not return a snapshot commit for an unqualified request.
- No examined skills.sh metadata maps a catalog `id` to its physical repo-relative directory or proves that same-named duplicate physical directories have distinct catalog IDs.
- GitHub's examined official docs do not state raw.githubusercontent.com rate limits or a complete raw-host authentication/LFS contract. Use REST blobs/Contents where those guarantees are required.
- A sparse Git-blob view cannot universally reproduce codeload when a repository opts into including LFS objects in source archives.
- Severe recursive-tree truncation can make non-recursive discovery more expensive than one archive in request count/time; the right fallback threshold needs measurements on real candidates.
- A current-HEAD hash match remains only an **Exact-Content Match**, not historical provenance. A failed sparse/snapshot fetch is unknown content, not a mismatch, and must not erase residual ambiguity.
