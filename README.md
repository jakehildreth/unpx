# unpx

![unpx wordmark](docs/wordmark.png)

Tell me if you've had this happen to you: a shiny new AI-agent skill repo shows up, the README says `npx skills add <thing>`, and now you're installing a whole Node toolchain just to... put some folders in the right place. Neat.

`unpx` is a standalone, cross-platform replacement for `npx skills` ([vercel-labs/skills](https://github.com/vercel-labs/skills)). One Go binary. No Node. No npm. No `git` needed for the common path. Your laptop fans will never know.

Every `npx skills` example works as-is. The only edit you need to make: just add a **u** to turn `npx` into `unpx`.

## Install

Pick by shell, not OS. Each script downloads the right binary for your machine, verifies its SHA-256 against the release `checksums.txt`, installs it, and adds the install dir to your PATH.

```sh
# zsh / bash / sh (macOS, Linux, WSL)
curl -fsSL https://github.com/jakehildreth/unpx/releases/latest/download/install.sh | sh
```

```powershell
# PowerShell (Windows, macOS, Linux)
irm https://github.com/jakehildreth/unpx/releases/latest/download/install.ps1 | iex
```

Every release binary carries a GitHub artifact attestation. Want proof the binary came from my CI and not from... anyone else? Verify it after install:

```sh
gh attestation verify ~/.local/bin/unpx --repo jakehildreth/unpx
```

Or build from source:

```sh
git clone https://github.com/jakehildreth/unpx
cd ./unpx
go build ./cmd/unpx
```

## Quick start

```sh
unpx skills add vercel-labs/skills   # install a skill
unpx skills list                     # show installed skills
unpx skills find <query>             # search skills.sh
unpx skills remove <name>            # remove a skill
```

Every command runs under the literal `skills` group, byte-compatible with `npx skills`. Anywhere a docs page says `npx skills <thing>`, you say `unpx skills <thing>` and get the same result on disk.

## Examples

```sh
unpx skills add owner/repo#v1.2.3        # pin a ref
unpx skills add owner/repo@skill-name    # pick one skill from a repo
unpx skills add ./local-skill            # link a local skill folder
unpx skills add --copy owner/repo        # copy instead of link
unpx skills adopt pdf -p -y --source pdf=owner/repo --path pdf=skills/pdf
unpx skills adopt pdf -p -y --content pdf=replace # replace canonical content during adoption
unpx skills check                        # find drift and repair broken links
unpx skills update --content pdf=preserve # acknowledge local edits without replacing them
unpx skills update --content pdf@claude-code=preserve # preserve an independent agent copy
```

## A note on locks

unpx keeps its own lock files and reads the ones `npx skills` writes. Only `adopt` writes an npx lock, and only to transfer selected ownership records with an upstream-compatible mutex and a raw-preserving writer. Every other command leaves npx locks untouched. Why so careful? `npx skills` silently wipes its global lock when it finds a format it doesn't like. I am not going to be the tool that eats your install records with no warning. If an unpx lock is from an unknown newer version, unpx stops and asks instead of quietly destroying data.

## Development

```sh
go build ./cmd/unpx     # build
go test -race ./...     # test (race detector always on)
golangci-lint run       # lint (defaults + gofumpt + revive)
go run ./cmd/unpx       # run locally
```

## Version checks

unpx checks for a newer release on every run: one HEAD request to GitHub, 1-second timeout, skipped silently on failure. Set `UNPX_NO_UPDATE_CHECK=1` to turn it off. Recommended in CI.

## License

MIT License w/Commons Clause - see [LICENSE](LICENSE) file for details.

---

Made with 💜 by [Jake Hildreth](https://jakehildreth.com)
