# install.Tests.ps1 — Pester tests for install.ps1.
# Drives the real script with the -OS/-Arch/-Tag/-BinDirOverride seams against
# a local HTTP listener serving a fake release, so the OS/arch matrix runs
# without network or a Windows host. Covers the release-day bugs: string[]
# Location on PS7, missing -SkipHttpErrorCheck on 5.1, LOCALAPPDATA absent
# off-Windows.

BeforeAll {
    function Get-RealUserState {
        <#
        .SYNOPSIS
            Captures read-only fingerprints of real user state protected by the suite.
        .OUTPUTS
            PSCustomObject containing profile, default-installation, and user-PATH state.
        #>
        [CmdletBinding()]
        [OutputType([PSCustomObject])]
        param()

        $profiles = @(
            foreach ($profileName in '.zprofile', '.bash_profile', '.bashrc', '.profile') {
                $profilePath = Join-Path $HOME $profileName
                $profileExists = Test-Path -LiteralPath $profilePath -PathType Leaf
                [PSCustomObject]@{
                    Path = $profilePath
                    Exists = $profileExists
                    Hash = if ($profileExists) { (Get-FileHash -LiteralPath $profilePath -Algorithm SHA256).Hash } else { $null }
                }
            }
        )

        $defaultPath = if ($env:LOCALAPPDATA) { Join-Path $env:LOCALAPPDATA 'Programs\unpx' } else { Join-Path $HOME '.local/bin' }
        $defaultExists = Test-Path -LiteralPath $defaultPath
        $defaultEntries = @()
        if ($defaultExists) {
            $root = (Resolve-Path -LiteralPath $defaultPath).Path
            $defaultEntries = @(
                Get-ChildItem -LiteralPath $root -Recurse -Force |
                    Sort-Object FullName |
                    ForEach-Object {
                        $relativePath = $_.FullName.Substring($root.Length).TrimStart([IO.Path]::DirectorySeparatorChar, [IO.Path]::AltDirectorySeparatorChar)
                        [PSCustomObject]@{
                            Path = $relativePath
                            IsDirectory = $_.PSIsContainer
                            Hash = if (-not $_.PSIsContainer) { (Get-FileHash -LiteralPath $_.FullName -Algorithm SHA256).Hash } else { $null }
                        }
                    }
            )
        }

        [PSCustomObject]@{
            Profiles = $profiles
            DefaultInstall = [PSCustomObject]@{
                Path = $defaultPath
                Exists = $defaultExists
                Entries = $defaultEntries
            }
            UserPath = [Environment]::GetEnvironmentVariable('Path', 'User')
        }
    }

    function Assert-RealUserStateUnchanged {
        <#
        .SYNOPSIS
            Fails loudly when a real user-state fingerprint changes.
        .PARAMETER Before
            State captured before installer activity.
        .PARAMETER After
            State captured after installer activity.
        #>
        [CmdletBinding()]
        param(
            [Parameter(Mandatory)]
            [PSCustomObject]$Before,

            [Parameter(Mandatory)]
            [PSCustomObject]$After
        )

        $changes = @()
        for ($index = 0; $index -lt $Before.Profiles.Count; $index++) {
            $beforeProfile = $Before.Profiles[$index]
            $afterProfile = $After.Profiles[$index]
            if ($beforeProfile.Exists -ne $afterProfile.Exists -or $beforeProfile.Hash -ne $afterProfile.Hash) {
                $changes += "shell profile $($beforeProfile.Path)"
            }
        }
        $beforeInstall = $Before.DefaultInstall | ConvertTo-Json -Depth 6 -Compress
        $afterInstall = $After.DefaultInstall | ConvertTo-Json -Depth 6 -Compress
        if ($beforeInstall -ne $afterInstall) {
            $changes += "default installation $($Before.DefaultInstall.Path)"
        }
        if ($Before.UserPath -ne $After.UserPath) {
            $changes += 'real user PATH'
        }
        if ($changes.Count) {
            throw "Real user-state guard failed: $($changes -join ', ') changed during installer tests."
        }
    }

    $Script:RealUserStateBefore = Get-RealUserState
    $Script:Installer = Join-Path $PSScriptRoot 'install.ps1'

    # Fake release server: one fixed "binary" per asset plus checksums.txt.
    $Script:ServedContent = 'fake-unpx-binary'
    $sum = [System.BitConverter]::ToString(
        [System.Security.Cryptography.SHA256]::HashData(
            [System.Text.Encoding]::UTF8.GetBytes($Script:ServedContent))
    ).Replace('-', '').ToLowerInvariant()
    $Script:Assets = @(
        'unpx-windows-amd64.exe', 'unpx-windows-arm64.exe',
        'unpx-linux-amd64', 'unpx-linux-arm64',
        'unpx-darwin-amd64', 'unpx-darwin-arm64'
    )
    $Script:Checksums = ($Script:Assets | ForEach-Object { "$sum  $_" }) -join "`n"
    $mismatchSum = '0' * 64
    $Script:MismatchChecksums = ($Script:Assets | ForEach-Object { "$mismatchSum  $_" }) -join "`n"

    $Script:Listener = [System.Net.HttpListener]::new()
    $Script:Listener.Prefixes.Add('http://127.0.0.1:18923/')
    $Script:Listener.Start()
    $Script:ServerJob = Start-ThreadJob -ScriptBlock {
        param($listener, $content, $checksums, $mismatchChecksums)
        while ($listener.IsListening) {
            try { $ctx = $listener.GetContext() } catch { break }
            $path = $ctx.Request.Url.AbsolutePath
            $body = if ($path.EndsWith('checksums-mismatch.txt')) { $mismatchChecksums }
                    elseif ($path.EndsWith('checksums.txt')) { $checksums }
                    else { $content }
            $bytes = [System.Text.Encoding]::UTF8.GetBytes($body)
            $ctx.Response.ContentLength64 = $bytes.Length
            $ctx.Response.OutputStream.Write($bytes, 0, $bytes.Length)
            $ctx.Response.Close()
        }
    } -ArgumentList $Script:Listener, $Script:ServedContent, $Script:Checksums, $Script:MismatchChecksums

    # The script builds its download base as "https://github.com/$Repo/..." —
    # swap the scheme+host prefix so tests hit the local listener instead.
    $Script:LocalScript = Join-Path $TestDrive 'install-local.ps1'
    (Get-Content $Script:Installer -Raw) -replace 'https://github\.com/\$Repo/releases/download', 'http://127.0.0.1:18923' |
        Set-Content $Script:LocalScript

    $Script:PowerShellPath = (Get-Process -Id $PID).Path

    function Invoke-InstallerChild {
        <#
        .SYNOPSIS
            Runs the installer in a fresh process with disposable user directories.
        .DESCRIPTION
            Captures the child process output and exit code without changing the
            Pester process environment. UNPX_BIN_DIR is omitted unless explicitly
            supplied for an override test.
        .PARAMETER TargetOS
            Target operating system passed to the real installer entry point.
        .PARAMETER TargetArch
            Target architecture passed to the real installer entry point.
        .PARAMETER BinDirOverride
            Optional explicit installation directory argument.
        .PARAMETER BinDirEnvironment
            Optional UNPX_BIN_DIR value for environment-override coverage.
        .PARAMETER InstallerPath
            Installer entry point to invoke. Defaults to the local-release copy.
        .PARAMETER UserPathFile
            Optional file-backed Windows user PATH store.
        .PARAMETER ScratchDirectory
            Optional disposable directory to reuse for repeated installs in one test.
        .PARAMETER RemoveLocalAppData
            Removes LOCALAPPDATA to exercise the home-based default install directory.
        .PARAMETER ShellPath
            Optional known shell identity for deterministic profile persistence.
        .EXAMPLE
            Invoke-InstallerChild -TargetOS linux -TargetArch amd64 -BinDirOverride $bin
            Runs a Linux AMD64 installation into a disposable override directory.
        .OUTPUTS
            PSCustomObject containing process results and disposable paths.
        #>
        [CmdletBinding()]
        [OutputType([PSCustomObject])]
        param(
            [Parameter(Mandatory)]
            [ValidateSet('windows', 'linux', 'darwin')]
            [string]$TargetOS,

            [Parameter(Mandatory)]
            [ValidateSet('amd64', 'arm64')]
            [string]$TargetArch,

            [Parameter()]
            [string]$BinDirOverride,

            [Parameter()]
            [string]$BinDirEnvironment,

            [Parameter()]
            [string]$InstallerPath = $Script:LocalScript,

            [Parameter()]
            [string]$UserPathFile,

            [Parameter()]
            [string]$ScratchDirectory,

            [Parameter()]
            [switch]$RemoveLocalAppData,

            [Parameter()]
            [string]$ShellPath
        )

        $scratch = if ($ScratchDirectory) { $ScratchDirectory } else { Join-Path $TestDrive ("child-" + [Guid]::NewGuid().ToString('N')) }
        $homeDirectory = Join-Path $scratch 'home'
        $userProfile = $homeDirectory
        $localAppData = Join-Path $scratch 'local-app-data'
        New-Item -ItemType Directory -Force -Path $homeDirectory, $userProfile, $localAppData | Out-Null

        $startInfo = [System.Diagnostics.ProcessStartInfo]::new()
        $startInfo.FileName = $Script:PowerShellPath
        $startInfo.UseShellExecute = $false
        $startInfo.RedirectStandardOutput = $true
        $startInfo.RedirectStandardError = $true
        $startInfo.CreateNoWindow = $true
        $startInfo.EnvironmentVariables['HOME'] = $homeDirectory
        $startInfo.EnvironmentVariables['USERPROFILE'] = $userProfile
        $startInfo.EnvironmentVariables['LOCALAPPDATA'] = $localAppData
        if ($RemoveLocalAppData.IsPresent) {
            $startInfo.EnvironmentVariables.Remove('LOCALAPPDATA')
        }
        if ($ShellPath) {
            $startInfo.EnvironmentVariables['SHELL'] = $ShellPath
        }
        $startInfo.EnvironmentVariables.Remove('UNPX_BIN_DIR')
        $startInfo.EnvironmentVariables.Remove('UNPX_TEST_USER_PATH_FILE')
        if ($BinDirEnvironment) {
            $startInfo.EnvironmentVariables['UNPX_BIN_DIR'] = $BinDirEnvironment
        }
        if ($UserPathFile) {
            $startInfo.EnvironmentVariables['UNPX_TEST_USER_PATH_FILE'] = $UserPathFile
        }

        $arguments = @(
            '-NoLogo', '-NoProfile', '-NonInteractive',
            '-File', $InstallerPath,
            '-TargetOS', $TargetOS,
            '-TargetArch', $TargetArch,
            '-Tag', '2099.1.10100'
        )
        if ($BinDirOverride) {
            $arguments += @('-BinDirOverride', $BinDirOverride)
        }
        if ($startInfo.PSObject.Properties.Name -contains 'ArgumentList') {
            foreach ($argument in $arguments) {
                $startInfo.ArgumentList.Add($argument)
            }
        } else {
            $startInfo.Arguments = ($arguments | ForEach-Object { '"' + $_.Replace('"', '\"') + '"' }) -join ' '
        }

        $process = [System.Diagnostics.Process]::new()
        $process.StartInfo = $startInfo
        [void]$process.Start()
        $stdOut = $process.StandardOutput.ReadToEnd()
        $stdErr = $process.StandardError.ReadToEnd()
        $process.WaitForExit()
        $exitCode = $process.ExitCode
        $process.Dispose()

        [PSCustomObject]@{
            ExitCode = $exitCode
            StdOut = $stdOut
            StdErr = $stdErr
            Scratch = $scratch
            Home = $homeDirectory
            UserProfile = $userProfile
            LocalAppData = $localAppData
        }
    }
}

