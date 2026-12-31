<#
.SYNOPSIS
    Builds, tests, packages and installs Spareshelf.

.DESCRIPTION
    This exists because `go build` on its own produces a binary that looks
    broken in ways nothing warns you about: no icon in the taskbar or alt-tab,
    and placeholder metadata in the Properties panel. The icon lives in a .syso
    that has to be generated first, and that .syso is generated from an .ico
    this repository generates from source. Miss either step and the build still
    succeeds.

    Packaging exists for a related reason. Running the binary out of gui\bin is
    not an installation: that directory is a build artifact and is gitignored,
    so the sign-in entry pointed at a file every rebuild replaced and `git
    clean` would delete. Autostart then fails silently — no window, no error,
    and the backups simply stop.

.EXAMPLE
    .\build.ps1                 Build to gui\bin\Spareshelf.exe
    .\build.ps1 -Run            Build, then start it
    .\build.ps1 -Dev            Unoptimised, with a console attached
    .\build.ps1 -Test           Build, then run the test suite
    .\build.ps1 -Package        Build and produce dist\Spareshelf-Setup-x.y.z.exe
    .\build.ps1 -Test -Package  Both, and try the setup out before (installer\try.ps1)
    .\build.ps1 -Install        Package, then install it and start it
    .\build.ps1 -Clean          Remove build output
#>
#requires -Version 7.4
[CmdletBinding()]
param(
    [switch]$Run,
    [switch]$Dev,
    [switch]$Test,
    [switch]$Package,
    [switch]$Install,
    [switch]$Clean,
    # Overrides the VERSION file, for a one-off build.
    [string]$Version
)

$ErrorActionPreference = 'Stop'
$root    = $PSScriptRoot
$gui     = Join-Path $root 'gui'
$distDir = Join-Path $root 'dist'
$exePath = Join-Path $gui 'bin\Spareshelf.exe'

function Step($name) { Write-Host "==> $name" -ForegroundColor Cyan }
function Note($text) { Write-Host "    $text" }
function Good($text) { Write-Host "    $text" -ForegroundColor Green }

# ---------------------------------------------------------------- toolchain

# Go and wails3 are not always on PATH in a non-interactive shell, which is
# where this script most often runs.
function Initialize-Tools {
    if (-not (Get-Command go -ErrorAction SilentlyContinue)) {
        $candidate = 'C:\Program Files\Go\bin'
        if (Test-Path (Join-Path $candidate 'go.exe')) { $env:PATH = "$candidate;$env:PATH" }
        else { throw 'go was not found on PATH, and is not at C:\Program Files\Go\bin.' }
    }
    if (-not (Get-Command wails3 -ErrorAction SilentlyContinue)) {
        $env:PATH = "$env:USERPROFILE\go\bin;$env:PATH"
    }
    # What it generates has to fit the library, which has the version in go.mod.
    $wails = & go -C $root list -m -f '{{.Version}}' github.com/wailsapp/wails/v3
    if ($LASTEXITCODE -ne 0) { throw 'go.mod could not be read' }
    if (-not (Test-Tool wails3 github.com/wailsapp/wails/v3 $wails)) {
        throw "wails3 $wails was not found. Install it with: go install github.com/wailsapp/wails/v3/cmd/wails3@$wails"
    }
    if (-not (Test-Tool go-winres github.com/tc-hib/go-winres $winresVersion)) {
        Note "installing go-winres $winresVersion (needed for the executable's icon and version metadata)"
        & go install "github.com/tc-hib/go-winres@$winresVersion"
        if ($LASTEXITCODE -ne 0) { throw 'go install go-winres failed' }
    }
    if (-not (Test-Tool go-winres github.com/tc-hib/go-winres $winresVersion)) {
        throw "go-winres $winresVersion was installed, and is not the one on PATH. Check that " +
              "$env:USERPROFILE\go\bin comes first."
    }
}

# What go-winres makes becomes a part of the program that others run. So it is a
# release that has been used here, and not whichever is the newest that day.
$winresVersion = 'v0.3.3'

# Whether the tool on PATH is that version. Go writes it into what it builds.
function Test-Tool([string]$name, [string]$module, [string]$version) {
    $tool = Get-Command $name -CommandType Application -ErrorAction SilentlyContinue | Select-Object -First 1
    if (-not $tool) { return $false }
    return [bool]((& go version -m $tool.Source) -match "^\s*mod\s+$([regex]::Escape($module))\s+$([regex]::Escape($version))(\s|$)")
}

