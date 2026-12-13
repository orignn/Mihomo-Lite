#requires -Version 5.1
<#
.SYNOPSIS
Reports logical bytes, not allocated or reclaimable disk space. No cleanup mode.
.EXAMPLE
.\tools\preview-workspace-storage.ps1
.EXAMPLE
$r = .\tools\preview-workspace-storage.ps1 -IncludeCandidates -AsJson | ConvertFrom-Json
$r.candidateReview.groups | ForEach-Object { $_.candidates }
#>
[CmdletBinding()]
param([string]$WorkspaceRoot = '', [switch]$IncludeCandidates, [switch]$AsJson)
$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'
$legacyRoot = '.cache/tests/release-tun-verify'
$bundleNames = @('MihomoLite-TUN-Setup.exe','MihomoLite.exe','mihomo.exe','tun-release.json','tun-release.sig')
# Device, offline, recall-on-open, recall-on-data-access. Do not hydrate placeholders.
$specialMask = 0x40 -bor 0x1000 -bor 0x40000 -bor 0x400000

function Get-StorageFailure($Exception) {
    $cause = $Exception.GetBaseException()
    if ($cause -is [UnauthorizedAccessException] -or $cause -is [Security.SecurityException]) { return 'accessDenied' }
    if ($cause -is [IO.FileNotFoundException] -or $cause -is [IO.DirectoryNotFoundException]) { return 'missing' }
    if ($cause -is [IO.IOException] -and ($cause.HResult -band 65535) -in @(32,33)) { return 'inUse' }
    return 'unavailable'
}

# Check ancestors from the volume down, stopping BEFORE inspecting a link's children.
function Get-StoragePathKind([string]$Path) {
    $chain = [Collections.Generic.Stack[string]]::new()
    for ($p = [IO.DirectoryInfo]::new($Path); $null -ne $p; $p = $p.Parent) { $chain.Push($p.FullName) }
    try {
        while ($chain.Count) {
            $a = [int][IO.File]::GetAttributes($chain.Pop())
            if ($a -band [int][IO.FileAttributes]::ReparsePoint) { return 'reparse' }
            if ($a -band $specialMask) { return 'special' }
            if (-not ($a -band [int][IO.FileAttributes]::Directory)) {
                if ($chain.Count) { return 'unexpectedLayout' }; return 'file'
            }
        }
        return 'directory'
    } catch { return (Get-StorageFailure $_.Exception) }
}

function New-StorageRow([string]$Path) {
    [pscustomobject][ordered]@{path=$Path; state='notObserved'; bytes=0L; files=0L; directories=0L;
        skippedReparsePoints=0L; skippedSpecial=0L; accessDenied=0L; unavailable=0L}
}
function Add-StorageGap($Row, [string]$Kind) {
    switch ($Kind) {
        reparse { $Row.skippedReparsePoints++ }
        special { $Row.skippedSpecial++ }
        accessDenied { $Row.accessDenied++ }
        default { $Row.unavailable++ }
    }
}
function Add-StorageRow($To, $From) {
    foreach ($key in @('bytes','files','directories','skippedReparsePoints','skippedSpecial','accessDenied','unavailable')) { $To.$key += $From.$key }
}
function Get-StorageAdvisory([long]$Bytes) {
    $level = if ($Bytes -ge 15GB) { 'high' } elseif ($Bytes -ge 10GB) { 'warning' } else { 'normal' }
    [pscustomobject][ordered]@{level=$level; warningBytes=[long](10GB); highBytes=[long](15GB); blocking=$false}
}

