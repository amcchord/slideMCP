# Slide MCP server installer for Windows (Windows PowerShell 5.1 and PowerShell 7+).
#
#   irm https://raw.githubusercontent.com/amcchord/slideMCP/main/install.ps1 | iex
#
# Downloads slide-mcp-server for Windows x64 from GitHub Releases, verifies it
# against the release's checksums.sha256, installs it as
# %LOCALAPPDATA%\Programs\slide-mcp-server\slide-mcp-server.exe (no admin
# rights), adds that folder to your user PATH, then starts the built-in
# `slide-mcp-server setup` wizard, which asks for your Slide API token and
# registers the server with the MCP apps it finds (Claude Code, Codex, Cursor,
# VS Code, Windsurf). Re-run the same command to upgrade.
#
# Claude Desktop users: install the drag-and-drop bundle instead:
#   https://github.com/amcchord/slideMCP/releases/latest/download/slide-mcp-server.mcpb
#
# Windows on ARM: there is no native ARM64 build yet. The x64 build is
# installed; Windows 11 on ARM runs it under x64 emulation.
#
# `irm | iex` cannot pass arguments. To hand arguments to setup, either set
# $env:SLIDE_SETUP_ARGS first or use the script-block form:
#   & ([scriptblock]::Create((irm https://raw.githubusercontent.com/amcchord/slideMCP/main/install.ps1))) --tools read-only
#
# Uninstall (runs `slide-mcp-server setup --remove`, deletes the program and
# takes its folder off your user PATH):
#   & ([scriptblock]::Create((irm https://raw.githubusercontent.com/amcchord/slideMCP/main/install.ps1))) --uninstall
#
# Environment:
#   SLIDE_VERSION=v5.2.0     install this release instead of the latest one
#   SLIDE_INSTALL_DIR=DIR    install directory
#                            (default: %LOCALAPPDATA%\Programs\slide-mcp-server)
#   SLIDE_NO_SETUP=1         install the program only; skip the setup wizard
#   SLIDE_SETUP_ARGS=...     space-separated arguments for setup
#   SLIDE_UNINSTALL=1        same as --uninstall
#   SLIDE_NO_MODIFY_PATH=1   leave the user PATH alone
#   SLIDE_API_KEY=tk_...     handed to the setup wizard; never printed
#   SLIDE_RELEASE_BASE_URL   release mirror; default
#                            https://github.com/amcchord/slideMCP/releases
#   NO_COLOR=1               plain output
#
# No admin rights, no telemetry. Besides the program itself, the only change
# is the user PATH entry (skip it with SLIDE_NO_MODIFY_PATH=1).
#
# Keep this file ASCII-only: Windows PowerShell 5.1 reads BOM-less scripts as
# ANSI. Everything runs inside one script block, so `irm | iex` leaves no
# functions or variables behind in your session and never closes the window.