function Get-InnoCompiler {
    $candidates = @(
        "${env:ProgramFiles(x86)}\Inno Setup 6\ISCC.exe",
        "$env:ProgramFiles\Inno Setup 6\ISCC.exe",
        "$env:LOCALAPPDATA\Programs\Inno Setup 6\ISCC.exe" # installed for one account
    )
    foreach ($c in $candidates) { if (Test-Path $c) { return $c } }
    throw "Inno Setup 6 was not found. Install it with: winget install JRSoftware.InnoSetup"
}

# The restic that goes into the installer: one of the releases Spareshelf is tested
# with (testedMinors in internal/restic/version.go), byte for byte. It is taken
# from this PC and never downloaded here: WinGet fetches it from restic's own
# releases and checks it against the sum published beside it, and the sum below
# is that of the program inside.
$resticVersion = '0.20.0'
$resticSha256  = '2683EB2B061F11568B9132AC0242F183BA4B3A0ED7630F1186A57E889C82A0E2'

function Get-Restic {
    # Where WinGet may not make links, there is only the package, whose program has a longer name.
    $candidates = @("$env:LOCALAPPDATA\Microsoft\WinGet\Links\restic.exe") +
        @(Get-ChildItem "$env:LOCALAPPDATA\Microsoft\WinGet\Packages\restic.restic_*\restic*.exe" -ErrorAction SilentlyContinue | ForEach-Object FullName) +
        @(Get-Command restic -CommandType Application -All -ErrorAction SilentlyContinue | ForEach-Object Source)
    foreach ($c in $candidates) {
        if ((Test-Path $c) -and (Get-FileHash $c -Algorithm SHA256).Hash -eq $resticSha256) { return $c }
    }
    throw "The installer brings restic $resticVersion, and no copy of exactly that one was found. " +
          "Install it with: winget install restic.restic --version $resticVersion"
}

# ------------------------------------------------------------------ version

# One source of truth. Without this the version appears in three places — the
# VERSION file, the executable's Properties panel and Add/Remove Programs — and
# they drift apart the first time one of them is edited by hand.
function Get-Version {
    if ($Version) { return $Version.Trim() }
    $f = Join-Path $root 'VERSION'
    if (-not (Test-Path $f)) { throw "VERSION file is missing at $f" }
    $v = (Get-Content $f -Raw).Trim()
    if ($v -notmatch '^\d+\.\d+\.\d+$') { throw "VERSION must be x.y.z, got '$v'" }
    return $v
}

# Rewrites the Windows resource metadata so the Properties panel agrees with
# the VERSION file.
function Sync-VersionMetadata([string]$v) {
    $p = Join-Path $gui "build\windows\winres.json"
    $w = Get-Content $p -Raw | ConvertFrom-Json
    $block = $w.RT_VERSION."#1"."0000"
    # The fixed block takes four parts; the string block is what people read.
    $block.fixed.file_version = "$v.0"
    $block.fixed.product_version = "$v.0"
    $block.info."0409".FileVersion = $v
    $block.info."0409".ProductVersion = $v
    # With the line ends that it has in git. Go would otherwise write into the program that it
    # was not built from the commit alone.
    ($w | ConvertTo-Json -Depth 20).ReplaceLineEndings("`n") + "`n" | Set-Content $p -Encoding UTF8 -NoNewline
}

# Under the ordinary name and version nobody could tell the two apart.
if ($Dev -and ($Package -or $Install)) {
    throw '-Dev is for looking into Spareshelf, with a console and developer tools. ' +
          'It does not go into an installer: leave out -Dev, or -Package and -Install.'
}

# ------------------------------------------------------------------- clean

if ($Clean) {
    Step 'Clean'
    foreach ($p in @((Join-Path $gui 'bin'), $distDir,
                     (Join-Path $gui 'frontend\dist'),
                     (Join-Path $gui 'wails_windows_amd64.syso'))) {
        if (Test-Path $p) { Remove-Item $p -Recurse -Force; Note "removed $p" }
    }
    Good 'clean'
    return
}

Initialize-Tools
$ver = Get-Version
Note "version $ver"

# --------------------------------------------------------------------- build

Step 'Icon'
# Writes gui\build\appicon.png and gui\build\windows\icon.ico.
Push-Location $root
try {
    & go run ./build/icon gui/build | Write-Host
    if ($LASTEXITCODE -ne 0) { throw "the icon could not be made ($LASTEXITCODE)" }
} finally { Pop-Location }

