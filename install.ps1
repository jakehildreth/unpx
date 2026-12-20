#Requires -Version 5.1
<#
.SYNOPSIS
    Installs unpx from GitHub Releases.

.DESCRIPTION
    Downloads the correct unpx binary for the current OS and architecture,
    verifies its SHA-256 against the release checksums.txt with built-in
    tools, installs it, and adds the install directory to the user PATH.

    Install directory: %LOCALAPPDATA%\Programs\unpx on Windows, ~/.local/bin
    on macOS/Linux. Override with -BinDirOverride or $env:UNPX_BIN_DIR.

    Verify provenance after install:
      gh attestation verify <installed path> --repo jakehildreth/unpx

.PARAMETER TargetOS
    Test seam: override OS detection (renamed off $OS: that is an automatic variable and cannot be bound via iex). One of windows, linux, darwin.

.PARAMETER TargetArch
    Test seam: override architecture detection. One of amd64, arm64.

.PARAMETER Tag
    Test seam: skip the latest-release lookup and install this tag.

.PARAMETER BinDirOverride
    Test seam: install to this directory instead of the default.

.EXAMPLE
    irm https://github.com/jakehildreth/unpx/releases/latest/download/install.ps1 | iex

.EXAMPLE
    .\install.ps1 -Verbose
    Installs with verbose output.
#>
[CmdletBinding()]
param(
    # No ValidateSet here: iex of a piped script validates the empty default
    # against the set and fails binding ("variable ... would no longer be
    # valid"). Values are checked manually below.
    [Parameter()]
    [string]$TargetOS,

    [Parameter()]
    [string]$TargetArch,

    [Parameter()]
    [string]$Tag,

    [Parameter()]
    [string]$BinDirOverride
)

$ErrorActionPreference = 'Stop'

$Repo = 'jakehildreth/unpx'

# Default install dir is OS-aware: %LOCALAPPDATA% exists only on Windows;
# macOS/Linux get ~/.local/bin like install.sh. UNPX_BIN_DIR overrides both.
$BinDir = if ($BinDirOverride) { $BinDirOverride }
          elseif ($env:UNPX_BIN_DIR) { $env:UNPX_BIN_DIR }
          elseif ($env:LOCALAPPDATA) { Join-Path $env:LOCALAPPDATA 'Programs\unpx' }
          else { Join-Path $HOME '.local/bin' }

function Stop-Install {
    # Terminating error with a proper ErrorRecord (category + target).
    [CmdletBinding()]
    param(
        [Parameter(Mandatory)]
        [string]$Message,

        [Parameter()]
        [string]$Target
    )
    $errorRecord = [System.Management.Automation.ErrorRecord]::new(
        [System.Exception]::new($Message),
        'InstallFailed',
        [System.Management.Automation.ErrorCategory]::NotSpecified,
        $Target
    )
    $PSCmdlet.ThrowTerminatingError($errorRecord)
}

# Native OS/arch: pwsh runs everywhere, so detect the OS at runtime rather
# than assuming Windows. $IsWindows/$IsMacOS/$IsLinux exist on PS 6+; 5.1 is
# Windows-only, so the default branch is Windows.
if (-not $TargetOS) {
    $TargetOS = if ($IsMacOS) { 'darwin' } elseif ($IsLinux) { 'linux' } else { 'windows' }
}
if (-not $TargetArch) {
    $TargetArch = if ($env:PROCESSOR_ARCHITECTURE -eq 'AMD64') { 'amd64' }
            elseif ($env:PROCESSOR_ARCHITECTURE -eq 'ARM64') { 'arm64' }
            elseif ([System.Runtime.InteropServices.RuntimeInformation]::OSArchitecture -eq 'Arm64') { 'arm64' }
            else { 'amd64' }
}

if ($TargetOS -notin 'windows', 'linux', 'darwin') { Stop-Install "invalid TargetOS '$TargetOS'" -Target $TargetOS }
if ($TargetArch -notin 'amd64', 'arm64') { Stop-Install "invalid TargetArch '$TargetArch'" -Target $TargetArch }
$Ext = if ($TargetOS -eq 'windows') { '.exe' } else { '' }
$Name = "unpx-$TargetOS-$TargetArch$Ext"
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
if (-not $Tag) { Stop-Install 'could not resolve latest release tag' -Target $Repo }
Write-Verbose "installing unpx $Tag ($TargetOS/$TargetArch)"