# Attribute/length-only pass. Unknown cache directories and loose files are one anonymous
# remainder. No filenames or exception strings from private/unknown trees reach the report.
function Measure-StorageTree([IO.DirectoryInfo]$Root) {
    $work = New-StorageRow '.'; $cache = New-StorageRow '.cache'; $parts = [ordered]@{}
    foreach ($name in @('build','tests','toolchain','downloads','package')) { $parts[$name] = New-StorageRow ('.cache/'+$name) }
    $other = New-StorageRow '.cache/(other)'; $other.state='remainder'
    $stack = [Collections.Generic.Stack[object]]::new()
    $work.state = Get-StoragePathKind $Root.FullName
    if ($work.state -eq 'directory') { $stack.Push(@{dir=$Root; row=$work; layer='root'}) }
    else { Add-StorageGap $work $work.state }
    while ($stack.Count) {
        $task=$stack.Pop(); $dir=$task.dir; $row=$task.row
        try {
            # Recheck a queued directory, not just its attributes at discovery time.
            $a=[int][IO.File]::GetAttributes($dir.FullName)
            if ($a -band [int][IO.FileAttributes]::ReparsePoint) { Add-StorageGap $row 'reparse'; continue }
            if ($a -band $specialMask) { Add-StorageGap $row 'special'; continue }
            if (-not ($a -band [int][IO.FileAttributes]::Directory)) { Add-StorageGap $row 'changed'; continue }
            $row.directories++
            foreach ($item in $dir.EnumerateFileSystemInfos()) {
                $dest=$row; $layer='inner'; $section=$false
                if ($task.layer -eq 'root' -and $item.Name -ceq '.cache') { $dest=$cache; $layer='cache'; $section=$true }
                elseif ($task.layer -eq 'cache') {
                    if ($parts.Contains($item.Name)) { $dest=$parts[$item.Name]; $section=$true } else { $dest=$other }
                }
                try {
                    $a=[int]$item.Attributes
                    if ($a -band [int][IO.FileAttributes]::ReparsePoint) { if ($section) { $dest.state='reparse' }; Add-StorageGap $dest 'reparse'; continue }
                    if ($a -band $specialMask) { if ($section) { $dest.state='special' }; Add-StorageGap $dest 'special'; continue }
                    if ($item -is [IO.DirectoryInfo]) {
                        if ($section) { $dest.state='directory' }; $stack.Push(@{dir=$item; row=$dest; layer=$layer})
                    } else {
                        if ($section) { $dest.state='unexpectedFile' }; $dest.bytes += $item.Length; $dest.files++
                    }
                } catch { Add-StorageGap $dest (Get-StorageFailure $_.Exception) }
            }
        } catch { Add-StorageGap $row (Get-StorageFailure $_.Exception) }
    }
    $rows=@($parts.Values)+@($other)
    foreach ($r in $rows) { Add-StorageRow $cache $r }; Add-StorageRow $work $cache
    [pscustomobject]@{workspace=$work; cache=$cache; partitions=$rows}
}

# These checks are only used for content reads. LinkType also detects NTFS hard links,
# which FileAttributes.ReparsePoint cannot. Named data streams are not ordinary payload.
function Get-StorageContentKind([string]$Path, [switch]$RejectStreams) {
    $kind=Get-StoragePathKind $Path
    if ($kind -ne 'file') { return $kind }
    try {
        $f=Get-Item -LiteralPath $Path -Force
        if ($null -eq $f.PSObject.Properties['LinkType']) { return 'unavailable' }
        if ($f.LinkType) { return 'linked' }
        if ($RejectStreams) {
            $streams=@(Get-Item -LiteralPath $Path -Stream '*' -Force)
            if ($streams.Count -ne 1 -or $streams[0].Stream -cne ':$DATA') { return 'extraStream' }
        }
        return 'file'
    } catch { return (Get-StorageFailure $_.Exception) }
}

