#requires -Version 5.1
[CmdletBinding()]
param(
    [switch]$SkipTests,
    [switch]$Promote,
    [string]$NodePath,
    [string]$TunReleasePublicKeyBase64,
    [switch]$PassThru,
    [ValidatePattern('\A[0-9a-fA-F]{64}\z')]
    [string]$ExpectedLauncherSha256
)
$ErrorActionPreference = 'Stop'

function Get-WorkspacePath {
    param([string]$Relative)
    $path = [IO.Path]::GetFullPath((Join-Path $script:Workspace $Relative))
    $prefix = $script:Workspace.TrimEnd('\') + '\'
    if ($path -ne $script:Workspace -and -not $path.StartsWith($prefix, [StringComparison]::OrdinalIgnoreCase)) { throw "Path escapes workspace: $Relative" }
    $cursor = $path
    while ($cursor) {
        if (Test-Path -LiteralPath $cursor) {
            $item = Get-Item -LiteralPath $cursor -Force
            if (($item.Attributes -band [IO.FileAttributes]::ReparsePoint) -ne 0) { throw "Reparse point is not allowed: $cursor" }
        }
        if ($cursor -eq $script:Workspace) { break }
        $cursor = [IO.Path]::GetDirectoryName($cursor)
    }
    return $path
}
function New-WorkspaceDirectory {
    param([string]$Relative, [switch]$Exclusive)
    $path = Get-WorkspacePath $Relative
    if ($Exclusive -and (Test-Path -LiteralPath $path)) { throw "Output already exists: $path" }
    if (-not (Test-Path -LiteralPath $path)) { New-Item -ItemType Directory -Path $path -Force | Out-Null }
    if (-not (Get-Item -LiteralPath $path).PSIsContainer) { throw "Not a directory: $path" }
    return $path
}
function Get-FileRecord {
    param([string]$Path, [string]$Relative)
    $item = Get-Item -LiteralPath $Path -Force
    if ($item.PSIsContainer) { throw "Expected a regular file: $Path" }
    return [ordered]@{ path=$Relative.Replace('\','/'); sha256=(Get-FileHash -LiteralPath $Path -Algorithm SHA256).Hash.ToLowerInvariant(); size=[long]$item.Length }
}
function Get-SafeFiles {
    param([string]$Directory)
    foreach ($item in (Get-ChildItem -LiteralPath $Directory -Force | Sort-Object Name)) {
        $relative = $item.FullName.Substring($script:Workspace.Length + 1)
        $safe = Get-WorkspacePath $relative
        if ($item.PSIsContainer) { Get-SafeFiles $safe } else { $safe }
    }
}
function Get-SourceManifest {
    $paths = @('go.mod','go.sum','build.ps1','tools/package.ps1','tools/build-metrics.ps1','tools/workspace-layout.ps1','tools/build-release.ps1','tools/release-geodata.ps1','tools/prepare-geodata.ps1','tools/check-workspace.ps1','tests/build-pipeline.test.ps1','tests/package-pipeline.test.ps1','tests/release-geodata.test.ps1','tests/maintenance-safety.test.ps1','tests/package-geodata.test.ps1','tests/workspace-constraints.test.ps1','tests/opt005007008-ui.test.cjs','tests/home-theme-ui.test.cjs','tests/tray-card.test.cjs','tests/fixtures/home-preview-opt039.html','tests/runtime-settings.test.cjs','tests/profile-controls.test.cjs','tests/rule-selection.test.cjs','tests/unified-proxy-ui.test.cjs','tests/draft-protection.test.cjs','tests/frontend-harness.cjs','tests/browser-drafts-smoke.cjs','tests/browser-optimizations-smoke.cjs','tests/browser-connection-share-smoke.cjs','tests/browser-opt005007008-smoke.cjs','tools/update-version-resource.py')
    # Newly introduced release inputs are optional only for older isolated source fixtures.
    # A complete current checkout records every present key script/test/workflow without rerunning Go.
    $releasePaths = @('tools/release-resource-cache.ps1','tests/release-resource-cache.test.ps1','tools/migrate-workspace-app.ps1','tests/workspace-app-layout.test.ps1','tools/build-ci-release.ps1','tools/publish-github-release.ps1','tools/release-download.ps1','tools/release-components.ps1','tools/prepare-release-components.ps1','tools/release-notices.ps1','tools/prepare-release-notices.ps1','tests/ci-release-policy.test.ps1','tests/ci-release.test.ps1','tests/github-release.test.ps1','tests/release-components.test.ps1','tests/release-notices.test.ps1','tests/release-notices-transport.test.ps1','tests/release-notices-archive.test.ps1','.github/workflows/release.yml','docs/THIRD-PARTY.md')
    foreach ($relative in $releasePaths) { if (Test-Path -LiteralPath (Get-WorkspacePath $relative) -PathType Leaf) { $paths += $relative } }
    $files = @($paths | ForEach-Object { Get-WorkspacePath $_ }) + @(Get-SafeFiles (Get-WorkspacePath 'cmd/mihomolite'))
    return @($files | Sort-Object -Unique | ForEach-Object { Get-FileRecord -Path $_ -Relative ($_.Substring($script:Workspace.Length + 1)) })
}
function Assert-SourceUnchanged {
    param($Records)
    foreach ($record in $Records) {
        $path = Get-WorkspacePath $record.path
        $actual = Get-FileRecord $path $record.path
        if ($actual.sha256 -ne $record.sha256 -or $actual.size -ne $record.size) { throw "Source changed during build: $($record.path)" }
    }
    $now = @(Get-SourceManifest)
    if ($now.Count -ne @($Records).Count) { throw 'Source file set changed during build.' }
}
function Write-JsonAtomic {
    param([string]$Path, $Value)
    $relative = $Path.Substring($script:Workspace.Length + 1)
    $safe = Get-WorkspacePath $relative
    $temp = Get-WorkspacePath ($relative + '.tmp-' + [guid]::NewGuid().ToString('N'))
    [IO.File]::WriteAllText($temp, ($Value | ConvertTo-Json -Depth 16) + "`r`n", (New-Object Text.UTF8Encoding($false)))
    if (Test-Path -LiteralPath $safe) { [IO.File]::Replace($temp, $safe, [Management.Automation.Language.NullString]::Value) } else { [IO.File]::Move($temp, $safe) }
}
function Invoke-CheckedNative {
    param([string]$Executable, [string[]]$Arguments, [string]$LogPath, [switch]$Quiet)
    $oldPreference = $ErrorActionPreference
    try {
        $ErrorActionPreference = 'Continue'
        & $Executable @Arguments 2>&1 | Tee-Object -FilePath $LogPath | ForEach-Object { if (-not $Quiet) { Write-Host $_ } }
        $code = $LASTEXITCODE
    } finally { $ErrorActionPreference = $oldPreference }
    if ($code -ne 0) { throw "Native command failed (exit $code): $Executable $($Arguments -join ' ')" }
}
function Write-GoTestFailureLog {
    param([string]$Path, [int]$MaxLines = 200)
    if (-not (Test-Path -LiteralPath $Path -PathType Leaf)) { return }
    $failedTests = New-Object 'System.Collections.Generic.HashSet[string]'
    $outputByTest = @{}
    $packageLines = New-Object 'System.Collections.Generic.List[string]'
    foreach ($line in [IO.File]::ReadLines($Path)) {
        if ([string]::IsNullOrWhiteSpace($line)) { continue }
        try {
            $event = $line | ConvertFrom-Json
        } catch {
            $packageLines.Add($line)
            continue
        }
        if ($event.Test) {
            if ($event.Action -eq 'output' -and $null -ne $event.Output) {
                if (-not $outputByTest.ContainsKey($event.Test)) {
                    $outputByTest[$event.Test] = New-Object 'System.Collections.Generic.List[string]'
                }
                $outputByTest[$event.Test].Add(([string]$event.Output).TrimEnd("`r","`n"))
            } elseif ($event.Action -eq 'fail') {
                $null = $failedTests.Add([string]$event.Test)
            }
        } elseif ($event.Action -eq 'output' -and $null -ne $event.Output) {
            $text = ([string]$event.Output).TrimEnd("`r","`n")
            if ($text -and $text -notmatch '^(PASS|ok\s+)') { $packageLines.Add($text) }
        }
    }
    $printed = 0
    if ($failedTests.Count -gt 0) {
        $sorted = @($failedTests | Sort-Object)
        Write-Host ('Failed Go tests ({0}): {1}' -f $sorted.Count, ($sorted -join ', '))
        foreach ($name in $sorted) {
            if ($outputByTest.ContainsKey($name)) {
                foreach ($outLine in $outputByTest[$name]) {
                    if ($printed -ge $MaxLines) { Write-Host '... (failure output truncated)'; return }
                    Write-Host $outLine
                    $printed++
                }
            }
        }
    } elseif ($packageLines.Count -gt 0) {
        Write-Host 'Go test package output:'
        foreach ($outLine in $packageLines) {
            if ($printed -ge $MaxLines) { Write-Host '... (failure output truncated)'; return }
            Write-Host $outLine
            $printed++
        }
    }
}
function Write-NodeTestFailureLog {
    param([string]$Path, [int]$MaxLines = 120)
    if (-not (Test-Path -LiteralPath $Path -PathType Leaf)) { return }
    $lines = @([IO.File]::ReadLines($Path))
    if ($lines.Count -eq 0) { return }
    $start = [math]::Max(0, $lines.Count - $MaxLines)
    Write-Host ("Node test failure tail ({0}):" -f [IO.Path]::GetFileName($Path))
    for ($k = $start; $k -lt $lines.Count; $k++) { Write-Host $lines[$k] }
}
function Assert-ReleaseBuildInfo {
    param([string[]]$Info)
    $text = $Info -join "`n"
    if ($text -match '(?m)^\s*build\s+-tags(?:=|\s)' -or $text -match 'isolatedtest') { throw 'Tagged/debug binary cannot be promoted.' }
    foreach ($setting in @('GOOS=windows','GOARCH=amd64','CGO_ENABLED=0','-trimpath=true')) {
        if ($text -notmatch ('(?m)^\s*build\s+' + [regex]::Escape($setting) + '\s*$')) { throw "Missing release build setting: $setting" }
    }
}
function Assert-PromotionPackageAvailable {
    param([string]$Version, [string]$BinaryHash)
    $name = 'release/MihomoLite-v' + $Version + '-' + $BinaryHash.Substring(0,12) + '-win-x64.zip'
    if (Test-Path -LiteralPath (Get-WorkspacePath $name)) { throw 'Promotion refused: this launcher-hash package already exists; no current entry has been replaced.' }
}
function Assert-PromotionIdle {
    param([string]$RootBinary)
    $processes = @(Get-CimInstance -ClassName Win32_Process -ErrorAction Stop)
    foreach ($process in $processes) {
        if ($process.Name -ieq 'mihomo.exe') { throw "Promotion refused: mihomo is running (PID $($process.ProcessId))." }
        if ($process.Name -ieq 'MihomoLite.exe') {
            if (-not $process.ExecutablePath) { throw "Promotion refused: cannot resolve launcher PID $($process.ProcessId)." }
            $path = [IO.Path]::GetFullPath([string]$process.ExecutablePath)
            if ($path -ieq $RootBinary) { throw "Promotion refused: root launcher is running (PID $($process.ProcessId))." }
        }
    }
}

function Get-PromotionRecord {
    param([string]$Relative)
    $path = Get-WorkspacePath $Relative
    if (Test-Path -LiteralPath $path) { Get-FileRecord $path $Relative }
}
function Test-PromotionRecord {
    param($Actual, $Expected)
    if ($null -eq $Actual -or $null -eq $Expected) { return ($null -eq $Actual -and $null -eq $Expected) }
    return ($Actual.sha256 -ceq $Expected.sha256 -and $Actual.size -eq $Expected.size)
}
function Set-PromotionFile {
    param([string]$Target, [string]$Staged, $Before)
    $dest = Get-WorkspacePath $Target
    $source = Get-WorkspacePath $Staged
    if (-not (Test-PromotionRecord (Get-PromotionRecord $Target) $Before)) { throw "Promotion target changed before replacement: $Target" }
    if ($null -eq $Before) { [IO.File]::Move($source, $dest) }
    else { [IO.File]::Replace($source, $dest, [Management.Automation.Language.NullString]::Value) }
}
function Restore-PendingPromotion {
    $pending = Get-WorkspacePath 'archive/promotions/pending.json'
    if (-not (Test-Path -LiteralPath $pending)) { return }
    $journal = [IO.File]::ReadAllText($pending) | ConvertFrom-Json
    if ($journal.schemaVersion -ne 1 -or $journal.archive -cnotmatch '\Aarchive/promotions/[0-9]{8}T[0-9]{9}Z-[a-f0-9]{8}\z' -or
        $journal.buildManifest -cnotmatch '\A\.cache/build/[A-Za-z0-9.-]+/build\.json\z') { throw 'Invalid pending promotion journal; automatic rollback refused.' }
    $dailyBinary = (Get-WorkspaceDailyLayout $script:Workspace).binary
    if ($journal.candidateBinary.path -cne $dailyBinary -or ($journal.previousBinary -and $journal.previousBinary.path -cne $dailyBinary)) {
        throw 'Pending promotion target does not match the daily layout; automatic rollback refused.'
    }
    $entries = @(
        @{name=$dailyBinary;archiveName='MihomoLite.exe';previous=$journal.previousBinary;candidate=$journal.candidateBinary},
        @{name='CURRENT.json';archiveName='CURRENT.json';previous=$journal.previousCurrent;candidate=$journal.candidateCurrent}
    )
    $archivedJournal = Get-WorkspacePath ($journal.archive + '/rolled-back.json')
    $rootBinary = Get-WorkspacePath $dailyBinary
    # Verify both recovery copies and refuse to overwrite either file if its contents are unknown.
    foreach ($entry in $entries) {
        $entry.backup = $journal.archive + '/' + $entry.archiveName
        if ($entry.candidate.sha256 -cnotmatch '\A[a-f0-9]{64}\z' -or $null -eq $entry.candidate.size -or
            -not (Test-PromotionRecord (Get-PromotionRecord $entry.backup) $entry.previous)) {
            throw "Invalid promotion recovery copy or metadata for $($entry.name)."
        }
        $entry.actual = Get-PromotionRecord $entry.name
        if ($entry.actual -and -not (Test-PromotionRecord $entry.actual $entry.previous) -and -not (Test-PromotionRecord $entry.actual $entry.candidate)) {
            throw "Promotion target contains unrecognized bytes; rollback refused: $($entry.name)"
        }
    }
    foreach ($entry in $entries) {
        if (Test-PromotionRecord $entry.actual $entry.previous) { continue }
        Assert-PromotionIdle $rootBinary
        $temp = $journal.archive + '/rollback-' + [guid]::NewGuid().ToString('N') + '-' + $entry.archiveName
        if ($entry.previous) {
            [IO.File]::Copy((Get-WorkspacePath $entry.backup), (Get-WorkspacePath $temp))
            if (-not (Test-PromotionRecord (Get-PromotionRecord $temp) $entry.previous)) { throw "Promotion recovery staging changed: $($entry.name)" }
        }
        if ($entry.previous) { Set-PromotionFile $entry.name $temp $entry.actual }
        else {
            if (-not (Test-PromotionRecord (Get-PromotionRecord $entry.name) $entry.actual)) { throw "Promotion target changed before rollback: $($entry.name)" }
            [IO.File]::Move((Get-WorkspacePath $entry.name), (Get-WorkspacePath $temp))
        }
    }
    foreach ($entry in $entries) {
        if (-not (Test-PromotionRecord (Get-PromotionRecord $entry.name) $entry.previous)) { throw "Promotion rollback did not restore $($entry.name)." }
    }
    $buildPath = Get-WorkspacePath $journal.buildManifest
    $rollbackRecord = [ordered]@{status='rolled-back';archive=$journal.archive;recordedAt=[datetime]::UtcNow.ToString('o')}
    if (Test-Path -LiteralPath $buildPath -PathType Leaf) {
        $buildRecord = [IO.File]::ReadAllText($buildPath) | ConvertFrom-Json
        if ($buildRecord.binary.sha256 -ne $journal.candidateBinary.sha256) { throw 'The interrupted build manifest no longer describes the promotion candidate.' }
        $buildRecord.promotion = $rollbackRecord
        Write-JsonAtomic $buildPath $buildRecord
    }
    [IO.File]::Move($pending, $archivedJournal)
    return $rollbackRecord
}

$script:Workspace = [IO.Path]::GetFullPath($PSScriptRoot).TrimEnd('\')
$previousLocation = Get-Location
$environmentNames = @('GOCACHE','GOMODCACHE','GOPATH','GOOS','GOARCH','GOAMD64','CGO_ENABLED','GOFLAGS','GOENV','GOWORK','GOTOOLCHAIN','GOPROXY','GOSUMDB','TEMP','TMP','NODE_OPTIONS','NODE_PATH')
# Inherited opt-in integration/probe variables must never turn default tests into real proxy/window tests.
$applicationEnvironmentNames = @([Environment]::GetEnvironmentVariables('Process').Keys | Where-Object { ([string]$_).StartsWith('MIHOMOLITE_', [StringComparison]::OrdinalIgnoreCase) })
$environmentNames = @($environmentNames + $applicationEnvironmentNames | Sort-Object -Unique)
$previousEnvironment = @{}
foreach ($name in $environmentNames) { $previousEnvironment[$name] = [Environment]::GetEnvironmentVariable($name, 'Process') }
$manifest = $null
$manifestPath = $null
$promotionLock = $null
$metrics = $null; $metricsClock = $null; $activeStage = $null
try {
    Set-Location -LiteralPath $script:Workspace
    foreach ($name in $applicationEnvironmentNames) { [Environment]::SetEnvironmentVariable($name, $null, 'Process') }
    $env:NODE_OPTIONS = ''; $env:NODE_PATH = ''
    if ($env:OS -ne 'Windows_NT') { throw 'This release build requires Windows.' }
    if ($SkipTests -and $Promote) { throw '-Promote is forbidden with -SkipTests.' }
    if ($ExpectedLauncherSha256 -and -not $Promote) { throw '-ExpectedLauncherSha256 requires -Promote.' }
    . (Get-WorkspacePath 'tools/build-metrics.ps1')
    $metrics = New-BuildMetrics; $metricsClock = [Diagnostics.Stopwatch]::StartNew()
    $activeStage = Start-BuildStage $metrics 'prepare'
    if ($Promote) {
        $null = New-WorkspaceDirectory 'archive/promotions'
        $promotionLock = [IO.File]::Open((Get-WorkspacePath 'archive/promotions/promotion.lock'), 'OpenOrCreate', 'ReadWrite', 'None')
        . (Get-WorkspacePath 'tools/workspace-layout.ps1')
        $layout = Get-WorkspaceDailyLayout $script:Workspace
        $dailyBinary = $layout.binary
        Assert-PromotionIdle (Get-WorkspacePath $dailyBinary)
        Restore-PendingPromotion
        Assert-WorkspaceCurrentLayout $script:Workspace $layout
        if ($layout.prefix -and -not (Test-Path -LiteralPath (Get-WorkspacePath 'app/release/current.json') -PathType Leaf)) {
            throw 'Migrated app/ is missing its controlled release identity; promotion refused.'
        }
    }
    $goCommand = Get-Command go -CommandType Application -ErrorAction SilentlyContinue | Select-Object -First 1
    if (-not $goCommand) { throw 'Go 1.23 or newer must be installed; no network/toolchain download is performed.' }
    $go = $goCommand.Source
    $versionSource = [IO.File]::ReadAllText((Get-WorkspacePath 'cmd/mihomolite/types.go'))
    $versionMatch = [regex]::Match($versionSource, '(?m)^const AppVersion = "([0-9]+\.[0-9]+\.[0-9]+)"\s*$')
    if (-not $versionMatch.Success) { throw 'Cannot determine AppVersion from source.' }
    $version = $versionMatch.Groups[1].Value
    $timestamp = [datetime]::UtcNow.ToString('yyyyMMddTHHmmssfffZ')
    $buildId = $version + '-' + $timestamp
    $outputRelative = '.cache/build/' + $buildId
    $output = New-WorkspaceDirectory $outputRelative -Exclusive
    $binaryPath = Get-WorkspacePath ($outputRelative + '/MihomoLite.exe')
    $manifestPath = Get-WorkspacePath ($outputRelative + '/build.json')
    $testDirectory = New-WorkspaceDirectory ('.cache/tests/' + $buildId) -Exclusive
    $env:GOCACHE = New-WorkspaceDirectory '.cache/toolchain/gobuild'
    $env:GOMODCACHE = New-WorkspaceDirectory '.cache/toolchain/gomod'
    $env:GOPATH = New-WorkspaceDirectory '.cache/toolchain/gopath'
    $env:GOOS = 'windows'; $env:GOARCH = 'amd64'; $env:GOAMD64 = 'v1'; $env:CGO_ENABLED = '0'
    $env:GOFLAGS = ''; $env:GOENV = 'off'; $env:GOWORK = 'off'; $env:GOTOOLCHAIN = 'local'; $env:GOPROXY = 'off'; $env:GOSUMDB = 'off'
    $env:TEMP = $testDirectory; $env:TMP = $testDirectory
    $sourceManifest = @(Get-SourceManifest)
    Stop-BuildStage $activeStage; $activeStage = $null
    $testEntries = @(
        [ordered]@{name='go test ./cmd/mihomolite';status='pending'},
        [ordered]@{name='tests/runtime-settings.test.cjs';status='pending'},
        [ordered]@{name='tests/profile-controls.test.cjs';status='pending'},
        [ordered]@{name='tests/rule-selection.test.cjs';status='pending'},
        [ordered]@{name='tests/unified-proxy-ui.test.cjs';status='pending'},
        [ordered]@{name='tests/draft-protection.test.cjs';status='pending'},
        [ordered]@{name='tests/opt005007008-ui.test.cjs';status='pending'},
        [ordered]@{name='tests/home-theme-ui.test.cjs';status='pending'},
        [ordered]@{name='tests/tray-card.test.cjs';status='pending'}
    )
    $manifest = [ordered]@{schemaVersion=1;version=$version;buildId=$buildId;status='started';binary=$null;sourceManifest=$sourceManifest;tests=[ordered]@{status='pending';entries=$testEntries;summary=[ordered]@{go=$null;node=@()}};timings=$metrics;provenance='source-build';sourceVerified=$false;createdAt=[datetime]::UtcNow.ToString('o');buildSettings=[ordered]@{GOOS='windows';GOARCH='amd64';GOAMD64='v1';CGO_ENABLED='0';trimpath=$true;ldflags='-s -w -H=windowsgui';tags=@();offline=$true};promotion=$null}
    Write-JsonAtomic $manifestPath $manifest
    if ($SkipTests) {
        $manifest.tests.status = 'skipped'
        foreach ($entry in $testEntries) { $entry.status = 'skipped' }
    } else {
        if ($NodePath) {
            $node = [IO.Path]::GetFullPath($NodePath)
            if (-not (Test-Path -LiteralPath $node -PathType Leaf)) { throw "Explicit -NodePath does not exist: $node" }
        } else {
            $nodeCommand = Get-Command node -CommandType Application -ErrorAction SilentlyContinue | Select-Object -First 1
            if (-not $nodeCommand) { throw 'Node.js is required for regression tests. Install it or supply -NodePath; tests are never silently skipped.' }
            $node = $nodeCommand.Source
        }
        $manifest.tests.status = 'running'
        for ($i = 0; $i -lt $testEntries.Count; $i++) {
            $entry = $testEntries[$i]; $entry.status = 'running'
            Write-JsonAtomic $manifestPath $manifest
            try {
                $activeStage = Start-BuildStage $metrics $entry.name
                if ($i -eq 0) {
                    $goLog = Join-Path $output 'go-test.jsonl'
                    try {
                        Invoke-CheckedNative $go @('test','-json','./cmd/mihomolite') $goLog -Quiet
                    } catch {
                        Write-GoTestFailureLog $goLog
                        throw
                    }
                    $summary = Get-GoRegressionSummary $goLog
                    $manifest.tests.summary.go = $summary
                    $summaryText = 'Go: {0} top-level PASS, {1} subtests PASS, {2} top-level SKIP; package {3:N3}s; cached={4}' -f $summary.topLevelPassed,$summary.subtestsPassed,$summary.topLevelSkipped,$summary.elapsedSeconds,$summary.cached
                    [IO.File]::WriteAllText((Join-Path $output 'go-test.log'), $summaryText + [Environment]::NewLine, (New-Object Text.UTF8Encoding($false)))
                    Write-Host $summaryText
                } else {
                    $nodeLog = Join-Path $output ('node-test-' + $i + '.log')
                    try {
                        Invoke-CheckedNative $node @('--test','--test-reporter=tap',$entry.name) $nodeLog -Quiet
                    } catch {
                        Write-NodeTestFailureLog $nodeLog
                        throw
                    }
                    $summary = Get-NodeRegressionSummary $nodeLog
                    $summary.name = $entry.name
                    $manifest.tests.summary.node += $summary
                    Write-Host ('Node: {0}: {1} PASS, {2} SKIP' -f $entry.name,$summary.passed,$summary.skipped)
                }
                Stop-BuildStage $activeStage; $activeStage = $null
                $entry.status = 'passed'
            } catch { $entry.status = 'failed'; $manifest.tests.status = 'failed'; throw }
        }
        $manifest.tests.status = 'passed'
    }
    Assert-SourceUnchanged $sourceManifest
    $activeStage = Start-BuildStage $metrics 'compile'
    $appLinkFlags = '-s -w -H=windowsgui'
    if ($TunReleasePublicKeyBase64) {
        if ($TunReleasePublicKeyBase64 -notmatch '^[A-Za-z0-9+/]{43}=$' -or [Convert]::FromBase64String($TunReleasePublicKeyBase64).Length -ne 32) { throw 'TUN release public key must be canonical Base64 for 32 bytes.' }
        $appLinkFlags += " -X main.tunReleasePublicKeyBase64=$TunReleasePublicKeyBase64"
    }
    $manifest.buildSettings.ldflags = $appLinkFlags
    Invoke-CheckedNative $go @('build','-trimpath','-ldflags',$appLinkFlags,'-o',$binaryPath,'./cmd/mihomolite') (Join-Path $output 'go-build.log')
    Stop-BuildStage $activeStage
    $activeStage = Start-BuildStage $metrics 'verify-build'
    $info = @(& $go version -m $binaryPath 2>&1 | ForEach-Object { [string]$_ })
    if ($LASTEXITCODE -ne 0) { throw 'Cannot inspect built binary with go version -m.' }
    Assert-ReleaseBuildInfo $info
    Assert-SourceUnchanged $sourceManifest
    $resourceVersion = (Get-Item -LiteralPath $binaryPath).VersionInfo.FileVersion
    if ($resourceVersion -ne $version) { throw "Binary resource version '$resourceVersion' differs from AppVersion '$version'; no source/resource versions are rewritten." }
    $manifest.binary = Get-FileRecord $binaryPath ($outputRelative + '/MihomoLite.exe')
    $manifest.buildInfo = $info
    $manifest.sourceVerified = $true
    $manifest.status = 'built'
    Stop-BuildStage $activeStage; $activeStage = $null
    Write-JsonAtomic $manifestPath $manifest
    if ($Promote) {
        if ($manifest.tests.status -ne 'passed') { throw 'Only a tested build can be promoted.' }
        if ($ExpectedLauncherSha256 -and $manifest.binary.sha256 -cne $ExpectedLauncherSha256.ToLowerInvariant()) {
            throw 'Promotion refused: built launcher SHA-256 does not match the verified payload; daily files were not replaced.'
        }
        Assert-PromotionPackageAvailable $version $manifest.binary.sha256
        $activeStage = Start-BuildStage $metrics 'promote'
        $rootBinary = Get-WorkspacePath $dailyBinary
        Assert-PromotionIdle $rootBinary
        $promotionStamp = [datetime]::UtcNow.ToString('yyyyMMddTHHmmssfffZ') + '-' + [guid]::NewGuid().ToString('N').Substring(0,8)
        $archiveRelative = 'archive/promotions/' + $promotionStamp
        $null = New-WorkspaceDirectory $archiveRelative -Exclusive
        $pendingPath = Get-WorkspacePath 'archive/promotions/pending.json'
        if (Test-Path -LiteralPath $pendingPath) { throw 'A previous promotion rollback is pending; no files were replaced.' }

        $oldRoot = Get-PromotionRecord $dailyBinary
        $oldCurrent = Get-PromotionRecord 'CURRENT.json'
        foreach ($record in @($oldRoot, $oldCurrent)) {
            if ($null -eq $record) { continue }
            $backupRelative = $archiveRelative + '/' + [IO.Path]::GetFileName($record.path)
            [IO.File]::Copy((Get-WorkspacePath $record.path), (Get-WorkspacePath $backupRelative))
            if (-not (Test-PromotionRecord (Get-PromotionRecord $backupRelative) $record)) { throw "Promotion backup hash mismatch: $($record.path)" }
        }
        $stagedBinary = $outputRelative + '/promotion-MihomoLite.exe'
        $stagedCurrent = $outputRelative + '/promotion-CURRENT.json'
        [IO.File]::Copy($binaryPath, (Get-WorkspacePath $stagedBinary))
        if (-not (Test-PromotionRecord (Get-PromotionRecord $stagedBinary) $manifest.binary)) { throw 'Promotion staging hash mismatch.' }
        $rootRecord = [ordered]@{path=$dailyBinary;sha256=$manifest.binary.sha256;size=$manifest.binary.size}
        $current = [ordered]@{schemaVersion=1;version=$version;buildId=($version + '-' + $rootRecord.sha256.Substring(0,12));binary=$rootRecord;provenance='source-build';sourceVerified=$true;buildManifest=($outputRelative + '/build.json');tests=$manifest.tests;release=$null;recordedAt=[datetime]::UtcNow.ToString('o')}
        Write-JsonAtomic (Get-WorkspacePath $stagedCurrent) $current
        $currentRecord = Get-PromotionRecord $stagedCurrent
        $journal = [ordered]@{schemaVersion=1;archive=$archiveRelative;buildManifest=$current.buildManifest;createdAt=[datetime]::UtcNow.ToString('o');previousBinary=$oldRoot;previousCurrent=$oldCurrent;candidateBinary=$rootRecord;candidateCurrent=$currentRecord}
        $committed = Get-WorkspacePath ($archiveRelative + '/promotion.json')
        Assert-PromotionIdle $rootBinary
        if (-not (Test-PromotionRecord (Get-PromotionRecord 'CURRENT.json') $oldCurrent)) { throw 'CURRENT.json changed before promotion.' }
        Write-JsonAtomic $pendingPath $journal
        try {
            Assert-PromotionIdle $rootBinary
            Set-PromotionFile $dailyBinary $stagedBinary $oldRoot
            Set-PromotionFile 'CURRENT.json' $stagedCurrent $oldCurrent
            if (-not (Test-PromotionRecord (Get-PromotionRecord $dailyBinary) $rootRecord) -or
                -not (Test-PromotionRecord (Get-PromotionRecord 'CURRENT.json') $currentRecord)) { throw 'Promoted launcher or manifest failed hash verification.' }
            $manifest.promotion = [ordered]@{status='promoted';archive=($(if ($oldRoot) { $archiveRelative + '/MihomoLite.exe' } else { $null }));recordedAt=[datetime]::UtcNow.ToString('o')}
            Write-JsonAtomic $manifestPath $manifest
            [IO.File]::Move($pendingPath, $committed)
        } catch {
            $failure = $_
            $manifest.promotion = $null
            try { $manifest.promotion = Restore-PendingPromotion } catch {
                throw "Promotion failed; rollback is pending ($archiveRelative). Retry promotion after releasing locks. Promotion: $($failure.Exception.Message) Rollback: $($_.Exception.Message)"
            }
            throw $failure
        }
        Write-Host 'Promoted tested binary. Release is unpublished; run tools/package.ps1 explicitly.'
    }
    Stop-BuildStage $activeStage; $activeStage = $null
    Complete-BuildMetrics $metrics $metricsClock 'passed'
    Write-JsonAtomic $manifestPath $manifest
    Write-Host ('Build finished in {0:N2}s' -f ($metrics.durationMs / 1000))
    Write-Host "Build output: $binaryPath"
    Write-Host "Build manifest: $manifestPath"
    if ($PassThru) { [pscustomobject]@{manifest=($outputRelative + '/build.json');binary=$manifest.binary;tests=$manifest.tests;timings=$metrics;promoted=[bool]$Promote} }
} catch {
    if ($metrics) { Stop-BuildStage $activeStage -Status failed; Complete-BuildMetrics $metrics $metricsClock 'failed' }
    if ($manifest -and $manifestPath) {
        $manifest.status = 'failed'; $manifest.error = $_.Exception.Message
        if ($manifest.tests.status -in @('pending','running')) { $manifest.tests.status = 'failed' }
        try { Write-JsonAtomic $manifestPath $manifest } catch { Write-Warning 'Could not persist failure manifest.' }
    }
    throw
} finally {
    if ($promotionLock) { $promotionLock.Dispose() }
    foreach ($name in $environmentNames) { [Environment]::SetEnvironmentVariable($name, $previousEnvironment[$name], 'Process') }
    Set-Location -LiteralPath $previousLocation.Path
}
