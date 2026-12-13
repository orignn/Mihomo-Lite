#requires -Version 5.1
# Windows / NTFS, synthetic fixtures only. No launcher, verifier, build or real workspace scan.
[CmdletBinding()] param()
$ErrorActionPreference='Stop'; $ProgressPreference='SilentlyContinue'
$project=Split-Path -Parent $PSScriptRoot; $preview=Join-Path $project 'tools/preview-workspace-storage.ps1'
$base=Join-Path $project '.cache/tests/workspace-storage'; $id=[guid]::NewGuid().ToString('N')
$chain=[Collections.Generic.Stack[string]]::new()
for ($d=[IO.DirectoryInfo]::new($base); $null -ne $d; $d=$d.Parent) { $chain.Push($d.FullName) }
while ($chain.Count) {
    $path=$chain.Pop()
    try { $attrs=[IO.File]::GetAttributes($path) }
    catch [IO.FileNotFoundException] { [void][IO.Directory]::CreateDirectory($path); $attrs=[IO.File]::GetAttributes($path) }
    catch [IO.DirectoryNotFoundException] { [void][IO.Directory]::CreateDirectory($path); $attrs=[IO.File]::GetAttributes($path) }
    if (($attrs -band [IO.FileAttributes]::ReparsePoint) -or -not ($attrs -band [IO.FileAttributes]::Directory)) { throw 'Unsafe test parent.' }
}
$run=(New-Item -Path (Join-Path $base $id) -ItemType Directory).FullName
$meta=Join-Path $run 'metadata'; $fixture=Join-Path $run 'legacy'; $scope='.cache/tests/release-tun-verify'; $names=@('MihomoLite-TUN-Setup.exe','MihomoLite.exe','mihomo.exe','tun-release.json','tun-release.sig')
$rows=[Collections.Generic.List[object]]::new(); $encoding=[Text.UTF8Encoding]::new($false)
function Put([string]$Root,[string]$Relative,[string]$Text) {
    $p=[IO.Path]::GetFullPath((Join-Path $Root $Relative)); if (-not $p.StartsWith($run+'\',[StringComparison]::OrdinalIgnoreCase)) { throw 'Unsafe fixture destination.' }
    [void][IO.Directory]::CreateDirectory([IO.Path]::GetDirectoryName($p)); [IO.File]::WriteAllText($p,$Text,$encoding)
}
function Token([int]$N) { $N.ToString('x32') }
function Bundle([string]$Root,[string]$Rel,[string]$Variant='A',[string]$Omit='') {
    foreach ($name in $names) {
        if ($name -ceq $Omit) { continue }; $s=switch -CaseSensitive ($name) {
            'MihomoLite.exe' { if ($Variant -eq 'S') { 'core' } else { 'tool' } }
            'mihomo.exe' { if ($Variant -eq 'S') { 'tool' } else { 'core' } }
            'MihomoLite-TUN-Setup.exe' { 'test-not-executable' }
            'tun-release.json' { '{"version":"0.0.0"}' }
            'tun-release.sig' { if ($Variant -eq 'B') { 'b'*64 } else { 'a'*64 } }
        }; Put $Root ($Rel+'/'+$name) $s
    }
}
function Assert([bool]$Ok,[string]$Why) { if (-not $Ok) { throw $Why } }
function Case([string]$Name,[scriptblock]$Body) {
    try { & $Body; $rows.Add(@{name=$Name;status='PASS'}); "PASS $Name" }
    catch { $rows.Add(@{name=$Name;status='FAIL';message=$_.Exception.Message}); "FAIL $Name : $($_.Exception.Message)" }
}
function Review { $json=@(& $preview -WorkspaceRoot $fixture -IncludeCandidates -AsJson *>&1); Assert ($json.Count -eq 1 -and $json[0] -is [string]) 'JSON not standalone'; return ($json[0] | ConvertFrom-Json) }
function TreeStamp([string]$Path) {
    # Only used on a tiny, link-free synthetic tree (before link cases).
    @(Get-ChildItem -LiteralPath $Path -Recurse -Force | Sort-Object FullName | ForEach-Object {
        # NTFS can return stale directory-index timestamps immediately after fixture creation.
        # Compare the namespace plus refreshed file write times, lengths and hashes instead.
        $stamp=$_.FullName; if ($_.PSIsContainer) { $stamp+=':directory' } else { $_.Refresh(); $stamp+=':'+$_.LastWriteTimeUtc.Ticks+':'+$_.Length+':'+(Get-FileHash -LiteralPath $_.FullName).Hash }; $stamp
    }) -join "`n"
}

Put $meta 'data/private-name.yaml' 'private-sentinel'; Put $meta '.cache/build/small' 'ab'; Put $meta '.cache/downloads/public' 'abc'; Put $meta '.cache/unknown/private-filename' '1234'; Put $meta '.cache/loose' 'z'
Case 'exact logical totals, partitions and anonymous remainder; no private names or content' {
    $s=[IO.File]::Open((Join-Path $meta 'data/private-name.yaml'),'Open','Read','None')
    try { $o=@(& $preview -WorkspaceRoot $meta -AsJson *>&1) } finally { $s.Dispose() }
    Assert ($o.Count -eq 1 -and $o[0] -is [string]) 'extra stream output'; $r=$o[0] | ConvertFrom-Json
    Assert ($r.schemaVersion -eq 1 -and $r.workspace.bytes -eq 26 -and $r.workspace.files -eq 5 -and $r.cache.bytes -eq 10 -and $r.cache.files -eq 4) 'incorrect totals'
    Assert ($r.partitions.Count -eq 6 -and ($r.partitions | Where-Object path -eq '.cache/(other)').bytes -eq 5 -and $r.partitions[0].bytes -eq 2) 'partition totals'
    Assert ($r.workspace.unavailable -eq 0 -and $r.workspace.accessDenied -eq 0 -and $r.advisory.level -eq 'normal' -and $null -eq $r.candidateReview) 'default not metadata-only'
    Assert ($o[0] -notmatch 'private-name|private-sentinel|private-filename') 'private data exposed'
}
Case '10/15 GiB notification boundaries are inclusive and nonblocking (no giant fixtures)' {
    & { $null=. $preview -WorkspaceRoot $meta -AsJson; foreach ($t in @(@((10GB-1),'normal'),@(10GB,'warning'),@((15GB-1),'warning'),@(15GB,'high'))) {
        $a=Get-StorageAdvisory $t[0]; Assert ($a.level -ceq $t[1] -and -not $a.blocking) 'threshold or blocking'
    } }
}
Case 'text presentation, missing candidate root and no mutation switch' {
    $r=& $preview -WorkspaceRoot $meta -IncludeCandidates -AsJson | ConvertFrom-Json
    Assert ($r.candidateReview.state -eq 'missing' -and $r.candidateReview.candidateCount -eq 0) 'missing root misreported'
    $text=(& $preview -WorkspaceRoot $meta | Out-String); Assert ($text -match 'Cache advisory: normal' -and $text -notmatch 'private-sentinel') 'text report'
    $rejected=$false; try { $null=& $preview -WorkspaceRoot $meta -Apply } catch [Management.Automation.ParameterBindingException] { $rejected=$true }; Assert $rejected 'accepted cleanup switch'
}

foreach ($n in @(3,1,2,5,4,6,7,8,9,10,11)) { $v=if ($n -in @(4,5)) {'B'} elseif ($n -eq 6) {'S'} else {'A'}; Bundle $fixture ($scope+'/'+(Token $n)) $v }
Put $fixture ($scope+'/'+(Token 7)+'/extra') 'failed'; Put $fixture ($scope+'/'+(Token 8)+'/tun-release.sig') ''; Bundle $fixture ($scope+'/'+(Token 12)) 'A' 'tun-release.sig'
Bundle $fixture ($scope+'/run-'+(Token 13)); Bundle $fixture ($scope+'/unknown-name'); Bundle $fixture ('release/'+(Token 14)); Bundle $fixture ('.cache/downloads/'+(Token 15)); Bundle $fixture ('.cache/tests/big/'+(Token 16))
Put $fixture 'docs/notes/report.md' ('retain ../'+$scope+'/'+(Token 3)+'/mihomo.exe'); Put $fixture 'CURRENT.json' ('{"pin":"'+$scope.Replace('/','\\')+'\\'+(Token 2)+'"}')
Set-Content -LiteralPath (Join-Path $fixture ($scope+'/'+(Token 10)+'/mihomo.exe')) -Stream 'canary' -Value 'named stream' -NoNewline -Encoding Ascii
$locked=Join-Path $fixture ($scope+'/'+(Token 9)+'/mihomo.exe')
# Duplicate rows not referenced by any real process: test real lock handling separately.
$probe=$null; $snapshot=TreeStamp $fixture
try {
    $probe=[IO.File]::Open($locked,'Open','Read','ReadWrite')
    Case 'five named hashes, lengths, group/keep/candidate bytes and bounded references' {
        $review=(Review).candidateReview; $kept=@($review.groups | ForEach-Object { $_.keep } | ForEach-Object { $_.path }); $cands=@($review.groups | ForEach-Object { $_.candidates } | ForEach-Object { $_.path })
        Assert ($review.referenceCheck.processSnapshot -eq 'observed' -and $review.referenceCheck.otherGaps -eq 0) 'reference snapshot incomplete'
        Assert ($review.groups.Count -eq 3 -and $review.inspected -eq 7) ('unexpected grouping/eligible count: '+$review.groups.Count+'/'+$review.inspected+'; exclusions: '+(($review.excluded | ForEach-Object reason) -join ','))
        Assert ($review.candidateCount -eq 3 -and $cands -contains ($scope+'/'+(Token 1)) -and $cands -contains ($scope+'/'+(Token 5)) -and $cands -contains ($scope+'/'+(Token 11))) 'unexpected candidate paths'
        Assert ($kept -contains ($scope+'/'+(Token 2)) -and $kept -contains ($scope+'/'+(Token 3)) -and $kept -contains ($scope+'/'+(Token 4)) -and $kept -contains ($scope+'/'+(Token 6))) 'lost pin/representative'
        foreach ($g in $review.groups) { Assert ($g.identity -cmatch '^[0-9a-f]{64}$' -and $g.files.Count -eq 5 -and @($g.files | Where-Object { $_.sha256 -cnotmatch '^[0-9a-f]{64}$' }).Count -eq 0) 'malformed identity' }
        $realBytes=(Get-ChildItem -LiteralPath (Join-Path $fixture ($scope+'/'+(Token 1))) -File | Measure-Object Length -Sum).Sum
        Assert ($review.candidateBytes -eq 3*$realBytes) 'incorrect candidate bytes'
        Assert ($review.skipped.nonLegacy -eq 2 -and $review.skipped.legacy -eq 5) 'wrong exclusion counts'
        Assert (@($review.excluded | Where-Object reason -eq 'extraStream').Count -eq 1 -and @($review.excluded | Where-Object reason -eq 'inUse').Count -eq 1) 'busy/ADS not excluded'
        $next=(Review).candidateReview; Assert (($review.groups | ConvertTo-Json -Depth 8 -Compress) -ceq ($next.groups | ConvertTo-Json -Depth 8 -Compress)) 'unstable group/row ordering'
    }
} finally { if ($probe) { $probe.Dispose() } }
Case 'two reviews made no file, directory or payload edits' {
    $after=TreeStamp $fixture
    if ($after -cne $snapshot) {
        $changed=@(Compare-Object ($snapshot -split "`n") ($after -split "`n") | Select-Object -First 4 | ForEach-Object { ([string]$_.InputObject).Replace($fixture,'fixture') })
        throw ('Synthetic snapshot changed: '+($changed -join '; '))
    }
}
Case 'unreadable reference document withholds ALL recommendations' {
    $s=[IO.File]::Open((Join-Path $fixture 'CURRENT.json'),'Open','Read','None'); try { $r=(Review).candidateReview } finally { $s.Dispose() }
    Assert ($r.referenceCheck.otherGaps -ge 1 -and $r.candidateCount -eq 0 -and $r.inspected -gt 0) 'incomplete reference scope accepted'
}
Case 'visible process reference retained; unavailable process enumeration fails closed' {
    function Get-CimInstance { [CmdletBinding()] param($ClassName,$Property,$OperationTimeoutSec); [pscustomobject]@{ExecutablePath='fixture';CommandLine=('verify '+(Token 11))} }
    $r=(Review).candidateReview; Assert (@($r.excluded | Where-Object { $_.path -eq ($scope+'/'+(Token 11)) -and $_.reason -eq 'processReference' }).Count -eq 1) 'active reference not excluded'
    function Get-CimInstance { [CmdletBinding()] param($ClassName,$Property,$OperationTimeoutSec); throw 'test unavailable' }
    $r=(Review).candidateReview; Assert ($r.candidateCount -eq 0 -and $r.referenceCheck.processSnapshot -eq 'unavailable') 'unavailable snapshot accepted'
}
Case 'hard-linked payload excluded even without reparse attributes' {
    $rel=$scope+'/'+(Token 17); Bundle $fixture $rel 'A' 'mihomo.exe'; Put $run 'link-target.bin' 'core'; $p=Join-Path $fixture ($rel+'/mihomo.exe')
    $null=New-Item -ItemType HardLink -Path $p -Target (Join-Path $run 'link-target.bin'); $r=(Review).candidateReview
    Assert (@($r.excluded | Where-Object { $_.path -eq $rel -and $_.reason -eq 'linked' }).Count -eq 1) 'hard link accepted'
}
Case 'junction and descendant beneath linked WorkspaceRoot are not traversed' {
    $p=Join-Path $fixture ($scope+'/'+(Token 18)); $target=Join-Path $run 'junction-target'; Put $target 'nested/canary' 'do not traverse'
    $null=New-Item -ItemType Junction -Path $p -Target $target
    try {
        $r=Review; Assert ($r.workspace.skippedReparsePoints -ge 1 -and @($r.candidateReview.excluded | Where-Object reason -eq 'reparse').Count -eq 1) 'junction not recorded'
        $q=& $preview -WorkspaceRoot (Join-Path $p 'nested') -IncludeCandidates -AsJson | ConvertFrom-Json
        Assert ($q.workspace.state -eq 'reparse' -and $q.workspace.files -eq 0 -and $q.candidateReview.candidateCount -eq 0) 'followed linked ancestor'
    } finally {
        $j=Get-Item -LiteralPath $p -Force; if ($j.FullName -cne [IO.Path]::GetFullPath($p) -or -not $j.FullName.StartsWith($run+'\',[StringComparison]::OrdinalIgnoreCase) -or $j.LinkType -ne 'Junction') { throw 'Refused fixture junction removal.' }
        [IO.Directory]::Delete($j.FullName,$false)
    }
}
Case 'directory access denial is counted without traversing or changing that ACL' {
    $rbase=Join-Path $run 'denied-tree'; Put $rbase '.cache/build/closed/file' 'private'; $path=Join-Path $rbase '.cache/build/closed'; $original=Get-Acl -LiteralPath $path; $acl=Get-Acl -LiteralPath $path
    $rule=[Security.AccessControl.FileSystemAccessRule]::new([Security.Principal.WindowsIdentity]::GetCurrent().User,'ListDirectory','Deny'); $acl.AddAccessRule($rule)
    try { Set-Acl -LiteralPath $path -AclObject $acl; $r=& $preview -WorkspaceRoot $rbase -AsJson | ConvertFrom-Json; Assert ($r.workspace.accessDenied -ge 1 -and $r.partitions[0].accessDenied -ge 1 -and $r.workspace.files -eq 0) 'denial absent' }
    finally { Set-Acl -LiteralPath $path -AclObject $original }
}
$result=[ordered]@{engine=$PSVersionTable.PSVersion.ToString(); passed=@($rows | Where-Object status -eq 'PASS').Count; failed=@($rows | Where-Object status -eq 'FAIL').Count; cases=$rows.ToArray()}
[IO.File]::WriteAllText((Join-Path $run 'results.json'),($result | ConvertTo-Json -Depth 5),$encoding)
"PowerShell $($result.engine): $($result.passed) passed, $($result.failed) failed; .cache/tests/workspace-storage/$id/results.json"
if ($result.failed) { throw 'Isolated workspace storage regression failed.' }
