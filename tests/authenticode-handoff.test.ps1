[CmdletBinding()]
param()
$ErrorActionPreference = 'Stop'
$root = [IO.Path]::GetFullPath((Join-Path $PSScriptRoot '..'))
. (Join-Path $root 'tools/workspace-layout.ps1')
Assert-WorkspaceLayoutAncestors $root
$parent = $root
foreach ($name in @('.cache', 'tests', 'authenticode-handoff')) {
    $parent = Join-Path $parent $name
    if ($null -eq (Get-WorkspaceLayoutAttributes $parent)) { $null = New-Item -ItemType Directory -Path $parent }
    Assert-WorkspaceLayoutAncestors $parent
}
$run = Join-Path $parent ([guid]::NewGuid().ToString('N'))
$null = New-Item -ItemType Directory -Path $run
Assert-WorkspaceLayoutAncestors $run
$compare = Join-Path $root 'tools/compare-authenticode-build.ps1'

function Put16([byte[]]$Image, [int]$Offset, [uint16]$Value) { [BitConverter]::GetBytes($Value).CopyTo($Image, $Offset) }
function Put32([byte[]]$Image, [int]$Offset, [uint32]$Value) { [BitConverter]::GetBytes($Value).CopyTo($Image, $Offset) }
function Fixture([string]$Name, [byte[]]$Image) {
    $path = Join-Path $run ($Name + '.bin')
    [IO.File]::WriteAllBytes($path, $Image)
    return $path
}
function Digest([string]$Path) { return (Get-FileHash -LiteralPath $Path -Algorithm SHA256).Hash.ToLowerInvariant() }
function Reject([string]$Cause, [string]$From, [string]$ExpectedHash, [string]$To, [string]$ErrorLike) {
    try { $null = & $compare -UnsignedPath $From -UnsignedSha256 $ExpectedHash -SignedPath $To }
    catch {
        if ($_.Exception.Message -notlike $ErrorLike) { throw }
        return $Cause
    }
    throw "Unexpected acceptance: $Cause"
}

# Synthetic framing only: no executable sections or real signature. Never run a fixture.
$unsigned = [byte[]]::new(515)
$optional = 0x98
$security = $optional + 144
Put16 $unsigned 0 0x5a4d
Put32 $unsigned 0x3c 0x80
Put32 $unsigned 0x80 0x4550
Put16 $unsigned 0x84 0x8664
Put16 $unsigned 0x86 1
Put16 $unsigned 0x94 240
Put16 $unsigned $optional 0x20b
Put32 $unsigned ($optional + 64) 123
Put32 $unsigned ($optional + 108) 16
$unsigned[0x1d0] = 27
$cert = 520
$returned = [byte[]]::new($cert + 16)
$unsigned.CopyTo($returned, 0)
Put32 $returned ($optional + 64) 456
Put32 $returned $security $cert
Put32 $returned ($security + 4) 16
Put32 $returned $cert 11
Put16 $returned ($cert + 4) 0x0200
Put16 $returned ($cert + 6) 2
$returned[$cert + 8] = 17

$from = Fixture 'unsigned' $unsigned
$fromHash = Digest $from
$to = Fixture 'returned-shape' $returned
$toHash = Digest $to
$result = & $compare -UnsignedPath $from -UnsignedSha256 $fromHash -SignedPath $to
if ($result.status -cne 'bytes-match-only' -or $result.windowsTrust -cne 'not-checked' -or $result.publisherApproval -cne 'not-checked' -or
    $result.unsignedSha256 -cne $fromHash -or $result.returnedSha256 -cne $toHash -or $result.certificateTableOffset -ne $cert -or
    $result.unsignedSize -ne $unsigned.Length -or $result.returnedSize -ne $returned.Length -or $result.certificateTableSize -ne 16 -or
    (Digest $from) -cne $fromHash -or (Digest $to) -cne $toHash) { throw 'Expected byte-lineage evidence only, and unchanged input files.' }

$cases = @('aligned certificate shape, full digests and unchanged inputs')
$cases += Reject 'wrong pinned unsigned digest' $from ('0' * 64) $to '*independent build SHA-256*'
$cases += Reject 'same path' $from $fromHash $from '*keep the unsigned original*'
$cases += Reject 'unsigned return' $from $fromHash (Fixture 'unsigned-return' $unsigned) '*certificate table appended*'
$bad = [byte[]]$returned.Clone(); $bad[0x1d0] = 28
$cases += Reject 'image byte changed' $from $fromHash (Fixture 'image-changed' $bad) '*differs outside*'
$bad = [byte[]]$returned.Clone(); $bad[$unsigned.Length] = 1
$cases += Reject 'nonzero gap before certificate' $from $fromHash (Fixture 'bad-gap' $bad) '*padding before*'
$bad = [byte[]]$returned.Clone(); $bad[$cert + 11] = 1
$cases += Reject 'nonzero certificate alignment' $from $fromHash (Fixture 'bad-padding' $bad) '*entry alignment padding*'
$bad = [byte[]]$returned.Clone(); Put32 $bad $security 513
$cases += Reject 'misplaced certificate' $from $fromHash (Fixture 'bad-offset' $bad) '*certificate table appended*'
$bad = [byte[]]$returned.Clone(); Put16 $bad ($cert + 6) 1
$cases += Reject 'wrong certificate entry type' $from $fromHash (Fixture 'bad-type' $bad) '*WIN_CERTIFICATE framing*'
$bad = [byte[]]::new($returned.Length + 8); $returned.CopyTo($bad, 0)
$cases += Reject 'overlay after certificate table' $from $fromHash (Fixture 'overlay' $bad) '*certificate table appended*'
$bad = [byte[]]$unsigned.Clone(); Put32 $bad 0x3c 0x100000
$malformed = Fixture 'malformed-header' $bad
$cases += Reject 'out-of-bounds PE header' $malformed (Digest $malformed) $to '*invalid PE header*'
$cases += Reject 'already signed-shaped original' $to $toHash (Fixture 'second-return' $returned) '*already declares*'

$report = [pscustomobject]@{ status = 'passed'; scope = 'synthetic PE byte-lineage tests only'; windowsTrust = 'not-checked'; casesPassed = $cases.Count; cases = $cases }
$log = Join-Path $run 'test-result.json'
[IO.File]::WriteAllText($log, ($report | ConvertTo-Json -Depth 3) + [Environment]::NewLine, [Text.UTF8Encoding]::new($false))
Write-Output ('Authenticode handoff byte-lineage: {0} cases passed; evidence: {1}' -f $cases.Count, $log)
