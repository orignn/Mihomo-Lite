#requires -Version 5.1
[CmdletBinding()]
param(
    [string]$WorkspaceRoot = (Split-Path -Parent $PSScriptRoot),
    [Parameter(Mandatory)][ValidatePattern('\A[0-9a-f]{64}\z')][string]$ExpectedLauncherSha256,
    [switch]$Apply,
    [switch]$RetargetAutoStart
)
$ErrorActionPreference = 'Stop'
. (Join-Path $PSScriptRoot 'workspace-layout.ps1')
$root = [IO.Path]::GetFullPath($WorkspaceRoot).TrimEnd('\')
if ($root -notmatch '^[A-Za-z]:\\' -or [IO.DriveInfo]::new([IO.Path]::GetPathRoot($root)).DriveType -ne [IO.DriveType]::Fixed) {
    throw 'Migration requires an existing workspace on a local fixed drive.'
}
$layout = Get-WorkspaceDailyLayout $root
if ($layout.prefix) { throw 'Migration target app/ already exists.' }
Assert-WorkspaceCurrentLayout $root $layout
$utf8 = [Text.UTF8Encoding]::new($false, $true)

# All values passed to this function are fixed internal paths, a checked public ZIP
# name, or a generated evidence name. Inspect parents before looking at the leaf.
function Resolve-MigrationPath([string]$Relative) {
    if ($Relative -notmatch '\A[A-Za-z0-9_.-]+(?:/[A-Za-z0-9_.-]+)*\z' -or $Relative -match '(^|/)\.\.?(/|$)') { throw 'Unsafe migration path.' }
    $path = [IO.Path]::GetFullPath((Join-Path $root $Relative))
    if (-not $path.StartsWith($root + '\', [StringComparison]::OrdinalIgnoreCase)) { throw 'Migration path escapes the workspace.' }
    Assert-WorkspaceLayoutAncestors ([IO.Path]::GetDirectoryName($path))
    [void](Get-WorkspaceLayoutAttributes $path)
    return $path
}
function Assert-MigrationIdle {
    $live = @(Get-CimInstance -ClassName Win32_Process -Filter "Name='MihomoLite.exe' OR Name='mihomo.exe' OR Name='MihomoLite-TUN-Setup.exe'" -ErrorAction Stop)
    if ($live.Count) { throw 'A launcher, core or TUN setup is running; exit it normally before migration.' }
}
function Assert-MigrationReady {
    foreach ($name in @('data/proxy-recovery.dat','data/core.pid','archive/promotions/pending.json','archive/component-updates',
        '.cache/downloads/component-updates','.cache/tun-rule-download')) {
        # Test each segment, including any optional parent, without following a link.
        $cursor = $root
        foreach ($part in $name.Split('/')) {
            $cursor = Join-Path $cursor $part
            $a = Get-WorkspaceLayoutAttributes $cursor
            if ($null -eq $a) { break }
            if ($cursor -eq (Join-Path $root $name)) { throw "Runtime or maintenance state requires review before migration: $name." }
            if (-not ($a -band [IO.FileAttributes]::Directory)) { throw 'Unexpected runtime recovery path type.' }
        }
    }
    $dataDir = [IO.DirectoryInfo]::new((Resolve-MigrationPath 'data'))
    foreach ($item in $dataDir.EnumerateFileSystemInfos()) {
        if ($item.Name -match '^\.(?:proxy-recovery|backup-import-staging)') { throw 'An unfinished runtime staging item requires review.' }
    }
    $recovery = Resolve-MigrationPath 'data/backup-import-recovery'
    if ($null -ne (Get-WorkspaceLayoutAttributes $recovery)) {
        foreach ($item in [IO.DirectoryInfo]::new($recovery).EnumerateFileSystemInfos()) {
            if ($item.Name -notlike 'snapshot-*') { continue }
            Assert-WorkspaceLayoutAncestors $item.FullName
            $journal = Join-Path $item.FullName 'journal.json'
            if ($null -eq (Get-WorkspaceLayoutAttributes $journal)) { throw 'A backup snapshot has no reviewable journal.' }
            # Inspect only the state preceding entries; do not retain backup paths or values.
            $stream = [IO.File]::Open($journal, 'Open', 'Read', 'None')
            try { $header = New-Object byte[] 512; $n = $stream.Read($header, 0, $header.Length) } finally { $stream.Dispose() }
            $prefix = [Text.Encoding]::UTF8.GetString($header, 0, $n) -split '"entries"\s*:', 2
            if ($prefix.Count -ne 2 -or $prefix[0] -cnotmatch '"state"\s*:\s*"(committed|rolled-back)"') { throw 'A backup transaction is not in a settled state.' }
        }
    }
}
function Get-MigrationBytesHash([byte[]]$Bytes) {
    $sha = [Security.Cryptography.SHA256]::Create()
    try { return [BitConverter]::ToString($sha.ComputeHash($Bytes)).Replace('-','').ToLowerInvariant() } finally { $sha.Dispose() }
}
function Get-MigrationFileRecord([string]$Path) {
    if ($null -eq (Get-WorkspaceLayoutAttributes $Path)) { throw 'Required file is missing.' }
    $sha = [Security.Cryptography.SHA256]::Create()
    try {
        $stream = [IO.File]::Open($Path, 'Open', 'Read', 'None')
        try { return @{bytes=$stream.Length;sha256=[BitConverter]::ToString($sha.ComputeHash($stream)).Replace('-','').ToLowerInvariant()} }
        finally { $stream.Dispose() }
    } finally { $sha.Dispose() }
}
function Get-MigrationSignature([string]$Path, [bool]$Directory, [string]$Label) {
    try {
        Assert-WorkspaceLayoutAncestors ([IO.Path]::GetDirectoryName($Path))
        $attributes = Get-WorkspaceLayoutAttributes $Path
        if ($null -eq $attributes -or [bool]($attributes -band [IO.FileAttributes]::Directory) -ne $Directory) { throw 'Incorrect source type.' }
        $rows = [Collections.Generic.List[string]]::new()
        $todo = [Collections.Generic.Stack[string]]::new(); $todo.Push($Path)
        $files = 0L; $directories = 0L; $bytes = 0L
        while ($todo.Count) {
            $p = $todo.Pop(); $relative = $p.Substring($Path.Length)
            $a = Get-WorkspaceLayoutAttributes $p
            if ($null -eq $a) { throw 'Inventory changed.' }
            if ($a -band [IO.FileAttributes]::Directory) {
                $directories++; $rows.Add("D|$relative")
                foreach ($child in [IO.DirectoryInfo]::new($p).EnumerateFileSystemInfos()) { $todo.Push($child.FullName) }
            } else {
                $record = Get-MigrationFileRecord $p
                $files++; $bytes += $record.bytes
                $rows.Add(('F|{0}|{1}|{2}' -f $relative, $record.bytes, $record.sha256))
            }
        }
        $rows.Sort([StringComparer]::Ordinal)
        return [ordered]@{sha256=(Get-MigrationBytesHash ($utf8.GetBytes(($rows -join "`n"))));files=$files;directories=$directories;bytes=$bytes}
    } catch { throw "Cannot fully read or verify $Label (occupied, missing or unsafe path)." }
}
function Assert-MigrationSignature([string]$Path, $Entry) {
    $got = Get-MigrationSignature $Path $Entry.directory $Entry.name
    if ($got.sha256 -cne $Entry.signature.sha256) { throw "Content or inventory changed: $($Entry.name)." }
}
function Write-MigrationNew([string]$Path, [byte[]]$Bytes) {
    Assert-WorkspaceLayoutAncestors ([IO.Path]::GetDirectoryName($Path))
    $stream = [IO.File]::Open($Path, 'CreateNew', 'Write', 'None')
    try { $stream.Write($Bytes, 0, $Bytes.Length); $stream.Flush($true) } finally { $stream.Dispose() }
}
function Move-MigrationEntry([string]$Source, [string]$Destination, [bool]$Directory) {
    Assert-WorkspaceLayoutAncestors ([IO.Path]::GetDirectoryName($Source))
    Assert-WorkspaceLayoutAncestors ([IO.Path]::GetDirectoryName($Destination))
    $a = Get-WorkspaceLayoutAttributes $Source
    if ($null -eq $a -or [bool]($a -band [IO.FileAttributes]::Directory) -ne $Directory -or
        $null -ne (Get-WorkspaceLayoutAttributes $Destination)) { throw 'Migration move endpoint changed; will not overwrite.' }
    if ($Directory) { [IO.Directory]::Move($Source, $Destination) } else { [IO.File]::Move($Source, $Destination) }
}
function Get-MigrationRunValue($Key) {
    if (-not $Key -or $Key.GetValueNames() -notcontains 'MihomoLite') { throw 'Existing MihomoLite autostart registration not found.' }
    $kind = $Key.GetValueKind('MihomoLite')
    $raw = $Key.GetValue('MihomoLite', $null, [Microsoft.Win32.RegistryValueOptions]::DoNotExpandEnvironmentNames)
    if ($kind -notin @([Microsoft.Win32.RegistryValueKind]::String,[Microsoft.Win32.RegistryValueKind]::ExpandString) -or $raw -isnot [string]) { throw 'Unexpected MihomoLite autostart registry value type.' }
    return @{kind=$kind; value=$raw}
}

Assert-MigrationIdle
$archive = Resolve-MigrationPath 'archive'
$paths = @('MihomoLite.exe','data','runtime','logs','launcher.json','tun-update')
$alreadyIgnored = Join-Path $root '.gitignore'
if ($Apply -and ($null -eq (Get-WorkspaceLayoutAttributes $alreadyIgnored) -or -not ([IO.File]::ReadAllLines($alreadyIgnored) -ccontains '/app/'))) { throw 'The private app/ tree must be Git-ignored before migration.' }
$plan = @($paths | ForEach-Object {
    $source = Resolve-MigrationPath $_
    $directory = $_ -in @('data','runtime','logs','tun-update')
    [pscustomobject]@{name=$_;source=$source;destination=(Join-Path $root ('app/' + $_));directory=$directory;signature=(Get-MigrationSignature $source $directory $_)}
})
Assert-MigrationReady
$currentPath = Resolve-MigrationPath 'CURRENT.json'
$currentBytes = [IO.File]::ReadAllBytes($currentPath)
$oldText = $utf8.GetString($currentBytes)
$current = $oldText.TrimStart([char]0xfeff) | ConvertFrom-Json
$launcher = Get-MigrationFileRecord $plan[0].source
if ($current.version -cnotmatch '\A[0-9]+\.[0-9]+\.[0-9]+\z' -or $current.binary.path -cne 'MihomoLite.exe' -or
    $current.binary.sha256 -cne $ExpectedLauncherSha256.ToLowerInvariant() -or $launcher.sha256 -cne $current.binary.sha256 -or
    $launcher.bytes -ne $current.binary.size -or $current.buildId -cne ($current.version + '-' + $launcher.sha256.Substring(0,12))) { throw 'Existing launcher does not match the requested adopted build.' }
$pattern = [regex]::new('("binary"\s*:\s*\{\s*"path"\s*:\s*")MihomoLite\.exe(")')
if ($pattern.Matches($oldText).Count -ne 1) { throw 'Cannot isolate the single manifest launcher path.' }
$newBytes = $utf8.GetBytes($pattern.Replace($oldText, '${1}app/MihomoLite.exe${2}', 1))
$oldCurrentHash = Get-MigrationBytesHash $currentBytes; $newCurrentHash = Get-MigrationBytesHash $newBytes
$zip = 'MihomoLite-v' + $current.buildId + '-win-x64.zip'
if ($current.release.path -cne ('release/' + $zip) -or $current.release.manifest -cne 'release/current.json') { throw 'Expected a published current release.' }
$releasePath = Resolve-MigrationPath 'release'
$releaseBefore = Get-MigrationSignature $releasePath $true 'official release directory'
$mirrorBytes = [IO.File]::ReadAllBytes((Resolve-MigrationPath 'release/current.json'))
$release = $utf8.GetString($mirrorBytes).TrimStart([char]0xfeff) | ConvertFrom-Json
$zipRecord = Get-MigrationFileRecord (Resolve-MigrationPath ('release/' + $zip))
if ($release.buildId -cne $current.buildId -or $release.version -cne $current.version -or
    $release.binary.path -cne 'MihomoLite/MihomoLite.exe' -or $release.binary.sha256 -cne $launcher.sha256 -or $release.binary.size -ne $launcher.bytes -or
    $release.artifact.path -cne $zip -or $release.artifact.size -ne $zipRecord.bytes -or
    $release.artifact.sha256 -cne $zipRecord.sha256 -or $current.release.sha256 -cne $zipRecord.sha256) { throw 'The official ZIP and manifests do not agree.' }

$oldRun = '"' + $plan[0].source + '" --silent'; $newRun = '"' + $plan[0].destination + '" --silent'
$runKeyName = 'Software\Microsoft\Windows\CurrentVersion\Run'
$key = $null; $lock = $null
try {
    if ($RetargetAutoStart) {
        $key = [Microsoft.Win32.Registry]::CurrentUser.OpenSubKey($runKeyName, [bool]$Apply)
        $originalRun = Get-MigrationRunValue $key
        if ($originalRun.value.Trim() -ine $oldRun) { throw 'Autostart does not point to the expected old launcher. Nothing was changed.' }
    }
    $ledger = [ordered]@{schemaVersion=1;workspace=$root;version=$current.version;buildId=$current.buildId;launcherSha256=$launcher.sha256;
        releaseZipSha256=$zipRecord.sha256;releaseDirectory=$releaseBefore;currentBefore=$oldCurrentHash;currentAfter=$newCurrentHash;
        mirrorSha256=(Get-MigrationBytesHash $mirrorBytes);moves=$plan;autoStartRetarget=[bool]$RetargetAutoStart;status='planned'}
    if ($RetargetAutoStart) { $ledger.autoStart = @{key=('HKCU\' + $runKeyName);name='MihomoLite';kind=$originalRun.kind.ToString();before=$originalRun.value;after=$newRun} }
    if (-not $Apply) { [pscustomobject]$ledger; return }
    if (-not [IO.Directory]::Exists($archive)) { [void](New-Item -ItemType Directory -Path $archive) }
    $promotion = Resolve-MigrationPath 'archive/promotions'
    if (-not [IO.Directory]::Exists($promotion)) { [void](New-Item -ItemType Directory -Path $promotion) }
    $lock = [IO.File]::Open((Resolve-MigrationPath 'archive/promotions/promotion.lock'), 'OpenOrCreate', 'ReadWrite', 'None')
    Assert-MigrationIdle
    Assert-MigrationReady
    $null = Get-WorkspaceDailyLayout $root
    if ((Get-MigrationFileRecord $currentPath).sha256 -cne $oldCurrentHash) { throw 'CURRENT.json changed before migration.' }
    $journalParent = Resolve-MigrationPath 'archive/layout-migrations'
    if (-not [IO.Directory]::Exists($journalParent)) { [void](New-Item -ItemType Directory -Path $journalParent) }
    $batch = [DateTime]::UtcNow.ToString('yyyyMMddTHHmmssfffZ') + '-' + [guid]::NewGuid().ToString('N').Substring(0,8)
    $evidence = Resolve-MigrationPath ('archive/layout-migrations/' + $batch)
    [void](New-Item -ItemType Directory -Path $evidence)
    $pending = Resolve-MigrationPath 'archive/layout-migrations/pending.json'
    $app = Resolve-MigrationPath 'app'
    $beforeFile = Join-Path $evidence 'CURRENT.before.json'
    $nextFile = Join-Path $evidence 'CURRENT.next.json'
    Write-MigrationNew $beforeFile $currentBytes
    Write-MigrationNew $nextFile $newBytes
    $ledger.evidence = $evidence
    $planBytes = $utf8.GetBytes(($ledger | ConvertTo-Json -Depth 9))
    Write-MigrationNew (Join-Path $evidence 'moves.json') $planBytes
    Write-MigrationNew $pending $planBytes
    $hiddenExe = Join-Path $app '.pending-launcher'
    $moved = [Collections.Generic.List[object]]::new()
    $appCreated = $false; $publishedExe = $false; $registryAttempted = $false
    try {
        [void](New-Item -ItemType Directory -Path $app)
        $appCreated = $true
        Assert-MigrationIdle
        foreach ($entry in $plan) {
            $target = if ($entry.name -ceq 'MihomoLite.exe') { $hiddenExe } else { $entry.destination }
            Move-MigrationEntry $entry.source $target $entry.directory
            $moved.Add(@{entry=$entry;target=$target})
        }
        foreach ($move in $moved) { Assert-MigrationSignature $move.target $move.entry }
        Assert-MigrationSignature $releasePath @{name='official release directory';directory=$true;signature=$releaseBefore}
        [void](New-Item -ItemType Directory -Path (Resolve-MigrationPath 'app/release'))
        $mirrorPath = Resolve-MigrationPath 'app/release/current.json'
        Write-MigrationNew $mirrorPath $mirrorBytes
        if ((Get-MigrationFileRecord $mirrorPath).sha256 -cne $ledger.mirrorSha256) { throw 'App release identity mirror verification failed.' }
        if ((Get-MigrationFileRecord $currentPath).sha256 -cne $oldCurrentHash) { throw 'CURRENT.json changed during migration.' }
        [IO.File]::Replace($nextFile, $currentPath, (Join-Path $evidence 'CURRENT.replaced.json'))
        if ((Get-MigrationFileRecord $currentPath).sha256 -cne $newCurrentHash) { throw 'Migrated manifest verification failed.' }
        Assert-MigrationIdle
        if ($RetargetAutoStart) {
            $now = Get-MigrationRunValue $key
            if ($now.kind -ne $originalRun.kind -or $now.value -cne $originalRun.value) { throw 'Autostart changed during migration; no registry write was made.' }
            $registryAttempted = $true
            $key.SetValue('MihomoLite', $newRun, $originalRun.kind); $key.Flush()
            $now = Get-MigrationRunValue $key
            if ($now.kind -ne $originalRun.kind -or $now.value -cne $newRun) { throw 'Autostart readback failed.' }
        }
        Move-MigrationEntry $hiddenExe $plan[0].destination $false
        $publishedExe = $true
        if ((Get-MigrationFileRecord $plan[0].destination).sha256 -cne $launcher.sha256) { throw 'Final launcher verification failed.' }
        foreach ($entry in $plan) { if ($null -ne (Get-WorkspaceLayoutAttributes $entry.source)) { throw 'An old runtime location reappeared.' } }
        $ledger.status = 'verified'
        Write-MigrationNew (Join-Path $evidence 'verified.json') ($utf8.GetBytes(($ledger | ConvertTo-Json -Depth 9)))
        Move-MigrationEntry $pending (Join-Path $evidence 'committed.json') $false
        [pscustomobject]$ledger
    } catch {
        $failure = $_
        try {
            Assert-MigrationIdle
            if ($publishedExe) { Assert-MigrationSignature $plan[0].destination $plan[0]; Move-MigrationEntry $plan[0].destination $hiddenExe $false }
            foreach ($move in $moved) {
                if ($null -ne (Get-WorkspaceLayoutAttributes $move.entry.source)) { throw 'Original path is occupied; automatic rollback refused.' }
                Assert-MigrationSignature $move.target $move.entry
            }
            if ($registryAttempted) {
                $now = Get-MigrationRunValue $key
                if ($now.kind -ne $originalRun.kind -or $now.value -cnotin @($newRun, $originalRun.value)) { throw 'Autostart contains an unrecognized value.' }
                if ($now.value -ceq $newRun) { $key.SetValue('MihomoLite', $originalRun.value, $originalRun.kind); $key.Flush() }
            }
            $actual = Get-MigrationFileRecord $currentPath
            if ($actual.sha256 -ceq $newCurrentHash) {
                $restore = Join-Path $evidence 'CURRENT.restore.json'
                Write-MigrationNew $restore $currentBytes
                [IO.File]::Replace($restore, $currentPath, (Join-Path $evidence 'CURRENT.failed.json'))
            } elseif ($actual.sha256 -cne $oldCurrentHash) { throw 'CURRENT.json contains unrecognized bytes.' }
            if ((Get-MigrationFileRecord $currentPath).sha256 -cne $oldCurrentHash) { throw 'Original manifest was not restored.' }
            for ($i = $moved.Count - 1; $i -ge 0; $i--) {
                $move = $moved[$i]
                Move-MigrationEntry $move.target $move.entry.source $move.entry.directory
            }
            if ($appCreated) {
                foreach ($e in [IO.DirectoryInfo]::new($app).EnumerateFileSystemInfos()) {
                    if ($e.Name -cne 'release') { throw 'Unexpected staged entry; leaving it in place.' }
                    $items = @([IO.DirectoryInfo]::new($e.FullName).EnumerateFileSystemInfos())
                    if ($items.Count -gt 1 -or ($items.Count -eq 1 -and ($items[0].Name -cne 'current.json' -or (Get-MigrationFileRecord $items[0].FullName).sha256 -cne $ledger.mirrorSha256))) { throw 'App release staging contains unrecognized data.' }
                }
                Move-MigrationEntry $app (Join-Path $evidence 'rolled-back-app') $true
            }
            Move-MigrationEntry $pending (Join-Path $evidence 'rolled-back.json') $false
        } catch { throw "Migration stopped; automatic rollback did not finish. Review $evidence and the pending marker before use. $($_.Exception.Message)" }
        throw "Migration rolled back without replacing user data. See $evidence. $($failure.Exception.Message)"
    }
} finally {
    if ($lock) { $lock.Dispose() }
    if ($key) { $key.Dispose() }
}
