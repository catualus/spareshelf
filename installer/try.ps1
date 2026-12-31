#requires -Version 7.4
<#
.SYNOPSIS
    Tries the setup out: installs, updates and removes a stand-in for Spareshelf.

.DESCRIPTION
    The Spareshelf on this PC takes no part in it. The stand-in (standin\main.go)
    has another name and another entry in Add/Remove Programs, everything goes
    into a made-up user profile in the temporary folder, and no window appears
    (trial.iss). Checked is what the setup has Spareshelf do and when, what it
    asks the person in front of it, and what is left of that person's data.

    Needs Go and Inno Setup 6, and takes about two minutes.
#>
[CmdletBinding()]
param()

$ErrorActionPreference = 'Stop'
$name    = 'Spareshelf Trial'
$exe     = 'SpareshelfTrial.exe'
$oldName = 'FileSync Trial' # as the real one was called once
$oldExe  = 'FileSyncTrial.exe'
$guid    = '5E1D7C52-0B4A-4E55-8C7B-3F2A9D6E1B70'
$mutex   = 'dev.catualus.spareshelf-trial.running'
$key     = "HKCU:\Software\Microsoft\Windows\CurrentVersion\Uninstall\{$guid}_is1"
$theirKey = "HKCU:\Software\Classes\AppUserModelId\$oldName"
$trial   = Join-Path ([IO.Path]::GetTempPath()) "spareshelf-setup-$PID"
$person  = Join-Path $trial 'person'
$log     = Join-Path $trial 'said.txt'
$roaming = Join-Path $person 'AppData\Roaming'
$local   = Join-Path $person 'AppData\Local'
$app     = Join-Path $local "Programs\$name"
$oldApp  = Join-Path $local "Programs\$oldName"
$menu    = "$roaming\Microsoft\Windows\Start Menu\Programs"
$wrong   = 0

function Confirm-That([string]$What, [bool]$Is, $Got) {
    if ($Is) { Write-Host "    ok     $What" -ForegroundColor Green; return }
    $script:wrong++
    Write-Host "    WRONG  $What" -ForegroundColor Red
    $Got | Format-List | Out-String | Write-Host
}

# Runs a setup or an uninstaller until it has ended, with all that it started.
# Answer is what the person in front of it says to every question; without one
# there is nobody. Refused is what the stand-in is asked to do and fails at.
function Start-Trial([string]$Program, [string]$Answer, [string]$Refused, [string[]]$With, [switch]$Running) {
    Remove-Item -LiteralPath $log -ErrorAction Ignore
    $runs = if ($Running) { [Threading.Mutex]::new($false, $mutex) }
    try {
        $p = Start-Process $Program -Wait -PassThru -WindowStyle Hidden `
            -ArgumentList (@('/VERYSILENT', '/SUPPRESSMSGBOXES', '/NORESTART') + $With) `
            -Environment @{
                USERPROFILE = $person; APPDATA = $roaming; LOCALAPPDATA = $local
                TEMP = "$local\Temp"; TMP = "$local\Temp"
                TRIAL_HOME = $person; TRIAL_LOG = $log; TRIAL_ANSWER = $Answer; TRIAL_REFUSED = $Refused
            }
    } finally { if ($runs) { $runs.Dispose() } }
    $lines = @(Get-Content -LiteralPath $log -ErrorAction Ignore)
    [pscustomobject]@{
        Code    = $p.ExitCode
        Ran     = @($lines -match '^RAN ' -replace '^RAN (.*) FROM .*$', '$1') -join ', '
        From    = @($lines -match '^RAN ' -replace '^RAN .* FROM ', '')
        Said    = @($lines -match '^SAID ' -replace '^SAID ', '')
        Version = (Get-ItemProperty -LiteralPath $key -ErrorAction Ignore).DisplayVersion
    }
}

$kept = "$roaming\$name", "$local\$name", "$roaming\$exe"

function New-Data([string[]]$In = $kept) {
    foreach ($d in $In) {
        New-Item -ItemType Directory -Force -Path "$d\inside" | Out-Null
        Set-Content -LiteralPath "$d\inside\a file.txt" 'kept'
    }
}
function Get-Data { @($kept | Where-Object { Test-Path -LiteralPath "$_\inside\a file.txt" }) }
function Install($With)  { Start-Trial $older -With $With | Out-Null }
$remove = "$app\unins000.exe"