Step 'Windows resources'
# Embeds the icon, the manifest and the version metadata.
#
# go-winres rather than `wails3 generate syso`, because the latter accepts an
# -info file and then does not write a version resource from it at all. The
# strings end up in the .syso as bytes, so searching the file for them finds
# them and everything looks correct — but the resource directory has no
# RT_VERSION entry, GetFileVersionInfoSize returns 0 with "resource type not
# found", and the Properties panel is simply blank.
Sync-VersionMetadata $ver
Push-Location (Join-Path $gui 'build\windows')
try {
    & go-winres make --in winres.json --arch amd64 --out ../../wails
    if ($LASTEXITCODE -ne 0) { throw "go-winres failed ($LASTEXITCODE)" }
} finally { Pop-Location }

Step 'Bindings'
# The TypeScript bindings are generated from the App service's method set and
# are not committed. Regenerating here rather than by hand is what stops a new
# Go method from building cleanly and then being undefined at runtime — vite
# only warns about the missing export, it does not fail the build.
Push-Location $gui
try {
    & wails3 generate bindings -silent
    if ($LASTEXITCODE -ne 0) { throw "wails3 generate bindings failed ($LASTEXITCODE)" }
} finally { Pop-Location }

Step 'Frontend'
Push-Location (Join-Path $gui 'frontend')
try {
    # The lockfile pins every package. A missing node_modules is installed
    # from it exactly. One older than the lockfile is brought up to it with
    # npm install, which never deletes the folder first: npm ci does, and
    # fails half-way with EPERM when an editor's language server has Vite's
    # native binding loaded, leaving no node_modules at all.
    $lock = Get-Item 'package-lock.json'
    $installed = Get-Item 'node_modules\.package-lock.json' -ErrorAction SilentlyContinue
    if (-not (Test-Path 'node_modules')) {
        & npm ci
        if ($LASTEXITCODE -ne 0) { throw "npm ci failed ($LASTEXITCODE)" }
    } elseif (-not $installed -or $installed.LastWriteTime -lt $lock.LastWriteTime) {
        & npm install
        if ($LASTEXITCODE -ne 0) { throw "npm install failed ($LASTEXITCODE)" }
    }
    # Type errors fail the build. vite strips types without checking them, so
    # a binding renamed on the Go side otherwise built cleanly and broke at
    # run time.
    & npm run check
    if ($LASTEXITCODE -ne 0) { throw "frontend type check failed ($LASTEXITCODE)" }
    if ($Dev) { & npm run build:dev } else { & npm run build }
    if ($LASTEXITCODE -ne 0) { throw "frontend build failed ($LASTEXITCODE)" }
} finally { Pop-Location }

Step 'Binary'
Push-Location $gui
try {
    # Only the copy being replaced. The installed app is also called Spareshelf,
    # and killing it could stop an archive or offload halfway through deleting.
    $target = [IO.Path]::GetFullPath((Join-Path $gui 'bin\Spareshelf.exe'))
    $mine = Get-Process Spareshelf -ErrorAction SilentlyContinue |
        Where-Object { $_.Path -and ([IO.Path]::GetFullPath($_.Path) -ieq $target) }
    if ($mine) {
        Note 'stopping the running dev build so the binary can be replaced'
        $mine | Stop-Process -Force -Confirm:$false
        Start-Sleep -Milliseconds 400
    }
    # The version is compiled in as well as embedded in the resources, so the
    # running program can report what it is rather than the interface having a
    # number typed into it by hand.
    # -trimpath keeps this PC's folder names, and with them its user's, out of
    # the program.
    $stamp = "-X main.buildVersion=$ver"
    if ($Dev) {
        # No -H windowsgui, so the console stays attached and log output from
        # the scheduler is visible.
        & go build -trimpath -ldflags $stamp -o 'bin\Spareshelf.exe' .
    } else {
        & go build -trimpath -tags production -ldflags "-w -s -H windowsgui $stamp" -o 'bin\Spareshelf.exe' .
    }
    if ($LASTEXITCODE -ne 0) { throw "go build failed ($LASTEXITCODE)" }
    Good ("gui\bin\Spareshelf.exe  {0:N1} MB" -f ((Get-Item 'bin\Spareshelf.exe').Length / 1MB))
} finally { Pop-Location }

# --------------------------------------------------------------------- test

