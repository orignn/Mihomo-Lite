# Read-only byte lineage check for the controlled Windows x64 unsigned build and
# a returned file. This is NOT a Windows trust or publisher verification tool.
[CmdletBinding()]
param(
    [Parameter(Mandatory)][string]$UnsignedPath,
    [Parameter(Mandatory)][ValidatePattern('\A[0-9a-fA-F]{64}\z')][string]$UnsignedSha256,
    [Parameter(Mandatory)][string]$SignedPath
)
$ErrorActionPreference = 'Stop'
. (Join-Path $PSScriptRoot 'workspace-layout.ps1')

function Resolve-HandoffPath([string]$Path) {
    if ($Path -notmatch '\A[A-Za-z]:[\\/][^:\x00]+\z') { throw 'Use an absolute, local file path for each handoff input.' }
    $full = [IO.Path]::GetFullPath($Path)
    if ([IO.DriveInfo]::new([IO.Path]::GetPathRoot($full)).DriveType -ne [IO.DriveType]::Fixed) { throw 'Handoff inputs must be on a local fixed drive.' }
    Assert-WorkspaceLayoutAncestors ([IO.Path]::GetDirectoryName($full))
    $attributes = Get-WorkspaceLayoutAttributes $full
    if ($null -eq $attributes -or ($attributes -band [IO.FileAttributes]::Directory)) { throw 'Expected an existing regular handoff input file.' }
    return $full
}

function Read-HandoffImage([IO.FileStream]$Stream) {
    if ($Stream.Length -lt 64 -or $Stream.Length -gt 64MB) { throw 'Handoff input is outside the supported PE size range.' }
    $bytes = [byte[]]::new([int]$Stream.Length)
    for ($at = 0; $at -lt $bytes.Length; $at += $read) {
        $read = $Stream.Read($bytes, $at, $bytes.Length - $at)
        if ($read -eq 0) { throw 'Handoff input ended before its recorded file length.' }
    }
    return ,$bytes
}

function Get-HandoffPeFields([byte[]]$Image) {
    $pe = [long][BitConverter]::ToUInt32($Image, 0x3c)
    if ([BitConverter]::ToUInt16($Image, 0) -ne 0x5a4d -or $pe -lt 64 -or $pe + 24 -gt $Image.Length -or [BitConverter]::ToUInt32($Image, [int]$pe) -ne 0x4550) {
        throw 'Invalid PE header.'
    }
    $optional = [int]($pe + 24)
    $optionalSize = [BitConverter]::ToUInt16($Image, [int]($pe + 20))
    $sections = [BitConverter]::ToUInt16($Image, [int]($pe + 6))
    if ([BitConverter]::ToUInt16($Image, [int]($pe + 4)) -ne 0x8664 -or $sections -lt 1 -or $optionalSize -lt 152 -or
        $optional + $optionalSize + 40L * $sections -gt $Image.Length -or [BitConverter]::ToUInt16($Image, $optional) -ne 0x20b) {
        throw 'Handoff requires a well-framed Windows x64 PE32+ image.'
    }
    $directories = [long][BitConverter]::ToUInt32($Image, $optional + 108)
    if ($directories -lt 5 -or 112 + 8L * $directories -gt $optionalSize) { throw 'Invalid PE data directory bounds.' }
    # Data directory index 4 uses a file offset, not an RVA.
    $security = $optional + 112 + 4 * 8
    return [pscustomobject]@{
        checksum = $optional + 64
        security = $security
        certificateOffset = [long][BitConverter]::ToUInt32($Image, $security)
        certificateSize = [long][BitConverter]::ToUInt32($Image, $security + 4)
    }
}

function Align-HandoffEight([long]$Length) { return (($Length + 7L) -band (-8L)) }
function Get-HandoffDigest([Security.Cryptography.SHA256]$Algorithm, [byte[]]$Image, [int]$Count) {
    return ([BitConverter]::ToString($Algorithm.ComputeHash($Image, 0, $Count))).Replace('-', '').ToLowerInvariant()
}

$originalFull = Resolve-HandoffPath $UnsignedPath
$returnedFull = Resolve-HandoffPath $SignedPath
if ($originalFull -ieq $returnedFull) { throw 'Keep the unsigned original and returned file separate.' }
$originalFile = [IO.File]::Open($originalFull, [IO.FileMode]::Open, [IO.FileAccess]::Read, [IO.FileShare]::Read)
$returnedFile = $null
$sha = $null
try {
    $returnedFile = [IO.File]::Open($returnedFull, [IO.FileMode]::Open, [IO.FileAccess]::Read, [IO.FileShare]::Read)
    $original = Read-HandoffImage $originalFile
    $returned = Read-HandoffImage $returnedFile
    $sha = [Security.Cryptography.SHA256]::Create()
    $beforeHash = Get-HandoffDigest $sha $original $original.Length
    if ($beforeHash -ine $UnsignedSha256) { throw 'The unsigned file does not match the independent build SHA-256.' }
    $before = Get-HandoffPeFields $original
    $after = Get-HandoffPeFields $returned
    if ($before.certificateOffset -ne 0 -or $before.certificateSize -ne 0) { throw 'The unsigned input already declares a certificate table.' }
    if ($after.checksum -ne $before.checksum -or $after.security -ne $before.security) { throw 'The PE header layout changed outside the signing fields.' }
    $cert = $after.certificateOffset
    if ($cert -ne (Align-HandoffEight $original.Length) -or $after.certificateSize -lt 16 -or $cert + $after.certificateSize -ne $returned.Length) {
        throw 'Expected a single aligned certificate table appended at end of file.'
    }
    $declared = [long][BitConverter]::ToUInt32($returned, [int]$cert)
    if ($declared -le 8 -or (Align-HandoffEight $declared) -ne $after.certificateSize -or
        [BitConverter]::ToUInt16($returned, [int]($cert + 4)) -ne 0x0200 -or [BitConverter]::ToUInt16($returned, [int]($cert + 6)) -ne 2) {
        throw 'Unsupported WIN_CERTIFICATE framing (expected one PKCS#7 entry).'
    }
    for ($i = $original.Length; $i -lt $cert; $i++) {
        if ($returned[$i] -ne 0) { throw 'Nonzero padding before the certificate table.' }
    }
    for ($i = $cert + $declared; $i -lt $returned.Length; $i++) {
        if ($returned[$i] -ne 0) { throw 'Nonzero certificate entry alignment padding.' }
    }
    $afterHash = Get-HandoffDigest $sha $returned $returned.Length
    # Only compare normalized snapshots in memory. Never write either file.
    foreach ($image in @($original, $returned)) {
        [Array]::Clear($image, $before.checksum, 4)
        [Array]::Clear($image, $before.security, 8)
    }
    if ((Get-HandoffDigest $sha $original $original.Length) -cne (Get-HandoffDigest $sha $returned $original.Length)) {
        throw 'The returned image differs outside the permitted signing fields and suffix.'
    }
    [pscustomobject]@{
        schemaVersion = 1
        status = 'bytes-match-only'
        windowsTrust = 'not-checked'
        publisherApproval = 'not-checked'
        unsignedSha256 = $beforeHash
        unsignedSize = $original.Length
        returnedSha256 = $afterHash
        returnedSize = $returned.Length
        certificateTableOffset = $cert
        certificateTableSize = $after.certificateSize
    }
} finally {
    if ($sha) { $sha.Dispose() }
    if ($returnedFile) { $returnedFile.Dispose() }
    $originalFile.Dispose()
}