# Match GUID tokens, not arbitrary linked destinations. This handles absolute, relative,
# Markdown and JSON-escaped paths. False positives pin extra copies; no text is echoed.
function Add-StoragePins([string]$Text, $Pins) {
    foreach ($m in [regex]::Matches($Text,'(?i)(?<![0-9a-f])[0-9a-f]{32}(?![0-9a-f])')) { [void]$Pins.Add($m.Value) }
}
function Get-StoragePins([string]$Root) {
    $pins=[Collections.Generic.HashSet[string]]::new([StringComparer]::OrdinalIgnoreCase)
    $active=[Collections.Generic.HashSet[string]]::new([StringComparer]::OrdinalIgnoreCase)
    $info=[ordered]@{scope='Root AGENTS.md, WORKSPACE.md, README.md, CURRENT.json; release/current.json and README.md; docs/**/*.md; visible Win32 process paths/arguments.';
        filesRead=0; accessDenied=0; otherGaps=0; processSnapshot='unavailable'; processesWithMissingMetadata=0}
    $files=[Collections.Generic.List[string]]::new(); $docs=[Collections.Generic.Stack[IO.DirectoryInfo]]::new()
    foreach ($rel in @('AGENTS.md','WORKSPACE.md','README.md','CURRENT.json','release/current.json','release/README.md','docs')) {
        $path=[IO.Path]::Combine($Root,$rel); $kind=Get-StoragePathKind $path
        if ($kind -eq 'missing') { continue }
        if ($kind -eq 'directory' -and $rel -eq 'docs') { $docs.Push([IO.DirectoryInfo]::new($path)) }
        elseif ($kind -eq 'file' -and $rel -ne 'docs') { $files.Add($path) }
        elseif ($kind -eq 'accessDenied') { $info.accessDenied++ } else { $info.otherGaps++ }
    }
    while ($docs.Count) {
        $d=$docs.Pop()
        try {
            $kind=Get-StoragePathKind $d.FullName
            if ($kind -eq 'accessDenied') { $info.accessDenied++; continue }; if ($kind -ne 'directory') { $info.otherGaps++; continue }
            foreach ($f in $d.EnumerateFileSystemInfos()) {
                if ($f -is [IO.DirectoryInfo]) {
                    if ([int]$f.Attributes -band ([int][IO.FileAttributes]::ReparsePoint -bor $specialMask)) { $info.otherGaps++ } else { $docs.Push($f) }
                } elseif ($f.Extension -ieq '.md') { $files.Add($f.FullName) }
            }
        } catch { if ((Get-StorageFailure $_.Exception) -eq 'accessDenied') { $info.accessDenied++ } else { $info.otherGaps++ } }
    }
    foreach ($path in $files) {
        $s=$null; $reader=$null
        try {
            $kind=Get-StorageContentKind $path
            if ($kind -eq 'accessDenied') { $info.accessDenied++; continue }; if ($kind -ne 'file') { $info.otherGaps++; continue }
            $s=[IO.File]::Open($path,[IO.FileMode]::Open,[IO.FileAccess]::Read,[IO.FileShare]::Read)
            if ($s.Length -gt 4MB) { $info.otherGaps++; continue }
            $reader=[IO.StreamReader]::new($s,[Text.UTF8Encoding]::new($false,$true),$true)
            $text=$reader.ReadToEnd(); if ($text.IndexOf([char]0) -ge 0) { $info.otherGaps++; continue }
            Add-StoragePins $text $pins; $info.filesRead++
        } catch { if ((Get-StorageFailure $_.Exception) -eq 'accessDenied') { $info.accessDenied++ } else { $info.otherGaps++ } }
        finally { if ($reader) { $reader.Dispose() }; if ($s) { $s.Dispose() } }
    }
    try {
        $processes=@(Get-CimInstance -ClassName Win32_Process -Property ExecutablePath,CommandLine -OperationTimeoutSec 5 -ErrorAction Stop)
        if ($processes.Count) {
            $info.processSnapshot='observed'
            foreach ($p in $processes) {
                if (-not $p.ExecutablePath -or -not $p.CommandLine) { $info.processesWithMissingMetadata++ }
                Add-StoragePins ([string]$p.ExecutablePath) $active; Add-StoragePins ([string]$p.CommandLine) $active
            }
        }
    } catch { $info.processSnapshot='unavailable' }
    return @{documents=$pins; processes=$active; info=$info}
}

