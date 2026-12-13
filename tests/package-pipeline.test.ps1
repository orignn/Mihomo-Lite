#requires -Version 5.1
[CmdletBinding()]
param([string]$WorkspaceRoot = '')
$ErrorActionPreference = 'Stop'
if ([string]::IsNullOrWhiteSpace($WorkspaceRoot)) { $WorkspaceRoot = Split-Path -Parent $PSScriptRoot }
$root = [IO.Path]::GetFullPath($WorkspaceRoot)
$run = Join-Path $root ('.cache/tests/package-pipeline/' + [guid]::NewGuid().ToString('N'))
$fixture = Join-Path $run 'fixture'
New-Item -ItemType Directory -Path (Join-Path $fixture 'tools'),(Join-Path $fixture 'cmd/mihomolite'),(Join-Path $fixture 'data/ui'),(Join-Path $fixture 'runtime'),(Join-Path $fixture 'docs'),(Join-Path $fixture '.cache/downloads/synthetic-geodata') -Force | Out-Null
$passed = 0
function Assert-Case([bool]$Condition, [string]$Message) {
    if (-not $Condition) { throw $Message }
    $script:passed++; Write-Host ('PASS: ' + $Message)
}
# Read-only launcher fixture is inspected by go version -m and never executed.
. (Join-Path $root 'tools/workspace-layout.ps1')
$liveBinary = Join-Path $root (Get-WorkspaceDailyLayout $root).binary
$original = (Get-FileHash -LiteralPath $liveBinary -Algorithm SHA256).Hash
$binary = Get-Item -LiteralPath $liveBinary
$version = $binary.VersionInfo.ProductVersion.Trim()
[IO.File]::Copy($binary.FullName, (Join-Path $fixture 'MihomoLite.exe'))
foreach ($relative in @('tools/build-release.ps1','tools/build-metrics.ps1','tools/release-geodata.ps1','tools/package.ps1','tools/check-workspace.ps1','tools/workspace-layout.ps1')) {
    [IO.File]::Copy((Join-Path $root $relative), (Join-Path $fixture $relative))
}
[IO.File]::WriteAllText((Join-Path $fixture 'cmd/mihomolite/types.go'), ('package main' + [Environment]::NewLine + 'const AppVersion = "' + $version + '"' + [Environment]::NewLine))
foreach ($relative in @('runtime/mihomo.exe','data/geoip.metadb','data/ui/index.html','example.yaml','README.md','docs/DEVELOPMENT.md','docs/RELEASE.md','docs/CHANGELOG.md')) {
    [IO.File]::WriteAllText((Join-Path $fixture $relative), 'SYNTHETIC PACKAGING FIXTURE; NEVER EXECUTE; NOT A RELEASE')
}
$geoRoot = '.cache/downloads/synthetic-geodata'
foreach ($name in @('geosite.dat','geoip.dat')) {
    $path = Join-Path $fixture ($geoRoot + '/' + $name)
    [IO.File]::WriteAllText($path, ('Synthetic geodata: ' + $name))
    $hash = (Get-FileHash -LiteralPath $path -Algorithm SHA256).Hash.ToLowerInvariant()
    [IO.File]::WriteAllText(($path + '.sha256sum'), $hash + '  ' + $name)
}
# Synthetic permission texts and directory table; never sourced from private runtime files.
$noticeRelative = '.cache/downloads/release-notices-synthetic/notices.json'
New-Item -ItemType Directory -Path (Join-Path $fixture 'LICENSES'),(Join-Path $fixture '.cache/downloads/release-notices-synthetic') -Force | Out-Null
$noticeRecords = @()
foreach ($relative in @('THIRD_PARTY_NOTICES.md','LICENSES/synthetic-license.txt')) {
    [IO.File]::WriteAllText((Join-Path $fixture $relative), 'SYNTHETIC PERMISSION TEXT; TEST FIXTURE ONLY; NOT A RELEASE')
    $file = Get-Item -LiteralPath (Join-Path $fixture $relative)
    $noticeRecords += [ordered]@{path=$relative;sha256=(Get-FileHash -LiteralPath $file.FullName -Algorithm SHA256).Hash.ToLowerInvariant();size=[long]$file.Length}
}
[IO.File]::WriteAllText((Join-Path $fixture 'LICENSES/manifest.json'), ([ordered]@{schemaVersion=1;records=@($noticeRecords | Where-Object { $_.path -cne 'THIRD_PARTY_NOTICES.md' });sourceAssets=@()} | ConvertTo-Json -Depth 10))
$indexFile = Get-Item -LiteralPath (Join-Path $fixture 'LICENSES/manifest.json')
$noticeRecords += [ordered]@{path='LICENSES/manifest.json';sha256=(Get-FileHash -LiteralPath $indexFile.FullName -Algorithm SHA256).Hash.ToLowerInvariant();size=[long]$indexFile.Length}
$syntheticArchiveRel = '.cache/downloads/release-notices-synthetic/synthetic-mihomo.tar.gz'
$syntheticArchivePath = Join-Path $fixture $syntheticArchiveRel
[IO.File]::WriteAllText($syntheticArchivePath, 'SYNTHETIC SOURCE ARCHIVE; TEST FIXTURE ONLY; NOT A RELEASE')
$syntheticArchiveFile = Get-Item -LiteralPath $syntheticArchivePath
$syntheticCommit = '0000000000000000000000000000000000000000'
$syntheticSourceArchives = @([ordered]@{path=$syntheticArchiveRel;repository='MetaCubeX/mihomo';commit=$syntheticCommit;url=('https://github.com/MetaCubeX/mihomo/archive/' + $syntheticCommit + '.tar.gz');sha256=(Get-FileHash -LiteralPath $syntheticArchiveFile.FullName -Algorithm SHA256).Hash.ToLowerInvariant();size=[long]$syntheticArchiveFile.Length})
[IO.File]::WriteAllText((Join-Path $fixture $noticeRelative), ([ordered]@{schemaVersion=1;status='verified-ready';redistributionReady=$true;records=$noticeRecords;sourceArchives=$syntheticSourceArchives;scope='synthetic-fixture-only'} | ConvertTo-Json -Depth 10))
# Duplicate only this synthetic source fixture to cover locally retained setup/internal history.
$localFixture = Join-Path $run 'fixture-with-local-setup'
Copy-Item -LiteralPath $fixture -Destination $localFixture -Recurse
# Move only explicitly generated synthetic inputs to exercise nested packaging.
$app = Join-Path $localFixture 'app'
[void][IO.Directory]::CreateDirectory((Join-Path $app 'logs'))
foreach ($name in @('data','runtime','MihomoLite.exe')) {
    $old = Join-Path $localFixture $name; $new = Join-Path $app $name
    Assert-WorkspaceLayoutAncestors $localFixture
    Assert-WorkspaceLayoutAncestors $app
    if ($null -ne (Get-WorkspaceLayoutAttributes $new)) { throw 'Synthetic app destination already exists.' }
    if ((Get-WorkspaceLayoutAttributes $old) -band [IO.FileAttributes]::Directory) { [IO.Directory]::Move($old,$new) } else { [IO.File]::Move($old,$new) }
}
foreach ($name in @('launcher.json','data/private.yaml','logs/session.log')) {
    [IO.File]::WriteAllText((Join-Path $app $name), 'SYNTHETIC PRIVATE FILE: MUST NOT BE PACKAGED')
}
foreach ($name in @('setup.ps1','UPDATE.md')) { [IO.File]::WriteAllText((Join-Path $localFixture $name), 'LOCAL ONLY SYNTHETIC FIXTURE; NEVER EXECUTE') }
$localSetupHash = (Get-FileHash -LiteralPath (Join-Path $localFixture 'setup.ps1') -Algorithm SHA256).Hash
function Assert-PublicPayload([string]$FixtureRoot, [string]$Artifact) {
    $manifest = [IO.File]::ReadAllText((Join-Path $FixtureRoot 'release/current.json')) | ConvertFrom-Json
    $excluded = @('MihomoLite/setup.ps1','MihomoLite/UPDATE.md')
    Assert-Case (@($manifest.files | Where-Object { $_.path -in $excluded }).Count -eq 0) 'New manifest excludes local setup and internal history'
    $sums = [IO.File]::ReadAllText((Join-Path $FixtureRoot 'release/SHA256SUMS.txt'))
    Assert-Case ($sums -notmatch 'MihomoLite/(setup\.ps1|UPDATE\.md)') 'New SHA256SUMS excludes local setup and internal history'
    $archive = [IO.Compression.ZipFile]::OpenRead((Join-Path $FixtureRoot $Artifact))
    try {
        $names = @($archive.Entries.FullName)
        Assert-Case (@($names | Where-Object { $_ -in $excluded }).Count -eq 0) 'New ZIP excludes local setup and internal history'
        Assert-Case ('MihomoLite/MihomoLite.exe' -cin $names -and 'MihomoLite/runtime/mihomo.exe' -cin $names -and -not @($names | Where-Object { $_ -match '^MihomoLite/(app/|launcher\.json$|logs/|data/private\.yaml$|release/)' }).Count) 'Portable paths stay flat and no private app paths or identity mirror enter the ZIP'
        Assert-Case (@($names | Where-Object { $_ -in @('MihomoLite/docs/DEVELOPMENT.md','MihomoLite/docs/RELEASE.md','MihomoLite/docs/CHANGELOG.md') }).Count -eq 3) 'New ZIP contains the complete public documentation set'
    } finally { $archive.Dispose() }
}
# No build manifest is fabricated: this is an adopted-existing-binary fixture,
# sourceVerified=false, with synthetic payload files. It is not EXE acceptance.
function Invoke-WebRequest { throw 'Unexpected network operation in offline package integration.' }
function Invoke-RestMethod { throw 'Unexpected network operation in offline package integration.' }
try {
    $priorBatch = Join-Path $fixture '.cache/package/prior-historical-batch'
    New-Item -ItemType Directory -Path $priorBatch -Force | Out-Null
    $priorFile = Join-Path $priorBatch 'keep.txt'
    [IO.File]::WriteAllText($priorFile, 'PRIOR BATCH MUST NOT BE RECLAIMED')
    $result = & (Join-Path $fixture 'tools/build-release.ps1') -PackageOnly -GeoDataRoot $geoRoot -NoticeManifest $noticeRelative
    Assert-Case (-not (Test-Path -LiteralPath (Join-Path $fixture 'setup.ps1'))) 'Public-source fixture has no setup.ps1'
    Assert-PublicPayload $fixture $result.package.artifact
    Assert-Case ($result.status -eq 'passed' -and $result.mode -eq 'package' -and $null -eq $result.build) 'PackageOnly executes real packaging and consolidated verification without a build'
    $report = [IO.File]::ReadAllText((Join-Path $fixture $result.report)) | ConvertFrom-Json
    Assert-Case ($report.geo.source -eq 'local' -and -not $report.geo.downloaded) 'Local geodata is reused without network access'
    Assert-Case ($report.verification.status -eq 'passed' -and $report.verification.verifyPayload) 'Full payload and SHA256SUMS pass in the consolidated checker'
    Assert-Case ($report.protected.checked -eq 3 -and -not @($report.protected.changed).Count -and -not @($report.protected.added).Count -and -not @($report.protected.removed).Count) 'Synthetic runtime files remain unchanged'
    $packageReport = [IO.File]::ReadAllText((Join-Path $fixture $result.package.report)) | ConvertFrom-Json
    Assert-Case ($packageReport.status -eq 'passed' -and $packageReport.timings.status -eq 'passed' -and $packageReport.timings.durationMs -gt 0) 'Package report records successful total duration'
    Assert-Case ((@($packageReport.timings.stages.name) -join ',') -eq 'verify-inputs,stage-payload,compress,verify-package,publish') 'Package report records all five measured stages'
    $stageDir = [IO.Path]::GetDirectoryName((Join-Path $fixture $result.package.report))
    Assert-Case ($packageReport.stagingPayloadReclaimed -eq $true -and -not (Test-Path -LiteralPath (Join-Path $stageDir 'MihomoLite'))) 'Successful packaging reclaims only the current run staging payload directory'
    Assert-Case ((Test-Path -LiteralPath $priorFile -PathType Leaf) -and ([IO.File]::ReadAllText($priorFile) -ceq 'PRIOR BATCH MUST NOT BE RECLAIMED')) 'Staging reclamation never touches prior .cache/package directories'
    $release = [IO.File]::ReadAllText((Join-Path $fixture 'release/current.json')) | ConvertFrom-Json
    Assert-Case ($release.provenance -eq 'adopted-existing-binary' -and -not $release.sourceVerified) 'Read-only executable fixture retains honest adopted-binary provenance'
    Assert-Case ($release.geoDataPolicy -eq 1 -and @($release.files | Where-Object { $_.path -in @('MihomoLite/data/geosite.dat','MihomoLite/data/geoip.dat') }).Count -eq 2) 'Both lowercase DAT payloads are present'
    $zip = Join-Path $fixture $result.package.artifact
    $hashBefore = (Get-FileHash -LiteralPath $zip -Algorithm SHA256).Hash
    $message = $null
    try { & (Join-Path $fixture 'tools/package.ps1') -WorkspaceRoot $fixture -GeoDataRoot $geoRoot -NoticeManifest $noticeRelative | Out-Null } catch { $message = $_.Exception.Message }
    Assert-Case ($message -match 'already exists') 'Existing same-hash package is still refused'
    Assert-Case ((Get-FileHash -LiteralPath $zip -Algorithm SHA256).Hash -eq $hashBefore) 'Refused duplicate does not overwrite the ZIP'
    Assert-Case ((Get-FileHash -LiteralPath $liveBinary -Algorithm SHA256).Hash -eq $original) 'Real launcher is unchanged'
    # The migrated app has an existing controlled release marker. Use only the
    # synthetic manifest produced above; never read app configuration or old archives.
    $mirror = Join-Path $app 'release/current.json'
    [void][IO.Directory]::CreateDirectory([IO.Path]::GetDirectoryName($mirror))
    [IO.File]::Copy((Join-Path $fixture 'release/current.json'), $mirror, $false)
    $localResult = & (Join-Path $localFixture 'tools/build-release.ps1') -PackageOnly -GeoDataRoot $geoRoot -NoticeManifest $noticeRelative
    $localReport = [IO.File]::ReadAllText((Join-Path $localFixture $localResult.report)) | ConvertFrom-Json
    Assert-Case ($localResult.status -eq 'passed' -and $localReport.verification.status -eq 'passed') 'Locally retained setup/internal history do not prevent public packaging or full verification'
    Assert-PublicPayload $localFixture $localResult.package.artifact
    $nestedCurrent = [IO.File]::ReadAllText((Join-Path $localFixture 'CURRENT.json')) | ConvertFrom-Json
    Assert-Case ($nestedCurrent.binary.path -ceq 'app/MihomoLite.exe' -and $localReport.protected.checked -eq 6 -and -not $localReport.protected.changed.Count) 'App path is recorded and private fixture data stays protected'
    $mirror = Join-Path $app 'release/current.json'
    Assert-Case ((Get-FileHash -LiteralPath $mirror).Hash -ceq (Get-FileHash -LiteralPath (Join-Path $localFixture 'release/current.json')).Hash) 'App release identity mirror is a byte-identical copy'
    $localChecker = Join-Path $localFixture 'tools/check-workspace.ps1'
    [IO.File]::WriteAllText((Join-Path $localFixture 'cmd/mihomolite/types.go'), 'const AppVersion = "99.9.9"')
    & $localChecker -RequireGeoData -VerifyPayload | Out-Null
    Assert-Case ($LASTEXITCODE -ne 0) 'The normal checker still rejects a newer source version against an older release'
    & $localChecker -VerifyAdoptedRelease -RequireGeoData -VerifyPayload | Out-Null
    Assert-Case ($LASTEXITCODE -eq 0) 'Existing-release mode verifies the entire adopted package despite a newer source version'
    [IO.File]::AppendAllText($mirror, [Environment]::NewLine)
    & $localChecker -VerifyAdoptedRelease -RequireGeoData -VerifyPayload | Out-Null
    Assert-Case ($LASTEXITCODE -ne 0) 'Existing-release mode still rejects a changed app identity mirror'
    Assert-Case ((Get-FileHash -LiteralPath (Join-Path $localFixture 'setup.ps1') -Algorithm SHA256).Hash -eq $localSetupHash) 'Packaging preserves locally retained setup.ps1'
    $summary = [ordered]@{passed=$passed;scope='real packaging/checker on synthetic payload and read-only adopted EXE; no build or EXE execution; no network/proxy/registry';pipeline=$result.report;run=$run}
    [IO.File]::WriteAllText((Join-Path $run 'results.json'),($summary|ConvertTo-Json -Depth 5),(New-Object Text.UTF8Encoding($false)))
    Write-Host ('RESULT: {0} passed; fixtures: {1}' -f $passed,$run)
} finally {
    Remove-Item -LiteralPath Function:Invoke-WebRequest,Function:Invoke-RestMethod
}
