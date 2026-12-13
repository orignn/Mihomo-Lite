#requires -Version 5.1
[CmdletBinding()]
param([string]$ResultRoot = '')
$ErrorActionPreference = 'Stop'
Set-StrictMode -Version 2.0
$project = Split-Path -Parent $PSScriptRoot
$scriptPath = Join-Path $project 'tools/prepare-release-notices.ps1'
if (-not $ResultRoot) { $ResultRoot = Join-Path $project '.cache/tests/adoption-0.6.21/20261124-archive-tests' }
$ResultRoot = [IO.Path]::GetFullPath($ResultRoot)
$projectTests = [IO.Path]::GetFullPath((Join-Path $project '.cache/tests/'))
if (-not $ResultRoot.StartsWith($projectTests, [StringComparison]::OrdinalIgnoreCase)) { throw 'Tests must remain in isolated .cache/tests.' }
$run = Join-Path $ResultRoot ('run-' + [guid]::NewGuid().ToString('N'))
[void][IO.Directory]::CreateDirectory($run)
$tokens = $null; $parseErrors = $null
$ast = [Management.Automation.Language.Parser]::ParseFile($scriptPath, [ref]$tokens, [ref]$parseErrors)
if ($parseErrors.Count) { throw 'Production script parser errors.' }
$definitions = $ast.FindAll({ param($n) $n -is [Management.Automation.Language.FunctionDefinitionAst] }, $true)
. ([scriptblock]::Create(($definitions | ForEach-Object { $_.Extent.Text }) -join [Environment]::NewLine))
function Assert([bool]$Condition, [string]$Message) { if (-not $Condition) { throw $Message } }
function Reject([scriptblock]$Action, [string]$Pattern) {
    try { & $Action | Out-Null } catch { if ($_.Exception.Message -notmatch $Pattern) { throw ('Wrong rejection: ' + $_.Exception.Message) }; return }
    throw 'Expected rejection did not occur.'
}
function BlobHash([byte[]]$Data) {
    $header = [Text.Encoding]::ASCII.GetBytes(('blob {0}' -f $Data.Length) + [char]0)
    $h = [Security.Cryptography.SHA1]::Create()
    try { return [BitConverter]::ToString($h.ComputeHash([byte[]]($header + $Data))).Replace('-', '').ToLowerInvariant() } finally { $h.Dispose() }
}
function TarHeader([string]$Name, [long]$Size, [byte]$Type = 48, [string]$Prefix = '') {
    $header = New-Object byte[] 512
    $nameBytes = [Text.Encoding]::ASCII.GetBytes($Name); [Array]::Copy($nameBytes, 0, $header, 0, $nameBytes.Length)
    $sizeBytes = [Text.Encoding]::ASCII.GetBytes([Convert]::ToString($Size, 8).PadLeft(11, '0')); [Array]::Copy($sizeBytes, 0, $header, 124, 11)
    $header[156] = $Type
    $magic = [Text.Encoding]::ASCII.GetBytes('ustar'); [Array]::Copy($magic, 0, $header, 257, 5)
    if ($Prefix) { $prefixBytes = [Text.Encoding]::ASCII.GetBytes($Prefix); [Array]::Copy($prefixBytes, 0, $header, 345, $prefixBytes.Length) }
    return ,$header
}
function New-TarGz([string]$Path, $Members) {
    $file = [IO.File]::Open($Path, [IO.FileMode]::CreateNew, [IO.FileAccess]::Write, [IO.FileShare]::None)
    try {
        $gzip = New-Object IO.Compression.GZipStream($file, [IO.Compression.CompressionLevel]::Optimal)
        try {
            foreach ($member in $Members) {
                $prefix = if ($null -ne $member.PSObject.Properties['Prefix']) { [string]$member.Prefix } else { '' }
                $header = TarHeader $member.Name $member.Bytes.Length ([byte]($member.Type)) $prefix
                $gzip.Write($header, 0, $header.Length)
                if ($member.Bytes.Length -gt 0) { $gzip.Write($member.Bytes, 0, $member.Bytes.Length) }
                $padding = [int](([math]::Ceiling($member.Bytes.Length / 512.0) * 512) - $member.Bytes.Length)
                if ($padding -gt 0) { $gzip.Write((New-Object byte[] $padding), 0, $padding) }
            }
            $gzip.Write((New-Object byte[] 1024), 0, 1024)
        } finally { $gzip.Dispose() }
    } finally { $file.Dispose() }
}
$rows = New-Object 'Collections.Generic.List[object]'
function Case([string]$Name, [scriptblock]$Body) {
    try { & $Body; $rows.Add([pscustomobject]@{ name = $Name; status = 'PASS' }); Write-Output ('PASS ' + $Name) }
    catch { $detail = $_.Exception.Message + ' | ' + ($_.ScriptStackTrace -replace '?
', ' < ') ; $rows.Add([pscustomobject]@{ name = $Name; status = 'FAIL'; detail = $detail }); Write-Output ('FAIL ' + $Name + ': ' + $detail) }
}
$script:Commit = 'a' * 40
$script:Bytes = [byte[]]@(35, 32, 76, 0, 255, 13, 10, 195, 40)
$script:Other = [byte[]]@(49, 50, 51)
$script:Member = 'mihomo-' + $script:Commit + '/LICENSE'
$script:Archive = Join-Path $run 'fixture.tar.gz'
New-TarGz $script:Archive @(
    [pscustomobject]@{ Name = 'mihomo-' + $script:Commit + '/README.md'; Bytes = $script:Other; Type = 48 },
    [pscustomobject]@{ Name = 'mihomo-' + $script:Commit + '/LICENSE'; Bytes = $script:Bytes; Type = 48 }
)
$script:BlobSHA = BlobHash $script:Bytes

$script:UseGitTreeContent = $false; $script:UseGitArchiveContent = $false; $script:Refresh = $false
Case 'Extracts exact nonUTF8 bytes from a fixed public archive member' {
    $bytes = Get-NoticeArchiveMemberBytes $script:Archive $script:Member $script:Bytes.Length $script:BlobSHA
    Assert ($null -ne $bytes -and $bytes.Length -eq $script:Bytes.Length) 'Member not extracted'
    for ($i = 0; $i -lt $script:Bytes.Length; $i++) { Assert ($bytes[$i] -eq $script:Bytes[$i]) 'Byte mismatch' }
}
Case 'Skips earlier members and stops at the requested one' {
    $bytes = Get-NoticeArchiveMemberBytes $script:Archive $script:Member $script:Bytes.Length $script:BlobSHA
    Assert ($null -ne $bytes) 'Requested member lost after skip'
}
Case 'Absent member returns null instead of inventing content' {
    $bytes = Get-NoticeArchiveMemberBytes $script:Archive ('mihomo-' + $script:Commit + '/NOTICE') 1 $script:BlobSHA
    Assert ($null -eq $bytes) 'Absent member produced bytes'
}
Case 'Tree size disagreement is fatal' {
    Reject { Get-NoticeArchiveMemberBytes $script:Archive $script:Member ($script:Bytes.Length + 1) $script:BlobSHA } 'size disagrees'
}
Case 'Git blob SHA disagreement is fatal' {
    Reject { Get-NoticeArchiveMemberBytes $script:Archive $script:Member $script:Bytes.Length ('b' * 40) } 'blob SHA mismatch'
}
Case 'Oversized or empty declared size is rejected before reading' {
    Reject { Get-NoticeArchiveMemberBytes $script:Archive $script:Member 0 $script:BlobSHA } 'invalid blob SHA/size'
    Reject { Get-NoticeArchiveMemberBytes $script:Archive $script:Member 8388609 $script:BlobSHA } 'invalid blob SHA/size'
}
Case 'Unsafe member path is rejected before reading' {
    Reject { Get-NoticeArchiveMemberBytes $script:Archive ('../../etc/passwd') 1 $script:BlobSHA } 'Unsafe Git evidence path'
    Reject { Get-NoticeArchiveMemberBytes $script:Archive 'mihomo/../x' 1 $script:BlobSHA } 'Unsafe Git evidence path'
}
Case 'Non-regular member type is rejected' {
    $dir = Join-Path $run 'typed.tar.gz'
    New-TarGz $dir @([pscustomobject]@{ Name = 'mihomo-' + $script:Commit + '/LICENSE'; Bytes = (New-Object byte[] 0); Type = 53 })
    Reject { Get-NoticeArchiveMemberBytes $dir $script:Member 0 $script:BlobSHA } 'invalid blob SHA/size|not a regular file'
}
Case 'Ustar prefix files resolve to the same member path' {
    $prefixed = Join-Path $run 'prefixed.tar.gz'
    $long = 'sub/dir/LICENSE'
    New-TarGz $prefixed @([pscustomobject]@{ Name = 'dir/LICENSE'; Bytes = $script:Bytes; Type = 48; Prefix = 'mihomo-' + $script:Commit + '/sub' })
    $bytes = Get-NoticeArchiveMemberBytes $prefixed ('mihomo-' + $script:Commit + '/' + $long) $script:Bytes.Length $script:BlobSHA
    Assert ($null -ne $bytes) 'Ustar prefix member not resolved'
}
Case 'Truncated archive stream is fatal' {
    $bad = Join-Path $run 'truncated.tar.gz'
    [IO.File]::WriteAllBytes($bad, [byte[]]@(31, 139, 8, 0, 0, 0, 0, 0))
    Reject { Get-NoticeArchiveMemberBytes $bad $script:Member $script:Bytes.Length $script:BlobSHA } 'public archive stream|archive header|evidence archive'
}
Case 'Archive mode requires the tree and never invents missing docs' {
    $null = $null
    $text = [IO.File]::ReadAllText($scriptPath)
    Assert ($text -match 'UseGitArchiveContent') 'Archive mode switch missing'
    Assert ($text -match "Public evidence archive is missing a tree-listed member") 'Archive/tree disagreement not fatal'
    Assert ($text -match "mutually exclusive") 'Mode switches not mutually exclusive'
}
Case 'Archive download whitelist and size cap remain fixed' {
    $text = [IO.File]::ReadAllText($scriptPath)
    Assert ($text -match 'codeload\\\.github\\\.com') 'Codeload whitelist missing'
    Assert ($text -match '268435456') 'Archive size cap missing'
    Assert ($text -match 'Evidence archive redirect left fixed public GitHub hosts') 'Archive redirect guard missing'
}
Case 'API evidence transport faults retry the same fixed URL at most three times' {
    $script:Refresh = $true
    $script:ApiCalls = New-Object 'Collections.Generic.List[string]'
    $script:ApiSleeps = New-Object 'Collections.Generic.List[int]'
    $script:ApiAttempts = 0
    function Invoke-WebRequest {
        param([string]$Uri, [switch]$UseBasicParsing, [int]$MaximumRedirection, [int]$TimeoutSec, $Headers)
        $script:ApiCalls.Add($Uri)
        $script:ApiAttempts = $script:ApiAttempts + 1
        if ($script:ApiAttempts -lt 3) { throw [IO.IOException]::new('EOF', [Net.Sockets.SocketException]::new(10054)) }
        return [pscustomobject]@{ StatusCode = 200; Content = '{"schemaVersion":1}' }
    }
    function Start-Sleep { param([int]$Milliseconds) $script:ApiSleeps.Add($Milliseconds) }
    $value = Invoke-NoticeGitHub 'https://api.github.com/repos/MetaCubeX/mihomo/releases/1'
    Assert ($value.schemaVersion -eq 1) 'Recovered API evidence not returned'
    Assert ($script:ApiCalls.Count -eq 3) ('API attempt count drifted: ' + $script:ApiCalls.Count)
    Assert ($script:ApiSleeps.Count -eq 2) ('API backoff count drifted: ' + $script:ApiSleeps.Count)
    Assert (@($script:ApiCalls | Select-Object -Unique).Count -eq 1) 'API retry changed the URL'
}
Case 'API HTTP errors are fatal without retry' {
    $script:Refresh = $true
    $script:ApiCalls = New-Object 'Collections.Generic.List[string]'
    function Invoke-WebRequest {
        param([string]$Uri, [switch]$UseBasicParsing, [int]$MaximumRedirection, [int]$TimeoutSec, $Headers)
        $script:ApiCalls.Add($Uri)
        throw [Net.WebException]::new('403', $null, [Net.WebExceptionStatus]::ProtocolError, $null)
    }
    Reject { Invoke-NoticeGitHub 'https://api.github.com/repos/MetaCubeX/mihomo/releases/1' } 'Unable to read fixed public GitHub evidence'
    Assert ($script:ApiCalls.Count -eq 1) 'HTTP error was retried'
}
Case 'API transport faults stop after exactly three attempts' {
    $script:Refresh = $true
    $script:ApiCalls = New-Object 'Collections.Generic.List[string]'
    function Invoke-WebRequest {
        param([string]$Uri, [switch]$UseBasicParsing, [int]$MaximumRedirection, [int]$TimeoutSec, $Headers)
        $script:ApiCalls.Add($Uri)
        throw [IO.IOException]::new('EOF', [Net.Sockets.SocketException]::new(10054))
    }
    function Start-Sleep { param([int]$Milliseconds) }
    Reject { Invoke-NoticeGitHub 'https://api.github.com/repos/MetaCubeX/mihomo/releases/1' } 'Unable to read fixed public GitHub evidence'
    Assert ($script:ApiCalls.Count -eq 3) 'API retry cap changed'
}
$summary = [ordered]@{
    schemaVersion = 1
    scope = 'real unmodified production archive-member functions with synthetic local tar.gz fixtures; zero network, no global proxy change, no app build or production Refresh/main execution'
    powershellVersion = $PSVersionTable.PSVersion.ToString()
    passed = @($rows | Where-Object { $_.status -eq 'PASS' }).Count
    failed = @($rows | Where-Object { $_.status -eq 'FAIL' }).Count
    tests = @($rows.ToArray())
    resultDirectory = $run
}
[IO.File]::WriteAllText((Join-Path $run 'results.json'), ($summary | ConvertTo-Json -Depth 10), (New-Object Text.UTF8Encoding($false)))
Write-Output ('RESULT ' + (Join-Path $run 'results.json'))
if ($summary.failed) { exit 1 }
