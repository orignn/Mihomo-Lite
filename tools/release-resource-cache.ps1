#requires -Version 5.1
# Offline, dot-source-only public release resource cache. No network or runtime discovery.
function Assert-RRItem {
    param([string]$Path, [switch]$Directory, [switch]$Missing)
    try { $a = [IO.File]::GetAttributes($Path) }
    catch [IO.FileNotFoundException], [IO.DirectoryNotFoundException] { if ($Missing) { return }; throw 'Required resource path is missing.' }
    if ($a -band [IO.FileAttributes]::ReparsePoint) { throw 'Reparse points are forbidden in resource paths.' }
    if ([bool]($a -band [IO.FileAttributes]::Directory) -ne [bool]$Directory) { throw 'Unexpected resource path type.' }
    return $a
}
function Get-RRRoot {
    param([string]$Root, [switch]$Missing)
    if (-not [IO.Path]::IsPathRooted($Root) -or ([IO.Path]::DirectorySeparatorChar -eq [char]92 -and $Root -notmatch '^[A-Za-z]:[/\\]')) { throw 'Resource root must be an absolute local path.' }
    $p = [IO.Path]::GetFullPath($Root)
    if ($p.Length -gt [IO.Path]::GetPathRoot($p).Length) { $p = $p.TrimEnd([char[]]@('/', [char]92)) }
    $ancestors = New-Object 'Collections.Generic.Stack[string]'
    for ($q = $p; $q; $q = [IO.Path]::GetDirectoryName($q)) { $ancestors.Push($q) }
    foreach ($q in $ancestors) { $null = Assert-RRItem $q -Directory -Missing:$Missing }
    return $p
}
function Assert-RRRelative {
    param([string]$Relative)
    if ([string]::IsNullOrWhiteSpace($Relative)) { throw 'Unsafe resource relative path.' }
    foreach ($s in $Relative.Split('/')) {
        if ($s -in @('', '.', '..') -or $s -match '[\x00-\x1f<>:"|?*\\]|[. ]$|^(?:CON|PRN|AUX|NUL|COM[1-9\u00b9\u00b2\u00b3]|LPT[1-9\u00b9\u00b2\u00b3]|CONIN\$|CONOUT\$)(?:[ .]|$)') { throw 'Unsafe resource relative path segment.' }
    }
}
function Get-RRPath {
    param([string]$Root, [string]$Relative, [switch]$Directory, [switch]$Missing)
    Assert-RRRelative $Relative
    $null = Get-RRRoot $Root -Missing:$Missing
    $p = $Root; $parts = $Relative.Split('/')
    for ($i = 0; $i -lt $parts.Count; $i++) {
        $p = [IO.Path]::Combine($p, $parts[$i])
        $null = Assert-RRItem $p -Directory:($Directory -or $i -lt $parts.Count - 1) -Missing:$Missing
    }
    return $p
}
function Get-RRRecord {
    param([string]$Root, [string]$Relative)
    $p = Get-RRPath $Root $Relative
    $s = [IO.File]::Open($p, [IO.FileMode]::Open, [IO.FileAccess]::Read, [IO.FileShare]::Read)
    $h = [Security.Cryptography.SHA256]::Create()
    try { return [pscustomobject]@{ path = $Relative; sha256 = [BitConverter]::ToString($h.ComputeHash($s)).Replace('-', '').ToLowerInvariant(); size = $s.Length } }
    finally { $h.Dispose(); $s.Dispose() }
}
function Assert-RRRecord {
    param([string]$Root, $Record)
    if ($Record.path -isnot [string] -or $Record.sha256 -isnot [string] -or $Record.sha256 -cnotmatch '^[a-f0-9]{64}$' -or ($Record.size -isnot [int] -and $Record.size -isnot [long]) -or $Record.size -le 0) { throw 'Invalid resource file record.' }
    $actual = Get-RRRecord $Root $Record.path
    if ($actual.sha256 -cne $Record.sha256 -or $actual.size -ne $Record.size) { throw 'Resource hash/size mismatch.' }
}
function Read-RRJson {
    param([string]$Root, [string]$Relative)
    $p = Get-RRPath $Root $Relative
    if ((Get-Item -LiteralPath $p).Length -gt 16777216) { throw 'Resource manifest exceeds size limit.' }
    try { $o = ConvertFrom-Json -InputObject ([IO.File]::ReadAllText($p)) -ErrorAction Stop } catch { throw 'Invalid resource manifest JSON.' }
    if ($o -isnot [pscustomobject]) { throw 'Resource manifest must be an object.' }
    return $o
}
function Assert-RRKey {
    param([string]$Key)
    if ($Key -cnotmatch '^[a-f0-9]{64}$') { throw 'Invalid resource cache key.' }
}
function Get-ReleaseResourceKey {
    [CmdletBinding()]
    param([Parameter(Mandatory)][string]$WorkspaceRoot)
    $root = Get-RRRoot $WorkspaceRoot
    $names = @('go.mod','go.sum','LICENSE','tools/prepare-geodata.ps1','tools/release-geodata.ps1','tools/prepare-release-components.ps1','tools/release-download.ps1','tools/prepare-release-notices.ps1','tools/release-resource-cache.ps1')
    $text = New-Object Text.StringBuilder
    foreach ($name in $names) {
        $p = Get-RRPath $root $name -Missing
        if ($name -ceq 'LICENSE' -and $null -eq (Assert-RRItem $p -Missing)) { [void]$text.Append('LICENSE absent').Append([char]10); continue }
        $r = Get-RRRecord $root $name
        [void]$text.Append($name).Append(' ').Append($r.sha256).Append(' ').Append($r.size.ToString([Globalization.CultureInfo]::InvariantCulture)).Append([char]10)
    }
    $h = [Security.Cryptography.SHA256]::Create()
    try { return [BitConverter]::ToString($h.ComputeHash([Text.Encoding]::UTF8.GetBytes($text.ToString()))).Replace('-', '').ToLowerInvariant() } finally { $h.Dispose() }
}
function Get-RRInventory {
    param([string]$Root, [string]$GeoDataRoot, [string]$ComponentManifest, [string]$NoticeManifest)
    foreach ($p in @($GeoDataRoot,$ComponentManifest,$NoticeManifest)) { Assert-RRRelative $p }
    if ($GeoDataRoot -cnotmatch '^\.cache/downloads/release-geodata-[A-Za-z0-9._-]+$' -or $ComponentManifest -cnotmatch '^\.cache/downloads/release-components-[A-Za-z0-9._-]+/components\.json$' -or $NoticeManifest -cnotmatch '^\.cache/downloads/release-notices-[A-Za-z0-9._-]+/notices\.json$') { throw 'Resource manifest path is outside the whitelist.' }
    # Load only the established offline Geo verifier in this local function scope.
    . (Join-Path $PSScriptRoot 'release-geodata.ps1')
    $geo = Get-ReleaseGeoProvenance $Root $GeoDataRoot
    $geoRecords = @(Get-ReleaseGeoBatchRecords $Root $GeoDataRoot)
    Assert-ReleaseGeoOfficialDigests $geoRecords $geo.assets
    $proof = Read-RRJson $Root "$GeoDataRoot/provenance.json"
    if ($proof.geoDataRoot -cne $GeoDataRoot -or $proof.releaseMetadataStableAfterDownload -isnot [bool] -or $proof.releaseMetadataStableAfterDownload -ne $true) { throw 'Geo provenance is not verified stable official evidence.' }
    $component = Read-RRJson $Root $ComponentManifest
    $notice = Read-RRJson $Root $NoticeManifest
    if ($component.schemaVersion -ne 1 -or $component.status -cne 'verified-ready' -or $component.verified -isnot [bool] -or $component.verified -ne $true -or $component.geoDataRoot -cne $GeoDataRoot -or $component.geoReleaseId -ne $geo.releaseId) { throw 'Components are not verified-ready for this Geo batch.' }
    if ($notice.componentManifest -cne $ComponentManifest -or $notice.schemaVersion -ne 1 -or $notice.status -cne 'verified-ready' -or $notice.redistributionReady -isnot [bool] -or $notice.redistributionReady -ne $true) { throw 'Notices are not verified-ready for redistribution.' }
    $files = New-Object 'Collections.Generic.List[object]'
    foreach ($p in @("$GeoDataRoot/provenance.json",$ComponentManifest,$NoticeManifest)) { $files.Add((Get-RRRecord $Root $p)) }
    foreach ($r in $geoRecords) { $files.Add((Get-RRRecord $Root $r.path)); $files.Add((Get-RRRecord $Root $r.checksum.path)) }
    $batch = $ComponentManifest.Substring(0,$ComponentManifest.LastIndexOf('/'))
    $seenComponents = @{}; $payload = @{}
    foreach ($c in @($component.components)) {
        if ($c.name -cnotin @('core','panel','metadb') -or $seenComponents.ContainsKey($c.name)) { throw 'Invalid or duplicate component.' }
        $seenComponents[$c.name] = $true
        $repo = @{core='MetaCubeX/mihomo';panel='Zephyruso/zashboard';metadb='MetaCubeX/meta-rules-dat'}[$c.name]
        $assetName = @{core=('mihomo-windows-amd64-compatible-' + $c.version + '.zip');panel='dist-no-fonts.zip';metadb='geoip.metadb'}[$c.name]
        $destination = @{core='runtime/mihomo.exe';panel='data/ui';metadb='data/geoip.metadb'}[$c.name]
        if ($c.repository -cne $repo -or $c.destination -cne $destination -or $c.asset.name -cne $assetName -or $c.asset.path -cne "$batch/$assetName" -or $c.asset.downloadUrl -cne "https://github.com/$repo/releases/download/$($c.version)/$assetName" -or $c.asset.digest -cnotmatch '^sha256:[a-f0-9]{64}$') { throw 'Invalid official component asset path or identity.' }
        $assetRecord = [pscustomobject]@{path=$c.asset.path;sha256=$c.asset.digest.Substring(7);size=$c.asset.size}
        Assert-RRRecord $Root $assetRecord; $files.Add($assetRecord)
        if (@($c.files).Count -lt 1 -or ($c.name -cne 'panel' -and @($c.files).Count -ne 1)) { throw 'Missing or unexpected component payload.' }
        foreach ($r in @($c.files)) {
            if (($c.name -ceq 'panel' -and $r.path -cnotmatch '^data/ui/.+$') -or ($c.name -cne 'panel' -and $r.path -cne $destination) -or $payload.ContainsKey($r.path)) { throw 'Component payload is outside the whitelist or duplicate.' }
            Assert-RRRecord $Root $r; $files.Add($r); $payload[$r.path] = $r
        }
    }
    if ($seenComponents.Count -ne 3 -or @($component.files).Count -ne $payload.Count) { throw 'Component inventory mismatch.' }
    $topSeen = @{}
    foreach ($r in @($component.files)) {
        if ($topSeen.ContainsKey($r.path) -or -not $payload.ContainsKey($r.path) -or $payload[$r.path].sha256 -cne $r.sha256 -or $payload[$r.path].size -ne $r.size) { throw 'Component inventory mismatch.' }
        $topSeen[$r.path] = $true
    }
    $noticeSeen = @{}
    foreach ($r in @($notice.records)) {
        if ($r.path -cnotin @('THIRD_PARTY_NOTICES.md','LICENSES/sources.json','LICENSES/manifest.json','LICENSES/SOURCE_OFFER.md') -and $r.path -cnotmatch '^LICENSES/[a-z0-9][a-z0-9-]*/[A-Za-z0-9._-]+\.(?:txt|md|json)$') { throw 'Notice payload is outside the whitelist.' }
        if ($noticeSeen.ContainsKey($r.path)) { throw 'Duplicate notice record.' }; $noticeSeen[$r.path] = $true
        Assert-RRRecord $Root $r; $files.Add($r)
    }
    foreach ($p in @('THIRD_PARTY_NOTICES.md','LICENSES/sources.json','LICENSES/manifest.json','LICENSES/SOURCE_OFFER.md')) { if (-not $noticeSeen.ContainsKey($p)) { throw 'Required notices record missing.' } }
    $noticeBatch = $NoticeManifest.Substring(0,$NoticeManifest.LastIndexOf('/'))
    $archives = @{}
    foreach ($r in @($notice.sourceArchives)) {
        if ($r.component -cnotin @('core','metadb','panel') -or $archives.ContainsKey($r.component) -or $r.commit -cnotmatch '^[a-f0-9]{40}$' -or $r.path -cne "$noticeBatch/$($r.component)-source-$($r.commit).tar.gz") { throw 'Source archive is outside the same notices batch whitelist.' }
        $archives[$r.component] = $true
        Assert-RRRecord $Root $r; $files.Add($r)
    }
    if (-not $archives.ContainsKey('core') -or -not $archives.ContainsKey('metadb')) { throw 'Required source archives missing.' }
    $seen = @{}
    foreach ($r in $files) { Assert-RRRelative $r.path; if ($seen.ContainsKey($r.path)) { throw 'Duplicate resource record.' }; $seen[$r.path] = $true; Assert-RRRecord $Root $r }
    return [pscustomobject]@{files=$files.ToArray();components=@($component.components)}
}
function Copy-RRFiles {
    param([string]$Source, [string]$Target, $Records)
    # Complete preflight before any directory creation or file copy.
    $seen = @{}
    foreach ($r in $Records) {
        Assert-RRRecord $Source $r
        if ($seen.ContainsKey($r.path)) { throw 'Duplicate resource destination.' }; $seen[$r.path] = $true
        $p = Get-RRPath $Target $r.path -Missing
        if ($null -ne (Assert-RRItem $p -Missing)) { throw 'Resource destination exists; never overwrite.' }
    }
    foreach ($r in $Records) {
        $ancestor = $r.path
        while ($ancestor.Contains('/')) {
            $ancestor = $ancestor.Substring(0,$ancestor.LastIndexOf('/'))
            if ($seen.ContainsKey($ancestor)) { throw 'Resource destination file/ancestor conflict.' }
        }
    }
    foreach ($r in $Records) {
        $from = Get-RRPath $Source $r.path; $to = Get-RRPath $Target $r.path -Missing
        [void][IO.Directory]::CreateDirectory([IO.Path]::GetDirectoryName($to))
        $null = Get-RRPath $Target $r.path -Missing
        [IO.File]::Copy($from,$to,$false)
        Assert-RRRecord $Target $r
    }
}
function Assert-RRCacheLocation {
    param([string]$Workspace, [string]$Cache)
    $w = $Workspace.Replace([char]92,[char]47).TrimEnd('/') + '/'
    $c = $Cache.Replace([char]92,[char]47).TrimEnd('/') + '/'
    if ($c -cnotmatch '/\.cache/downloads/[^/]+/' -or $w.StartsWith($c,[StringComparison]::OrdinalIgnoreCase)) { throw 'Cache must be inside .cache/downloads and must not contain the resource workspace.' }
}
function Assert-RRBatchSeparation {
    param([string]$Workspace,[string]$Cache,[string]$Geo,[string]$Components,[string]$Notices)
    $cachePrefix = $Cache.Replace([char]92,[char]47).TrimEnd('/') + '/'
    foreach ($relative in @($Geo,$Components.Substring(0,$Components.LastIndexOf('/')),$Notices.Substring(0,$Notices.LastIndexOf('/')))) {
        Assert-RRRelative $relative
        $batchPrefix = ([IO.Path]::Combine($Workspace,$relative)).Replace([char]92,[char]47).TrimEnd('/') + '/'
        if ($cachePrefix.StartsWith($batchPrefix,[StringComparison]::OrdinalIgnoreCase) -or $batchPrefix.StartsWith($cachePrefix,[StringComparison]::OrdinalIgnoreCase)) { throw 'Cache must not overlap any selected resource batch.' }
    }
}
function Save-ReleaseResources {
    [CmdletBinding()]
    param([Parameter(Mandatory)][string]$WorkspaceRoot,[Parameter(Mandatory)][string]$CacheRoot,[Parameter(Mandatory)][string]$Key,
        [Parameter(Mandatory)][string]$GeoDataRoot,[Parameter(Mandatory)][string]$ComponentManifest,[Parameter(Mandatory)][string]$NoticeManifest)
    Assert-RRKey $Key
    $root = Get-RRRoot $WorkspaceRoot; $cache = Get-RRRoot $CacheRoot -Missing
    Assert-RRCacheLocation $root $cache
    if ($Key -cne (Get-ReleaseResourceKey $root)) { throw 'Resource cache key does not match workspace resource inputs.' }
    Assert-RRBatchSeparation $root $cache $GeoDataRoot $ComponentManifest $NoticeManifest
    $inventory = Get-RRInventory $root $GeoDataRoot $ComponentManifest $NoticeManifest
    $id = 'batch-' + [datetime]::UtcNow.ToString('yyyyMMddTHHmmssZ') + '-' + [guid]::NewGuid().ToString('N').Substring(0,8)
    $stageRelative = "$Key/$id.stage"
    $stage = Get-RRPath $cache $stageRelative -Directory -Missing
    if ($null -ne (Assert-RRItem $stage -Directory -Missing)) { throw 'Cache staging destination exists.' }
    Copy-RRFiles $root $stage $inventory.files
    $manifest = [ordered]@{schemaVersion=1;status='completed';key=$Key;geoDataRoot=$GeoDataRoot;geoManifest="$GeoDataRoot/provenance.json";componentManifest=$ComponentManifest;noticeManifest=$NoticeManifest;files=$inventory.files}
    $p = Get-RRPath $stage 'resources.json' -Missing
    $s = [IO.File]::Open($p,[IO.FileMode]::CreateNew,[IO.FileAccess]::Write,[IO.FileShare]::None)
    try { $bytes = [Text.Encoding]::UTF8.GetBytes(($manifest | ConvertTo-Json -Depth 20)); $s.Write($bytes,0,$bytes.Length) } finally { $s.Dispose() }
    $null = Get-RRRoot $stage
    $target = Get-RRPath $cache "$Key/$id" -Directory -Missing
    if ($null -ne (Assert-RRItem $target -Directory -Missing)) { throw 'Cache batch destination exists.' }
    [IO.Directory]::Move($stage,$target)
}
function Restore-ReleaseResources {
    [CmdletBinding()]
    param([Parameter(Mandatory)][string]$WorkspaceRoot,[Parameter(Mandatory)][string]$CacheRoot,[Parameter(Mandatory)][string]$Key)
    Assert-RRKey $Key
    $root = Get-RRRoot $WorkspaceRoot; $cache = Get-RRRoot $CacheRoot -Missing
    Assert-RRCacheLocation $root $cache
    foreach ($name in @('app','data','runtime','logs','launcher.json','CURRENT.json','MihomoLite.exe','LICENSES','THIRD_PARTY_NOTICES.md')) {
        if (Test-Path -LiteralPath (Join-Path $root $name)) { throw 'Restore requires a clean isolated resource destination.' }
    }
    if ((Test-Path -LiteralPath (Join-Path $root 'go.mod') -PathType Leaf) -and (Test-Path -LiteralPath (Join-Path $root 'go.sum') -PathType Leaf)) {
        if ($Key -cne (Get-ReleaseResourceKey $root)) { throw 'Resource cache key does not match destination workspace inputs.' }
    }
    $keyRoot = Get-RRPath $cache $Key -Directory -Missing
    if ($null -eq (Assert-RRItem $keyRoot -Directory -Missing)) { return $null }
    $candidates = @()
    foreach ($entry in @(Get-ChildItem -LiteralPath $keyRoot -Force)) {
        if ($entry.Name.EndsWith('.stage',[StringComparison]::Ordinal)) { continue }
        if ($entry.Name -cnotmatch '^batch-[A-Za-z0-9-]+$') { continue }
        $batch = Get-RRPath $keyRoot $entry.Name -Directory
        $p = Get-RRPath $batch 'resources.json' -Missing
        if ($null -eq (Assert-RRItem $p -Missing)) { continue }
        $candidates += $entry.Name
    }
    if (-not $candidates.Count) { throw 'Resource cache key exists without a completed batch.' }
    $ordered = New-Object 'Collections.Generic.List[string]'
    foreach ($candidate in $candidates) { $ordered.Add($candidate) }
    $ordered.Sort([StringComparer]::Ordinal)
    $name = $ordered[$ordered.Count - 1]
    $batch = Get-RRPath $keyRoot $name -Directory
    $m = Read-RRJson $batch 'resources.json'
    if ($m.schemaVersion -ne 1 -or $m.status -cne 'completed' -or $m.key -cne $Key -or $m.geoManifest -cne ($m.geoDataRoot + '/provenance.json')) { throw 'Invalid completed resource cache manifest.' }
    $seen = @{}
    foreach ($r in @($m.files)) { Assert-RRRecord $batch $r; if ($seen.ContainsKey($r.path)) { throw 'Duplicate cached resource record.' }; $seen[$r.path]=$r }
    $inventory = Get-RRInventory $batch $m.geoDataRoot $m.componentManifest $m.noticeManifest
    if ($inventory.files.Count -ne @($m.files).Count) { throw 'Cached resources disagree with manifests.' }
    foreach ($r in $inventory.files) { if (-not $seen.ContainsKey($r.path) -or $seen[$r.path].sha256 -cne $r.sha256 -or $seen[$r.path].size -ne $r.size) { throw 'Cached resource inventory mismatch.' } }
    Assert-RRBatchSeparation $root $cache $m.geoDataRoot $m.componentManifest $m.noticeManifest
    Copy-RRFiles $batch $root $m.files
    return @{geo=@{root=$m.geoDataRoot};components=@{manifest=$m.componentManifest;components=$inventory.components};notices=@{manifest=$m.noticeManifest};cacheHit=$true}
}
