#!/bin/sh
# install.sh — install unpx from GitHub Releases.
# Downloads the right binary for this OS/arch, verifies its SHA-256 against
# the release checksums.txt, and installs it to ~/.local/bin (or UNPX_BIN_DIR).
# Verify provenance after install:
#   gh attestation verify ~/.local/bin/unpx --repo jakehildreth/unpx
set -eu

REPO="jakehildreth/unpx"
BIN_DIR="${UNPX_BIN_DIR:-$HOME/.local/bin}"

fail() { printf 'install: %s\n' "$1" >&2; exit 1; }

# OS and arch per the release matrix.
os=$(uname -s | tr '[:upper:]' '[:lower:]')
arch=$(uname -m)
case "$arch" in
    x86_64|amd64) arch=amd64 ;;
    arm64|aarch64) arch=arm64 ;;
    *) fail "unsupported architecture: $arch" ;;
esac
case "$os" in
    linux|darwin) ;;
    *) fail "unsupported OS: $os (use install.ps1 on Windows)" ;;
esac

name="unpx-${os}-${arch}"

# Latest tag from the redirect target (no API rate limit).
tag=$(curl -fsSI "https://github.com/${REPO}/releases/latest" | sed -n 's/^location: .*\/tag\/\([^[:space:]]*\).*/\1/p' | tr -d '\r')
[ -n "$tag" ] || fail "could not resolve latest release tag"
printf 'installing unpx %s (%s/%s)\n' "$tag" "$os" "$arch"

base="https://github.com/${REPO}/releases/download/${tag}"
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

curl -fsSL "${base}/${name}" -o "${tmp}/unpx" || fail "download failed: ${base}/${name}"
curl -fsSL "${base}/checksums.txt" -o "${tmp}/checksums.txt" || fail "download failed: checksums.txt"

# Verify SHA-256 with built-in tools.
want=$(awk -v f="$name" '$2 == f {print $1}' "${tmp}/checksums.txt")
[ -n "$want" ] || fail "no checksum for ${name} in checksums.txt"
if command -v shasum >/dev/null 2>&1; then
    got=$(shasum -a 256 "${tmp}/unpx" | awk '{print $1}')
else
    got=$(sha256sum "${tmp}/unpx" | awk '{print $1}')
fi
[ "$got" = "$want" ] || fail "SHA-256 mismatch for ${name}: got $got, want $want"

mkdir -p "$BIN_DIR"
install -m 0755 "${tmp}/unpx" "${BIN_DIR}/unpx"
printf 'installed %s\n' "${BIN_DIR}/unpx"

# Ensure BIN_DIR is on PATH: profile entry for future shells plus a hint for
# the current one. Skipped when UNPX_BIN_DIR overrides the install dir: the
# override is a test/temporary seam, and writing a throwaway dir into the
# user's profile pollutes every future shell.
if [ -z "${UNPX_BIN_DIR:-}" ]; then
    case ":$PATH:" in
        *":$BIN_DIR:"*) on_path=1 ;;
        *) on_path=0 ;;
    esac
    if [ "$on_path" -eq 0 ]; then
        shell_name=$(basename "${SHELL:-sh}")
        case "$shell_name" in
            zsh)  profile="$HOME/.zprofile" ;;
            bash)
                if [ -f "$HOME/.bash_profile" ]; then profile="$HOME/.bash_profile"
                else profile="$HOME/.bashrc"; fi ;;
            *)    profile="$HOME/.profile" ;;
        esac
        line="export PATH=\"\$PATH:$BIN_DIR\""
        if [ ! -f "$profile" ] || ! grep -qF "$BIN_DIR" "$profile"; then
            printf '\n# unpx\n%s\n' "$line" >> "$profile"
            printf 'added %s to PATH in %s\n' "$BIN_DIR" "$profile"
        fi
        printf 'restart your shell or run: export PATH="$PATH:%s"\n' "$BIN_DIR"
    fi
fi
printf 'verify: gh attestation verify %s --repo %s\n' "${BIN_DIR}/unpx" "$REPO"