# Get content identity without executing a bundle, interpreting a version, or accepting a
# partial hash. Acquire all five non-sharing read handles before hashing any of them.
function Get-StorageBundle([IO.DirectoryInfo]$Dir) {
    $open=@{}; $sha=$null
    try {
        $kind=Get-StoragePathKind $Dir.FullName
        if ($kind -ne 'directory') { return @{skip=$kind} }
        $members=@{}
        foreach ($item in $Dir.EnumerateFileSystemInfos()) {
            if ($item -isnot [IO.FileInfo] -or $item.Name -cnotin $bundleNames -or $members.ContainsKey($item.Name)) { return @{skip='unexpectedLayout'} }
            $members[$item.Name]=$item
        }
        if ($members.Count -ne $bundleNames.Count) { return @{skip='unexpectedLayout'} }
        foreach ($name in $bundleNames) {
            $item=$members[$name]; $kind=Get-StorageContentKind $item.FullName -RejectStreams
            if ($kind -ne 'file') { return @{skip=$kind} }
            $s=[IO.File]::Open($item.FullName,[IO.FileMode]::Open,[IO.FileAccess]::Read,[IO.FileShare]::None); $open[$name]=$s
            if ($s.Length -le 0 -or $s.Length -gt 99614720 -or $s.Length -ne $item.Length -or
                ($name -ceq 'tun-release.sig' -and $s.Length -ne 64) -or ($name -ceq 'tun-release.json' -and $s.Length -gt 16384)) { return @{skip='unexpectedSize'} }
        }
        $records=[Collections.Generic.List[object]]::new(); $identityLines=[Collections.Generic.List[string]]::new(); [long]$bytes=0
        $sha=[Security.Cryptography.SHA256]::Create()
        foreach ($name in $bundleNames) {
            $s=$open[$name]; $hex=[BitConverter]::ToString($sha.ComputeHash($s)).Replace('-','').ToLowerInvariant(); $bytes+=$s.Length
            $records.Add([ordered]@{name=$name; bytes=$s.Length; sha256=$hex})
            $identityLines.Add($name+':'+$s.Length.ToString([Globalization.CultureInfo]::InvariantCulture)+':'+$hex)
        }
        if ((Get-StoragePathKind $Dir.FullName) -ne 'directory') { return @{skip='changed'} }
        $again=@($Dir.EnumerateFileSystemInfos())
        if ($again.Count -ne $bundleNames.Count) { return @{skip='changed'} }
        foreach ($item in $again) {
            if ($item -isnot [IO.FileInfo] -or $item.Name -cnotin $bundleNames -or ([int]$item.Attributes -band ([int][IO.FileAttributes]::ReparsePoint -bor $specialMask)) -or $item.Length -ne $open[$item.Name].Length) { return @{skip='changed'} }
        }
        $id=[BitConverter]::ToString($sha.ComputeHash([Text.Encoding]::UTF8.GetBytes(($identityLines -join "`n")))).Replace('-','').ToLowerInvariant()
        return @{identity=$id; bytes=$bytes; files=$records.ToArray()}
    } catch { return @{skip=(Get-StorageFailure $_.Exception)} }
    finally { foreach ($s in $open.Values) { $s.Dispose() }; if ($null -ne $sha) { $sha.Dispose() } }
}

function Get-StorageReview([string]$Root) {
    $base=[IO.DirectoryInfo]::new([IO.Path]::Combine($Root,$legacyRoot)); $state=Get-StoragePathKind $base.FullName
    $review=[ordered]@{scope=$legacyRoot; state=$state; referenceCheck=$null; inspected=0; skipped=[ordered]@{nonLegacy=0; legacy=0}; excluded=@(); groups=@(); candidateCount=0; candidateBytes=0L;
        limitation='Manual review only. Byte identity is not proof of a successful run. References outside the stated scope, hidden processes, directory handles, subsequent changes and physical disk savings are not established.'}
    if ($state -ne 'directory') { return $review }
    $dirs=[Collections.Generic.SortedDictionary[string,object]]::new([StringComparer]::Ordinal)
    try {
        foreach ($e in $base.EnumerateFileSystemInfos()) {
            if ($e.Name -cnotmatch '\A[0-9a-fA-F]{32}\z') { $review.skipped.nonLegacy++; continue }
            $dirs.Add($e.Name,$e)
        }
    } catch { $review.state=Get-StorageFailure $_.Exception; return $review }
    if (-not $dirs.Count) { return $review }
    $pins=Get-StoragePins $Root; $review.referenceCheck=$pins.info
    $hold=($pins.info.accessDenied -gt 0 -or $pins.info.otherGaps -gt 0 -or $pins.info.processSnapshot -ne 'observed')
    $sets=[Collections.Generic.SortedDictionary[string,object]]::new([StringComparer]::Ordinal)
    $excluded=[Collections.Generic.List[object]]::new()
    foreach ($entry in $dirs.GetEnumerator()) {
        $name=$entry.Key; $path=$legacyRoot+'/'+$name; $e=$entry.Value
        if ($e -isnot [IO.DirectoryInfo]) { $bundle=@{skip='unexpectedLayout'} }
        elseif ($pins.processes.Contains($name)) { $bundle=@{skip='processReference'} }
        else { $bundle=Get-StorageBundle $e }
        if ($bundle.skip) { $excluded.Add([ordered]@{path=$path; reason=$bundle.skip}); $review.skipped.legacy++; continue }
        $review.inspected++
        if (-not $sets.ContainsKey($bundle.identity)) { $sets[$bundle.identity]=@{files=$bundle.files; copies=[Collections.Generic.List[object]]::new()} }
        $reason=if ($pins.documents.Contains($name)) { 'documentReference' } elseif ($hold) { 'incompleteReferenceCheck' } else { '' }
        $sets[$bundle.identity].copies.Add([ordered]@{path=$path; bytes=$bundle.bytes; reason=$reason})
    }
    $groups=[Collections.Generic.List[object]]::new()
    foreach ($set in $sets.GetEnumerator()) {
        $copies=$set.Value.copies; $keep=@($copies | Where-Object { $_.reason })
        if (-not $keep.Count) { $copies[0].reason='retainRepresentative'; $keep=@($copies[0]) }
        $candidates=@($copies | Where-Object { -not $_.reason })
        foreach ($copy in $candidates) { $copy.reason='byteIdentical'; $review.candidateCount++; $review.candidateBytes+=$copy.bytes }
        $groups.Add([ordered]@{identity=$set.Key; files=$set.Value.files; keep=$keep; candidates=$candidates})
    }
    $review.excluded=$excluded.ToArray(); $review.groups=$groups.ToArray(); return $review
}