try {
    Write-Host 'Building the stand-in and two versions of its setup'
    New-Item -ItemType Directory -Force "$trial\bin", "$local\Temp", "$roaming\Microsoft\Windows\Start Menu\Programs", "$person\Desktop" | Out-Null
    Push-Location $PSScriptRoot
    try { & go build -ldflags '-w -s -H windowsgui' -o "$trial\bin\$exe" ./standin } finally { Pop-Location }
    if ($LASTEXITCODE -ne 0) { throw "go build failed ($LASTEXITCODE)" }
    Set-Content -LiteralPath "$trial\bin\restic.exe" 'not restic'
    Set-Content -LiteralPath "$trial\bin\THIRD-PARTY-LICENSES.txt" 'by others'
    $iscc = "${env:ProgramFiles(x86)}\Inno Setup 6\ISCC.exe", "$env:ProgramFiles\Inno Setup 6\ISCC.exe",
        "$env:LOCALAPPDATA\Programs\Inno Setup 6\ISCC.exe" |
        Where-Object { Test-Path $_ } | Select-Object -First 1
    if (-not $iscc) { throw 'Inno Setup 6 was not found. Install it with: winget install JRSoftware.InnoSetup' }
    # 0.10.0 is the later one, though not by the alphabet.
    # And one from when it had its other name.
    Copy-Item "$trial\bin\$exe" "$trial\bin\$oldExe"
    foreach ($s in @('0.9.0', $name, $exe, 'out'), @('0.10.0', $name, $exe, 'out'), @('0.8.0', $oldName, $oldExe, 'old')) {
        $before = if ($s[1] -eq $oldName) { 'Nothing Trial', 'NothingTrial.exe' } else { $oldName, $oldExe }
        $said = & $iscc /DTrial "/DAppName=$($s[1])" "/DAppExeName=$($s[2])" "/DOldName=$($before[0])" "/DOldExeName=$($before[1])" `
            "/DAppGuid=$guid" "/DRunningMutex=$mutex" "/DAppVersion=$($s[0])" "/DSourceDir=$trial\bin" "/DOutputDir=$trial\$($s[3])" "$PSScriptRoot\spareshelf.iss"
        if ($LASTEXITCODE -ne 0) { throw "Inno Setup failed ($LASTEXITCODE): $($said | Select-Object -Last 5 | Out-String)" }
    }
    $older = "$trial\out\Spareshelf-Setup-0.9.0.exe"
    $newer = "$trial\out\Spareshelf-Setup-0.10.0.exe"
    $renamed = "$trial\old\Spareshelf-Setup-0.8.0.exe"

    Write-Host 'The first installation'
    $r = Start-Trial $older
    Confirm-That 'goes into the person''s own folder' ($r.Code -eq 0 -and $r.Version -eq '0.9.0' -and (Test-Path "$app\$exe") -and (Test-Path "$app\restic.exe")) $r
    $licences = @(Get-ChildItem -LiteralPath $app -Filter '*LICENSE*').Name
    Confirm-That 'brings the licences, Spareshelf''s own and those of others' ($licences.Count -eq 3) $licences
    Confirm-That 'has a link in the Start menu' (Test-Path "$roaming\Microsoft\Windows\Start Menu\Programs\$name.lnk") $r
    Confirm-That 'sets it to start at sign-in, and asks nothing' ($r.Ran -eq '--register-autostart' -and -not $r.Said) $r

    Write-Host 'An update'
    $r = Start-Trial $newer -Answer yes -Refused '--quit' -Running
    Confirm-That 'is called off when Spareshelf goes on running' ($r.Code -eq 7 -and $r.Version -eq '0.9.0' -and $r.Ran -eq '--quit') $r
    $r = Start-Trial $newer -Answer yes -Running -With '/TASKS=autostart'
    Confirm-That 'has Spareshelf quit first, by the one that it brings' ($r.Code -eq 0 -and $r.Version -eq '0.10.0' -and $r.Ran -eq '--quit' -and $r.From -notcontains $app) $r
    $r = Start-Trial $newer -Running -With '/TASKS=autostart'
    Confirm-That 'does so without a question when nobody is there, and has it start again' ($r.Code -eq 0 -and
        $r.Ran -eq '--quit-now, --startup' -and $r.From[1] -eq $app -and -not $r.Said) $r
    $busy = [IO.File]::Open("$app\restic.exe", 'Open', 'Read', 'None')
    # Or Windows would be asked to close who has that file, which is this script.
    try { $r = Start-Trial $newer -Answer yes -Running -With '/NOCLOSEAPPLICATIONS' } finally { $busy.Dispose() }
    Confirm-That 'has Spareshelf start again when it comes to nothing' ($r.Code -ne 0 -and $r.Ran -eq '--quit, --startup' -and $r.From[1] -eq $app) $r
    $r = Start-Trial $newer -With '/TASKS=autostart'
    Confirm-That 'leaves starting at sign-in as it is, and Spareshelf alone when it isn''t running' ($r.Code -eq 0 -and -not $r.Ran -and -not $r.Said) $r

    Write-Host 'An older version over a newer one'
    $r = Start-Trial $older -Answer no
    Confirm-That 'is asked about, with both versions' ($r.Said.Count -eq 1 -and $r.Said[0] -match '0\.10\.0 is installed.* 0\.9\.0,') $r
    Confirm-That 'is not installed after a No' ($r.Code -eq 1 -and $r.Version -eq '0.10.0') $r
    $r = Start-Trial $older
    Confirm-That 'is not installed when nobody is there' ($r.Code -eq 1 -and $r.Version -eq '0.10.0') $r
    $r = Start-Trial $older -Answer yes
    Confirm-That 'is installed after a Yes' ($r.Code -eq 0 -and $r.Version -eq '0.9.0') $r

    Write-Host 'Uninstalling'
    New-Data
    $r = Start-Trial $remove -Answer yes -Refused '--quit' -Running
    Confirm-That 'is called off when Spareshelf goes on running' ($r.Code -ne 0 -and $r.Version -eq '0.9.0' -and (Test-Path "$app\$exe") -and
        $r.Ran -eq '--quit' -and $r.Said.Count -eq 1 -and $r.Said[0] -match 'not removed' -and (Get-Data).Count -eq 3) $r
    $r = Start-Trial $remove -Running
    Confirm-That 'has Spareshelf quit, and not start any more' ($r.Code -eq 0 -and $r.Ran -eq '--quit-now, --unregister-autostart') $r
    Confirm-That 'removes the program, its link and its entry' (-not (Test-Path $app) -and -not $r.Version -and
        -not (Test-Path "$roaming\Microsoft\Windows\Start Menu\Programs\$name.lnk")) $r
    Confirm-That 'keeps the person''s data when nobody is there' (-not $r.Said -and (Get-Data).Count -eq 3) $r

    Install
    $r = Start-Trial $remove -Answer no
    Confirm-That 'asks about the data, and names each folder' ($r.Said.Count -eq 1 -and -not ($kept | Where-Object { $r.Said[0] -notlike "*$_*" })) $r
    Confirm-That 'keeps it after a No' ((Get-Data).Count -eq 3) $r

    Install
    New-Item -ItemType Directory -Force "$local\restic", "$local\$name 2" | Out-Null
    $r = Start-Trial $remove -Answer yes
    Confirm-That 'deletes all of it after a Yes' ($r.Said.Count -eq 1 -and -not ($kept | Where-Object { Test-Path -LiteralPath $_ })) $r
    Confirm-That 'and nothing beside it' ((Test-Path "$local\restic") -and (Test-Path "$local\$name 2")) $r

    Install
    $r = Start-Trial $remove -Answer yes
    Confirm-That 'asks nothing when there is no data' (-not $r.Said) $r

    Install
    New-Data $kept[1]
    $busy = [IO.File]::Open("$($kept[1])\inside\a file.txt", 'Open', 'Read', 'None')
    $free = Start-ThreadJob { Start-Sleep 3; ($using:busy).Dispose() }
    $r = Start-Trial $remove -Answer yes
    Confirm-That 'waits for a file that is in use a little longer' ($r.Said.Count -eq 1 -and $r.Said[0] -notlike "*$($kept[0])*" -and -not (Test-Path $kept[1])) $r
    Remove-Job $free -Force

    Install
    New-Data
    $busy = [IO.File]::Open("$($kept[1])\inside\a file.txt", 'Open', 'Read', 'None')
    try { $r = Start-Trial $remove -Answer yes } finally { $busy.Dispose() }
    Confirm-That 'says what it could not delete' ($r.Said.Count -eq 2 -and $r.Said[1] -like "*This is left:*$($kept[1])" -and
        -not (Test-Path $kept[0]) -and -not (Test-Path $kept[2])) $r

    Write-Host 'The first installation, once more'
    $r = Start-Trial $older -With '/MERGETASKS=!autostart'
    Confirm-That 'leaves nothing that starts at sign-in when the box is unticked' ($r.Code -eq 0 -and $r.Ran -eq '--unregister-autostart') $r
    Start-Trial $remove | Out-Null
    $r = Start-Trial $older -Answer yes -Refused '--register-autostart'
    Confirm-That 'says so when Windows doesn''t let it start at sign-in' ($r.Code -eq 0 -and $r.Said.Count -eq 1 -and $r.Said[0] -match 'refused') $r
    Start-Trial $remove | Out-Null

    Write-Host 'Beside another program that has its old name'
    $theirs = "$roaming\$oldName", "$local\$oldName", "$roaming\$oldExe"
    New-Data $theirs
    Set-Content -LiteralPath "$roaming\$oldName\config.json" '{"jobs": []}'
    New-Item $theirKey -Force | Out-Null
    $r = Start-Trial $older -Answer yes
    Confirm-That 'takes nothing over, and leaves its entry' ($r.Code -eq 0 -and $r.Ran -eq '--register-autostart' -and (Test-Path $theirKey)) $r
    New-Data
    $r = Start-Trial $remove -Answer yes
    Confirm-That 'neither names nor deletes what is the other one''s' ($r.Said.Count -eq 1 -and $r.Said[0] -notlike "*$oldName*" -and
        $r.Said[0] -notlike "*$oldExe*" -and -not ($theirs | Where-Object { -not (Test-Path "$_\inside\a file.txt") }) -and -not (Get-Data)) $r
    Remove-Item $theirs -Recurse -Force -Confirm:$false
    Remove-Item $theirKey -Confirm:$false

    Write-Host 'An update of one that has its old name'
    $r = Start-Trial $renamed -Answer yes -With '/TASKS=autostart,desktopicon'
    Confirm-That 'begins with one by that name' ($r.Code -eq 0 -and $r.Version -eq '0.8.0' -and (Test-Path "$oldApp\$oldExe") -and
        (Test-Path "$menu\$oldName.lnk") -and (Test-Path "$person\Desktop\$oldName.lnk") -and -not (Test-Path $app)) $r
    New-Item -ItemType Directory -Force $app | Out-Null
    Set-Content -LiteralPath "$app\restic.exe" 'in the way'
    $busy =[IO.File]::Open("$app\restic.exe", 'Open', 'Read', 'None')
    try { $r = Start-Trial $newer -Answer yes -Running -With '/NOCLOSEAPPLICATIONS' } finally { $busy.Dispose() }
    Confirm-That 'has the old one start again when it comes to nothing' ($r.Code -ne 0 -and $r.Ran -eq '--quit, --startup' -and
        $r.From[1] -eq $oldApp -and (Test-Path "$oldApp\$oldExe")) $r
    Remove-Item -LiteralPath $app -Recurse -Force -Confirm:$false
    $r = Start-Trial $newer -Answer yes -Refused '--quit without a word' -Running
    Confirm-That 'is called off when the old one gives no answer' ($r.Code -eq 7 -and $r.Version -eq '0.8.0' -and $r.Ran -eq '--quit' -and
        (Test-Path "$oldApp\$oldExe") -and -not (Test-Path $app)) $r
    $r = Start-Trial $newer -Answer yes -Running
    Confirm-That 'has it quit, and the new one take over' ($r.Code -eq 0 -and $r.Version -eq '0.10.0' -and
        $r.Ran -eq '--quit, --take-over' -and $r.From[1] -eq $app -and -not $r.Said) $r
    Confirm-That 'puts it into a folder of its new name, and nothing stays in the old one' ((Test-Path "$app\$exe") -and
        (Test-Path "$app\restic.exe") -and (Test-Path $remove) -and -not (Test-Path $oldApp)) (Get-ChildItem "$local\Programs" -Recurse)
    Confirm-That 'has the links lead to the new one' ((Test-Path "$menu\$name.lnk") -and (Test-Path "$person\Desktop\$name.lnk") -and
        -not (Test-Path "$menu\$oldName.lnk") -and -not (Test-Path "$person\Desktop\$oldName.lnk")) $r
    $r = Start-Trial $newer -With '/TASKS=autostart'
    Confirm-That 'has nothing to take over the next time' ($r.Code -eq 0 -and -not $r.Ran) $r
    $r = Start-Trial $remove
    Confirm-That 'can be removed whole' ($r.Code -eq 0 -and -not (Test-Path $app) -and -not $r.Version) $r

    Start-Trial $renamed | Out-Null
    Set-Content -LiteralPath "$oldApp\my notes.txt" 'mine'
    $r = Start-Trial $newer -Running
    Confirm-That 'does the same with nobody there, and starts the new one' ($r.Code -eq 0 -and
        $r.Ran -eq '--quit-now, --take-over, --startup' -and $r.From[2] -eq $app) $r
    Confirm-That 'leaves what somebody else keeps in the old folder' ((@(Get-ChildItem $oldApp).Name -join ', ') -eq 'my notes.txt') (Get-ChildItem $oldApp)
    New-Data "$roaming\$oldName", "$local\$oldName", "$roaming\$oldExe"
    New-Item -ItemType Directory "$local\$oldName\logs" | Out-Null
    Set-Content -LiteralPath "$local\$oldName\logs\filesync.log" 'a line'
    Set-Content -LiteralPath "$roaming\$oldName\config.json" '{"repos": [], "sources": []}'
    $r = Start-Trial $remove -Answer yes
    Confirm-That 'has data by the old name asked about and deleted with the rest' ($r.Said.Count -eq 1 -and
        $r.Said[0] -like "*$local\$oldName*" -and -not (Test-Path "$roaming\$oldName") -and -not (Test-Path "$local\$oldName") -and -not (Test-Path "$roaming\$oldExe")) $r

    Start-Trial $renamed | Out-Null
    $busy = [IO.File]::Open("$oldApp\$oldExe", 'Open', 'Read', 'Read') # as Windows has a program that runs
    try { $r = Start-Trial $newer -With '/NOCLOSEAPPLICATIONS' } finally { $busy.Dispose() }
    Confirm-That 'leaves an old one whole that still runs' ($r.Code -eq 0 -and $r.Ran -eq '--take-over' -and (Test-Path "$oldApp\$oldExe") -and
        (Test-Path "$oldApp\restic.exe") -and (Test-Path "$menu\$oldName.lnk")) (Get-ChildItem "$local\Programs" -Recurse)
    Start-Trial $remove | Out-Null
    Remove-Item -LiteralPath $oldApp -Recurse -Force -Confirm:$false
    Remove-Item -LiteralPath "$menu\$oldName.lnk" -Confirm:$false

    Start-Trial $renamed | Out-Null
    Remove-Item -LiteralPath "$oldApp\$oldExe" -Confirm:$false
    $r = Start-Trial $newer
    Confirm-That 'does the same where the old program is gone' ($r.Code -eq 0 -and $r.Ran -eq '--take-over' -and (Test-Path "$app\$exe") -and
        -not (Test-Path $oldApp) -and -not (Test-Path "$menu\$oldName.lnk")) (Get-ChildItem "$local\Programs" -Recurse)
    Start-Trial $remove | Out-Null

    $chosen = "$person\Tools\Backup"
    Start-Trial $renamed -With "/DIR=`"$chosen`"" | Out-Null
    $r = Start-Trial $newer
    Confirm-That 'stays in a folder that somebody chose' ($r.Code -eq 0 -and $r.Ran -eq '--take-over' -and (Test-Path "$chosen\$exe") -and
        (Test-Path "$chosen\restic.exe") -and -not (Test-Path "$chosen\$oldExe") -and -not (Test-Path $app)) (Get-ChildItem $chosen)
    $r = Start-Trial "$chosen\unins000.exe"
    Confirm-That 'and can be removed from there' ($r.Code -eq 0 -and -not (Test-Path $chosen) -and -not $r.Version) $r
} finally {
    foreach ($u in $remove, "$oldApp\unins000.exe", "$person\Tools\Backup\unins000.exe") {
        if (Test-Path $u) { Start-Trial $u | Out-Null }
    }
    foreach ($k in $key, $theirKey) {
        if (Test-Path -LiteralPath $k) { Remove-Item -LiteralPath $k -Recurse -Confirm:$false }
    }
    Remove-Item -LiteralPath $trial -Recurse -Force -Confirm:$false -ErrorAction Continue
}
if ($wrong) { throw "$wrong of it went wrong" }
Write-Host 'All of it is as it should be.'
