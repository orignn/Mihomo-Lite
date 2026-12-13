#requires -Version 5.1
<#
Offline-only notice binding for an isolated TUN trial. Public upstream evidence is
reused unchanged; only current local Go dependency evidence is rebound. This does
not refresh a release resource cache, assert new upstream facts, or publish/adopt.
#>
[CmdletBinding()]
param(
    [string]$WorkspaceRoot = '',
    [Parameter(Mandatory = $true)][string]$PublicResourceRoot,
    [string]$OutputRoot = '',
    [switch]$PassThru
)
$ErrorActionPreference = 'Stop'
Set-StrictMode -Version 2.0
if (-not $WorkspaceRoot) { $WorkspaceRoot = Split-Path -Parent $PSScriptRoot }
. (Join-Path $PSScriptRoot 'release-resource-cache.ps1')
$workspace = Get-RRRoot ([IO.Path]::GetFullPath($WorkspaceRoot))
$public = Get-RRRoot ([IO.Path]::GetFullPath($PublicResourceRoot))
$publicPrefix = (Join-Path $workspace '.cache/downloads').TrimEnd('\') + '\'
if (-not $public.StartsWith($publicPrefix, [StringComparison]::OrdinalIgnoreCase)) { throw 'PublicResourceRoot must be an explicit public batch inside workspace .cache/downloads.' }

function Read-TrialNoticeJson([string]$Root, [string]$Relative) { Read-RRJson $Root $Relative }
function Get-TrialNoticeHash([byte[]]$Bytes) {
    $sha = [Security.Cryptography.SHA256]::Create()
    try { [BitConverter]::ToString($sha.ComputeHash($Bytes)).Replace('-', '').ToLowerInvariant() } finally { $sha.Dispose() }
}
function Copy-TrialNoticeRecord($Record, [string]$RootKind) {
    [pscustomobject]@{path=$Record.path;sha256=$Record.sha256;size=[long]$Record.size;rootKind=$RootKind}
}
function Get-TrialNoticeLicenses([string]$Relative) {
    $directory = Get-RRPath $workspace $Relative -Directory
    foreach ($child in @(Get-ChildItem -LiteralPath $directory -Force | Sort-Object Name)) {
        $r = $Relative + '/' + $child.Name
        $null = Get-RRPath $workspace $r -Directory:$child.PSIsContainer
        if ($child.PSIsContainer) { Get-TrialNoticeLicenses $r }
        elseif ($child.Name -match '^(?i:LICENSE|LICENCE|NOTICE|COPYING|COPYRIGHT)(?:[._-][A-Za-z0-9._-]+)?$') { $r }
    }
}
function Get-TrialNoticeModuleLocks {
    $mod = [IO.File]::ReadAllText((Get-RRPath $workspace 'go.mod'))
    $sum = [IO.File]::ReadAllText((Get-RRPath $workspace 'go.sum'))
    if ($mod -match '(?m)^\s*(replace|exclude)\b' -or $mod -match '/\*') { throw 'Unsupported go.mod replace/exclude/comment syntax.' }
    $locks = @{}
    foreach ($line in $sum.Split([char]10)) {
        if ([string]::IsNullOrWhiteSpace($line)) { continue }
        if ($line.Trim() -notmatch '^([a-z0-9][A-Za-z0-9._~!/+\-]*) (v[0-9][A-Za-z0-9.+\-]*)(/go\.mod)? (h1:[A-Za-z0-9+/]{43}=)$') { throw 'Malformed module content lock.' }
        $name=$Matches[1]; $version=$Matches[2]; $modSuffix=$Matches[3]; $value=$Matches[4]
        if ($name -notmatch '^[a-z0-9][a-z0-9.-]*\.[a-z][A-Za-z0-9._~!/+\-]*/' -or $name.Contains('..') -or $name.Contains('!') -or $name.Contains('//')) { throw 'Non-public or unsafe module name.' }
        if (-not $modSuffix) {
            $key=$name+'@'+$version
            if ($locks.ContainsKey($key)) { throw 'Duplicate module content lock.' }
            $locks[$key]=[pscustomobject]@{module=$name;version=$version;goSum=$value}
        }
    }
    $inRequire=$false
    foreach ($line in $mod.Split([char]10)) {
        $text=($line -replace '//.*$','').Trim()
        if ($text -eq 'require (') { $inRequire=$true; continue }
        if ($inRequire -and $text -eq ')') { $inRequire=$false; continue }
        if ($inRequire -or $text -match '^require ') {
            $text=$text -replace '^require\s+',''
            if (-not $text) { continue }
            if ($text -notmatch '^(\S+)\s+(v\S+)$' -or -not $locks.ContainsKey($Matches[1]+'@'+$Matches[2])) { throw 'Required module lacks a pinned content hash.' }
        }
    }
    if (-not $locks.Count) { throw 'No pinned public modules.' }
    @($locks.Values | Sort-Object module,version)
}

$resource = Read-TrialNoticeJson $public 'resources.json'
if ($resource.schemaVersion -ne 1 -or $resource.status -cne 'completed') { throw 'Require completed public resource evidence.' }
$resourceSeen=@{}
foreach ($r in @($resource.files)) {
    Assert-RRRecord $public $r
    if ($resourceSeen.ContainsKey($r.path)) { throw 'Duplicate public resource record.' }
    $resourceSeen[$r.path]=$r
}
$inventory=Get-RRInventory $public $resource.geoDataRoot $resource.componentManifest $resource.noticeManifest
if (@($inventory.files).Count -ne @($resource.files).Count) { throw 'Public resource inventory count mismatch.' }
foreach ($r in @($inventory.files)) {
    if (-not $resourceSeen.ContainsKey($r.path) -or $resourceSeen[$r.path].sha256 -cne $r.sha256 -or $resourceSeen[$r.path].size -ne $r.size) { throw 'Public resource inventory mismatch.' }
}
$old = Read-TrialNoticeJson $public $resource.noticeManifest
$sources = Read-TrialNoticeJson $public 'LICENSES/sources.json'
$index = Read-TrialNoticeJson $public 'LICENSES/manifest.json'
if ($old.status -cne 'verified-ready' -or -not $old.redistributionReady -or @($old.blockingIssues).Count) { throw 'Original public notices are blocked.' }
$oldRecords=@{}
foreach ($r in @($old.records)) {
    Assert-RRRecord $public $r
    if ($oldRecords.ContainsKey($r.path)) { throw 'Duplicate old notice record.' }
    $oldRecords[$r.path]=$r
}
$expectedIndexed=@($old.records | Where-Object { $_.path.StartsWith('LICENSES/',[StringComparison]::Ordinal) -and $_.path -cne 'LICENSES/manifest.json' })
if ($index.schemaVersion -ne 1 -or @($index.records).Count -ne $expectedIndexed.Count) { throw 'Old license index count mismatch.' }
foreach ($r in @($index.records)) {
    if (-not $oldRecords.ContainsKey($r.path) -or $oldRecords[$r.path].sha256 -cne $r.sha256 -or $oldRecords[$r.path].size -ne $r.size) { throw 'Old license index mismatch.' }
}
if (@($index.sourceArchives).Count -ne @($old.sourceArchives).Count) { throw 'Old source archive count mismatch.' }
foreach ($r in @($old.sourceArchives)) {
    if ($r.repository -cnotin @('MetaCubeX/mihomo','MetaCubeX/meta-rules-dat','Zephyruso/zashboard') -or $r.commit -cnotmatch '^[a-f0-9]{40}$' -or $r.url -cne ('https://github.com/'+$r.repository+'/archive/'+$r.commit+'.tar.gz')) { throw 'Unapproved fixed public source archive identity.' }
    Assert-RRRecord $public $r
    if (@($index.sourceArchives | Where-Object { $_.path -ceq $r.path -and $_.sha256 -ceq $r.sha256 -and $_.size -eq $r.size -and $_.commit -ceq $r.commit -and $_.url -ceq $r.url }).Count -ne 1) { throw 'Old source archive index mismatch.' }
}
$inputs=New-Object 'Collections.Generic.List[object]'
$inputSeen=@{}
function Add-TrialNoticeInput($Record,[string]$RootKind) {
    $key=$RootKind+':'+$Record.path
    if ($inputSeen.ContainsKey($key)) {
        $prior=$inputSeen[$key]
        if ($prior.sha256 -cne $Record.sha256 -or $prior.size -ne $Record.size) { throw 'Conflicting notice input record.' }
        return
    }
    $r=Copy-TrialNoticeRecord $Record $RootKind
    $inputSeen[$key]=$r; $inputs.Add($r)
}
$changedLocks=New-Object 'Collections.Generic.List[string]'
foreach ($r in @($old.inputs)) {
    if ($r.path -in @('go.mod','go.sum')) {
        $current=Get-RRRecord $workspace $r.path
        if ($current.sha256 -cne $r.sha256 -or $current.size -ne $r.size) { $changedLocks.Add($r.path) }
        Add-TrialNoticeInput $current 'workspace'
    } elseif ($r.path.StartsWith('.cache/downloads/',[StringComparison]::Ordinal)) {
        Assert-RRRecord $public $r; Add-TrialNoticeInput $r 'public-resource'
    } elseif ($r.path.StartsWith('.cache/toolchain/gomod/',[StringComparison]::Ordinal)) {
        Assert-RRRecord $workspace $r; Add-TrialNoticeInput $r 'workspace'
    } else { throw 'Original evidence has an unapproved input; only go.mod/go.sum may be rebound.' }
}
if ((Test-Path -LiteralPath (Join-Path $workspace 'LICENSE')) -and -not $oldRecords.ContainsKey('LICENSES/project/LICENSE.txt')) { throw 'Project license presence changed; separate evidence review required.' }
$moduleLocks=@(Get-TrialNoticeModuleLocks)
foreach ($oldModule in @($sources.goModules)) {
    if (@($moduleLocks | Where-Object { $_.module -ceq $oldModule.module -and $_.version -ceq $oldModule.version -and $_.goSum -ceq $oldModule.goSum }).Count -ne 1) { throw 'An original module was removed or changed; this narrow additive binding refuses it.' }
}
Add-Type -AssemblyName System.IO.Compression.FileSystem
$moduleEvidence=New-Object 'Collections.Generic.List[object]'
$licenseInputs=New-Object 'Collections.Generic.List[object]'
foreach ($m in $moduleLocks) {
    $escaped=[regex]::Replace($m.module,'[A-Z]',{param($match) '!'+$match.Value.ToLowerInvariant()})
    $base='.cache/toolchain/gomod/'+$escaped+'@'+$m.version
    $null=Get-RRPath $workspace $base -Directory
    $cacheBase='.cache/toolchain/gomod/cache/download/'+$escaped+'/@v/'+$m.version
    $ziphash=$cacheBase+'.ziphash'; $zipPath=$cacheBase+'.zip'
    if ([IO.File]::ReadAllText((Get-RRPath $workspace $ziphash)).Trim() -cne $m.goSum) { throw 'Local cached module ziphash differs from go.sum.' }
    $zipRecord=Get-RRRecord $workspace $zipPath
    $zip=[IO.Compression.ZipFile]::OpenRead((Get-RRPath $workspace $zipPath))
    $entryDigests=@{}
    try {
        $entryNames=New-Object 'Collections.Generic.List[string]'
        $entries=@{}
        $prefix=$m.module+'@'+$m.version+'/'
        foreach ($entry in $zip.Entries) {
            if ($entry.FullName.EndsWith('/')) { continue }
            if (-not $entry.FullName.StartsWith($prefix,[StringComparison]::Ordinal) -or $entries.ContainsKey($entry.FullName)) { throw 'Unexpected or duplicate module ZIP entry.' }
            Assert-RRRelative $entry.FullName
            $entries[$entry.FullName]=$entry; $entryNames.Add($entry.FullName)
        }
        $entryNames.Sort([StringComparer]::Ordinal)
        $lines=New-Object Text.StringBuilder
        foreach ($name in $entryNames) {
            $stream=$entries[$name].Open(); $sha=[Security.Cryptography.SHA256]::Create()
            try { $digest=[BitConverter]::ToString($sha.ComputeHash($stream)).Replace('-','').ToLowerInvariant() } finally { $sha.Dispose(); $stream.Dispose() }
            $entryDigests[$name]=$digest
            [void]$lines.Append($digest).Append('  ').Append($name).Append([char]10)
        }
        $sha=[Security.Cryptography.SHA256]::Create()
        try { $actualH1='h1:'+ [Convert]::ToBase64String($sha.ComputeHash([Text.Encoding]::UTF8.GetBytes($lines.ToString()))) } finally { $sha.Dispose() }
        if ($actualH1 -cne $m.goSum) { throw 'Actual module ZIP h1 differs from go.sum.' }
        $modPath=$base+'/go.mod'
        if (-not (Test-Path -LiteralPath (Get-RRPath $workspace $modPath -Missing))) { $modPath=$cacheBase+'.mod' }
        if ([IO.File]::ReadAllText((Get-RRPath $workspace $modPath)) -match '(?m)^\s*replace\b') { throw 'Module replacement declaration is forbidden.' }
        $locks=@((Get-RRRecord $workspace $modPath),(Get-RRRecord $workspace $ziphash),$zipRecord)
        foreach ($r in $locks) { Add-TrialNoticeInput $r 'workspace' }
        $found=@(Get-TrialNoticeLicenses $base)
        if (@($found | Where-Object { [IO.Path]::GetFileName($_) -match '^(?i:LICENSE|LICENCE|COPYING)(?:[._-]|$)' }).Count -eq 0) { throw 'A module has no local license text.' }
        $id=(Get-TrialNoticeHash ([Text.Encoding]::UTF8.GetBytes($m.module+'@'+$m.version))).Substring(0,20)
        $files=@()
        foreach ($file in $found) {
            $relative=$file.Substring($base.Length+1)
            $r=Get-RRRecord $workspace $file
            $entryName=$prefix+$relative
            if (-not $entryDigests.ContainsKey($entryName) -or $entryDigests[$entryName] -cne $r.sha256) { throw 'Module license differs from the Go-locked ZIP.' }
            $target='LICENSES/go-'+$id+'/'+(Get-TrialNoticeHash ([Text.Encoding]::UTF8.GetBytes($relative))).Substring(0,16)+'.txt'
            Add-TrialNoticeInput $r 'workspace'
            $files += [pscustomobject]@{input=$r;path=$target;originalPath=$relative}
            $licenseInputs.Add([pscustomobject]@{input=$r;path=$target})
        }
        $moduleEvidence.Add([pscustomobject]@{module=$m.module;version=$m.version;goSum=$m.goSum;cacheVerification='Actual cached ZIP h1 recomputed against go.sum; each copied license matches its ZIP entry. Offline lock consistency, not a new independent sumdb attestation.';files=$files;lockInputs=$locks})
    } finally { $zip.Dispose() }
}

# All source preflight finishes before the first output directory or payload write.
if (-not $OutputRoot) { $OutputRoot='.cache/package/tun-trial-notices-'+[datetime]::UtcNow.ToString('yyyyMMddTHHmmssfffZ')+'-'+[guid]::NewGuid().ToString('N') }
if ([IO.Path]::IsPathRooted($OutputRoot)) {
    $absolute=[IO.Path]::GetFullPath($OutputRoot)
    if (-not $absolute.StartsWith($workspace+'\',[StringComparison]::OrdinalIgnoreCase)) { throw 'Output must remain inside workspace.' }
    $OutputRoot=$absolute.Substring($workspace.Length+1).Replace('\','/')
}
if ($OutputRoot -cnotmatch '^\.cache/(?:package/tun-trial-notices-[A-Za-z0-9._-]+|tests/opt012/[A-Za-z0-9._/-]+)$') { throw 'OutputRoot must be a new isolated trial notice directory.' }
$out=Get-RRPath $workspace $OutputRoot -Directory -Missing
if (Test-Path -LiteralPath $out) { throw 'Refusing existing notice output.' }
[void][IO.Directory]::CreateDirectory($out)
function Write-TrialNoticeBytes([string]$Relative,[byte[]]$Bytes) {
    $path=Get-RRPath $out $Relative -Missing
    [void][IO.Directory]::CreateDirectory([IO.Path]::GetDirectoryName($path))
    $null=Get-RRPath $out $Relative -Missing
    $stream=[IO.File]::Open($path,[IO.FileMode]::CreateNew,[IO.FileAccess]::Write,[IO.FileShare]::None)
    try { $stream.Write($Bytes,0,$Bytes.Length); $stream.Flush($true) } finally { $stream.Dispose() }
}
function Write-TrialNoticeJson([string]$Relative,$Value) { Write-TrialNoticeBytes $Relative ([Text.Encoding]::UTF8.GetBytes(($Value | ConvertTo-Json -Depth 40)+[Environment]::NewLine)) }
$payload=New-Object 'Collections.Generic.List[object]'
$payloadSeen=@{}
foreach ($r in @($old.records)) {
    if ($r.path -in @('THIRD_PARTY_NOTICES.md','LICENSES/sources.json','LICENSES/manifest.json')) { continue }
    Write-TrialNoticeBytes $r.path ([IO.File]::ReadAllBytes((Get-RRPath $public $r.path)))
    Assert-RRRecord $out $r; $payload.Add((Get-RRRecord $out $r.path)); $payloadSeen[$r.path]=$r
}
foreach ($item in $licenseInputs) {
    if ($payloadSeen.ContainsKey($item.path)) {
        if ($payloadSeen[$item.path].sha256 -cne $item.input.sha256 -or $payloadSeen[$item.path].size -ne $item.input.size) { throw 'Cached/current module license conflict.' }
        continue
    }
    Write-TrialNoticeBytes $item.path ([IO.File]::ReadAllBytes((Get-RRPath $workspace $item.input.path)))
    $record=Get-RRRecord $out $item.path
    if ($record.sha256 -cne $item.input.sha256 -or $record.size -ne $item.input.size) { throw 'New module license copy mismatch.' }
    $payload.Add($record); $payloadSeen[$item.path]=$record
}
$originalNotice=Get-RRRecord $public $resource.noticeManifest
$binding=[ordered]@{mode='offline-local-module-rebind';publicEvidenceRefreshed=$false;originalNoticeManifest=$originalNotice;originalResourceManifest=(Get-RRRecord $public 'resources.json');changedOriginalInputs=@($changedLocks.ToArray());moduleCount=$moduleEvidence.Count;upstreamEvidenceScope='Original fixed public batch reused unchanged; current local Go locks and licenses rebound for this trial only.'}
$sources.goModules=@($moduleEvidence.ToArray())
$sources | Add-Member -NotePropertyName offlineTrialBinding -NotePropertyValue $binding -Force
Write-TrialNoticeJson 'LICENSES/sources.json' $sources
$payload.Add((Get-RRRecord $out 'LICENSES/sources.json'))
$noticeText=[IO.File]::ReadAllText((Get-RRPath $public 'THIRD_PARTY_NOTICES.md'))
$noticeText += [Environment]::NewLine+[Environment]::NewLine+'## Isolated trial offline dependency binding'+[Environment]::NewLine+'The original upstream/public evidence above is reused unchanged, not refreshed or re-attested. Current local go.mod/go.sum are rebound with all locked module license texts. Actual cached module ZIP h1 hashes are recomputed against go.sum and copied license bytes match ZIP entries. This is offline lock consistency, not a new independent sumdb attestation. See LICENSES/sources.json for the exact current modules and original evidence binding.'+[Environment]::NewLine
Write-TrialNoticeBytes 'THIRD_PARTY_NOTICES.md' ([Text.Encoding]::UTF8.GetBytes($noticeText))
$payload.Add((Get-RRRecord $out 'THIRD_PARTY_NOTICES.md'))
$licenseRecords=@($payload | Where-Object { $_.path.StartsWith('LICENSES/',[StringComparison]::Ordinal) } | Sort-Object path)
Write-TrialNoticeJson 'LICENSES/manifest.json' ([ordered]@{schemaVersion=1;records=$licenseRecords;sourceArchives=@($old.sourceArchives)})
$payload.Add((Get-RRRecord $out 'LICENSES/manifest.json'))
foreach ($r in $inputs) { $root=if ($r.rootKind -ceq 'workspace') {$workspace} else {$public}; Assert-RRRecord $root $r }
foreach ($r in $payload) { Assert-RRRecord $out $r }
foreach ($r in @($old.sourceArchives)) { Assert-RRRecord $public $r }
$manifest=[ordered]@{schemaVersion=1;status='verified-ready';verified=$true;redistributionReady=$true;generatedAt=[datetime]::UtcNow.ToString('o');mode='offline-trial-notice-binding';componentManifest=$resource.componentManifest;records=@($payload.ToArray() | Sort-Object path);inputs=@($inputs.ToArray() | Sort-Object rootKind,path);inputRoots=[ordered]@{workspace=$workspace;'public-resource'=$public};sourceArchiveRoot=$public;sourceArchives=@($old.sourceArchives);blockingIssues=@();limitations=@($old.limitations);publicEvidenceBinding=$binding}
Write-TrialNoticeJson 'notices.json' $manifest
$summary=[ordered]@{schemaVersion=1;status='verified-ready';mode='offline-trial-notice-binding';publicResourcesVerified=@($resource.files).Count;originalNoticeRecords=@($old.records).Count;noticeRecords=$payload.Count;licenseIndexRecords=$licenseRecords.Count;moduleCount=$moduleEvidence.Count;moduleLicenseTexts=$licenseInputs.Count;actualModuleZipH1Verified=$moduleEvidence.Count;sourceArchives=@($old.sourceArchives).Count;changedOriginalInputs=@($changedLocks.ToArray());networkUsed=$false;publicEvidenceRefreshed=$false;originalCacheModified=$false;runtimeModified=$false;manifest='notices.json'}
Write-TrialNoticeJson 'preparation.json' $summary
if ($PassThru) { [pscustomobject]@{noticeRoot=$out;noticeManifest='notices.json';manifestPath=(Join-Path $out 'notices.json');summary=$summary} }
else { Write-Output ('NoticeRoot: '+$out); Write-Output 'NoticeManifest: notices.json' }
