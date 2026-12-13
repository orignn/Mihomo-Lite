#requires -Version 5.1
[CmdletBinding()]
param([string]$ResultRoot = '')
$ErrorActionPreference = 'Stop'
Set-StrictMode -Version 2.0
$project = Split-Path -Parent $PSScriptRoot
$scriptPath = Join-Path $project 'tools/prepare-release-notices.ps1'
if (-not $ResultRoot) { $ResultRoot = Join-Path $project '.cache/tests/adoption-0.6.21/20261124-transport-tests' }
$ResultRoot = [IO.Path]::GetFullPath($ResultRoot)
if (-not $ResultRoot.StartsWith([IO.Path]::GetFullPath((Join-Path $project '.cache/tests/')), [StringComparison]::OrdinalIgnoreCase)) { throw 'Tests must remain in isolated .cache/tests.' }
$run = Join-Path $ResultRoot ('run-' + [guid]::NewGuid().ToString('N'))
[void][IO.Directory]::CreateDirectory($run)
$t=$null; $parseErrors=$null
$ast=[Management.Automation.Language.Parser]::ParseFile($scriptPath,[ref]$t,[ref]$parseErrors)
if ($parseErrors.Count) { throw 'Production script parser errors.' }
# Load actual unmodified function ASTs, never production Refresh/main body.
$definitions=$ast.FindAll({param($n) $n -is [Management.Automation.Language.FunctionDefinitionAst]},$true)
. ([scriptblock]::Create(($definitions | ForEach-Object {$_.Extent.Text}) -join [Environment]::NewLine))
$script:OriginalNewRequest=(Get-Item Function:New-NoticePublicRequest).ScriptBlock
$script:Commit='a'*40; $script:Repo='MetaCubeX/mihomo'
$script:UseGitTreeContent=$false; $script:UseGitArchiveContent=$false; $script:Refresh=$false
$script:Raw='https://raw.githubusercontent.com/'+$script:Repo+'/'+$script:Commit+'/LICENSE'
$script:Archive='https://github.com/'+$script:Repo+'/archive/'+$script:Commit+'.tar.gz'
$script:Codeload='https://codeload.github.com/'+$script:Repo+'/tar.gz/'+$script:Commit
$script:Bytes=[byte[]]@(239,187,191,76,0,255,13,10,195,40,10)
$rows=New-Object 'Collections.Generic.List[object]'
function Assert([bool]$Condition,[string]$Message) { if (-not $Condition) { throw $Message } }
function Reject([scriptblock]$Action,[string]$Pattern) {
    try { & $Action | Out-Null } catch { if ($_.Exception.Message -notmatch $Pattern) { throw ('Wrong rejection: '+$_.Exception.Message) }; return }
    throw 'Expected rejection did not occur.'
}
function BlobHash([byte[]]$Data) {
    # Independent oracle hashes concatenated header+body, unlike streaming production.
    $header=[Text.Encoding]::ASCII.GetBytes(('blob {0}' -f $Data.Length)+[char]0)
    $h=[Security.Cryptography.SHA1]::Create()
    try { return [BitConverter]::ToString($h.ComputeHash([byte[]]($header+$Data))).Replace('-','').ToLowerInvariant() } finally { $h.Dispose() }
}
$script:BlobSHA=BlobHash $script:Bytes
function Entry([string]$Path='LICENSE',[string]$Type='blob',$Size=$script:Bytes.Length,[string]$SHA=$script:BlobSHA) { return [pscustomobject]@{path=$Path;type=$Type;sha=$SHA;size=$Size} }
function Tree($Entries,$Truncated=$false) { return [pscustomobject]@{truncated=$Truncated;tree=@($Entries)} }
function Response([int]$Status=200,[byte[]]$Data=$script:Bytes,[long]$Length=-1,[string]$Location='',$Stream=$null) {
    if ($null -eq $Stream) { $Stream=New-Object IO.MemoryStream (,$Data) }
    $r=[pscustomobject]@{StatusCode=$Status;ContentLength=$Length;Headers=@{Location=$Location};Stream=$Stream;Disposed=$false}
    $r | Add-Member ScriptMethod GetResponseStream { return $this.Stream }
    $r | Add-Member ScriptMethod Dispose { $this.Disposed=$true; $this.Stream.Dispose() }
    return $r
}
function SocketError { return [IO.IOException]::new('SYNTHETIC socket wrapper',[Net.Sockets.SocketException]::new(10060)) }
function WebError([Net.WebExceptionStatus]$Status,[Exception]$Inner=$null) { return [Net.WebException]::new('SYNTHETIC WebException',$Inner,$Status,$null) }
function Reset([string]$Name) {
    $script:NoticeRoot=Join-Path $run $Name
    [void][IO.Directory]::CreateDirectory((Join-Path $script:NoticeRoot '.cache/downloads/release-notices-fixture'))
    $script:Refresh=$true; $script:UseGitTreeContent=$true; $script:NoticeGitTrees=@{}
    $script:TreeFixture=Tree @(Entry); $script:ApiError=$null
    $script:ApiCalls=New-Object 'Collections.Generic.List[string]'
    $script:RequestCalls=New-Object 'Collections.Generic.List[string]'
    $script:SleepCalls=New-Object 'Collections.Generic.List[int]'
    $script:Queue=New-Object 'Collections.Generic.Queue[object]'
}
function Invoke-WebRequest {
    [CmdletBinding()]
    param([string]$Uri,[switch]$UseBasicParsing,[int]$MaximumRedirection,[int]$TimeoutSec,[hashtable]$Headers)
    $script:ApiCalls.Add($Uri)
    Assert ($MaximumRedirection -eq 0) 'GitHub API redirects must be disabled'
    if ($null -ne $script:ApiError) { throw $script:ApiError }
    if ($Uri -match '/git/trees/[a-f0-9]{40}\?recursive=1$') { $body=$script:TreeFixture }
    elseif ($Uri -match '/contents/LICENSE\?ref=[a-f0-9]{40}$') { $body=[pscustomobject]@{encoding='base64';type='file';path='LICENSE';content=[Convert]::ToBase64String($script:Bytes)} }
    else { throw 'Unexpected synthetic API request; live network forbidden' }
    return [pscustomobject]@{StatusCode=200;Content=($body | ConvertTo-Json -Depth 8)}
}
function New-NoticePublicRequest([string]$Url) {
    # Only request factory is mocked; reads, hash, retry and archive functions are real.
    $script:RequestCalls.Add($Url)
    $r=[pscustomobject]@{Url=$Url}
    $r | Add-Member ScriptMethod GetResponse {
        if ($script:Queue.Count -eq 0) { throw 'Empty mock queue; live network forbidden' }
        $v=$script:Queue.Dequeue()
        if ($v -is [Exception]) { throw $v }; return $v
    }
    return $r
}
function Start-Sleep([int]$Milliseconds) { $script:SleepCalls.Add($Milliseconds) }
function ArchivePath { return Join-Path $script:NoticeRoot ('.cache/downloads/release-notices-fixture/core-source-'+$script:Commit+'.tar.gz') }
function SaveArchive { return Save-NoticeArchive $script:Repo $script:Commit 'core' '.cache/downloads/release-notices-fixture' }
function Document { return Get-NoticeDocument $script:Repo $script:Commit 'LICENSE' 'fixture' }
function Case([string]$Name,[scriptblock]$Action) {
    Reset ('case-'+$rows.Count)
    try { & $Action; $rows.Add([pscustomobject]@{name=$Name;status='PASS'}); Write-Output ('PASS '+$Name) }
    catch { $rows.Add([pscustomobject]@{name=$Name;status='FAIL';error=$_.Exception.Message;stack=$_.ScriptStackTrace}); Write-Output ('FAIL '+$Name+': '+$_.Exception.Message) }
    finally { while ($script:Queue.Count) { $v=$script:Queue.Dequeue(); if ($v -isnot [Exception]) { $v.Dispose() } } }
}
Case 'Explicit opt-in switch; default content API remains byte compatible' {
    $p=@($ast.ParamBlock.Parameters | Where-Object {$_.Name.VariablePath.UserPath -eq 'UseGitTreeContent'})
    Assert ($p.Count -eq 1 -and $null -eq $p[0].DefaultValue) 'Switch must be explicit opt-in'
    $script:UseGitTreeContent=$false; $d=Document
    Assert ($script:ApiCalls.Count -eq 1 -and $script:ApiCalls[0] -match '/contents/' -and $script:RequestCalls.Count -eq 0) 'Default transport changed or silently fell back'
    Assert ([Convert]::ToBase64String([IO.File]::ReadAllBytes((Join-Path $script:NoticeRoot $d.path))) -ceq [Convert]::ToBase64String($script:Bytes)) 'Default bytes changed'
}
Case 'Tree preserves BOM NUL nonUTF8 CRLF bytes and verified Git blob provenance' {
    $r=Response -Length $script:Bytes.Length; $script:Queue.Enqueue($r); $d=Document
    Assert ([Convert]::ToBase64String([IO.File]::ReadAllBytes((Join-Path $script:NoticeRoot $d.path))) -ceq [Convert]::ToBase64String($script:Bytes)) 'Raw text transcoded'
    Assert ($d.blobSHA -ceq $script:BlobSHA -and $d.blobSize -eq $script:Bytes.Length -and $d.treeUrl -match '/git/trees/') 'Missing blob provenance'
    Assert ($script:RequestCalls[0] -ceq $script:Raw -and $r.Disposed) 'Wrong raw URL or undisposed response'
}
Case 'Complete tree alone proves missing; no raw HTTP request' {
    $script:TreeFixture=Tree @(); $d=Document
    Assert ($d.missing -and $script:RequestCalls.Count -eq 0 -and $script:ApiCalls.Count -eq 1) 'Missing inferred via HTTP'
    Assert (-not [IO.Directory]::Exists((Join-Path $script:NoticeRoot 'LICENSES'))) 'Missing output created'
}
Case 'Existing official tree reused without additional API calls' {
    $null=Get-NoticeGitIndex $script:Repo $script:Commit $script:TreeFixture
    $script:Queue.Enqueue((Response)); Document | Out-Null
    Assert ($script:ApiCalls.Count -eq 0) 'Official tree fetched twice'
}
Case 'Geo sources cache exactly one tree per repository plus fixed commit' {
    foreach ($repo in @('Loyalsoldier/geoip','v2fly/domain-list-community')) { foreach ($commit in @($script:Commit,('b'*40))) { foreach ($file in @('NOTICE','COPYING','README.md')) { Get-NoticeDocument $repo $commit $file 'geo' | Out-Null } } }
    Assert ($script:ApiCalls.Count -eq 4 -and $script:RequestCalls.Count -eq 0) 'Incorrect repo/commit tree cache'
}
Case 'Bad blob hash fails before output' {
    $script:TreeFixture=Tree @(Entry -SHA ('b'*40)); $script:Queue.Enqueue((Response))
    Reject {Document} 'Git blob SHA mismatch'
    Assert (-not [IO.Directory]::Exists((Join-Path $script:NoticeRoot 'LICENSES'))) 'Bad hash wrote output'
}
foreach ($delta in @(-1,1)) { Case ('Stream size mismatch: '+$delta) {
    $script:TreeFixture=Tree @(Entry -Size ($script:Bytes.Length+$delta)); $script:Queue.Enqueue((Response)); Reject {Document} 'size mismatch'
} }
Case 'HTTP Content-Length mismatch rejected' {
    $script:Queue.Enqueue((Response -Length ($script:Bytes.Length+1))); Reject {Document} 'size mismatch'
}
foreach ($size in @(0,8388609)) { Case ('Blob size bound before raw request: '+$size) {
    $script:TreeFixture=Tree @(Entry -Size $size); Reject {Document} 'size limits'; Assert ($script:RequestCalls.Count -eq 0) 'Empty/oversize contacted raw'
} }
foreach ($truncated in @($true,'false',$null)) { Case ('Reject invalid complete-tree flag: '+[string]$truncated) {
    $script:TreeFixture=Tree @(Entry) $truncated; Reject {Document} 'complete|truncated'
    Assert ($script:RequestCalls.Count -eq 0 -and $script:NoticeGitTrees.Count -eq 0) 'Rejected tree downloaded or cached'
} }
Case 'Absent tree array rejected' { $script:TreeFixture=[pscustomobject]@{truncated=$false}; Reject {Document} 'complete|truncated' }
foreach ($path in @('LICENSE','license')) { Case ('Duplicated Git path: '+$path) {
    $script:TreeFixture=Tree @((Entry),(Entry -Path $path)); Reject {Document} 'Duplicate'
} }
foreach ($type in @('tree','commit')) { Case ('Requested nonblob rejected: '+$type) {
    $script:TreeFixture=Tree @(Entry -Type $type); Reject {Document} 'not a blob'; Assert ($script:RequestCalls.Count -eq 0) 'Nonblob downloaded'
} }
foreach ($sha in @('bad',('A'*40),'')) { Case ('Invalid tree SHA: '+$sha.Length) {
    $script:TreeFixture=Tree @(Entry -SHA $sha); Reject {Document} 'SHA'
} }
foreach ($size in @(-1,'11',1.5,$null)) { Case ('Invalid tree size: '+[string]$size) {
    $script:TreeFixture=Tree @(Entry -Size $size); Reject {Document} 'blob size'
} }
Case 'Unknown unrelated Git entry type rejected' { $script:TreeFixture=Tree @(Entry -Path 'unrelated' -Type 'file'); Reject {Document} 'type or SHA' }
foreach ($path in @('../LICENSE','a/../LICENSE','/LICENSE','a//LICENSE','a\LICENSE','a/%2e%2e/LICENSE','a/evil?x','a/evil#x','C:/LICENSE','a/NUL.txt',('a/'+[char]0+'x'),'a/.','a/x.')) { Case ('Unsafe tree path: '+$rows.Count) {
    $script:TreeFixture=Tree @(Entry -Path $path); Reject {Document} 'Unsafe Git'
    Assert ($script:RequestCalls.Count -eq 0 -and $script:NoticeGitTrees.Count -eq 0) 'Unsafe tree downloaded or cached'
} }
Case 'Unsafe requested path rejected before API' {
    Reject {Get-NoticeDocument $script:Repo $script:Commit '../LICENSE' 'path'} 'Unsafe Git'
    Assert ($script:ApiCalls.Count -eq 0 -and $script:RequestCalls.Count -eq 0) 'Unsafe path contacted network'
}
foreach ($url in @(
    ($script:Raw.Replace('https:','http:')),($script:Raw.Replace('raw.githubusercontent.com','raw.githubusercontent.com.evil.test')),
    ($script:Raw.Replace('raw.githubusercontent.com','raw.githubusercontent.com@evil.test')),($script:Raw.Replace('raw.githubusercontent.com','raw.githubusercontent.com:443')),
    ($script:Raw+'?token=fake'),($script:Raw+'#fragment'),($script:Raw.Replace('/LICENSE','/%4cICENSE')),($script:Raw.Replace('/LICENSE','/a%2fLICENSE')),
    ($script:Raw.Replace('/LICENSE','/%2e%2e/LICENSE')),($script:Raw.Replace($script:Commit,'main')),($script:Raw.Replace($script:Repo,'Unknown/repo')),$script:Archive
)) { Case ('Strict raw URL rejection: '+$rows.Count) {
    Reject {Read-NoticeRawBytes $url $script:Bytes.Length $script:BlobSHA} 'strict|Unsafe|Noncanonical|allowed'
    Assert ($script:RequestCalls.Count -eq 0) 'Bad URL reached request factory'
} }
Case 'Safe relative raw path canonically encoded' {
    $url=Get-NoticeRawUrl $script:Repo $script:Commit 'nested/NOTICE with space'
    Assert ($url.EndsWith('/nested/NOTICE%20with%20space')) 'Path not encoded segment-wise'; Assert-NoticeRawUrl $url
}
Case 'Real factory disables redirects credentials and authorization without global proxy mutation' {
    $beforeProxy=[Net.WebRequest]::DefaultWebProxy; $beforeCredentials=$beforeProxy.Credentials; $oldToken=$env:GITHUB_TOKEN
    try {
        $env:GITHUB_TOKEN='SYNTHETIC-DO-NOT-FORWARD'
        foreach ($url in @($script:Raw,$script:Archive,$script:Codeload)) {
            $r=& $script:OriginalNewRequest $url
            Assert (-not $r.AllowAutoRedirect -and -not $r.UseDefaultCredentials -and -not $r.PreAuthenticate) 'Automatic redirects/auth enabled'
            Assert ($null -eq $r.Credentials -and $null -eq $r.Proxy.Credentials -and $null -eq $r.Headers['Authorization'] -and $null -eq $r.Headers['Proxy-Authorization']) 'Ambient credential forwarded'
            $r.Abort() # Request construction only: no GetResponse, no live network.
        }
        Assert ([object]::ReferenceEquals($beforeProxy,[Net.WebRequest]::DefaultWebProxy) -and [object]::ReferenceEquals($beforeCredentials,$beforeProxy.Credentials)) 'Global proxy mutated'
    } finally { $env:GITHUB_TOKEN=$oldToken }
}
Case 'Real factory rejects arbitrary hosts and requires explicit Refresh' {
    Reject {& $script:OriginalNewRequest 'https://evil.test/source'} 'fixed public GitHub hosts'
    $script:Refresh=$false; Reject {& $script:OriginalNewRequest $script:Raw} 'explicit Refresh'
}
foreach ($status in @(301,302,307,404,403,500)) { Case ('Raw HTTP fatal without missing or retry: '+$status) {
    $script:Queue.Enqueue((Response -Status $status -Location 'https://evil.test/')); Reject {Document} 'HTTP response'
    Assert ($script:RequestCalls.Count -eq 1 -and $script:SleepCalls.Count -eq 0) 'Raw HTTP followed/retried'
} }
Case 'API403 fatal with no silent raw fallback' {
    $script:ApiError=WebError ([Net.WebExceptionStatus]::ProtocolError); Reject {Document} 'Unable to read fixed public GitHub evidence'
    Assert ($script:ApiCalls.Count -eq 1 -and $script:RequestCalls.Count -eq 0 -and $script:NoticeGitTrees.Count -eq 0) 'API403 fallback or missing inference'
}
foreach ($errorObject in @((SocketError),(WebError ([Net.WebExceptionStatus]::Timeout)),(WebError ([Net.WebExceptionStatus]::TrustFailure)),(WebError ([Net.WebExceptionStatus]::SecureChannelFailure)))) { Case ('Raw transport/TLS immediately fatal: '+$rows.Count) {
    $script:Queue.Enqueue($errorObject); Reject {Document} 'Unable to read fixed raw'; Assert ($script:RequestCalls.Count -eq 1 -and $script:SleepCalls.Count -eq 0) 'Raw failure retried'
} }
Case 'Archive retries nested SocketException and Timeout then succeeds before CreateNew' {
    $script:Queue.Enqueue((SocketError)); $script:Queue.Enqueue((WebError ([Net.WebExceptionStatus]::Timeout))); $script:Queue.Enqueue((Response)); $d=SaveArchive
    Assert ($d.size -eq $script:Bytes.Length -and $script:RequestCalls.Count -eq 3 -and $script:SleepCalls.Count -eq 2) 'Wrong retry count'
    Assert (@($script:RequestCalls | Where-Object {$_ -cne $script:Codeload}).Count -eq 0 -and @($script:SleepCalls | Where-Object {$_ -ne 200}).Count -eq 0) 'Retry URL/backoff changed'
}
Case 'Archive capped at exactly three failed transport attempts' {
    1..3 | ForEach-Object {$script:Queue.Enqueue((SocketError))}; Reject {SaveArchive} 'Unable to download'
    Assert ($script:RequestCalls.Count -eq 3 -and $script:SleepCalls.Count -eq 2 -and -not [IO.File]::Exists((ArchivePath))) 'Cap or pre-output boundary violated'
}
foreach ($status in @([Net.WebExceptionStatus]::ProtocolError,[Net.WebExceptionStatus]::TrustFailure,[Net.WebExceptionStatus]::SecureChannelFailure,[Net.WebExceptionStatus]::UnknownError)) { Case ('Archive HTTP/TLS/nontransport never retries: '+$status) {
    $script:Queue.Enqueue((WebError $status)); Reject {SaveArchive} 'Unable to download'
    Assert ($script:RequestCalls.Count -eq 1 -and $script:SleepCalls.Count -eq 0) 'Nontransport retried'
} }
Case 'HTTP/TLS wrappers veto inner SocketException retry' {
    $socket=[Net.Sockets.SocketException]::new(10060)
    foreach ($e in @([Security.Authentication.AuthenticationException]::new('SYNTHETIC TLS',$socket),(WebError ([Net.WebExceptionStatus]::ProtocolError) $socket),(WebError ([Net.WebExceptionStatus]::TrustFailure) $socket))) { Assert (-not (Test-NoticeTransientTransport $e)) 'HTTP/TLS with inner socket retryable' }
}
Case 'Fixed codeload entry, redirect whitelist and same-URL retry per hop retained' {
    $script:Queue.Enqueue((Response -Status 302 -Location $script:Codeload)); $script:Queue.Enqueue((SocketError)); $script:Queue.Enqueue((Response)); SaveArchive | Out-Null
    Assert ($script:RequestCalls.Count -eq 3 -and $script:RequestCalls[0] -ceq $script:Codeload -and $script:RequestCalls[1] -ceq $script:Codeload -and $script:RequestCalls[2] -ceq $script:Codeload) 'Redirect/retry URLs changed'
}
Case 'Archive rejects off-whitelist redirect before next request' {
    $script:Queue.Enqueue((Response -Status 302 -Location 'https://evil.test/source')); Reject {SaveArchive} 'redirect left fixed'; Assert ($script:RequestCalls.Count -eq 1) 'Bad redirect followed'
}
Case 'Archive redirect limit remains five hops' {
    1..5 | ForEach-Object {$script:Queue.Enqueue((Response -Status 302 -Location $script:Codeload))}; Reject {SaveArchive} 'Too many source archive redirects'
    Assert ($script:RequestCalls.Count -eq 5 -and $script:SleepCalls.Count -eq 0) 'Five-hop limit changed'
}
Case 'Partial stream SocketException preserves output and is not retried' {
    $s=[pscustomobject]@{Reads=0;Disposed=$false}
    $s | Add-Member ScriptMethod Read { param([byte[]]$Buffer,[int]$Offset,[int]$Count) $this.Reads++; if ($this.Reads -eq 1) { $Buffer[$Offset]=42; return 1 }; throw [IO.IOException]::new('SYNTHETIC partial read',[Net.Sockets.SocketException]::new(10060)) }
    $s | Add-Member ScriptMethod Dispose { $this.Disposed=$true }
    $script:Queue.Enqueue((Response -Stream $s)); Reject {SaveArchive} 'partial read'
    Assert ([IO.File]::Exists((ArchivePath)) -and (Get-Item -LiteralPath (ArchivePath)).Length -eq 1 -and $script:RequestCalls.Count -eq 1 -and $script:SleepCalls.Count -eq 0 -and $s.Disposed) 'Partial output removed/retried'
    Reject {SaveArchive} 'not be overwritten'; Assert ($script:RequestCalls.Count -eq 1) 'Existing partial contacted network'
}
Case 'Archive 256MiB streamed maximum remains with no retry/deletion' {
    # Mock chunks avoid large test RAM; only isolated output is materialized and retained.
    $s=[pscustomobject]@{Reads=0;Disposed=$false}
    $s | Add-Member ScriptMethod Read { param([byte[]]$Buffer,[int]$Offset,[int]$Count) $this.Reads++; return $Count }
    $s | Add-Member ScriptMethod Dispose { $this.Disposed=$true }
    $script:Queue.Enqueue((Response -Stream $s)); Reject {SaveArchive} '256 MiB safe limit'
    Assert ((Get-Item -LiteralPath (ArchivePath)).Length -eq 268435456 -and $script:RequestCalls.Count -eq 1 -and $script:SleepCalls.Count -eq 0) 'Size cap/no-retry boundary changed'
}
$summary=[ordered]@{schemaVersion=1;scope='real unmodified production function ASTs; mocked factory/API; zero live network, no global proxy changes, no app build or production Refresh/main execution';powershellVersion=$PSVersionTable.PSVersion.ToString();passed=@($rows | Where-Object {$_.status -eq 'PASS'}).Count;failed=@($rows | Where-Object {$_.status -eq 'FAIL'}).Count;tests=@($rows.ToArray());resultDirectory=$run}
[IO.File]::WriteAllText((Join-Path $run 'results.json'),($summary | ConvertTo-Json -Depth 10),(New-Object Text.UTF8Encoding($false)))
Write-Output ('RESULT '+(Join-Path $run 'results.json'))
if ($summary.failed) { exit 1 }