if ([string]::IsNullOrWhiteSpace($WorkspaceRoot)) { $WorkspaceRoot=Split-Path -Parent $PSScriptRoot }
$rootPath=$ExecutionContext.SessionState.Path.GetUnresolvedProviderPathFromPSPath($WorkspaceRoot)
if ($rootPath -match '^[/\\]{2}') { throw 'Use a local filesystem workspace, not a network or device path.' }
$tree=Measure-StorageTree ([IO.DirectoryInfo]::new($rootPath))
$report=[ordered]@{schemaVersion=1; observedAtUtc=[datetime]::UtcNow.ToString('o'); measurement='Logical file length per directory entry; metadata snapshot, not allocated bytes. Skipped/unreadable entries are not zero-size evidence.';
    workspace=$tree.workspace; cache=$tree.cache; partitions=$tree.partitions; advisory=(Get-StorageAdvisory $tree.cache.bytes); candidateReview=$null}
if ($IncludeCandidates) { $report.candidateReview=Get-StorageReview $rootPath }
if ($AsJson) { $report | ConvertTo-Json -Depth 12 -Compress; return }
"Scope                     GiB          Bytes      Files  Reparse  Special  Denied  Other gaps  State"
foreach ($r in @($report.workspace,$report.cache)+$report.partitions) {
    '{0,-20} {1,8:F3} {2,14} {3,10} {4,8} {5,8} {6,7} {7,11}  {8}' -f $r.path,($r.bytes/1GB),$r.bytes,$r.files,$r.skippedReparsePoints,$r.skippedSpecial,$r.accessDenied,$r.unavailable,$r.state
}
$report.measurement
"Cache advisory: $($report.advisory.level) (10 GiB warning, 15 GiB high; advisory only)."
if ($IncludeCandidates) {
    $rev=$report.candidateReview
    "Legacy review: $($rev.state); $($rev.inspected) fingerprinted; $($rev.skipped.nonLegacy) non-legacy entries ignored; $($rev.skipped.legacy) legacy entries excluded."
    if ($rev.referenceCheck) { "Reference scope: $($rev.referenceCheck.scope) Document access denials: $($rev.referenceCheck.accessDenied); other gaps: $($rev.referenceCheck.otherGaps); process snapshot: $($rev.referenceCheck.processSnapshot); processes with missing fields: $($rev.referenceCheck.processesWithMissingMetadata)." }
    foreach ($e in $rev.excluded) { "EXCLUDED $($e.path) ($($e.reason))" }
    foreach ($g in $rev.groups) {
        "Group SHA-256: $($g.identity)"
        foreach ($e in $g.keep) { "  KEEP $($e.path) [$($e.bytes) bytes; $($e.reason)]" }
        foreach ($e in $g.candidates) { "  REVIEW $($e.path) [$($e.bytes) bytes; $($e.reason)]" }
    }
    "Review candidates: $($rev.candidateCount); logical bytes: $($rev.candidateBytes). $($rev.limitation)"
}
