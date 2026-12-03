# Offline tests for install.ps1. Windows only; CI runs this under Windows
# PowerShell 5.1 and PowerShell 7.
#
# Builds fake releases (a tiny Go stub that answers --version and `setup`),
# serves them on 127.0.0.1 with scripts/fake-release-server.py laid out like
# GitHub Releases, and runs install.ps1 against them in child PowerShell
# processes: as a file, as `irm <url> | iex`, and as the script-block form
# that takes arguments. Installs go to a temp folder whose path contains a
# space. The user PATH is only touched (and then restored) when CI=true.
#
# Usage: scripts/test-install.ps1 [-Shell powershell|pwsh]
# Needs: go and python on PATH.
#
# Keep this file ASCII-only (Windows PowerShell 5.1 reads it as ANSI).

param([ValidateSet('powershell', 'pwsh')][string]$Shell = 'powershell')

$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'

$Root = Split-Path -Parent $PSScriptRoot
$Installer = Join-Path $Root 'install.ps1'
$ServerScript = Join-Path $Root 'scripts\fake-release-server.py'
$Work = Join-Path ([IO.Path]::GetTempPath()) ('slide-install-test-' + [guid]::NewGuid().ToString('N'))
$Rel = Join-Path $Work 'release'
$InstallDir = Join-Path $Work 'Program Files Test\slide-mcp-server'
$ExePath = Join-Path $InstallDir 'slide-mcp-server.exe'
$StubLog = Join-Path $Work 'stub.log'
$ShellExe = (Get-Command $Shell -CommandType Application | Select-Object -First 1).Source
$script:Pass = 0
$script:Fail = 0
$serverProc = $null
$sleeper = $null

New-Item -ItemType Directory -Path $Rel -Force | Out-Null

# ------------------------------------------------------------ fake release

$StubSource = @'
package main

import (
	"fmt"
	"os"
	"strings"
	"time"
)

var (
	version = "0.0.0"
	setup   = "1"
)

