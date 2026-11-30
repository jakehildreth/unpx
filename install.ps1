# install.ps1 — install unpx from GitHub Releases.
# Downloads the right binary for this OS/architecture, verifies its SHA-256
# against the release checksums.txt, and installs it to
# %LOCALAPPDATA%\Programs\unpx on Windows, ~/.local/bin elsewhere
# (or $env:UNPX_BIN_DIR).
# Verify provenance after install:
#   gh attestation verify <installed path> --repo jakehildreth/unpx
#Requires -Version 5.1
[CmdletBinding()]
param(
    # Test seams: override OS/arch detection, the tag lookup, and the install
    # dir so Pester can exercise the matrix without network or a specific host.
    [ValidateSet('windows', 'linux', 'darwin')]
    [string]$OS,
    [ValidateSet('amd64', 'arm64')]
    [string]$Arch,
    [string]$Tag,
    [string]$BinDirOverride
)

$ErrorActionPreference = 'Stop'

$Repo = 'jakehildreth/unpx'
# Default install dir is OS-aware: %LOCALAPPDATA% exists only on Windows;
# macOS/Linux get ~/.local/bin like install.sh. UNPX_BIN_DIR overrides both.
$BinDir = if ($BinDirOverride) { $BinDirOverride } elseif ($env:UNPX_BIN_DIR) { $env:UNPX_BIN_DIR } elseif ($env:LOCALAPPDATA) { Join-Path $env:LOCALAPPDATA 'Programs\unpx' } else { Join-Path $HOME '.local/bin' }

function Fail([string]$Message) {
    Write-Error "install: $Message"
    exit 1
}

# Native OS/arch: pwsh runs everywhere, so detect the OS at runtime rather
# than assuming Windows. $IsWindows/$IsMacOS/$IsLinux exist on PS 6+; 5.1 is
# Windows-only, so the default branch is Windows.
if (-not $OS) {
    $OS = if ($IsMacOS) { 'darwin' } elseif ($IsLinux) { 'linux' } else { 'windows' }
}
if (-not $Arch) {
    $Arch = if ($env:PROCESSOR_ARCHITECTURE -eq 'AMD64') { 'amd64' }
            elseif ($env:PROCESSOR_ARCHITECTURE -eq 'ARM64') { 'arm64' }
            elseif ([System.Runtime.InteropServices.RuntimeInformation]::OSArchitecture -eq 'Arm64') { 'arm64' }
            else { 'amd64' }
}
$Ext = if ($OS -eq 'windows') { '.exe' } else { '' }
$Name = "unpx-$OS-$Arch$Ext"
$Bin = "unpx$Ext"

# Latest tag: follow the /releases/latest redirect and take the final URL's
# last segment. BaseResponse.ResponseUri is null on PowerShell Core (known
# CoreFX quirk); RequestMessage.RequestUri holds the final URL on both 5.1
# and 7. (Do not use -MaximumRedirection 0 + Headers.Location: 5.1 throws on
# the 302, and 7 returns Location as a string array.)
if (-not $Tag) {
    $Response = Invoke-WebRequest -Uri "https://github.com/$Repo/releases/latest" -Method Head
    $Tag = ($Response.BaseResponse.RequestMessage.RequestUri.AbsoluteUri -split '/')[-1]
}
if (-not $Tag) { Fail 'could not resolve latest release tag' }
Write-Verbose "installing unpx $Tag ($OS/$Arch)"

$Base = "https://github.com/$Repo/releases/download/$Tag"
$Tmp = Join-Path ([IO.Path]::GetTempPath()) ("unpx-install-" + [Guid]::NewGuid().ToString('N'))
New-Item -ItemType Directory -Path $Tmp | Out-Null
try {
    Invoke-WebRequest -Uri "$Base/$Name" -OutFile (Join-Path $Tmp $Bin)
    Invoke-WebRequest -Uri "$Base/checksums.txt" -OutFile (Join-Path $Tmp 'checksums.txt')

    # Verify SHA-256 with the built-in cmdlet.
    $Want = (Get-Content (Join-Path $Tmp 'checksums.txt') | Where-Object { $_ -match "\s$([regex]::Escape($Name))$" } | ForEach-Object { ($_ -split '\s+')[0] })
    if (-not $Want) { Fail "no checksum for $Name in checksums.txt" }
    $Got = (Get-FileHash (Join-Path $Tmp $Bin) -Algorithm SHA256).Hash.ToLowerInvariant()
    if ($Got -ne $Want.ToLowerInvariant()) { Fail "SHA-256 mismatch for ${Name}: got $Got, want $Want" }

    New-Item -ItemType Directory -Force -Path $BinDir | Out-Null
    $Dest = Join-Path $BinDir $Bin
    Copy-Item (Join-Path $Tmp $Bin) $Dest -Force
    if ($OS -ne 'windows') { chmod +x $Dest }
    Write-Host "installed $Dest"

    # Persist BinDir on the user PATH and update this session. Separator is
    # ';' on Windows, ':' elsewhere.
    $Sep = if ($OS -eq 'windows') { ';' } else { ':' }
    $UserPath = [Environment]::GetEnvironmentVariable('Path', 'User')
    if (-not ($UserPath -and ($UserPath -split [regex]::Escape($Sep)) -contains $BinDir)) {
        $NewUserPath = if ($UserPath) { "$UserPath$Sep$BinDir" } else { $BinDir }
        [Environment]::SetEnvironmentVariable('Path', $NewUserPath, 'User')
        Write-Host "added $BinDir to the user PATH (new terminals pick it up)"
    }
    if (-not (($env:Path -split [regex]::Escape($Sep)) -contains $BinDir)) {
        $env:Path = "$env:Path$Sep$BinDir"
    }
    Write-Host "verify: gh attestation verify $Dest --repo $Repo"
} finally {
    Remove-Item -Recurse -Force $Tmp -ErrorAction SilentlyContinue
}
