#requires -Version 5.1
[CmdletBinding()]
param([string]$WorkspaceRoot = '')
$ErrorActionPreference = 'Stop'
if (-not $WorkspaceRoot) { $WorkspaceRoot = Split-Path -Parent $PSScriptRoot }
. (Join-Path $WorkspaceRoot 'tools/release-resource-cache.ps1')
$run = Join-Path $WorkspaceRoot ('.cache/tests/release-resource-cache/' + [guid]::NewGuid().ToString('N'))
[void][IO.Directory]::CreateDirectory($run)
$rows = New-Object 'Collections.Generic.List[object]'
$g = '.cache/downloads/release-geodata-fixture'
$c = '.cache/downloads/release-components-fixture/components.json'
$n = '.cache/downloads/release-notices-fixture/notices.json'
function Put($Root,$Path,$Text) { $p=Join-Path $Root $Path; [void][IO.Directory]::CreateDirectory([IO.Path]::GetDirectoryName($p)); [IO.File]::WriteAllText($p,$Text,(New-Object Text.UTF8Encoding($false))) }
function Json($Root,$Path,$Value) { Put $Root $Path ($Value | ConvertTo-Json -Depth 25) }
function Assert($Condition,$Label) { if (-not $Condition) { throw $Label } }
function Reject([scriptblock]$Action) { $rejected=$false; try { $null=& $Action } catch { $rejected=$true }; Assert $rejected 'Expected rejection' }
function Case($Name,[scriptblock]$Action) { try { & $Action; $rows.Add(@{name=$Name;status='PASS'}); Write-Output "PASS $Name" } catch { $rows.Add(@{name=$Name;status='FAIL';error=$_.Exception.Message}); Write-Output "FAIL $Name : $($_.Exception.Message) $($_.ScriptStackTrace)" } }
function Empty { $p=Join-Path $run ([guid]::NewGuid().ToString('N')); [void][IO.Directory]::CreateDirectory($p); return $p }
function Fixture {
    $r=Empty
    foreach ($p in @('go.mod','go.sum','tools/prepare-geodata.ps1','tools/release-geodata.ps1','tools/prepare-release-components.ps1','tools/release-download.ps1','tools/prepare-release-notices.ps1','tools/release-resource-cache.ps1')) { Put $r $p ('fixture '+$p) }
    $assets=@(); $id=10
    foreach ($f in @('geoip.dat','geosite.dat')) { Put $r "$g/$f" ('PUBLIC '+$f); $rec=Get-RRRecord $r "$g/$f"; Put $r "$g/$f.sha256sum" ($rec.sha256+'  '+$f) }
    foreach ($f in @('geoip.dat','geosite.dat','geoip.dat.sha256sum','geosite.dat.sha256sum')) { $rec=Get-RRRecord $r "$g/$f"; $id++; $assets+=@{id=$id;name=$f;size=$rec.size;digest=('sha256:'+$rec.sha256)} }
    Json $r "$g/provenance.json" @{schemaVersion=1;status='verified-ready';verified=$true;source='public-official-upstream';repository='MetaCubeX/meta-rules-dat';releaseId=3;metadataUrl='https://api.github.com/repos/MetaCubeX/meta-rules-dat/releases/3';geoDataRoot=$g;releaseMetadataStableAfterDownload=$true;assets=$assets}
    $cs=@(); $all=@()
    foreach ($name in @('core','panel','metadb')) {
        $repo=@{core='MetaCubeX/mihomo';panel='Zephyruso/zashboard';metadb='MetaCubeX/meta-rules-dat'}[$name]
        $dest=@{core='runtime/mihomo.exe';panel='data/ui';metadb='data/geoip.metadb'}[$name]
        $file=$dest; if ($name -eq 'panel') { $file+='/index.html' }
        $asset=@{core='mihomo-windows-amd64-compatible-v1.2.3.zip';panel='dist-no-fonts.zip';metadb='geoip.metadb'}[$name]
        $a='.cache/downloads/release-components-fixture/'+$asset
        Put $r $a ('PUBLIC ASSET '+$name); Put $r $file ('PUBLIC PAYLOAD '+$name)
        $ar=Get-RRRecord $r $a; $fr=Get-RRRecord $r $file; $all+=$fr
        $cs+=@{name=$name;repository=$repo;version='v1.2.3';destination=$dest;asset=@{path=$a;name=$asset;digest=('sha256:'+$ar.sha256);size=$ar.size;downloadUrl="https://github.com/$repo/releases/download/v1.2.3/$asset"};files=@($fr)}
    }
    Json $r $c @{schemaVersion=1;status='verified-ready';verified=$true;geoDataRoot=$g;geoReleaseId=3;components=$cs;files=$all}
    $records=@(); foreach ($p in @('THIRD_PARTY_NOTICES.md','LICENSES/sources.json','LICENSES/manifest.json','LICENSES/SOURCE_OFFER.md','LICENSES/core/LICENSE.txt')) { Put $r $p ('PUBLIC '+$p); $records+=Get-RRRecord $r $p }
    $archives=@(); foreach ($name in @('core','metadb')) { $p='.cache/downloads/release-notices-fixture/'+$name+'-source-'+('a'*40)+'.tar.gz'; Put $r $p ('PUBLIC SOURCE '+$name); $ar=Get-RRRecord $r $p; $archives+=@{path=$p;sha256=$ar.sha256;size=$ar.size;component=$name;commit=('a'*40)} }
    Json $r $n @{schemaVersion=1;status='verified-ready';redistributionReady=$true;componentManifest=$c;records=$records;sourceArchives=$archives;inputs=@(@{path='.cache/toolchain/gomod/private';sha256=('a'*64);size=1})}
    foreach ($p in @('data/private.yaml','launcher.json','.cache/toolchain/gomod/private','logs/private.log',"$g/private.txt")) { Put $r $p 'PRIVATE SENTINEL' }
    return $r
}
function Cache { return (Join-Path (Empty) '.cache/downloads/resources') }
function Save($r,$cache,$key) { Save-ReleaseResources -WorkspaceRoot $r -CacheRoot $cache -Key $key -GeoDataRoot $g -ComponentManifest $c -NoticeManifest $n }
function Batch($cache,$key) { return (Get-ChildItem -LiteralPath (Join-Path $cache $key) -Directory | Where-Object { -not $_.Name.EndsWith('.stage') } | Sort-Object Name -Descending | Select-Object -First 1).FullName }
$source=Fixture; $cache=Cache; $key=Get-ReleaseResourceKey $source
Case 'missing cache and missing key return null' { Assert ($null -eq (Restore-ReleaseResources (Empty) $cache $key)) 'cache miss'; Save $source $cache $key; Assert ($null -eq (Restore-ReleaseResources (Empty) $cache ('b'*64))) 'key miss' }
Case 'cross-directory restore preserves all recorded hashes and excludes private files' {
    $target=Empty; $hit=Restore-ReleaseResources $target $cache $key
    Assert ($hit.cacheHit -and $hit.geo.root -ceq $g -and $hit.components.manifest -ceq $c -and $hit.notices.manifest -ceq $n -and $hit.components.components.Count -eq 3) 'return interface'
    $m=Read-RRJson (Batch $cache $key) 'resources.json'; foreach ($f in $m.files) { Assert-RRRecord $target $f }
    foreach ($p in @('go.mod','go.sum','launcher.json','data/private.yaml','logs/private.log','.cache/toolchain/gomod/private',"$g/private.txt")) { Assert (-not (Test-Path -LiteralPath (Join-Path $target $p))) 'private/input copied' }
    Reject { Restore-ReleaseResources $target $cache $key }
}
Case 'key excludes version/source and tracks every specified input' {
    $r=Fixture; $before=Get-ReleaseResourceKey $r; Put $r 'cmd/main.go' 'changed'; Put $r 'VERSION' '99.0'; Assert ((Get-ReleaseResourceKey $r) -ceq $before) 'source changed key'
    foreach ($p in @('go.mod','go.sum','tools/prepare-geodata.ps1','tools/release-geodata.ps1','tools/prepare-release-components.ps1','tools/release-download.ps1','tools/prepare-release-notices.ps1','tools/release-resource-cache.ps1','LICENSE')) { $before=Get-ReleaseResourceKey $r; Put $r $p ('changed '+[guid]::NewGuid()); Assert ((Get-ReleaseResourceKey $r) -cne $before) ('key input '+$p) }
}
Case 'save is immutable and ignores unfinished stages and unrelated cache files' {
    $first=Batch $cache $key; $digest=(Get-FileHash (Join-Path $first 'resources.json')).Hash; Save $source $cache $key
    Assert (@(Get-ChildItem (Join-Path $cache $key) -Directory).Count -eq 2) 'immutable batches'
    Assert ((Get-FileHash (Join-Path $first 'resources.json')).Hash -ceq $digest) 'old batch changed'
    Put (Join-Path $cache $key) 'batch-zzzz.stage/resources.json' 'incomplete'; Put (Batch $cache $key) 'private.txt' 'IGNORE'
    $target=Empty; $null=Restore-ReleaseResources $target $cache $key; Assert (-not (Test-Path (Join-Path $target 'private.txt'))) 'extra copied'
}
Case 'source hash damage rejects before cache creation' { $r=Fixture; Put $r 'runtime/mihomo.exe' 'CORRUPT'; $ca=Cache; Reject { Save $r $ca $key }; Assert (-not (Test-Path $ca)) 'partial cache' }
Case 'cache hash damage fails closed before destination creation' { $ca=Cache; Save $source $ca $key; Put (Batch $ca $key) 'runtime/mihomo.exe' 'CORRUPT'; $target=Empty; Reject { Restore-ReleaseResources $target $ca $key }; Assert (@(Get-ChildItem $target -Force).Count -eq 0) 'partial restore' }
Case 'malformed JSON and path injection fail closed' {
    foreach ($path in @('../escape','data/ui/../private','data/ui/NUL.txt','data/ui/CONIN$','data/ui/COM1.txt','data/ui/x:y','data/ui/a\b','data/ui/trailing.','data/ui//a',('data/ui/COM'+[char]0x00b9+'.txt'))) { Reject { Assert-RRRelative $path } }
    $ca=Cache; Save $source $ca $key; $b=Batch $ca $key; $m=Read-RRJson $b 'resources.json'; $m.files[0].path='../escape'; Json $b 'resources.json' $m; Reject { Restore-ReleaseResources (Empty) $ca $key }
    Put $b 'resources.json' '{bad'; Reject { Restore-ReleaseResources (Empty) $ca $key }
}
Case 'notice blocked and component unverified rejected' { $r=Fixture; $m=Read-RRJson $r $n; $m.redistributionReady=$false; Json $r $n $m; Reject { Save $r (Cache) $key }; $r=Fixture; $m=Read-RRJson $r $c; $m.verified=$false; Json $r $c $m; Reject { Save $r (Cache) $key } }
Case 'whitelist rejects component private payload and other-batch archives' {
    $r=Fixture; $m=Read-RRJson $r $c; $m.components[0].files[0]=Get-RRRecord $r 'data/private.yaml'; Json $r $c $m; Reject { Save $r (Cache) $key }
    $r=Fixture; $m=Read-RRJson $r $n; $m.sourceArchives[0].path=$m.sourceArchives[0].path.Replace('notices-fixture','notices-other'); Json $r $n $m; Reject { Save $r (Cache) $key }
}
Case 'destination preflight prevents partial copy and overwrite' { $target=Empty; Put $target $n 'existing'; Reject { Restore-ReleaseResources $target $cache $key }; Assert (-not (Test-Path (Join-Path $target $g))) 'partial copy'; Assert ([IO.File]::ReadAllText((Join-Path $target $n)) -ceq 'existing') 'overwritten' }
Case 'invalid key cache location and overlapping roots rejected' { foreach ($k in @('../x',('A'*64),('a'*63))) { Reject { Restore-ReleaseResources (Empty) $cache $k } }; Reject { Restore-ReleaseResources (Empty) (Join-Path $run 'data') $key }; Reject { Save $source (Join-Path $source ($g+'/resource-cache')) $key } }
Case 'junction roots source ancestors cache ancestors and destination ancestors rejected' {
    $outside=Empty; $link=Join-Path $run ('junction-'+[guid]::NewGuid().ToString('N')); $null=New-Item -ItemType Junction -Path $link -Target $outside
    Reject { Get-RRRoot $link }; Reject { Restore-ReleaseResources (Empty) (Join-Path $link '.cache/downloads/resources') $key }
    $r=Fixture; $null=New-Item -ItemType Junction -Path (Join-Path $r 'data/ui/link') -Target $outside; Reject { Get-RRPath $r 'data/ui/link/a' -Missing }
    $target=Empty; [void][IO.Directory]::CreateDirectory((Join-Path $target '.cache')); $null=New-Item -ItemType Junction -Path (Join-Path $target '.cache/downloads') -Target $outside; Reject { Restore-ReleaseResources $target $cache $key }
}
Case 'cache inventory extra duplicate and missing records rejected' {
    foreach ($mode in @('extra','duplicate','missing')) {
        $ca=Cache; Save $source $ca $key; $b=Batch $ca $key; $m=Read-RRJson $b 'resources.json'
        if ($mode -eq 'extra') { Put $b 'private.txt' 'SECRET'; $m.files+=Get-RRRecord $b 'private.txt' }
        if ($mode -eq 'duplicate') { $m.files+=$m.files[0] }
        if ($mode -eq 'missing') { $m.files=@($m.files|Select-Object -Skip 1) }
        Json $b 'resources.json' $m; $target=Empty; Reject { Restore-ReleaseResources $target $ca $key }; Assert (@(Get-ChildItem $target -Force).Count -eq 0) 'partial restore'
    }
}
Case 'only incomplete batches fail closed and latest completed corruption does not fall back' {
    $ca=Cache; Put (Join-Path $ca $key) 'batch-zzzz.stage/resources.json' '{}'; Reject { Restore-ReleaseResources (Empty) $ca $key }
    Save $source $ca $key; Save $source $ca $key; Put (Batch $ca $key) 'resources.json' '{broken'; Reject { Restore-ReleaseResources (Empty) $ca $key }
}
Case 'workspace local default cache saves and restores across clean directories' {
    $r=Fixture; $ca=Join-Path $r '.cache/downloads/release-resource-cache'; $k=Get-ReleaseResourceKey $r
    Save $r $ca $k; $target=Empty; $hit=Restore-ReleaseResources $target $ca $k
    Assert $hit.cacheHit 'default cache hit'; Assert (-not (Test-Path (Join-Path $target '.cache/downloads/release-resource-cache'))) 'cache copied recursively'
}
Case 'save rejects wrong key and notices from another component batch' {
    Reject { Save $source (Cache) ('b'*64) }
    $r=Fixture; $m=Read-RRJson $r $n; $m.componentManifest='.cache/downloads/release-components-other/components.json'; Json $r $n $m; Reject { Save $r (Cache) $key }
}
Case 'file ancestor collision rejected before copying' {
    $r=Empty; Put $r 'a' 'first'; Put $r 'b' 'second'; $a=Get-RRRecord $r 'a'; $b=Get-RRRecord $r 'b'; $b.path='a/b'
    # Collision preflight is independent of the cache whitelist; source path rejection also precedes writes.
    $target=Empty; Reject { Copy-RRFiles $r $target @($a,$b) }; Assert (@(Get-ChildItem $target -Force).Count -eq 0) 'partial copy'
}
Json $run 'results.json' @{powershell=$PSVersionTable.PSVersion.ToString();passed=@($rows|Where-Object {$_.status -eq 'PASS'}).Count;failed=@($rows|Where-Object {$_.status -eq 'FAIL'}).Count;cases=$rows.ToArray()}
Write-Output ('Results: '+(Join-Path $run 'results.json'))
if (@($rows|Where-Object {$_.status -eq 'FAIL'}).Count) { throw 'Resource cache tests failed.' }