func main() {
	args := os.Args[1:]
	if len(args) == 0 {
		os.Exit(64)
	}
	switch args[0] {
	case "--version":
		fmt.Println("slide-mcp-server version " + version)
	case "sleep":
		time.Sleep(120 * time.Second)
	case "setup":
		if setup != "1" {
			// Like releases before v5.2.0: "setup" is a stray argument, so
			// the MCP server starts if a token is set and fails fast otherwise.
			if os.Getenv("SLIDE_API_KEY") != "" {
				fmt.Fprintln(os.Stderr, "Slide MCP Server v"+version+" starting (mode=safe)...")
				return
			}
			fmt.Fprintln(os.Stderr, "Error: Slide API token not provided.")
			os.Exit(1)
		}
		if len(args) > 1 && args[1] == "--help" {
			fmt.Println("Usage: slide-mcp-server setup [flags]")
			return
		}
		if f, err := os.OpenFile(os.Getenv("STUB_LOG"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644); err == nil {
			fmt.Fprintln(f, strings.TrimSpace("setup "+strings.Join(args[1:], " ")))
			if os.Getenv("SLIDE_API_KEY") != "" {
				fmt.Fprintln(f, "stub saw SLIDE_API_KEY")
			}
			f.Close()
		}
		if code := os.Getenv("STUB_SETUP_EXIT"); code != "" && code != "0" {
			os.Exit(3)
		}
	default:
		fmt.Fprintln(os.Stderr, "unexpected arguments:", args)
		os.Exit(64)
	}
}
'@

$StubDir = Join-Path $Work 'stub-src'
New-Item -ItemType Directory -Path $StubDir -Force | Out-Null
[IO.File]::WriteAllText((Join-Path $StubDir 'main.go'), $StubSource)
[IO.File]::WriteAllText((Join-Path $StubDir 'go.mod'), "module stub`n`ngo 1.21`n")
$env:GOTOOLCHAIN = 'local'
$env:GOWORK = 'off'
$env:GOFLAGS = ''
$env:CGO_ENABLED = '0'

function Build-Stub([string]$OutFile, [string]$Version, [string]$Setup) {
    Push-Location $StubDir
    try {
        & go build -o $OutFile -ldflags "-X main.version=$Version -X main.setup=$Setup" .
        if ($LASTEXITCODE -ne 0) { throw "go build of the stub failed ($LASTEXITCODE)" }
    } finally {
        Pop-Location
    }
}

# New-FakeRelease TAG VERSION SETUP [MODE]; MODE: ok | corrupt | no-entry | no-checksums
function New-FakeRelease([string]$Tag, [string]$Version, [string]$Setup, [string]$Mode = 'ok') {
    $dir = Join-Path $Rel "download\$Tag"
    $stage = Join-Path $Work "stage\$Tag"
    New-Item -ItemType Directory -Force -Path $dir, $stage | Out-Null
    $exe = Join-Path $stage 'slide-mcp-server-windows-amd64.exe'
    Build-Stub $exe $Version $Setup
    $assetName = "slide-mcp-server-$Tag-windows-x64.zip"
    $zip = Join-Path $dir $assetName
    Compress-Archive -LiteralPath $exe -DestinationPath $zip -Force
    $hash = (Get-FileHash -Algorithm SHA256 -LiteralPath $zip).Hash.ToLowerInvariant()
    $line = "$hash  $assetName"
    switch ($Mode) {
        'corrupt' { [IO.File]::AppendAllText($zip, 'tampered') }
        'no-entry' { $line = ('0' * 64) + "  slide-mcp-server-$Tag-linux-amd64.tar.gz" }
        'no-checksums' { $line = $null }
    }
    if ($line) { [IO.File]::WriteAllText((Join-Path $dir 'checksums.sha256'), "$line`n") }
}

function Find-Python {
    foreach ($name in @('python', 'python3', 'py')) {
        $cmd = Get-Command $name -CommandType Application -ErrorAction SilentlyContinue | Select-Object -First 1
        if (-not $cmd) { continue }
        $ErrorActionPreference = 'Continue'
        $v = & $cmd.Source --version 2>&1 | Out-String
        if ($LASTEXITCODE -eq 0 -and $v -match 'Python 3') { return $cmd.Source }
    }
    throw 'python 3 is required to serve the fake release'
}

# ---------------------------------------------------------------- harness

function Check([string]$Name, [bool]$Condition, $Result = $null) {
    if ($Condition) {
        $script:Pass++
        Write-Host "ok   - $Name"
    } else {
        $script:Fail++
        Write-Host "FAIL - $Name"
        if ($Result) {
            Write-Host "       | exit code: $($Result.Code)"
            foreach ($l in ($Result.Output -split "`r?`n")) { Write-Host "       | $l" }
        }
    }
}

function Get-InstalledVersion {
    if (-not (Test-Path -LiteralPath $ExePath)) { return $null }
    $out = (& $ExePath --version | Out-String).Trim()
    return @($out -split '\s+')[-1]
}

function Get-StubLog {
    if (Test-Path -LiteralPath $StubLog) { return (Get-Content -LiteralPath $StubLog -Raw) }
    return ''
}

function Get-InstallDirNames {
    return @(Get-ChildItem -LiteralPath $InstallDir -Force -ErrorAction SilentlyContinue | ForEach-Object { $_.Name })
}

$EnvNames = @('SLIDE_VERSION', 'SLIDE_INSTALL_DIR', 'SLIDE_NO_SETUP', 'SLIDE_SETUP_ARGS', 'SLIDE_UNINSTALL',
    'SLIDE_NO_MODIFY_PATH', 'SLIDE_API_KEY', 'SLIDE_RELEASE_BASE_URL', 'STUB_LOG', 'STUB_SETUP_EXIT', 'NO_COLOR')

# Invoke-Installer -Vars @{...} -Arguments @(...) -Mode File|Iex|ScriptBlock
function Invoke-Installer {
    param([hashtable]$Vars = @{}, [string[]]$Arguments = @(), [string]$Mode = 'File')
    $saved = @{}
    foreach ($n in $EnvNames) {
        $saved[$n] = [Environment]::GetEnvironmentVariable($n, 'Process')
        [Environment]::SetEnvironmentVariable($n, $null, 'Process')
    }
    $env:SLIDE_RELEASE_BASE_URL = $BaseUrl
    $env:SLIDE_INSTALL_DIR = $InstallDir
    $env:SLIDE_NO_MODIFY_PATH = '1'
    $env:STUB_LOG = $StubLog
    $env:NO_COLOR = '1'
    foreach ($k in $Vars.Keys) { [Environment]::SetEnvironmentVariable($k, $Vars[$k], 'Process') }
    Remove-Item -LiteralPath $StubLog -Force -ErrorAction SilentlyContinue
    $ErrorActionPreference = 'Continue'
    try {
        $common = @('-NoProfile', '-NonInteractive', '-ExecutionPolicy', 'Bypass')
        switch ($Mode) {
            'File' {
                $out = & $ShellExe @common -File $Installer @Arguments 2>&1 | Out-String
            }
            'Iex' {
                $cmd = "irm '$BaseUrl/install.ps1' | iex; 'SESSION-STILL-OPEN'"
                $enc = [Convert]::ToBase64String([Text.Encoding]::Unicode.GetBytes($cmd))
                $out = & $ShellExe @common -EncodedCommand $enc 2>&1 | Out-String
            }
            'ScriptBlock' {
                $cmd = "& ([scriptblock]::Create((irm '$BaseUrl/install.ps1'))) $($Arguments -join ' '); 'SESSION-STILL-OPEN'"
                $enc = [Convert]::ToBase64String([Text.Encoding]::Unicode.GetBytes($cmd))
                $out = & $ShellExe @common -EncodedCommand $enc 2>&1 | Out-String
            }
            default { throw "unknown mode $Mode" }
        }
        return [pscustomobject]@{ Code = $LASTEXITCODE; Output = $out }
    } finally {
        foreach ($n in $EnvNames) { [Environment]::SetEnvironmentVariable($n, $saved[$n], 'Process') }
    }
}

function Get-UserPathValue {
    $key = [Microsoft.Win32.Registry]::CurrentUser.OpenSubKey('Environment')
    try {
        if (-not $key -or -not (@($key.GetValueNames()) -contains 'Path')) { return $null }
        return [pscustomobject]@{
            Value = [string]$key.GetValue('Path', '', [Microsoft.Win32.RegistryValueOptions]::DoNotExpandEnvironmentNames)
            Kind  = $key.GetValueKind('Path')
        }
    } finally {
        if ($key) { $key.Close() }
    }
}

function Set-UserPathValue($Saved) {
    $key = [Microsoft.Win32.Registry]::CurrentUser.CreateSubKey('Environment')
    try {
        if ($null -eq $Saved) { $key.DeleteValue('Path', $false) }
        else { $key.SetValue('Path', $Saved.Value, $Saved.Kind) }
    } finally {
        $key.Close()
    }
}

function Test-UserPathHas([string]$Dir) {
    $p = Get-UserPathValue
    if (-not $p) { return 0 }
    return @($p.Value -split ';' | Where-Object { $_.TrimEnd('\') -ieq $Dir.TrimEnd('\') }).Count
}

# ------------------------------------------------------------------ cases

try {
    Write-Host "# building fake releases"
    New-FakeRelease 'v9.0.0' '9.0.0' '1'
    New-FakeRelease 'v9.1.0' '9.1.0' '1'
    New-FakeRelease 'v9.2.0' '9.2.0' '1' 'corrupt'
    New-FakeRelease 'v9.3.0' '9.3.0' '1' 'no-entry'
    New-FakeRelease 'v9.4.0' '9.4.0' '1' 'no-checksums'
    New-FakeRelease 'v8.0.0' '8.0.0' '0'
    [IO.File]::WriteAllText((Join-Path $Rel 'LATEST'), "v9.0.0`n")
    Copy-Item -LiteralPath $Installer -Destination (Join-Path $Rel 'install.ps1')

    $python = Find-Python
    $portFile = Join-Path $Work 'port'
    $serverProc = Start-Process -FilePath $python -PassThru -NoNewWindow `
        -ArgumentList @('-I', "`"$ServerScript`"", "`"$Rel`"", "`"$portFile`"")
    $deadline = (Get-Date).AddSeconds(20)
    while (-not (Test-Path -LiteralPath $portFile) -and (Get-Date) -lt $deadline) { Start-Sleep -Milliseconds 100 }
    if (-not (Test-Path -LiteralPath $portFile)) { throw 'fake release server did not start' }
    $BaseUrl = 'http://127.0.0.1:' + (Get-Content -LiteralPath $portFile -Raw).Trim()

    $s = "[$Shell $((& $ShellExe -NoProfile -Command '$PSVersionTable.PSVersion.ToString()' | Out-String).Trim())]"
    Write-Host "# install.ps1 under $s"

    Check "$s install.ps1 is ASCII-only" (-not ([IO.File]::ReadAllText($Installer) -match '[^\x09\x0A\x0D\x20-\x7E]'))

    $r = Invoke-Installer -Vars @{ SLIDE_NO_SETUP = '1' }
    Check "$s fresh install of latest (redirect) exits 0" ($r.Code -eq 0) $r
    Check "$s fresh install resolves latest to 9.0.0" ((Get-InstalledVersion) -eq '9.0.0') $r
    Check "$s checksum verification reported" ($r.Output -match 'sha256 checksum verified') $r
    Check "$s SLIDE_NO_SETUP prints the wizard command" ($r.Output.Contains("& `"$ExePath`" setup")) $r
    Check "$s SLIDE_NO_SETUP mentions the Claude Desktop .mcpb" ($r.Output.Contains("$BaseUrl/latest/download/slide-mcp-server.mcpb")) $r
    Check "$s SLIDE_NO_MODIFY_PATH is honoured" ($r.Output -match 'was not added to your PATH') $r
    Check "$s install dir holds only the program" (((Get-InstallDirNames) -join ',') -eq 'slide-mcp-server.exe') $r

    $r = Invoke-Installer -Vars @{ SLIDE_NO_SETUP = '1'; SLIDE_VERSION = '9.1.0' }
    Check "$s pinned upgrade (version without v) exits 0" ($r.Code -eq 0) $r
    Check "$s pinned upgrade installs 9.1.0" ((Get-InstalledVersion) -eq '9.1.0') $r
    Check "$s upgrade reports the old version" ($r.Output -match '9\.1\.0 \(was 9\.0\.0\)') $r
    Check "$s upgrade leaves no staged files" (((Get-InstallDirNames) -join ',') -eq 'slide-mcp-server.exe') $r

    # An MCP app holding slide-mcp-server.exe open must not block upgrades.
    $sleeper = Start-Process -FilePath $ExePath -ArgumentList 'sleep' -PassThru -WindowStyle Hidden
    Start-Sleep -Milliseconds 500
    $r = Invoke-Installer -Vars @{ SLIDE_NO_SETUP = '1'; SLIDE_VERSION = 'v9.0.0' }
    Check "$s upgrade while the old exe is running exits 0" ($r.Code -eq 0) $r
    Check "$s upgrade while running installs 9.0.0" ((Get-InstalledVersion) -eq '9.0.0') $r
    Check "$s the running old exe was moved aside, not overwritten" (@(Get-InstallDirNames | Where-Object { $_ -like 'slide-mcp-server.exe.old-*' }).Count -eq 1) $r
    Stop-Process -Id $sleeper.Id -Force -ErrorAction SilentlyContinue
    $sleeper.WaitForExit(10000) | Out-Null
    $sleeper = $null
    $r = Invoke-Installer -Vars @{ SLIDE_NO_SETUP = '1'; SLIDE_VERSION = 'v9.1.0' }
    Check "$s next run cleans up the renamed old exe" (((Get-InstallDirNames) -join ',') -eq 'slide-mcp-server.exe') $r

    $r = Invoke-Installer -Vars @{ SLIDE_NO_SETUP = '1'; SLIDE_VERSION = 'v9.2.0' }
    Check "$s checksum mismatch is refused" ($r.Code -ne 0) $r
    Check "$s checksum mismatch explains why" ($r.Output -match 'checksum mismatch') $r
    Check "$s checksum mismatch keeps the previous program" ((Get-InstalledVersion) -eq '9.1.0') $r
    Check "$s checksum mismatch leaves no staged files" (((Get-InstallDirNames) -join ',') -eq 'slide-mcp-server.exe') $r

    $r = Invoke-Installer -Vars @{ SLIDE_NO_SETUP = '1'; SLIDE_VERSION = 'v9.3.0' }
    Check "$s missing checksum entry is refused" ($r.Code -ne 0) $r
    Check "$s missing checksum entry explains why" ($r.Output -match 'no valid entry') $r

    $r = Invoke-Installer -Vars @{ SLIDE_NO_SETUP = '1'; SLIDE_VERSION = 'v9.4.0' }
    Check "$s missing checksums.sha256 is refused" ($r.Code -ne 0) $r
    Check "$s missing checksums.sha256 explains why" ($r.Output -match 'refusing to install an unverified program') $r

    $r = Invoke-Installer -Vars @{ SLIDE_NO_SETUP = '1'; SLIDE_VERSION = 'v1.2.3;calc' }
    Check "$s malformed SLIDE_VERSION is refused" ($r.Code -ne 0) $r
    Check "$s malformed SLIDE_VERSION explains why" ($r.Output -match 'is not a release version') $r

    $r = Invoke-Installer -Vars @{ SLIDE_VERSION = 'v8.0.0'; SLIDE_SETUP_ARGS = '--yes'; SLIDE_API_KEY = 'tk_SECRET_OLD_RELEASE' }
    Check "$s old release without setup exits 0" ($r.Code -eq 0) $r
    Check "$s old release installs 8.0.0" ((Get-InstalledVersion) -eq '8.0.0') $r
    Check "$s old release explains the missing wizard" ($r.Output -match 'has no built-in setup wizard') $r
    Check "$s old release prints Claude Code command with quoted path" ($r.Output.Contains("claude mcp add slide --env SLIDE_API_KEY=<your-token> -- `"$ExePath`"")) $r
    Check "$s old release prints JSON with escaped backslashes" ($r.Output.Contains('"command": "' + $ExePath.Replace('\', '\\') + '",')) $r
    Check "$s old release prints the pinned .mcpb URL" ($r.Output.Contains("$BaseUrl/download/v8.0.0/slide-mcp-server.mcpb")) $r
    Check "$s old release never prints the token" (-not $r.Output.Contains('tk_SECRET_OLD_RELEASE')) $r
    Check "$s old release never runs setup" ((Get-StubLog) -eq '') $r

    $r = Invoke-Installer -Vars @{ SLIDE_VERSION = 'v9.1.0'; SLIDE_API_KEY = 'tk_SECRET_WIZARD' } -Arguments @('--yes', '--tools', 'read-only')
    Check "$s file mode with setup args exits 0" ($r.Code -eq 0) $r
    Check "$s setup receives script arguments" ((Get-StubLog) -match 'setup --yes --tools read-only') $r
    Check "$s setup receives SLIDE_API_KEY" ((Get-StubLog) -match 'stub saw SLIDE_API_KEY') $r
    Check "$s wizard run never prints the token" (-not $r.Output.Contains('tk_SECRET_WIZARD')) $r

    $r = Invoke-Installer -Vars @{ SLIDE_VERSION = 'v9.1.0'; SLIDE_SETUP_ARGS = ' --yes  --hosts none ' }
    Check "$s SLIDE_SETUP_ARGS reaches setup" ((Get-StubLog) -match 'setup --yes --hosts none') $r

    $r = Invoke-Installer -Vars @{ SLIDE_VERSION = 'v9.1.0'; SLIDE_SETUP_ARGS = '--yes'; SLIDE_NO_SETUP = '1' }
    Check "$s SLIDE_NO_SETUP=1 wins over setup args" ((Get-StubLog) -eq '') $r

    $r = Invoke-Installer -Vars @{ SLIDE_VERSION = 'v9.1.0' }
    Check "$s no-args install exits 0" ($r.Code -eq 0) $r
    Check "$s no-args install runs setup or prints the next step" (((Get-StubLog) -match 'setup') -or ($r.Output -match 'No interactive console')) $r

    $r = Invoke-Installer -Vars @{ SLIDE_VERSION = 'v9.1.0'; SLIDE_SETUP_ARGS = '--yes'; STUB_SETUP_EXIT = '3' }
    Check "$s failed setup returns its exit code" ($r.Code -eq 3) $r
    Check "$s failed setup keeps the program" ((Get-InstalledVersion) -eq '9.1.0') $r

    Remove-Item -LiteralPath $InstallDir -Recurse -Force
    $r = Invoke-Installer -Mode Iex -Vars @{ SLIDE_NO_SETUP = '1' }
    Check "$s irm | iex installs latest" ((Get-InstalledVersion) -eq '9.0.0') $r
    Check "$s irm | iex leaves the session open" ($r.Output -match 'SESSION-STILL-OPEN') $r

    $r = Invoke-Installer -Mode Iex -Vars @{ SLIDE_NO_SETUP = '1'; SLIDE_VERSION = 'v9.2.0' }
    Check "$s irm | iex reports failures" ($r.Output -match 'error: checksum mismatch') $r
    Check "$s irm | iex failure does not close the session" ($r.Output -match 'SESSION-STILL-OPEN') $r

    $r = Invoke-Installer -Mode ScriptBlock -Vars @{ SLIDE_VERSION = 'v9.1.0' } -Arguments @('--yes', '--tools', 'read-only')
    Check "$s script-block form passes arguments to setup" ((Get-StubLog) -match 'setup --yes --tools read-only') $r
    Check "$s script-block form leaves the session open" ($r.Output -match 'SESSION-STILL-OPEN') $r

    $r = Invoke-Installer -Mode ScriptBlock -Arguments @('--uninstall', '--yes')
    Check "$s --uninstall runs setup --remove with the other args" ((Get-StubLog) -match 'setup --remove --yes') $r
    Check "$s --uninstall deletes the program" (-not (Test-Path -LiteralPath $ExePath)) $r
    Check "$s --uninstall removes the empty install dir" (-not (Test-Path -LiteralPath $InstallDir)) $r

    $r = Invoke-Installer -Vars @{ SLIDE_UNINSTALL = '1' }
    Check "$s uninstall when not installed exits 0" ($r.Code -eq 0) $r
    Check "$s uninstall when not installed says so" ($r.Output -match 'is not installed') $r

    $null = Invoke-Installer -Vars @{ SLIDE_NO_SETUP = '1'; SLIDE_VERSION = 'v8.0.0' }
    $r = Invoke-Installer -Vars @{ SLIDE_UNINSTALL = '1' }
    Check "$s old-release uninstall exits 0" ($r.Code -eq 0) $r
    Check "$s old-release uninstall prints manual removal steps" ($r.Output -match 'claude mcp remove slide') $r
    Check "$s old-release uninstall deletes the program" (-not (Test-Path -LiteralPath $ExePath)) $r

    if ($env:CI -eq 'true') {
        $savedPath = Get-UserPathValue
        try {
            $r = Invoke-Installer -Vars @{ SLIDE_NO_SETUP = '1'; SLIDE_NO_MODIFY_PATH = $null }
            Check "$s install adds the folder to the user PATH" ((Test-UserPathHas $InstallDir) -eq 1) $r
            Check "$s install reports the PATH change" ($r.Output -match 'added .* to your user PATH') $r
            if ($savedPath) {
                Check "$s user PATH keeps its registry type" ((Get-UserPathValue).Kind -eq $savedPath.Kind) $r
            }
            $r = Invoke-Installer -Vars @{ SLIDE_NO_SETUP = '1'; SLIDE_NO_MODIFY_PATH = $null }
            Check "$s re-install does not duplicate the PATH entry" ((Test-UserPathHas $InstallDir) -eq 1) $r
            $r = Invoke-Installer -Vars @{ SLIDE_UNINSTALL = '1'; SLIDE_NO_SETUP = '1'; SLIDE_NO_MODIFY_PATH = $null }
            Check "$s uninstall removes the PATH entry" ((Test-UserPathHas $InstallDir) -eq 0) $r
        } finally {
            Set-UserPathValue $savedPath
        }
    } else {
        Write-Host 'skip - user PATH cases run only when CI=true'
    }
} finally {
    if ($sleeper) { Stop-Process -Id $sleeper.Id -Force -ErrorAction SilentlyContinue }
    if ($serverProc) { Stop-Process -Id $serverProc.Id -Force -ErrorAction SilentlyContinue }
    Start-Sleep -Milliseconds 300
    Remove-Item -LiteralPath $Work -Recurse -Force -ErrorAction SilentlyContinue
}

Write-Host ''
Write-Host "install.ps1 tests: $($script:Pass) passed, $($script:Fail) failed"
if ($script:Fail -ne 0) { exit 1 }
exit 0