& {
    param([bool]$RunAsFile, [object[]]$UserArgs)

    $ErrorActionPreference = 'Stop'
    # Windows PowerShell's progress bar makes Invoke-WebRequest many times slower.
    $ProgressPreference = 'SilentlyContinue'
    $PSNativeCommandUseErrorActionPreference = $false

    $BinName = 'slide-mcp-server'
    $ExeName = 'slide-mcp-server.exe'
    $DefaultReleaseBaseUrl = 'https://github.com/amcchord/slideMCP/releases'
    $ShOneLiner = 'curl -fsSL https://raw.githubusercontent.com/amcchord/slideMCP/main/install.sh | sh'
    $TokenHelp = 'https://console.slide.tech -> My Settings -> API Tokens'
    $UseColor = -not $env:NO_COLOR
    $State = @{ ExitCode = 0; Tag = $null; Pinned = $false; BaseUrl = $null }

    # ------------------------------------------------------------- output

    function Write-Step([string]$Text) {
        if ($UseColor) { Write-Host '==> ' -ForegroundColor Cyan -NoNewline; Write-Host $Text }
        else { Write-Host "==> $Text" }
    }
    function Write-Ok([string]$Text) {
        if ($UseColor) { Write-Host ' ok ' -ForegroundColor Green -NoNewline; Write-Host $Text }
        else { Write-Host " ok $Text" }
    }
    function Write-Warn([string]$Text) {
        if ($UseColor) { Write-Host 'warning: ' -ForegroundColor Yellow -NoNewline; Write-Host $Text }
        else { Write-Host "warning: $Text" }
    }
    function Write-Fail([string]$Text) {
        if ($UseColor) { Write-Host 'error: ' -ForegroundColor Red -NoNewline; Write-Host $Text }
        else { Write-Host "error: $Text" }
    }
    function Write-Cmd([string]$Text) {
        if ($UseColor) { Write-Host "    $Text" -ForegroundColor White }
        else { Write-Host "    $Text" }
    }
    function Write-Line([string]$Text = '') { Write-Host $Text }

    function Test-Truthy([string]$Value) {
        if (-not $Value) { return $false }
        return @('0', 'false', 'no', 'off') -notcontains $Value.Trim().ToLowerInvariant()
    }

    # -------------------------------------------------------- environment

    function Assert-Platform {
        $v = $PSVersionTable.PSVersion
        if ($v.Major -ge 6 -and -not $IsWindows) {
            throw "this installer is for Windows. On macOS or Linux run:`n    $ShOneLiner"
        }
        if ($v.Major -lt 5 -or ($v.Major -eq 5 -and $v.Minor -lt 1)) {
            throw "PowerShell 5.1 or newer is required (this is $v). Install PowerShell 7 from https://aka.ms/powershell and run this again."
        }
        if (-not [Environment]::Is64BitOperatingSystem) {
            throw 'slide-mcp-server needs 64-bit Windows; release builds exist for Windows x64 only.'
        }
        $arch = $env:PROCESSOR_ARCHITEW6432
        if (-not $arch) { $arch = $env:PROCESSOR_ARCHITECTURE }
        $osArch = ''
        try { $osArch = [string][System.Runtime.InteropServices.RuntimeInformation]::OSArchitecture } catch { $osArch = '' }
        if ($arch -eq 'ARM64' -or $osArch -eq 'Arm64') {
            Write-Line 'Windows on ARM: there is no native ARM64 build yet, so the x64 build is installed.'
            Write-Line 'Windows 11 on ARM runs it under x64 emulation.'
        }
    }

    function Enable-Tls12 {
        # Windows PowerShell 5.1 on older .NET defaults can still offer TLS 1.0
        # only; GitHub requires TLS 1.2+. PowerShell 7 already negotiates it.
        if ($PSVersionTable.PSVersion.Major -lt 6) {
            try {
                [Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor [Net.SecurityProtocolType]::Tls12
            } catch {
                Write-Warn 'could not enable TLS 1.2; downloads may fail'
            }
        }
    }

    function Get-InstallDir {
        $dir = $env:SLIDE_INSTALL_DIR
        if (-not $dir) {
            $base = $env:LOCALAPPDATA
            if (-not $base) { $base = Join-Path $env:USERPROFILE 'AppData\Local' }
            $dir = Join-Path $base 'Programs\slide-mcp-server'
        }
        $dir = [Environment]::ExpandEnvironmentVariables($dir)
        $dir = $ExecutionContext.SessionState.Path.GetUnresolvedProviderPathFromPSPath($dir)
        if ($dir.Length -gt 3) { $dir = $dir.TrimEnd('\', '/') }
        return $dir
    }

    function Test-SamePath([string]$A, [string]$B) {
        $x = [Environment]::ExpandEnvironmentVariables($A).Trim().TrimEnd('\')
        $y = [Environment]::ExpandEnvironmentVariables($B).Trim().TrimEnd('\')
        return [string]::Equals($x, $y, [StringComparison]::OrdinalIgnoreCase)
    }

    # Edits HKCU\Environment\Path directly so %VARIABLE% entries and the
    # REG_EXPAND_SZ type survive ([Environment]::SetEnvironmentVariable would
    # expand and retype them). Returns $true when the value changed.
    function Update-UserPath([string]$Dir, [bool]$Add) {
        $key = [Microsoft.Win32.Registry]::CurrentUser.CreateSubKey('Environment')
        try {
            $current = ''
            $kind = [Microsoft.Win32.RegistryValueKind]::ExpandString
            if (@($key.GetValueNames()) -contains 'Path') {
                $current = [string]$key.GetValue('Path', '', [Microsoft.Win32.RegistryValueOptions]::DoNotExpandEnvironmentNames)
                $existingKind = $key.GetValueKind('Path')
                if ($existingKind -eq [Microsoft.Win32.RegistryValueKind]::String) { $kind = $existingKind }
            }
            $entries = @($current -split ';' | Where-Object { $_.Trim() })
            $matching = @($entries | Where-Object { Test-SamePath $_ $Dir })
            if ($Add) {
                if ($matching.Count -gt 0) { return $false }
                $entries = @($entries) + $Dir
            } else {
                if ($matching.Count -eq 0) { return $false }
                $entries = @($entries | Where-Object { -not (Test-SamePath $_ $Dir) })
            }
            $key.SetValue('Path', ($entries -join ';'), $kind)
        } finally {
            $key.Close()
        }
        # Setting a User variable broadcasts WM_SETTINGCHANGE, which tells
        # Explorer (and terminals started from it) to reload the PATH.
        [Environment]::SetEnvironmentVariable('SLIDE_MCP_SERVER_PATH_REFRESH', '1', 'User')
        [Environment]::SetEnvironmentVariable('SLIDE_MCP_SERVER_PATH_REFRESH', $null, 'User')
        return $true
    }

    function Add-SessionPath([string]$Dir) {
        $current = [string]$env:Path
        $present = @($current -split ';' | Where-Object { $_ -and (Test-SamePath $_ $Dir) })
        if ($present.Count -eq 0) { $env:Path = $current.TrimEnd(';') + ';' + $Dir }
    }

    # ---------------------------------------------------------- networking

    function Resolve-LatestTag([string]$BaseUrl) {
        # Follow <base>/latest (a redirect to <base>/tag/<tag>) instead of
        # calling the GitHub API, so there is no API rate limit to hit.
        $final = $null
        try {
            $response = Invoke-WebRequest -Uri "$BaseUrl/latest" -Method Head -UseBasicParsing -MaximumRedirection 5
            $base = $response.BaseResponse
            if ($base.PSObject.Properties['ResponseUri'] -and $base.ResponseUri) {
                $final = $base.ResponseUri.AbsoluteUri                 # Windows PowerShell 5.1
            } elseif ($base.PSObject.Properties['RequestMessage'] -and $base.RequestMessage) {
                $final = $base.RequestMessage.RequestUri.AbsoluteUri   # PowerShell 7
            }
        } catch {
            throw "could not determine the latest release from $BaseUrl/latest ($($_.Exception.Message)). Set SLIDE_VERSION=vX.Y.Z to pin one."
        }
        if (-not $final -or -not ($final -match '/tag/([^/?#]+)')) {
            throw "could not determine the latest release from $BaseUrl/latest. Set SLIDE_VERSION=vX.Y.Z to pin one."
        }
        return [Uri]::UnescapeDataString($Matches[1])
    }

    function Save-Url([string]$Url, [string]$OutFile) {
        try {
            Invoke-WebRequest -Uri $Url -OutFile $OutFile -UseBasicParsing
        } catch {
            return $false
        }
        return ((Test-Path -LiteralPath $OutFile) -and (Get-Item -LiteralPath $OutFile).Length -gt 0)
    }

    function Test-ValidTag([string]$Tag) {
        return ($Tag -cmatch '^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.]+)?\z')
    }

    # ----------------------------------------------------- native commands

    # Runs a non-interactive command and captures its output. Stderr is
    # merged in with $ErrorActionPreference relaxed, because Windows
    # PowerShell 5.1 turns redirected native stderr into terminating errors
    # under 'Stop'. Stdin is an empty pipe so nothing can wait for input.
    function Invoke-Captured([string]$FilePath, [string[]]$Arguments) {
        $ErrorActionPreference = 'Continue'
        $output = @() | & $FilePath @Arguments 2>&1
        $code = $LASTEXITCODE
        $text = (@($output) | ForEach-Object { "$_" }) -join "`n"
        return [pscustomobject]@{ ExitCode = $code; Output = $text }
    }

    # True when VersionText (e.g. 5.2.0, v5.2.0-rc1) is Major.Minor or newer.
    # Unparseable versions count as newer so the `setup --help` probe decides.
    function Test-VersionAtLeast([string]$VersionText, [int]$Major, [int]$Minor) {
        if (-not ($VersionText -match '^v?([0-9]+)\.([0-9]+)')) { return $true }
        $ma = [int]$Matches[1]
        $mi = [int]$Matches[2]
        return ($ma -gt $Major -or ($ma -eq $Major -and $mi -ge $Minor))
    }

    # True when the binary ships the `setup` wizard (v5.2.0+). Releases
    # before 5.2.0 are never asked: they treat `setup` as a stray argument
    # and would try to start the MCP server. For newer ones `setup --help`
    # must exit 0; the token is unset and stdin is empty so it cannot block.
    function Test-SetupSupport([string]$Exe) {
        $ver = Invoke-Captured $Exe @('--version')
        if ($ver.ExitCode -ne 0) { return $false }
        $verText = @($ver.Output.Trim() -split '\s+')[-1]
        if (-not (Test-VersionAtLeast $verText 5 2)) { return $false }
        $savedKey = $env:SLIDE_API_KEY
        try {
            Remove-Item Env:SLIDE_API_KEY -ErrorAction SilentlyContinue
            $probe = Invoke-Captured $Exe @('setup', '--help')
        } finally {
            if ($savedKey) { $env:SLIDE_API_KEY = $savedKey }
        }
        return ($probe.ExitCode -eq 0 -and $probe.Output -match 'setup')
    }

    function Test-Interactive {
        if ($Host.Name -eq 'Windows PowerShell ISE Host') { return $false }
        try {
            return ([Environment]::UserInteractive -and -not [Console]::IsInputRedirected)
        } catch {
            return $false
        }
    }

    # ------------------------------------------------------------ messages

    function Get-McpbUrl {
        if ($State.Pinned) { return "$($State.BaseUrl)/download/$($State.Tag)/$BinName.mcpb" }
        return "$($State.BaseUrl)/latest/download/$BinName.mcpb"
    }

    function Write-ManualSteps([string]$Exe) {
        $jsonPath = $Exe.Replace('\', '\\')
        Write-Line
        Write-Line 'Next steps'
        Write-Line "  1. Create a Slide API token: $TokenHelp"
        Write-Line '  2. Connect your MCP app (replace <your-token> with that token):'
        Write-Line
        Write-Line '  Claude Desktop - use the drag-and-drop bundle instead of this program:'
        Write-Cmd (Get-McpbUrl)
        Write-Line '  Claude Code:'
        Write-Cmd "claude mcp add slide --env SLIDE_API_KEY=<your-token> -- `"$Exe`""
        Write-Line '  Codex:'
        Write-Cmd "codex mcp add slide --env SLIDE_API_KEY=<your-token> -- `"$Exe`""
        Write-Line '  Cursor, Windsurf and other MCP apps (JSON config):'
        Write-Line '    {'
        Write-Line '      "mcpServers": {'
        Write-Line '        "slide": {'
        Write-Line "          `"command`": `"$jsonPath`","
        Write-Line '          "env": { "SLIDE_API_KEY": "<your-token>" }'
        Write-Line '        }'
        Write-Line '      }'
        Write-Line '    }'
    }

    function Write-WizardHint([string]$Exe) {
        Write-Line
        Write-Line 'Next step: connect your Slide account and MCP apps with'
        Write-Cmd "& `"$Exe`" setup"
        Write-Line 'Claude Desktop users: install the drag-and-drop bundle instead:'
        Write-Cmd (Get-McpbUrl)
    }

    function Write-ManualRemoval {
        Write-Line 'Remove the "slide" server from your MCP apps by hand:'
        Write-Cmd 'claude mcp remove slide'
        Write-Cmd 'codex mcp remove slide'
        Write-Line '  Cursor, Windsurf, VS Code: delete the "slide" entry from their MCP config.'
        Write-Line '  Claude Desktop: remove the "Slide Backup" extension under Settings -> Extensions.'
    }

    # ------------------------------------------------------------- install

    function Remove-Leftovers([string]$Dir) {
        Get-ChildItem -LiteralPath $Dir -Force -ErrorAction SilentlyContinue |
            Where-Object { $_.Name -like "$ExeName.old-*" -or $_.Name -like "$BinName.new-*.exe" } |
            Remove-Item -Force -ErrorAction SilentlyContinue
    }

    function Invoke-Install([string]$InstallDir, [string[]]$SetupArgs) {
        Assert-Platform
        Enable-Tls12

        if ($env:SLIDE_VERSION) {
            $State.Pinned = $true
            $tag = $env:SLIDE_VERSION.Trim()
            if (-not $tag.StartsWith('v')) { $tag = "v$tag" }
            if (-not (Test-ValidTag $tag)) {
                throw "SLIDE_VERSION=$($env:SLIDE_VERSION) is not a release version (expected something like v5.2.0)"
            }
        } else {
            Write-Step 'Finding the latest release'
            $tag = Resolve-LatestTag $State.BaseUrl
            if (-not (Test-ValidTag $tag)) { throw "unexpected latest release tag: $tag" }
        }
        $State.Tag = $tag
        $asset = "$BinName-$tag-windows-x64.zip"
        $dest = Join-Path $InstallDir $ExeName

        $work = Join-Path ([IO.Path]::GetTempPath()) ("$BinName-" + [guid]::NewGuid().ToString('N'))
        New-Item -ItemType Directory -Path $work | Out-Null
        $staged = $null
        try {
            Write-Step "Downloading $BinName $tag for Windows x64"
            $zip = Join-Path $work $asset
            $sums = Join-Path $work 'checksums.sha256'
            if (-not (Save-Url "$($State.BaseUrl)/download/$tag/$asset" $zip)) {
                throw "download failed: $($State.BaseUrl)/download/$tag/$asset (does release $tag exist?)"
            }
            if (-not (Save-Url "$($State.BaseUrl)/download/$tag/checksums.sha256" $sums)) {
                throw "could not download checksums.sha256 for $tag; refusing to install an unverified program"
            }

            $expected = $null
            foreach ($line in (Get-Content -LiteralPath $sums)) {
                $parts = @($line.Trim() -split '\s+', 2)
                if ($parts.Count -eq 2 -and $parts[1].TrimStart('*') -eq $asset) {
                    $expected = $parts[0].ToLowerInvariant()
                    break
                }
            }
            if (-not $expected -or $expected -notmatch '^[0-9a-f]{64}\z') {
                throw "checksums.sha256 for $tag has no valid entry for $asset; refusing to install an unverified program"
            }
            $actual = (Get-FileHash -Algorithm SHA256 -LiteralPath $zip).Hash.ToLowerInvariant()
            if ($actual -ne $expected) {
                throw "checksum mismatch for $asset (expected $expected, got $actual); refusing to install"
            }
            Write-Ok 'sha256 checksum verified'

            $extractDir = Join-Path $work 'extract'
            Add-Type -AssemblyName System.IO.Compression.FileSystem
            [IO.Compression.ZipFile]::ExtractToDirectory($zip, $extractDir)
            $exes = @(Get-ChildItem -LiteralPath $extractDir -Recurse -File -Filter '*.exe')
            if ($exes.Count -ne 1) { throw "$asset does not contain exactly one .exe" }

            New-Item -ItemType Directory -Force -Path $InstallDir | Out-Null
            Remove-Leftovers $InstallDir
            $previous = $null
            if (Test-Path -LiteralPath $dest) {
                $old = Invoke-Captured $dest @('--version')
                if ($old.ExitCode -eq 0 -and $old.Output) { $previous = @($old.Output.Trim() -split '\s+')[-1] }
            }

            $staged = Join-Path $InstallDir ("$BinName.new-" + [guid]::NewGuid().ToString('N') + '.exe')
            Copy-Item -LiteralPath $exes[0].FullName -Destination $staged
            Unblock-File -LiteralPath $staged -ErrorAction SilentlyContinue
            $check = Invoke-Captured $staged @('--version')
            if ($check.ExitCode -ne 0) {
                throw "the downloaded program does not run on this machine: $($check.Output)"
            }
            $newVersion = @($check.Output.Trim() -split '\s+')[-1]

            # A running slide-mcp-server.exe (an MCP app has it open) cannot be
            # overwritten or deleted, but it can be renamed. Move it aside,
            # put the new file in place, and delete the old one if possible
            # (otherwise the next run cleans it up).
            $aside = $null
            if (Test-Path -LiteralPath $dest) {
                $aside = Join-Path $InstallDir ("$ExeName.old-" + [guid]::NewGuid().ToString('N'))
                Move-Item -LiteralPath $dest -Destination $aside
            }
            try {
                Move-Item -LiteralPath $staged -Destination $dest
                $staged = $null
            } catch {
                if ($aside) { Move-Item -LiteralPath $aside -Destination $dest -ErrorAction SilentlyContinue }
                throw "could not replace ${dest}: $($_.Exception.Message)"
            }
            if ($aside) { Remove-Item -LiteralPath $aside -Force -ErrorAction SilentlyContinue }

            if ($previous -and $previous -ne $newVersion) {
                Write-Ok "installed $BinName $newVersion (was $previous) at $dest"
            } else {
                Write-Ok "installed $BinName $newVersion at $dest"
            }
        } finally {
            if ($staged) { Remove-Item -LiteralPath $staged -Force -ErrorAction SilentlyContinue }
            Remove-Item -LiteralPath $work -Recurse -Force -ErrorAction SilentlyContinue
        }

        if (Test-Truthy $env:SLIDE_NO_MODIFY_PATH) {
            Write-Line
            Write-Line "SLIDE_NO_MODIFY_PATH is set: $InstallDir was not added to your PATH."
        } else {
            if (Update-UserPath $InstallDir $true) {
                Write-Ok "added $InstallDir to your user PATH (takes effect in new terminals)"
            }
            Add-SessionPath $InstallDir
        }
        $first = @(Get-Command $BinName -CommandType Application -ErrorAction SilentlyContinue | Select-Object -First 1)
        if ($first.Count -gt 0 -and $first[0].Source -and -not (Test-SamePath $first[0].Source $dest)) {
            Write-Warn "another $BinName at $($first[0].Source) comes first on your PATH"
        }

        if (Test-Truthy $env:SLIDE_NO_SETUP) {
            if (Test-SetupSupport $dest) { Write-WizardHint $dest } else { Write-ManualSteps $dest }
            return
        }
        if (-not (Test-SetupSupport $dest)) {
            Write-Line
            Write-Line "$BinName $tag has no built-in setup wizard; connect it by hand instead."
            Write-ManualSteps $dest
            return
        }
        if (-not (Test-Interactive) -and $SetupArgs.Count -eq 0) {
            Write-Line
            Write-Line 'No interactive console is available for the setup wizard.'
            Write-WizardHint $dest
            return
        }

        Write-Line
        Write-Step "Starting $BinName setup"
        & $dest setup @SetupArgs
        $code = $LASTEXITCODE
        if ($code -ne 0) {
            Write-Warn "setup did not finish (exit $code). $BinName is installed; re-run setup any time with:"
            Write-Cmd "& `"$dest`" setup"
            $State.ExitCode = $code
        }
    }

    # ----------------------------------------------------------- uninstall

    function Invoke-Uninstall([string]$InstallDir, [string[]]$SetupArgs) {
        $dest = Join-Path $InstallDir $ExeName
        if (-not (Test-Path -LiteralPath $dest)) {
            Write-Line "$BinName is not installed in $InstallDir (set SLIDE_INSTALL_DIR if you used another folder)."
        } else {
            if (Test-Truthy $env:SLIDE_NO_SETUP) {
                Write-Line 'SLIDE_NO_SETUP is set: MCP app registrations are left in place.'
                Write-ManualRemoval
            } elseif (Test-SetupSupport $dest) {
                if (-not (Test-Interactive) -and $SetupArgs.Count -eq 0) {
                    Write-Line 'No interactive console is available to confirm which MCP apps to remove Slide from.'
                    Write-Line 'Re-run with --yes (every app found) or --hosts LIST, or first run:'
                    Write-Cmd "& `"$dest`" setup --remove"
                    throw "$dest was kept so you can retry"
                }
                Write-Step 'Removing the slide server from your MCP apps'
                & $dest setup --remove @SetupArgs
                $code = $LASTEXITCODE
                if ($code -ne 0) {
                    throw "setup --remove failed (exit $code); $dest was kept so you can retry"
                }
            } else {
                Write-ManualRemoval
            }
            try {
                Remove-Item -LiteralPath $dest -Force
            } catch {
                throw "could not delete $dest, probably because an MCP app is running it. Quit Claude, Cursor, VS Code and similar apps, then run the uninstall again."
            }
            Remove-Leftovers $InstallDir
            Write-Ok "removed $dest"
            if (@(Get-ChildItem -LiteralPath $InstallDir -Force -ErrorAction SilentlyContinue).Count -eq 0) {
                Remove-Item -LiteralPath $InstallDir -Force -ErrorAction SilentlyContinue
            }
        }
        if (-not (Test-Truthy $env:SLIDE_NO_MODIFY_PATH)) {
            if (Update-UserPath $InstallDir $false) { Write-Ok "removed $InstallDir from your user PATH" }
        }
    }

    # ---------------------------------------------------------------- main

    try {
        $uninstall = Test-Truthy $env:SLIDE_UNINSTALL
        $setupArgs = @()
        if ($env:SLIDE_SETUP_ARGS) {
            $setupArgs += @($env:SLIDE_SETUP_ARGS.Trim() -split '\s+' | Where-Object { $_ })
        }
        foreach ($arg in @($UserArgs | Where-Object { $null -ne $_ })) {
            if ([string]$arg -eq '--uninstall') { $uninstall = $true } else { $setupArgs += [string]$arg }
        }

        $baseUrl = $env:SLIDE_RELEASE_BASE_URL
        if (-not $baseUrl) { $baseUrl = $DefaultReleaseBaseUrl }
        $baseUrl = $baseUrl.TrimEnd('/')
        if ($baseUrl -notmatch '^https?://') { throw 'SLIDE_RELEASE_BASE_URL must be an https:// URL' }
        $State.BaseUrl = $baseUrl

        $installDir = Get-InstallDir
        if ($uninstall) {
            Invoke-Uninstall $installDir ([string[]]$setupArgs)
        } else {
            Invoke-Install $installDir ([string[]]$setupArgs)
        }
    } catch {
        Write-Fail $_.Exception.Message
        $State.ExitCode = 1
    }

    # Only a script run as a file may exit: under `irm | iex` that would
    # close the user's PowerShell window.
    if ($RunAsFile -and $State.ExitCode -ne 0) { exit $State.ExitCode }
} -RunAsFile ($MyInvocation.MyCommand.CommandType -eq 'ExternalScript') -UserArgs $args
