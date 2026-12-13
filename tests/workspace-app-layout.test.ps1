#requires -Version 5.1
$ErrorActionPreference = 'Stop'
$workspace = Split-Path -Parent $PSScriptRoot
. (Join-Path $workspace 'tools/workspace-layout.ps1')
$migrate = Join-Path $workspace 'tools/migrate-workspace-app.ps1'
$run = Join-Path $workspace ('.cache/tests/workspace-app/' + [guid]::NewGuid().ToString('N').Substring(0,12))
[void](New-Item -ItemType Directory -Path $run -Force)
$script:passed = 0
$fixtureActivity = @{ running=$false }
function Get-CimInstance {
    [CmdletBinding()]
    param([string]$ClassName,[string]$Filter)
    if ($ClassName -cne 'Win32_Process' -or $Filter -notlike '*MihomoLite.exe*') { throw 'Unexpected fixture process query.' }
    if ($fixtureActivity.running) { return [pscustomobject]@{Name='MihomoLite.exe';ProcessId=-1} }
}
function Assert-Case([bool]$Condition, [string]$Message) {
    if (-not $Condition) { throw $Message }
    $script:passed++
    Write-Output ('PASS: ' + $Message)
}
function Assert-Refused([scriptblock]$Action, [string]$Reason) {
    $message = ''
    try { & $Action | Out-Null } catch { $message = $_.Exception.Message }
    Assert-Case ($message -match $Reason) "Refuses $Reason ($message)"
}
function Get-Hash([string]$Path) { return (Get-FileHash -LiteralPath $Path -Algorithm SHA256).Hash.ToLowerInvariant() }
function New-Fixture([string]$Name) {
    $path = Join-Path $run $Name
    foreach ($dir in @('data/empty','runtime','logs','tun-update','release')) { [void](New-Item -ItemType Directory -Path (Join-Path $path $dir) -Force) }
    foreach ($file in @('MihomoLite.exe','launcher.json','data/test.txt','runtime/mihomo.exe','logs/session.log','tun-update/check.txt')) {
        [IO.File]::WriteAllText((Join-Path $path $file), ('synthetic inert data: ' + $file))
    }
    [IO.File]::WriteAllText((Join-Path $path '.gitignore'), '/app/')
    $sha256 = Get-Hash (Join-Path $path 'MihomoLite.exe')
    $version = '0.0.1'; $id = $version + '-' + $sha256.Substring(0,12)
    $zip = 'MihomoLite-v' + $id + '-win-x64.zip'
    $zipPath = Join-Path $path ('release/' + $zip)
    [IO.File]::WriteAllText($zipPath,'inert digest-only artifact fixture')
    $zipHash = Get-Hash $zipPath
    $size = (Get-Item -LiteralPath (Join-Path $path 'MihomoLite.exe')).Length
    $current = [ordered]@{schemaVersion=1;version=$version;buildId=$id;binary=[ordered]@{path='MihomoLite.exe';sha256=$sha256;size=$size};release=@{path='release/'+$zip;manifest='release/current.json';sha256=$zipHash}}
    $release = [ordered]@{schemaVersion=1;version=$version;buildId=$id;binary=@{path='MihomoLite/MihomoLite.exe';sha256=$sha256;size=$size};artifact=@{path=$zip;sha256=$zipHash;size=(Get-Item -LiteralPath $zipPath).Length}}
    [IO.File]::WriteAllText((Join-Path $path 'CURRENT.json'), ($current | ConvertTo-Json -Depth 8))
    [IO.File]::WriteAllText((Join-Path $path 'release/current.json'), ($release | ConvertTo-Json -Depth 8))
    return @{path=$path;sha=$sha256;zipPath=$zipPath;zipHash=$zipHash;currentHash=(Get-Hash (Join-Path $path 'CURRENT.json'))}
}
function Confirm-Unmoved($Fixture) {
    $path = $Fixture.path
    Assert-Case ((Test-Path -LiteralPath (Join-Path $path 'MihomoLite.exe')) -and -not (Test-Path -LiteralPath (Join-Path $path 'app')) -and
        (Get-Hash (Join-Path $path 'CURRENT.json')) -ceq $Fixture.currentHash -and (Get-Hash $Fixture.zipPath) -ceq $Fixture.zipHash) 'Original launcher path, manifest and ZIP remain unchanged'
}