$Base = "https://github.com/$Repo/releases/download/$Tag"
$Tmp = Join-Path ([IO.Path]::GetTempPath()) ("unpx-install-" + [Guid]::NewGuid().ToString('N'))
New-Item -ItemType Directory -Path $Tmp | Out-Null
try {
    # ShouldProcess intentionally omitted: $PSCmdlet does not exist when the
    # script runs via irm | iex, which is the primary install path.
    Invoke-WebRequest -Uri "$Base/$Name" -OutFile (Join-Path $Tmp $Bin)
    Invoke-WebRequest -Uri "$Base/checksums.txt" -OutFile (Join-Path $Tmp 'checksums.txt')

    # Verify SHA-256 with the built-in cmdlet.
    $Want = (Get-Content (Join-Path $Tmp 'checksums.txt') | Where-Object { $_ -match "\s$([regex]::Escape($Name))$" } | ForEach-Object { ($_ -split '\s+')[0] })
    if (-not $Want) { Stop-Install "no checksum for $Name in checksums.txt" -Target $Name }
    $Got = (Get-FileHash (Join-Path $Tmp $Bin) -Algorithm SHA256).Hash.ToLowerInvariant()
    if ($Got -ne $Want.ToLowerInvariant()) { Stop-Install "SHA-256 mismatch for ${Name}: got $Got, want $Want" -Target $Name }

    New-Item -ItemType Directory -Force -Path $BinDir | Out-Null
    $Dest = Join-Path $BinDir $Bin
    Copy-Item (Join-Path $Tmp $Bin) $Dest -Force
    if ($TargetOS -ne 'windows') { chmod +x $Dest }
    Write-Host "installed $Dest"

    # Persist BinDir on the user PATH and update this session. Skipped when
    # -BinDirOverride or UNPX_BIN_DIR overrides the install dir: overrides
    # are test/temporary seams, and persisting a throwaway dir pollutes the
    # user PATH.
    if (-not $BinDirOverride -and -not $env:UNPX_BIN_DIR) {
        if ($TargetOS -eq 'windows') {
            # Tests redirect persistent user-PATH I/O to a file so child
            # processes never mutate the developer's Windows environment.
            $UserPath = if ($env:UNPX_TEST_USER_PATH_FILE) {
                if (Test-Path $env:UNPX_TEST_USER_PATH_FILE) { [IO.File]::ReadAllText($env:UNPX_TEST_USER_PATH_FILE) }
            } else {
                [Environment]::GetEnvironmentVariable('Path', 'User')
            }
            if (-not ($UserPath -and ($UserPath -split [regex]::Escape(';')) -contains $BinDir)) {
                $NewUserPath = if ($UserPath) { "$UserPath;$BinDir" } else { $BinDir }
                if ($env:UNPX_TEST_USER_PATH_FILE) {
                    [IO.File]::WriteAllText($env:UNPX_TEST_USER_PATH_FILE, $NewUserPath)
                } else {
                    [Environment]::SetEnvironmentVariable('Path', $NewUserPath, 'User')
                }
                Write-Host "added $BinDir to the user PATH (new terminals pick it up)"
            }
        } else {
            # [Environment]::SetEnvironmentVariable('User') is a no-op off
            # Windows (.NET behavior), so persist via the shell profile like
            # install.sh does.
            $ShellName = [IO.Path]::GetFileName((Get-Item "/proc/$$/cmdline" -ErrorAction SilentlyContinue).Name)
            if (-not $ShellName) { $ShellName = [IO.Path]::GetFileName($env:SHELL) }
            $ProfilePath = switch ($ShellName) {
                'zsh'  { Join-Path $HOME '.zprofile' }
                'bash' { if (Test-Path (Join-Path $HOME '.bash_profile')) { Join-Path $HOME '.bash_profile' } else { Join-Path $HOME '.bashrc' } }
                default { Join-Path $HOME '.profile' }
            }
            $Line = "export PATH=""`$PATH:$BinDir"""
            if (-not (Test-Path $ProfilePath) -or -not (Select-String -Path $ProfilePath -SimpleMatch $BinDir -Quiet)) {
                Add-Content -Path $ProfilePath -Value "`n# unpx`n$Line"
                Write-Host "added $BinDir to PATH in $ProfilePath"
            }
        }
        if (-not (($env:Path -split [regex]::Escape([IO.Path]::PathSeparator)) -contains $BinDir)) {
            $env:Path = "$env:Path$([IO.Path]::PathSeparator)$BinDir"
        }
    }
    Write-Host "verify: gh attestation verify $Dest --repo $Repo"
} finally {
    Remove-Item -Recurse -Force $Tmp -ErrorAction SilentlyContinue
}
