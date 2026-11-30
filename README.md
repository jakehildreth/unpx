# unpx

![unpx wordmark](docs/wordmark.png)

A standalone, cross-platform replacement for `npx skills` ([vercel-labs/skills](https://github.com/vercel-labs/skills)). Single Go binary. No Node, no npm, no `git` needed for the common path.

The only change to any upstream example: replace `npx` with `unpx`.

## Install

Pick by shell, not OS. Each script downloads the right binary for your machine, verifies its SHA-256 against the release `checksums.txt`, installs it, and adds the install dir to your PATH.

```sh
# zsh / bash / sh (macOS, Linux)
curl -fsSL https://github.com/jakehildreth/unpx/releases/latest/download/install.sh | sh
```

```powershell
# PowerShell (Windows, macOS, Linux)
irm https://github.com/jakehildreth/unpx/releases/latest/download/install.ps1 | iex
```

Every release binary carries a GitHub artifact attestation. Verify provenance after install:

```sh
gh attestation verify ~/.local/bin/unpx --repo jakehildreth/unpx
```

Or build from source:

```sh
go build ./cmd/unpx
```

## Quick start

```sh
unpx skills add vercel-labs/skills   # install a skill
unpx skills list                     # show installed skills
unpx skills find <query>             # search skills.sh
unpx skills remove <name>            # remove a skill
```

Every command runs under the literal `skills` group, byte-compatible with upstream invocations.

## Examples

```sh
unpx skills add owner/repo#v1.2.3        # pin a ref
unpx skills add owner/repo@skill-name    # pick one skill from a repo
unpx skills add ./local-skill            # link a local skill folder
unpx skills add --copy owner/repo        # copy instead of link
unpx skills check                        # find and repair broken links
```

## Development

```sh
go build ./cmd/unpx     # build
go test -race ./...     # test (race detector always on)
golangci-lint run       # lint (defaults + gofumpt + revive)
go run ./cmd/unpx       # run locally
```

## Version checks

unpx checks for a newer release on every run (one HEAD request to GitHub, 1-second timeout, skipped silently on failure). Set `UNPX_NO_UPDATE_CHECK=1` to turn it off — recommended in CI.

## License

MIT License w/Commons Clause - see [LICENSE](LICENSE) file for details.

---

Made with 💜 by [Jake Hildreth](https://jakehildreth.com)