$f = New-Fixture 'success'
$before = & $migrate -WorkspaceRoot $f.path -ExpectedLauncherSha256 $f.sha
Assert-Case ($before.status -ceq 'planned' -and $before.moves.Count -eq 6 -and -not (Test-Path -LiteralPath (Join-Path $f.path 'archive'))) 'Preview is read-only with an exclusive six-item plan'
$result = & $migrate -WorkspaceRoot $f.path -ExpectedLauncherSha256 $f.sha -Apply
Assert-Case ($result.status -ceq 'verified' -and (Test-Path -LiteralPath (Join-Path $result.evidence 'committed.json'))) 'Same-volume migration commits and retains the move record'
Assert-Case (-not @($result.moves | Where-Object { (Test-Path -LiteralPath $_.source) -or -not (Test-Path -LiteralPath $_.destination) }).Count) 'No duplicate old runtime paths remain'
Assert-Case ((Test-Path -LiteralPath (Join-Path $f.path 'app/data/empty') -PathType Container) -and (Get-Hash (Join-Path $f.path 'app/MihomoLite.exe')) -ceq $f.sha) 'Empty directories and exact launcher bytes survive'
$after = [IO.File]::ReadAllText((Join-Path $f.path 'CURRENT.json'))
$original = [IO.File]::ReadAllText((Join-Path $result.evidence 'CURRENT.before.json'))
Assert-Case ($after.Replace('app/MihomoLite.exe','MihomoLite.exe') -ceq $original -and (Get-Hash $f.zipPath) -ceq $f.zipHash) 'Only the launcher path changes in CURRENT; ZIP stays unchanged'
Assert-Case ((Get-Hash (Join-Path $f.path 'app/release/current.json')) -ceq (Get-Hash (Join-Path $f.path 'release/current.json'))) 'App retains the exact public controlled identity'
$appLayout = Get-WorkspaceDailyLayout $f.path
Assert-WorkspaceCurrentLayout $f.path $appLayout
Assert-Case ($appLayout.binary -ceq 'app/MihomoLite.exe' -and $appLayout.core -ceq 'app/runtime/mihomo.exe') 'Workspace tools select app paths without root fallback'
[IO.File]::WriteAllText((Join-Path $f.path 'launcher.json'), 'ambiguous old fixture path')
Assert-Refused { Get-WorkspaceDailyLayout $f.path } 'Mixed daily layouts'

$f = New-Fixture 'active'
$fixtureActivity.running = $true
try { Assert-Refused { & $migrate -WorkspaceRoot $f.path -ExpectedLauncherSha256 $f.sha -Apply } 'is running' } finally { $fixtureActivity.running = $false }
Confirm-Unmoved $f
$f = New-Fixture 'dpapi'
[IO.File]::WriteAllText((Join-Path $f.path 'data/proxy-recovery.dat'), 'inert DPAPI marker')
Assert-Refused { & $migrate -WorkspaceRoot $f.path -ExpectedLauncherSha256 $f.sha -Apply } 'requires review.*proxy-recovery'
Confirm-Unmoved $f
$f = New-Fixture 'occupied'
$handle = [IO.File]::Open((Join-Path $f.path 'data/test.txt'),'Open','Read','Read')
try { Assert-Refused { & $migrate -WorkspaceRoot $f.path -ExpectedLauncherSha256 $f.sha -Apply } 'Cannot fully read or verify data' } finally { $handle.Dispose() }
Confirm-Unmoved $f
$f = New-Fixture 'pending'
[void](New-Item -ItemType Directory -Path (Join-Path $f.path 'archive/layout-migrations') -Force)
[IO.File]::WriteAllText((Join-Path $f.path 'archive/layout-migrations/pending.json'), '{}')
Assert-Refused { & $migrate -WorkspaceRoot $f.path -ExpectedLauncherSha256 $f.sha -Apply } 'migration is pending'
Confirm-Unmoved $f

# Inject a failure in a private copy of the script, after the new manifest is
# installed but before the launcher is again executable. No registry branch runs.
$f = New-Fixture 'rollback'
$scriptText = [IO.File]::ReadAllText($migrate)
$needle = '        Move-MigrationEntry $hiddenExe $plan[0].destination $false'
if (([regex]::Matches($scriptText,[regex]::Escape($needle))).Count -ne 1) { throw 'Missing unique fixture interruption point.' }
$injected = Join-Path $run 'migrate-failure-fixture.ps1'
[IO.File]::WriteAllText($injected, $scriptText.Replace($needle, '        throw ''test interruption before entry reveal'''))
[IO.File]::Copy((Join-Path $workspace 'tools/workspace-layout.ps1'), (Join-Path $run 'workspace-layout.ps1'))
Assert-Refused { & $injected -WorkspaceRoot $f.path -ExpectedLauncherSha256 $f.sha -Apply } 'rolled back.*test interruption'
Confirm-Unmoved $f
Assert-Case ((Test-Path -LiteralPath (Join-Path $f.path 'data/test.txt')) -and -not (Test-Path -LiteralPath (Join-Path $f.path 'archive/layout-migrations/pending.json'))) 'Rollback returns the runtime and archives the pending marker'
Write-Output ('RESULT: {0} passed; synthetic fixtures: {1}' -f $script:passed,$run)