AfterAll {
    if ($Script:Listener) { $Script:Listener.Stop(); $Script:Listener.Dispose() }
    if ($Script:RealUserStateBefore) {
        Assert-RealUserStateUnchanged -Before $Script:RealUserStateBefore -After (Get-RealUserState)
    }
}

Describe 'install.ps1' {
    Context 'asset name matrix' {
        BeforeEach {
            $script:bin = Join-Path $TestDrive ("bin-" + [Guid]::NewGuid().ToString('N'))
        }
        It 'windows/amd64 installs unpx.exe' {
            $result = Invoke-InstallerChild -TargetOS windows -TargetArch amd64 -BinDirOverride $script:bin
            $result.ExitCode | Should -Be 0 -Because "stdout:`n$($result.StdOut)`nstderr:`n$($result.StdErr)"
            Test-Path (Join-Path $script:bin 'unpx.exe') | Should -BeTrue
        }
        It 'windows/arm64 installs unpx.exe' {
            $result = Invoke-InstallerChild -TargetOS windows -TargetArch arm64 -BinDirOverride $script:bin
            $result.ExitCode | Should -Be 0 -Because "stdout:`n$($result.StdOut)`nstderr:`n$($result.StdErr)"
            Test-Path (Join-Path $script:bin 'unpx.exe') | Should -BeTrue
        }
        It 'linux/amd64 installs unpx (no .exe)' {
            $result = Invoke-InstallerChild -TargetOS linux -TargetArch amd64 -BinDirOverride $script:bin
            $result.ExitCode | Should -Be 0 -Because "stdout:`n$($result.StdOut)`nstderr:`n$($result.StdErr)"
            Test-Path (Join-Path $script:bin 'unpx') | Should -BeTrue
        }
        It 'linux/arm64 installs unpx (no .exe)' {
            $result = Invoke-InstallerChild -TargetOS linux -TargetArch arm64 -BinDirOverride $script:bin
            $result.ExitCode | Should -Be 0 -Because "stdout:`n$($result.StdOut)`nstderr:`n$($result.StdErr)"
            Test-Path (Join-Path $script:bin 'unpx') | Should -BeTrue
        }
        It 'darwin/amd64 installs unpx (no .exe)' {
            $result = Invoke-InstallerChild -TargetOS darwin -TargetArch amd64 -BinDirOverride $script:bin
            $result.ExitCode | Should -Be 0 -Because "stdout:`n$($result.StdOut)`nstderr:`n$($result.StdErr)"
            Test-Path (Join-Path $script:bin 'unpx') | Should -BeTrue
        }
        It 'darwin/arm64 installs unpx (no .exe)' {
            $result = Invoke-InstallerChild -TargetOS darwin -TargetArch arm64 -BinDirOverride $script:bin
            $result.ExitCode | Should -Be 0 -Because "stdout:`n$($result.StdOut)`nstderr:`n$($result.StdErr)"
            Test-Path (Join-Path $script:bin 'unpx') | Should -BeTrue
        }
    }

    Context 'install dir defaults' {
        It 'uses disposable LOCALAPPDATA and the file-backed user PATH on Windows' {
            $realUserState = Get-RealUserState
            $userPathFile = Join-Path $TestDrive 'default-user-path.txt'
            $result = Invoke-InstallerChild -TargetOS windows -TargetArch amd64 -UserPathFile $userPathFile

            $result.ExitCode | Should -Be 0 -Because "stdout:`n$($result.StdOut)`nstderr:`n$($result.StdErr)"
            $defaultBin = Join-Path $result.LocalAppData 'Programs\unpx'
            Test-Path (Join-Path $defaultBin 'unpx.exe') | Should -BeTrue
            [IO.File]::ReadAllText($userPathFile) | Should -Be $defaultBin
            Assert-RealUserStateUnchanged -Before $realUserState -After (Get-RealUserState)
        }
        It 'installs under a disposable home and persists a deterministic shell profile' {
            $result = Invoke-InstallerChild -TargetOS linux -TargetArch amd64 -RemoveLocalAppData -ShellPath '/bin/sh'

            $result.ExitCode | Should -Be 0 -Because "stdout:`n$($result.StdOut)`nstderr:`n$($result.StdErr)"
            $defaultBin = Join-Path $result.Home '.local/bin'
            Test-Path (Join-Path $defaultBin 'unpx') | Should -BeTrue
            $profilePath = Join-Path $result.Home '.profile'
            $profileContent = Get-Content $profilePath -Raw
            $expectedLine = 'export PATH="$PATH:' + $defaultBin + '"'
            $profileContent | Should -Match ([regex]::Escape('# unpx'))
            $profileContent | Should -Match ([regex]::Escape($expectedLine))
        }
        It 'UNPX_BIN_DIR overrides the default' {
            $custom = Join-Path $TestDrive 'custom'
            $result = Invoke-InstallerChild -TargetOS linux -TargetArch amd64 -BinDirEnvironment $custom
            $result.ExitCode | Should -Be 0 -Because "stdout:`n$($result.StdOut)`nstderr:`n$($result.StdErr)"
            Test-Path (Join-Path $custom 'unpx') | Should -BeTrue
        }
        It 'BinDirOverride wins over everything' {
            $custom = Join-Path $TestDrive 'override'
            $competing = Join-Path $TestDrive 'competing'
            $result = Invoke-InstallerChild -TargetOS linux -TargetArch amd64 -BinDirOverride $custom -BinDirEnvironment $competing
            $result.ExitCode | Should -Be 0 -Because "stdout:`n$($result.StdOut)`nstderr:`n$($result.StdErr)"
            Test-Path (Join-Path $custom 'unpx') | Should -BeTrue
            Test-Path (Join-Path $competing 'unpx') | Should -BeFalse
        }
    }

    Context 'checksum verification' {
        It 'fails closed on SHA-256 mismatch' {
            $realUserState = Get-RealUserState
            # Request a well-formed checksum manifest whose digest for the
            # downloaded asset is deliberately incorrect.
            $mismatchScript = Join-Path $TestDrive 'install-mismatch.ps1'
            (Get-Content $Script:LocalScript -Raw) -replace 'checksums\.txt', 'checksums-mismatch.txt' |
                Set-Content $mismatchScript
            $bin = Join-Path $TestDrive 'bin-mismatch'
            $installerArgs = @{
                TargetOS = 'linux'
                TargetArch = 'amd64'
                BinDirOverride = $bin
                InstallerPath = $mismatchScript
            }
            $result = Invoke-InstallerChild @installerArgs
            $result.ExitCode | Should -Not -Be 0 -Because "stdout:`n$($result.StdOut)`nstderr:`n$($result.StdErr)"
            $result.StdErr | Should -Match 'SHA-256 mismatch'
            Test-Path (Join-Path $bin 'unpx') | Should -BeFalse
            Assert-RealUserStateUnchanged -Before $realUserState -After (Get-RealUserState)
        }
    }

    Context 'file-backed Windows user PATH' {
        It 'installs the default binary and appends to an existing PATH store' {
            $userPathFile = Join-Path $TestDrive 'user-path.txt'
            $existingPath = 'C:\existing\bin;D:\tools'
            [IO.File]::WriteAllText($userPathFile, $existingPath)

            $result = Invoke-InstallerChild -TargetOS windows -TargetArch amd64 -UserPathFile $userPathFile

            $result.ExitCode | Should -Be 0 -Because "stdout:`n$($result.StdOut)`nstderr:`n$($result.StdErr)"
            $defaultBin = Join-Path $result.LocalAppData 'Programs\unpx'
            Test-Path (Join-Path $defaultBin 'unpx.exe') | Should -BeTrue
            [IO.File]::ReadAllText($userPathFile) | Should -Be "$existingPath;$defaultBin"
        }

        It 'does not duplicate the default directory on repeated installs' {
            $userPathFile = Join-Path $TestDrive 'repeat-user-path.txt'
            $first = Invoke-InstallerChild -TargetOS windows -TargetArch amd64 -UserPathFile $userPathFile
            $first.ExitCode | Should -Be 0 -Because "stdout:`n$($first.StdOut)`nstderr:`n$($first.StdErr)"

            $second = Invoke-InstallerChild -TargetOS windows -TargetArch amd64 -UserPathFile $userPathFile -ScratchDirectory $first.Scratch

            $second.ExitCode | Should -Be 0 -Because "stdout:`n$($second.StdOut)`nstderr:`n$($second.StdErr)"
            $defaultBin = Join-Path $first.LocalAppData 'Programs\unpx'
            [IO.File]::ReadAllText($userPathFile) | Should -Be $defaultBin
        }

        It 'does not persist <Name> to either PATH store or a shell profile' -ForEach @(
            @{ Name = 'BinDirOverride'; UseEnvironment = $false }
            @{ Name = 'UNPX_BIN_DIR'; UseEnvironment = $true }
        ) {
            $userPathFile = Join-Path $TestDrive "override-$Name.txt"
            $existingPath = 'C:\existing\bin'
            [IO.File]::WriteAllText($userPathFile, $existingPath)
            $realUserPath = [Environment]::GetEnvironmentVariable('Path', 'User')
            $bin = Join-Path $TestDrive "override-$Name"
            $installerArgs = @{
                TargetOS = 'windows'
                TargetArch = 'amd64'
                UserPathFile = $userPathFile
            }
            if ($UseEnvironment) { $installerArgs.BinDirEnvironment = $bin } else { $installerArgs.BinDirOverride = $bin }

            $result = Invoke-InstallerChild @installerArgs

            $result.ExitCode | Should -Be 0 -Because "stdout:`n$($result.StdOut)`nstderr:`n$($result.StdErr)"
            Test-Path (Join-Path $bin 'unpx.exe') | Should -BeTrue
            [IO.File]::ReadAllText($userPathFile) | Should -Be $existingPath
            [Environment]::GetEnvironmentVariable('Path', 'User') | Should -Be $realUserPath
            foreach ($profileName in '.zprofile', '.bash_profile', '.bashrc', '.profile') {
                Test-Path (Join-Path $result.Home $profileName) | Should -BeFalse
            }
        }

        It 'ignores the PATH store outside the Windows persistence branch' {
            $userPathFile = Join-Path $TestDrive 'non-windows-user-path.txt'
            $existingPath = 'C:\existing\bin'
            [IO.File]::WriteAllText($userPathFile, $existingPath)

            $result = Invoke-InstallerChild -TargetOS linux -TargetArch amd64 -UserPathFile $userPathFile

            $result.ExitCode | Should -Be 0 -Because "stdout:`n$($result.StdOut)`nstderr:`n$($result.StdErr)"
            [IO.File]::ReadAllText($userPathFile) | Should -Be $existingPath
        }
    }

    Context 'child process isolation' {
        It 'does not leak an environment change into a later child or the Pester process' {
            $variableName = 'UNPX_TEST_CHILD_' + [Guid]::NewGuid().ToString('N')
            $first = Start-Job -ScriptBlock {
                param($name)
                [Environment]::SetEnvironmentVariable($name, 'changed', 'Process')
            } -ArgumentList $variableName
            $second = Start-Job -ScriptBlock {
                param($name)
                [Environment]::GetEnvironmentVariable($name, 'Process')
            } -ArgumentList $variableName
            try {
                $first | Wait-Job | Receive-Job -ErrorAction Stop
                $secondOutput = $second | Wait-Job | Receive-Job -ErrorAction Stop

                $first.State | Should -Be 'Completed'
                $second.State | Should -Be 'Completed'
                $secondOutput | Should -BeNullOrEmpty
                [Environment]::GetEnvironmentVariable($variableName, 'Process') | Should -BeNullOrEmpty
            } finally {
                Remove-Job -Job $first, $second -Force
            }
        }
    }

    Context 'PATH persistence' {
        It 'does not persist <Name> to a PATH store or disposable shell profile' -ForEach @(
            @{ Name = 'BinDirOverride'; UseEnvironment = $false }
            @{ Name = 'UNPX_BIN_DIR'; UseEnvironment = $true }
        ) {
            $userPathFile = Join-Path $TestDrive "linux-override-$Name.txt"
            $existingPath = 'C:\existing\bin'
            [IO.File]::WriteAllText($userPathFile, $existingPath)
            $realUserPath = [Environment]::GetEnvironmentVariable('Path', 'User')
            $bin = Join-Path $TestDrive "linux-override-$Name"
            $installerArgs = @{
                TargetOS = 'linux'
                TargetArch = 'amd64'
                UserPathFile = $userPathFile
                ShellPath = '/bin/sh'
            }
            if ($UseEnvironment) { $installerArgs.BinDirEnvironment = $bin } else { $installerArgs.BinDirOverride = $bin }

            $result = Invoke-InstallerChild @installerArgs

            $result.ExitCode | Should -Be 0 -Because "stdout:`n$($result.StdOut)`nstderr:`n$($result.StdErr)"
            [IO.File]::ReadAllText($userPathFile) | Should -Be $existingPath
            [Environment]::GetEnvironmentVariable('Path', 'User') | Should -Be $realUserPath
            foreach ($profileName in '.zprofile', '.bash_profile', '.bashrc', '.profile') {
                Test-Path (Join-Path $result.Home $profileName) | Should -BeFalse
            }
        }
    }
}
