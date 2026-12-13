#requires -Version 5.1
<#
Explicit, non-publication, complete TUN trial bundle. All inputs are explicit
public records or a passed candidate build. This never starts a core, installs
an administrator component, discovers user data, or publishes the candidate.
#>
[CmdletBinding()]
param(
    [Parameter(Mandatory=$true)][string]$BuildManifest,
    [Parameter(Mandatory=$true)][string]$SetupBinary,
    [Parameter(Mandatory=$true)][string]$CoreBinary,
    [Parameter(Mandatory=$true)][string]$ReleasePublicKeyBase64,
    [Parameter(Mandatory=$true)][string]$PublicResourceRoot,
    [Parameter(Mandatory=$true)][string]$NoticeRoot,
    [string]$NoticeManifest = 'notices.json',
    [string]$PrivateKeyFile = '',
    [string]$CompatibilityEvidence = '',
    [switch]$PrepareOnly
)
$ErrorActionPreference = 'Stop'
$workspace = [IO.Path]::GetFullPath((Split-Path -Parent $PSScriptRoot)).TrimEnd('\')
. (Join-Path $PSScriptRoot 'release-resource-cache.ps1')
function Get-TrialPath {
    param([string]$Relative, [switch]$Directory)
    Assert-RRRelative $Relative
    Get-RRPath $workspace $Relative -Directory:$Directory -Missing
}
function Get-TrialFile {
    param([string]$Path)
    if (-not [IO.Path]::IsPathRooted($Path)) { $Path = [IO.Path]::GetFullPath((Join-Path $workspace $Path)) }
    $null = Get-RRRoot ([IO.Path]::GetDirectoryName($Path))
    $null = Assert-RRItem $Path
    Get-Item -LiteralPath $Path -Force
}
function Copy-Exclusive {
    param([string]$Source, [string]$Destination)
    $null = Get-TrialFile $Source
    if (Test-Path -LiteralPath $Destination) { throw 'Refusing existing trial output.' }
    $sourceStream = [IO.File]::Open($Source, [IO.FileMode]::Open, [IO.FileAccess]::Read, [IO.FileShare]::Read)
    try {
        $targetStream = [IO.File]::Open($Destination, [IO.FileMode]::CreateNew, [IO.FileAccess]::Write, [IO.FileShare]::None)
        try { $sourceStream.CopyTo($targetStream); $targetStream.Flush($true) } finally { $targetStream.Dispose() }
    } finally { $sourceStream.Dispose() }
    if ((Get-FileHash -LiteralPath $Source -Algorithm SHA256).Hash -cne (Get-FileHash -LiteralPath $Destination -Algorithm SHA256).Hash) { throw 'Trial copy hash mismatch.' }
}
function Write-TrialJson {
    param([string]$Path, $Value)
    if (Test-Path -LiteralPath $Path) { throw 'Refusing existing trial report.' }
    [IO.File]::WriteAllText($Path, ($Value | ConvertTo-Json -Depth 30) + [Environment]::NewLine, (New-Object Text.UTF8Encoding($false)))
}
function Get-TrialProtectedState {
    $records = @{}; $unreadable = @()
    foreach ($relative in @('app','data','runtime','logs','launcher.json','MihomoLite.exe','tun-update','CURRENT.json','release')) {
        $path = Get-TrialPath $relative -Directory:($relative -cin @('app','data','runtime','logs','tun-update','release'))
        if (-not (Test-Path -LiteralPath $path)) { continue }
        $pending = New-Object 'Collections.Generic.Stack[string]'; $pending.Push($path)
        while ($pending.Count) {
            $candidate = $pending.Pop()
            $item = Get-Item -LiteralPath $candidate -Force
            $safe = Get-TrialPath ($candidate.Substring($workspace.Length + 1).Replace('\','/')) -Directory:$item.PSIsContainer
            if ($item.PSIsContainer) { foreach ($child in Get-ChildItem -LiteralPath $safe -Force) { $pending.Push($child.FullName) } }
            else {
                $key = $safe.Substring($workspace.Length + 1).Replace('\','/')
                try { $records[$key] = Get-RRRecord $workspace $key }
                catch [IO.IOException] { $unreadable += $key }
            }
        }
    }
    [pscustomobject]@{files=$records;unreadable=$unreadable}
}
function Assert-TrialSameInventory {
    param($Expected, $Actual)
    $seen = @{}
    foreach ($r in @($Expected)) {
        if ($seen.ContainsKey($r.path)) { throw 'Duplicate input inventory record.' }
        $seen[$r.path] = $r
    }
    if ($seen.Count -ne @($Actual).Count) { throw 'Resource inventory count mismatch.' }
    foreach ($r in @($Actual)) {
        if (-not $seen.ContainsKey($r.path) -or $seen[$r.path].sha256 -cne $r.sha256 -or $seen[$r.path].size -ne $r.size) { throw 'Resource inventory hash/size mismatch.' }
        $seen.Remove($r.path)
    }
    if ($seen.Count) { throw 'Resource inventory has missing entries.' }
}
function Add-TrialPayload {
    param([string]$Source, [string]$Relative, $Expected = $null)
    Assert-RRRelative $Relative
    if ($trialRecords.ContainsKey($Relative)) { throw 'Duplicate trial payload path.' }
    $target = Get-RRPath $trial $Relative -Missing
    [void][IO.Directory]::CreateDirectory([IO.Path]::GetDirectoryName($target))
    $target = Get-RRPath $trial $Relative -Missing
    Copy-Exclusive $Source $target
    $actual = Get-RRRecord $trial $Relative
    if ($Expected -and ($actual.sha256 -cne $Expected.sha256 -or $actual.size -ne $Expected.size)) { throw 'Copied trial payload differs from its preflight evidence.' }
    $trialRecords[$Relative] = $actual
}
if ($ReleasePublicKeyBase64 -notmatch '^[A-Za-z0-9+/]{43}=$' -or [Convert]::FromBase64String($ReleasePublicKeyBase64).Length -ne 32) { throw 'Require the independently confirmed 32-byte Ed25519 public key.' }
if (-not $PrepareOnly -and [string]::IsNullOrWhiteSpace($PrivateKeyFile)) { throw 'A matching external signing-key path is required to finalize; -PrepareOnly never creates a signed ZIP.' }
$stage = $null
$before = Get-TrialProtectedState
try {
    $buildItem = Get-TrialFile $BuildManifest
    $setupItem = Get-TrialFile $SetupBinary
    $coreItem = Get-TrialFile $CoreBinary
    $build = Get-Content -LiteralPath $buildItem.FullName -Raw | ConvertFrom-Json
    if ($build.status -cne 'built' -or $build.sourceVerified -ne $true -or $build.tests.status -cne 'passed' -or $build.promotion -or -not $build.sourceManifest) { throw 'Trial requires a passed, source-verified, unadopted controlled build.' }
    foreach ($r in @($build.sourceManifest)) { Assert-RRRecord $workspace $r }
    if ($build.buildSettings.ldflags -cne ('-s -w -H=windowsgui -X main.tunReleasePublicKeyBase64=' + $ReleasePublicKeyBase64)) { throw 'Candidate does not bind the independently confirmed release public key.' }
    $buildBinary = Get-TrialFile (Join-Path $buildItem.Directory.FullName 'MihomoLite.exe')
    $launcherHash = (Get-FileHash -LiteralPath $buildBinary.FullName -Algorithm SHA256).Hash.ToLowerInvariant()
    if ($build.binary.sha256 -cne $launcherHash -or $build.binary.size -ne $buildBinary.Length) { throw 'Build manifest does not match candidate bytes.' }
    $version = [string]$build.version
    if ($version -notmatch '^0\.[0-9]{1,4}\.[0-9]{1,4}$' -or $buildBinary.VersionInfo.FileVersion -cne $version -or $buildBinary.VersionInfo.ProductVersion -cne $version) { throw 'Candidate version/resource mismatch.' }
    $coreHash = (Get-FileHash -LiteralPath $coreItem.FullName -Algorithm SHA256).Hash.ToLowerInvariant()
    if ($coreHash -cne '5a0231811a80b27477ebdee15684b41946d01afbd2114534e9a4b256125ca147') { throw 'Core must match the pinned public upstream build.' }
    $setupHash = (Get-FileHash -LiteralPath $setupItem.FullName -Algorithm SHA256).Hash.ToLowerInvariant()
    $setupBuild = Read-RRJson $setupItem.Directory.FullName 'build.json'
    if ($setupBuild.publicKey -cne $ReleasePublicKeyBase64 -or $setupBuild.sha256 -cne $setupHash -or $setupBuild.installed -ne $false) { throw 'Installer build does not match the independent public key and bytes.' }

    # An old cache key is retained as origin evidence, never treated as a hit for
    # the current dependency lock. The separate notices must bind current inputs.
    $publicRoot = if ([IO.Path]::IsPathRooted($PublicResourceRoot)) { Get-RRRoot ([IO.Path]::GetFullPath($PublicResourceRoot)) } else { Get-RRRoot ([IO.Path]::GetFullPath((Join-Path $workspace $PublicResourceRoot))) }
    if (-not $publicRoot.StartsWith($workspace + '\.cache\downloads\', [StringComparison]::OrdinalIgnoreCase)) { throw 'Public resources must come from an explicit verified .cache/downloads batch.' }
    $resources = Read-RRJson $publicRoot 'resources.json'
    if ($resources.schemaVersion -ne 1 -or $resources.status -cne 'completed') { throw 'Require a completed public resource batch.' }
    Assert-RRKey $resources.key
    $inventory = Get-RRInventory $publicRoot $resources.geoDataRoot $resources.componentManifest $resources.noticeManifest
    Assert-TrialSameInventory $resources.files $inventory.files
    foreach ($r in @($resources.files)) { Assert-RRRecord $publicRoot $r }
    $publicCore = Get-RRRecord $publicRoot 'runtime/mihomo.exe'
    if ($publicCore.sha256 -cne $coreHash) { throw 'Candidate core differs from the verified public component.' }
    $currentResourceKey = Get-ReleaseResourceKey $workspace
    $noticeRootPath = if ([IO.Path]::IsPathRooted($NoticeRoot)) { Get-RRRoot ([IO.Path]::GetFullPath($NoticeRoot)) } else { Get-RRRoot ([IO.Path]::GetFullPath((Join-Path $workspace $NoticeRoot))) }
    if (-not $noticeRootPath.StartsWith($workspace + '\.cache\package\', [StringComparison]::OrdinalIgnoreCase) -and -not $noticeRootPath.StartsWith($workspace + '\.cache\tests\', [StringComparison]::OrdinalIgnoreCase)) { throw 'Rebound notices must live in an isolated preparation directory.' }
    $notice = Read-RRJson $noticeRootPath $NoticeManifest
    if ($notice.schemaVersion -ne 1 -or $notice.status -cne 'verified-ready' -or $notice.verified -isnot [bool] -or $notice.verified -ne $true -or $notice.redistributionReady -isnot [bool] -or $notice.redistributionReady -ne $true -or $notice.mode -cne 'offline-trial-notice-binding' -or @($notice.blockingIssues).Count -or @($notice.records).Count -lt 4) { throw 'Current notices are not verified-ready for this offline trial.' }
    if ($notice.componentManifest -cne $resources.componentManifest -or $notice.publicEvidenceBinding.mode -cne 'offline-local-module-rebind' -or $notice.publicEvidenceBinding.publicEvidenceRefreshed -isnot [bool] -or $notice.publicEvidenceBinding.publicEvidenceRefreshed -ne $false) { throw 'Notice binding does not preserve the selected public evidence scope.' }
    foreach ($binding in @(@{relative='resources.json';record=$notice.publicEvidenceBinding.originalResourceManifest},@{relative=$resources.noticeManifest;record=$notice.publicEvidenceBinding.originalNoticeManifest})) {
        $actual = Get-RRRecord $publicRoot $binding.relative
        if ($binding.record.path -cne $actual.path -or $binding.record.sha256 -cne $actual.sha256 -or $binding.record.size -ne $actual.size) { throw 'Notice binding selects different public origin evidence.' }
    }
    foreach ($name in @($notice.publicEvidenceBinding.changedOriginalInputs)) { if ($name -cnotin @('go.mod','go.sum')) { throw 'Offline notice binding changed an unapproved original input.' } }
    if ($notice.inputRoots.workspace -cne $workspace -or $notice.inputRoots.'public-resource' -cne $publicRoot -or $notice.sourceArchiveRoot -cne $publicRoot) { throw 'Notice evidence roots do not match the explicit public inputs.' }
    foreach ($r in @($notice.inputs)) {
        if ($r.rootKind -cnotin @('workspace','public-resource')) { throw 'Notice input root is not approved.' }
        $root = if ($r.rootKind -ceq 'workspace') { $workspace } else { $publicRoot }
        Assert-RRRecord $root $r
    }
    foreach ($lock in @('go.mod','go.sum')) {
        if (@($notice.inputs | Where-Object { $_.rootKind -ceq 'workspace' -and $_.path -ceq $lock }).Count -ne 1) { throw 'Notice inputs must bind both current Go lock files.' }
    }
    $noticeSeen = @{}
    foreach ($r in @($notice.records)) {
        if ($r.path -cne 'THIRD_PARTY_NOTICES.md' -and $r.path -cnotmatch '^LICENSES/(?:[a-z0-9][a-z0-9-]*/)*[A-Za-z0-9._-]+\.(?:txt|md|json)$') { throw 'Notice payload is outside the text/JSON whitelist.' }
        if ($noticeSeen.ContainsKey($r.path)) { throw 'Duplicate notice path.' }
        Assert-RRRecord $noticeRootPath $r
        $noticeSeen[$r.path] = $r
    }
    foreach ($name in @('THIRD_PARTY_NOTICES.md','LICENSES/manifest.json','LICENSES/sources.json','LICENSES/SOURCE_OFFER.md')) { if (-not $noticeSeen.ContainsKey($name)) { throw 'Required complete notice payload missing.' } }
    $index = Read-RRJson $noticeRootPath 'LICENSES/manifest.json'
    if ($index.schemaVersion -ne 1 -or @($index.records).Count -lt 1) { throw 'Invalid license index.' }
    $indexed = @{}
    foreach ($r in @($index.records)) {
        if ($r.path -ceq 'LICENSES/manifest.json' -or $indexed.ContainsKey($r.path) -or -not $noticeSeen.ContainsKey($r.path)) { throw 'Invalid or duplicate license index entry.' }
        if ($noticeSeen[$r.path].sha256 -cne $r.sha256 -or $noticeSeen[$r.path].size -ne $r.size) { throw 'License index hash/size mismatch.' }
        $indexed[$r.path] = $true
    }
    foreach ($r in @($notice.records)) { if ($r.path -cnotin @('THIRD_PARTY_NOTICES.md','LICENSES/manifest.json') -and -not $indexed.ContainsKey($r.path)) { throw 'License index omits a notice record.' } }
    $oldNotice = Read-RRJson $publicRoot $resources.noticeManifest
    Assert-TrialSameInventory $oldNotice.sourceArchives $notice.sourceArchives
    foreach ($r in @($notice.sourceArchives)) { Assert-RRRecord $publicRoot $r }
    foreach ($r in @($oldNotice.records)) {
        if ($r.path -cin @('THIRD_PARTY_NOTICES.md','LICENSES/sources.json','LICENSES/manifest.json')) { continue }
        if (-not $noticeSeen.ContainsKey($r.path) -or $noticeSeen[$r.path].sha256 -cne $r.sha256 -or $noticeSeen[$r.path].size -ne $r.size) { throw 'Current notice payload omits or changes original public license evidence.' }
    }
    $moduleLocks = @{}
    foreach ($line in [IO.File]::ReadAllLines((Get-RRPath $workspace 'go.sum'))) {
        if ([string]::IsNullOrWhiteSpace($line)) { continue }
        if ($line -cnotmatch '^(\S+) (v\S+) (h1:[A-Za-z0-9+/]{43}=)$') { throw 'Malformed current Go content lock.' }
        if ($Matches[2].EndsWith('/go.mod',[StringComparison]::Ordinal)) { continue }
        $moduleKey = $Matches[1] + '@' + $Matches[2]
        if ($moduleLocks.ContainsKey($moduleKey)) { throw 'Duplicate Go module content lock.' }
        $moduleLocks[$moduleKey] = $Matches[3]
    }
    $sources = Read-RRJson $noticeRootPath 'LICENSES/sources.json'
    if (@($sources.goModules).Count -ne $moduleLocks.Count -or $notice.publicEvidenceBinding.moduleCount -ne $moduleLocks.Count) { throw 'Notices do not cover all current Go content locks.' }
    $modulesSeen = @{}
    foreach ($m in @($sources.goModules)) {
        $moduleKey = $m.module + '@' + $m.version
        if ($modulesSeen.ContainsKey($moduleKey) -or -not $moduleLocks.ContainsKey($moduleKey) -or $m.goSum -cne $moduleLocks[$moduleKey] -or @($m.files).Count -lt 1) { throw 'A current Go module is missing, duplicated, or bound to different content.' }
        $modulesSeen[$moduleKey] = $true
        foreach ($file in @($m.files)) {
            $matchingInput = @($notice.inputs | Where-Object { $_.rootKind -ceq 'workspace' -and $_.path -ceq $file.input.path -and $_.sha256 -ceq $file.input.sha256 -and $_.size -eq $file.input.size })
            if ($matchingInput.Count -ne 1 -or -not $noticeSeen.ContainsKey($file.path) -or $noticeSeen[$file.path].sha256 -cne $file.input.sha256 -or $noticeSeen[$file.path].size -ne $file.input.size) { throw 'Module license is not bound to both a checked local input and packaged bytes.' }
        }
        if (@($m.lockInputs | Where-Object { $_.path.EndsWith('.zip',[StringComparison]::Ordinal) }).Count -ne 1) { throw 'Module evidence must retain its checked Go-locked ZIP input.' }
        foreach ($r in @($m.lockInputs)) {
            if (@($notice.inputs | Where-Object { $_.rootKind -ceq 'workspace' -and $_.path -ceq $r.path -and $_.sha256 -ceq $r.sha256 -and $_.size -eq $r.size }).Count -ne 1) { throw 'Module content evidence is absent from checked notice inputs.' }
        }
    }
    # Each approved candidate is bound to its own launcher bytes and its own
    # fixed-core evidence directory. A newer source tree can never reuse the
    # evidence of an older candidate, and an unknown build is refused.
    $approvedCandidates = @(
        [pscustomobject]@{version='0.6.45';launcherSha256='9e7e681a8f58e89d021d619cc3dcfe3dddbc7d28a8a19f961a57bb856f5327df';evidence='.cache/tests/opt012/bootstrap-final-20261206T1037';scope='resource-bootstrap-trial'},
        [pscustomobject]@{version='0.6.46';launcherSha256='6cad874699c91fabcc86b39f1fa28193927ec165984270ed67acabd363e97ec9';evidence='.cache/tests/opt012/bootstrap-native-20261206T1345';scope='stop-diagnostics-candidate'}
    )
    $candidate = @($approvedCandidates | Where-Object { $_.version -ceq $version -and $_.launcherSha256 -ceq $launcherHash })
    if ($candidate.Count -ne 1) { throw 'This trial and its fixed validation evidence cover explicitly approved candidates only.' }
    if ($CompatibilityEvidence -cnotmatch '^\.cache/tests/opt012/[A-Za-z0-9._-]+$') { throw 'Require the explicit isolated source-stage validation evidence directory.' }
    if ($CompatibilityEvidence -cne $candidate[0].evidence) { throw 'This candidate must use its own fixed validation evidence directory.' }
    $evidenceRoot = Get-RRPath $workspace $CompatibilityEvidence -Directory
    $routeEvidence = Read-RRJson $evidenceRoot 'route/report.json'
    $cacheEvidence = Read-RRJson $evidenceRoot 'empty-cache/report.json'
    foreach ($e in @($routeEvidence,$cacheEvidence)) { if ($e.passed -ne $true -or $e.launcherTokenElevated -ne $false -or $e.coreSHA256 -cne $coreHash) { throw 'Fixed-core ordinary-token validation evidence is incomplete.' } }
    if ($routeEvidence.DIRECTRouteVerified -ne $true -or $routeEvidence.REJECTRouteVerified -ne $true -or $cacheEvidence.scenarios.'complete-32'.resourceCount -ne 32 -or $cacheEvidence.scenarios.'complete-32'.originCalls -ne 32 -or $cacheEvidence.scenarios.'wrong-node-password'.originCalls -ne 0) { throw 'Required isolated route and 32-resource checks are absent.' }
    foreach ($name in @('complete-32','http404','cancel','wrong-node-password')) {
        $scenario = $cacheEvidence.scenarios.PSObject.Properties[$name].Value
        if ($scenario.passed -ne $true -or $scenario.processCleanupConfirmed -ne $true -or $scenario.dataDirectoryUnchanged -ne $true) { throw 'A required isolated lifecycle check did not pass.' }
    }
    $validationEvidence = [ordered]@{scope='Source-stage ordinary-token fixed-core loopback tests, initial acquisition failure injected; not launcher EXE or real TUN/UAC/network acceptance.';candidateScope=$candidate[0].scope;reports=@((Get-RRRecord $workspace ($CompatibilityEvidence + '/route/report.json')),(Get-RRRecord $workspace ($CompatibilityEvidence + '/empty-cache/report.json')))}

    $stamp = [datetime]::UtcNow.ToString('yyyyMMddTHHmmssfffZ')
    $stage = Get-TrialPath ('.cache/package/tun-trial-' + $version + '-' + $launcherHash.Substring(0,12) + '-' + $stamp) -Directory
    New-Item -ItemType Directory -Path $stage -ErrorAction Stop | Out-Null
    $payload = Join-Path $stage 'payload'; $update = Join-Path $stage 'tun-update'; $trial = Join-Path $stage 'isolated-trial'
    New-Item -ItemType Directory -Path $payload,$update,$trial | Out-Null
    $trialRecords = @{}
    Copy-Exclusive $buildBinary.FullName (Join-Path $payload 'MihomoLite.exe')
    Copy-Exclusive $setupItem.FullName (Join-Path $payload 'MihomoLite-TUN-Setup.exe')
    Copy-Exclusive $coreItem.FullName (Join-Path $payload 'mihomo.exe')
    Add-TrialPayload $buildBinary.FullName 'MihomoLite.exe' $build.binary
    Add-TrialPayload $coreItem.FullName 'runtime/mihomo.exe' $publicCore
    . (Join-Path $PSScriptRoot 'release-geodata.ps1')
    foreach ($r in @(Get-ReleaseGeoBatchRecords $publicRoot $resources.geoDataRoot)) { Add-TrialPayload (Get-RRPath $publicRoot $r.path) $r.payloadPath $r }
    foreach ($c in @($inventory.components | Where-Object { $_.name -cne 'core' })) { foreach ($r in @($c.files)) { Add-TrialPayload (Get-RRPath $publicRoot $r.path) $r.path $r } }
    foreach ($r in @($notice.records)) { Add-TrialPayload (Get-RRPath $noticeRootPath $r.path) $r.path $r }
    foreach ($r in @($notice.sourceArchives)) { Add-TrialPayload (Get-RRPath $publicRoot $r.path) ('sources/' + [IO.Path]::GetFileName($r.path)) $r }
    $sourceDirections = "This isolated trial includes the exact two fixed-commit source archives named in LICENSES/SOURCE_OFFER.md in this sources/ directory, at no additional charge. Their original upstream URLs, commits, SHA-256 hashes and sizes are retained in LICENSES/sources.json. No upstream source has been executed. Redistribution must preserve equivalent access and all applicable source obligations described in LICENSES/SOURCE_OFFER.md."
    $sourceDirectionsPath = Join-Path $stage 'source-directions.txt'
    [IO.File]::WriteAllText($sourceDirectionsPath, $sourceDirections + [Environment]::NewLine, (New-Object Text.UTF8Encoding($false)))
    Add-TrialPayload $sourceDirectionsPath 'sources/README.txt'
    foreach ($name in @('example.yaml','README.md','docs/DEVELOPMENT.md','docs/RELEASE.md','docs/CHANGELOG.md','docs/THIRD-PARTY.md','docs/OPT-012-TUN-TRIAL.md','docs/OPT-012-TUN-SETUP.md')) { Add-TrialPayload (Get-RRPath $workspace $name) $name }
    foreach ($name in @('MihomoLite.exe','MihomoLite-TUN-Setup.exe','mihomo.exe')) {
        $expected = switch ($name) {
            'MihomoLite.exe' { $build.binary }
            'mihomo.exe' { $publicCore }
            'MihomoLite-TUN-Setup.exe' { [pscustomobject]@{sha256=$setupHash;size=$setupItem.Length} }
        }
        $expectedPayload = [pscustomobject]@{path=$name;sha256=$expected.sha256;size=[long]$expected.size}
        Assert-RRRecord $payload $expectedPayload
        Copy-Exclusive (Join-Path $payload $name) (Join-Path $update $name)
        Assert-RRRecord $update $expectedPayload
        Add-TrialPayload (Join-Path $payload $name) ('tun-update/' + $name) $expected
    }
    if ($candidate[0].scope -ceq 'stop-diagnostics-candidate') {
        $notesExtra = @"

7. 本版只增加停止诊断：若本次 TUN 停止曾尝试强制结束专属 Job，连接诊断会明确显示“曾尝试强制结束本次专属 Job”。该标记只记录“尝试过”，不等于强停已完成，也不是清理已通过的证明。
8. 已知机制：固定内核内嵌 Wintun 0.14.1，只有经用户态正常关闭流程才会发起设备实例移除；被强制结束的进程不会执行这些清理，确认期内仍可能看到本次虚拟网卡。这是诊断候选，没有改变停止时序、超时或锁止条件，也没有修复已证实的设备残留根因。
9. 试用重点：连接 TUN 后正常停止一次；若诊断显示清理未获确认，请保持本程序窗口不关闭，记录诊断全文、是否出现“曾尝试强制结束本次专属 Job”，以及之后是否仍能看到 MihomoLite-* 网卡，再手动执行“重新检查清理”。
"@
    } else {
        $notesExtra = ''
    }
    $notes = @"
Mihomo Lite v$version — 完整 TUN 隔离试用包

启动器 SHA-256：$launcherHash
内核 SHA-256：$coreHash
管理员组件安装器 SHA-256：$setupHash

1. 将 ZIP 完整解压到一个新的独立目录，普通权限运行 MihomoLite.exe，在此目录重新导入订阅。
2. 包中包含固定内核、完整签名组件、公开 Geo 双 DAT、metadb、界面与许可材料。没有预置你的订阅、规则缓存或历史节点选择。
3. 选择 TUN 模式再连接。已安装同一可信安装器时不必重复首次引导；需要更新组件时，程序会先请求组件更新 UAC，复核成功后再请求连接 UAC。首次引导说明见 docs/OPT-012-TUN-SETUP.md。
4. 本版修复缺缓存时的启动前资源准备：直连获取失败后，经本实例临时普通权限内核的“统一代理”策略重试一次，资源齐备且临时进程确认退出后再进入管理员阶段。HTML、空内容、超限与失效内容继续拒绝。
5. 临时通道遵从原组初始策略，不继承以前手动选中的节点；原首选可能是 DIRECT、REJECT 或 PASS。下载期暂停依赖未就绪规则集的业务 DNS 策略。上游 HTTP 404 仍需订阅方修正，不会删规则绕过。
6. 已通过默认回归、固定内核合成回环 32 项空缓存获取及失败清理测试。真实订阅外网、UAC/TUN 路由、DNS 和断开恢复由本次试用继续验证。$notesExtra

这是独立候选，未采用为工作区正式入口。TUN 模式不开放代理端口、控制 API 或面板；随包界面供普通代理模式使用。
"@
    $notePath = Join-Path $stage '开始使用.txt'
    [IO.File]::WriteAllText($notePath, $notes + [Environment]::NewLine, (New-Object Text.UTF8Encoding($true)))
    Add-TrialPayload $notePath '开始使用.txt'
    $record = [ordered]@{schema=2;mode='complete-isolated-signed-trial';status='prepared-awaiting-signature';version=$version;launcherSha256=$launcherHash;coreSha256=$coreHash;setupSha256=$setupHash;publicKey=$ReleasePublicKeyBase64;buildManifest=$buildItem.FullName;compatibilityEvidence=$CompatibilityEvidence;validationEvidence=$validationEvidence;publicResourceManifest=(Get-RRRecord $publicRoot 'resources.json');publicResourceCount=@($resources.files).Count;noticeManifestRecord=(Get-RRRecord $noticeRootPath $NoticeManifest);noticeRecordCount=@($notice.records).Count;noticeInputCount=@($notice.inputs).Count;publicResourceRoot=$publicRoot;originResourceKey=$resources.key;currentResourceKey=$currentResourceKey;resourceKeyMatches=($resources.key -ceq $currentResourceKey);noticeRoot=$noticeRootPath;noticeManifest=$NoticeManifest;payloadDirectory=$trial;payloads=@($trialRecords.Values | Sort-Object path);archive=$null;archiveSha256=$null;signatureVerified=$false;installed=$false;tunActivated=$false;promoted=$false}
    Write-TrialJson (Join-Path $stage 'preparation.json') $record
    if (-not $PrepareOnly) {
    $private = Get-TrialFile $PrivateKeyFile
    if ($private.FullName.StartsWith($workspace + '\', [StringComparison]::OrdinalIgnoreCase)) { throw 'Signing key must stay outside the workspace.' }
    if (-not (Get-Acl -LiteralPath $private.FullName).AreAccessRulesProtected) { throw 'Signing key ACL must disable inheritance.' }
    $environmentNames = @('GOCACHE','GOMODCACHE','GOPATH','GOENV','GOFLAGS','GOWORK','GOPROXY','GOSUMDB','GOTOOLCHAIN')
    $previousEnvironment = @{}
    foreach ($name in $environmentNames) { $previousEnvironment[$name] = [Environment]::GetEnvironmentVariable($name, 'Process') }
    $go = (Get-Command go -CommandType Application -ErrorAction Stop).Source
    Push-Location $workspace
    try {
        $env:GOCACHE = Join-Path $workspace '.cache/toolchain/gobuild'; $env:GOMODCACHE = Join-Path $workspace '.cache/toolchain/gomod'; $env:GOPATH = Join-Path $workspace '.cache/toolchain/gopath'
        $env:GOENV = 'off'; $env:GOFLAGS = ''; $env:GOWORK = 'off'; $env:GOPROXY = 'off'; $env:GOSUMDB = 'off'; $env:GOTOOLCHAIN = 'local'
        & $go run tools/tun-release-sign.go -version $version -payload-dir $payload -private-key-file $private.FullName -expected-public-key $ReleasePublicKeyBase64 -output-dir (Join-Path $stage 'signed-manifest')
        if ($LASTEXITCODE) { throw 'Signing failed.' }
    } finally {
        Pop-Location
        foreach ($name in $environmentNames) { [Environment]::SetEnvironmentVariable($name, $previousEnvironment[$name], 'Process') }
    }
    foreach ($name in @('tun-release.json','tun-release.sig')) {
        Copy-Exclusive (Join-Path $stage ('signed-manifest/' + $name)) (Join-Path $update $name)
        Add-TrialPayload (Join-Path $update $name) ('tun-update/' + $name)
    }
    & $setupItem.FullName -verify-bundle $update
    if ($LASTEXITCODE) { throw 'The independently trusted installer rejected this signed bundle.' }
    $zip = Get-TrialPath ('.cache/package/MihomoLite-v' + $version + '-' + $launcherHash.Substring(0,12) + '-tun-trial.zip')
    if (Test-Path -LiteralPath $zip) { throw 'Trial ZIP already exists.' }
    Add-Type -AssemblyName System.IO.Compression
    Add-Type -AssemblyName System.IO.Compression.FileSystem
    $archive = [IO.Compression.ZipFile]::Open($zip, [IO.Compression.ZipArchiveMode]::Create)
    try { foreach ($r in @($trialRecords.Values | Sort-Object path)) { [IO.Compression.ZipFileExtensions]::CreateEntryFromFile($archive, (Get-RRPath $trial $r.path), $r.path, [IO.Compression.CompressionLevel]::Optimal) | Out-Null } } finally { $archive.Dispose() }
    $archive = [IO.Compression.ZipFile]::OpenRead($zip)
    try {
        $seen = @{}
        foreach ($entry in $archive.Entries) {
            if ($seen.ContainsKey($entry.FullName) -or -not $trialRecords.ContainsKey($entry.FullName)) { throw 'Duplicate or unexpected ZIP entry.' }
            $seen[$entry.FullName] = $true
            $expected = $trialRecords[$entry.FullName]
            $stream = $entry.Open(); $sha = [Security.Cryptography.SHA256]::Create()
            try { $actual = [BitConverter]::ToString($sha.ComputeHash($stream)).Replace('-','').ToLowerInvariant() } finally { $stream.Dispose(); $sha.Dispose() }
            if ($actual -cne $expected.sha256 -or $entry.Length -ne $expected.size) { throw 'ZIP payload hash/size mismatch.' }
        }
        if ($seen.Count -ne $trialRecords.Count) { throw 'ZIP entry count mismatch.' }
    } finally { $archive.Dispose() }
    $record.status = 'verified-payload-awaiting-protection'; $record.archive = $zip; $record.archiveSha256 = (Get-FileHash -LiteralPath $zip -Algorithm SHA256).Hash.ToLowerInvariant(); $record.signatureVerified = $true; $record.payloads = @($trialRecords.Values | Sort-Object path)
    }
} finally {
    $after = Get-TrialProtectedState
    $changed = @(); $added = @(); $removed = @()
    foreach ($key in $before.files.Keys) {
        if (-not $after.files.ContainsKey($key)) { $removed += $key }
        elseif ($before.files[$key].sha256 -cne $after.files[$key].sha256 -or $before.files[$key].size -ne $after.files[$key].size) { $changed += $key }
    }
    foreach ($key in $after.files.Keys) { if (-not $before.files.ContainsKey($key)) { $added += $key } }
    $protection = [ordered]@{checked=$before.files.Count;changed=$changed;added=$added;removed=$removed;unreadableBefore=$before.unreadable;unreadableAfter=$after.unreadable;before=@($before.files.Values | Sort-Object path);after=@($after.files.Values | Sort-Object path)}
    if ($stage) { Write-TrialJson (Join-Path $stage 'protected.json') $protection }
    if ($changed.Count -or $added.Count -or $removed.Count) {
        if ($stage) { Write-TrialJson (Join-Path $stage 'failed-protection.json') ([ordered]@{status='failed-protection-check';installed=$false;tunActivated=$false;promoted=$false}) }
        throw 'Protected workspace files changed during trial packaging; inspect protected.json.'
    }
}
if ($PrepareOnly) {
    Write-Output ('Prepared trial stage (signature still required): ' + $stage)
    Write-Output ('Prepared public payload count: ' + $trialRecords.Count)
} else {
    $record.status = 'verified-complete'
    $record['protected'] = [ordered]@{checked=$protection.checked;changed=$protection.changed;added=$protection.added;removed=$protection.removed;unreadableBefore=$protection.unreadableBefore;unreadableAfter=$protection.unreadableAfter}
    $publicManifest = [ordered]@{schemaVersion=1;version=$version;mode='complete-isolated-signed-trial';status='verified-complete';sourceVerified=$true;signatureVerified=$true;launcherSha256=$launcherHash;coreSha256=$coreHash;setupSha256=$setupHash;publicKey=$ReleasePublicKeyBase64;archive=[ordered]@{name=[IO.Path]::GetFileName($zip);sha256=$record.archiveSha256;size=[long](Get-Item -LiteralPath $zip).Length};files=$record.payloads;validationScope=$validationEvidence.scope;realTunUacValidated=$false;installed=$false;promoted=$false}
    Write-TrialJson ($zip + '.manifest.json') $publicManifest
    if (Test-Path -LiteralPath ($zip + '.sha256')) { throw 'ZIP checksum sidecar already exists.' }
    [IO.File]::WriteAllText(($zip + '.sha256'), $record.archiveSha256 + '  ' + [IO.Path]::GetFileName($zip) + [Environment]::NewLine, (New-Object Text.UTF8Encoding($false)))
    Write-TrialJson (Join-Path $stage 'trial.json') $record
    Write-Output ('Trial stage: ' + $stage)
    Write-Output ('Trial ZIP: ' + $zip)
    Write-Output ('ZIP SHA-256: ' + $record.archiveSha256)
    Write-Output ('ZIP verified payload count: ' + $trialRecords.Count)
}