if ($Test) {
    Step 'Tests'
    Push-Location $root
    try {
        & go vet ./...
        if ($LASTEXITCODE -ne 0) { throw "go vet failed ($LASTEXITCODE)" }
        # Before others get it, with the restic that they get, wherever that is what is tested.
        $real = @(if ($Package -or $Install) { '-real' })
        & go run ./build/tests @real
        if ($LASTEXITCODE -ne 0) { throw "the tests failed ($LASTEXITCODE)" }
        Good 'all tests passed'
    } finally { Pop-Location }
    if ($Package -or $Install) {
        Step 'The setup, with a stand-in'
        & (Join-Path $root 'installer\try.ps1')
    }
}

# ------------------------------------------------------------------ package

if ($Package -or $Install) {
    Step 'Installer'
    $iscc = Get-InnoCompiler
    New-Item -ItemType Directory -Force -Path $distDir | Out-Null
    # The contents and not the link that WinGet has on the PATH.
    Copy-Item (Get-Restic) (Join-Path $gui 'bin\restic.exe') -Force
    Good "restic $resticVersion goes with it"
    # Whose work is in Spareshelf, by the page that was just built, and in restic.
    Push-Location $root
    try {
        & go run ./build/licences gui/bin/THIRD-PARTY-LICENSES.txt gui/bin/restic.exe | ForEach-Object { Good $_ }
        if ($LASTEXITCODE -ne 0) { throw "the licences could not be collected ($LASTEXITCODE)" }
    } finally { Pop-Location }

    # It says a great deal and goes on after a warning, so nobody would see one.
    $said = & $iscc `
        "/DAppVersion=$ver" `
        "/DSourceDir=$(Join-Path $gui 'bin')" `
        "/DOutputDir=$distDir" `
        (Join-Path $root 'installer\spareshelf.iss') 2>&1 | ForEach-Object { "$_" }
    if ($LASTEXITCODE -ne 0) { throw "Inno Setup failed ($LASTEXITCODE): $($said | Select-Object -Last 4 | Out-String)" }
    if ($warned = $said -match '^\s*Warning') { throw "Inno Setup is not happy with the script: $($warned | Out-String)" }

    $setup = Join-Path $distDir "Spareshelf-Setup-$ver.exe"
    if (-not (Test-Path $setup)) { throw "the installer was not produced at $setup" }
    Good ("dist\Spareshelf-Setup-$ver.exe  {0:N1} MB" -f ((Get-Item $setup).Length / 1MB))
    # For the release notes, so that others can see whether they have the same file.
    Note "SHA-256 $((Get-FileHash $setup -Algorithm SHA256).Hash)"
}

# ------------------------------------------------------------------ install

if ($Install) {
    Step 'Install'
    $setup = Join-Path $distDir "Spareshelf-Setup-$ver.exe"
    # /SILENT rather than /VERYSILENT so there is a progress window: a silent
    # installer that takes two seconds is indistinguishable from one that did
    # nothing at all.
    # It starts at sign-in from the first installation on. After that it is a
    # switch in Settings, which an update leaves alone.
    $p = Start-Process $setup -ArgumentList '/SILENT', '/SUPPRESSMSGBOXES', '/NORESTART' -Wait -PassThru
    if ($p.ExitCode -ne 0) { throw "the installer exited with $($p.ExitCode)" }

    $installed = Join-Path $env:LOCALAPPDATA 'Programs\Spareshelf\Spareshelf.exe'
    if (-not (Test-Path $installed)) { throw "the installer reported success but $installed is missing" }
    Good "installed to $installed"

    # Autostart is a Task Scheduler task, not a Run-key entry, from which Windows
    # did not launch it dependably. Each account has its own. The setup
    # has one from when it was called FileSync taken over.
    $me = [Security.Principal.WindowsIdentity]::GetCurrent().User.Value
    $task = Get-ScheduledTask -TaskPath '\' -ErrorAction SilentlyContinue |
        Where-Object TaskName -eq "Spareshelf $me"
    if ($task) {
        $a = @($task.Actions)[0]
        Good "starts at sign-in: Task Scheduler runs `"$($a.Execute)`" $($a.Arguments)"
    } else { Note 'it does not start at sign-in, which is a switch in its Settings' }
    if ((Get-ItemProperty 'HKCU:\Software\Microsoft\Windows\CurrentVersion\Run' -Name FileSync -ErrorAction SilentlyContinue).FileSync) {
        Write-Warning 'the old Run-key entry is still present'
    }

    Start-Process $installed
    Good 'started'
    return
}

if ($Run) { Start-Process $exePath }
