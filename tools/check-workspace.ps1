#requires -Version 5.1
[CmdletBinding()]
param(
    [string]$WorkspaceRoot = '',
    [switch]$AllowUnpublished,
    [switch]$RequireGeoData,
    [switch]$VerifyPayload,
    [switch]$VerifyAdoptedRelease
)

# Never starts the launcher/core or writes to the release/runtime areas. Signed TUN
# verification uses its own scratch directory; a failed check retains the evidence.
$ErrorActionPreference = 'Stop'
if ([string]::IsNullOrWhiteSpace($WorkspaceRoot)) { $WorkspaceRoot = Split-Path -Parent $PSScriptRoot }
$script:Problems = New-Object 'System.Collections.Generic.List[string]'
function Add-Problem([string]$Message) { [void]$script:Problems.Add($Message) }
function Has-Property($Object, [string]$Name) {
    return $null -ne $Object -and $null -ne $Object.PSObject.Properties[$Name]
}
function Is-Object($Value) { return $Value -is [System.Management.Automation.PSCustomObject] }
function Is-Size($Value) {
    return ($Value -is [int] -or $Value -is [long] -or $Value -is [decimal] -or $Value -is [double]) -and $Value -ge 0 -and $Value -eq [math]::Floor([double]$Value)
}
function Test-HashValue($Value, [string]$Label) {
    if ($Value -isnot [string] -or $Value -cnotmatch '^[0-9a-f]{64}$') {
        Add-Problem "$Label must be a lowercase SHA-256 (64 hexadecimal characters)."
        return $false
    }
    return $true
}
function Test-IsoTime($Value, [string]$Label) {
    if ($Value -is [datetime]) {
        if ($Value.Kind -eq [DateTimeKind]::Unspecified) {
            Add-Problem "$Label must be an ISO-8601 timestamp including a time zone."
        }
        return
    }
    if ($Value -is [DateTimeOffset]) { return }
    $parsed = [DateTimeOffset]::MinValue
    if ($Value -isnot [string] -or $Value -notmatch '^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2})$' -or
        -not [DateTimeOffset]::TryParse($Value, [Globalization.CultureInfo]::InvariantCulture, [Globalization.DateTimeStyles]::None, [ref]$parsed)) {
        Add-Problem "$Label must be an ISO-8601 timestamp including a time zone."
    }
}
function Get-SafeSegments($Value, [string]$Label, [switch]$DirectoryEntry) {
    if ($Value -isnot [string] -or [string]::IsNullOrWhiteSpace($Value)) {
        Add-Problem "$Label must be a non-empty relative path."
        return $null
    }
    $name = $Value.Replace('\', '/')
    if ($DirectoryEntry) { $name = $name.TrimEnd('/') }
    if ($name -match '[\x00-\x1f<>:"|?*]' -or $name.StartsWith('/') -or [IO.Path]::IsPathRooted($name)) {
        Add-Problem "$Label is not a safe relative path: '$Value'."
        return $null
    }
    $parts = @($name.Split('/'))
    foreach ($part in $parts) {
        if ($part -eq '' -or $part -eq '.' -or $part -eq '..' -or $part -match '[. ]$' -or $part -match '^(?i:CON|PRN|AUX|NUL|COM[1-9]|LPT[1-9])(?:\..*)?$') {
            Add-Problem "$Label contains an unsafe path segment: '$Value'."
            return $null
        }
    }
    return ($parts -join '/')
}
function Get-SafeWorkspacePath($Value, [string]$Label) {
    $relative = Get-SafeSegments $Value $Label
    if ($null -eq $relative) { return $null }
    try {
        $absolute = [IO.Path]::GetFullPath((Join-Path $script:Root $relative.Replace('/', [IO.Path]::DirectorySeparatorChar)))
        if (-not $absolute.StartsWith($script:RootPrefix, [StringComparison]::OrdinalIgnoreCase)) {
            Add-Problem "$Label escapes the workspace: '$Value'."
            return $null
        }
        $cursor = $script:Root
        foreach ($part in $relative.Split('/')) {
            $cursor = Join-Path $cursor $part
            if (Test-Path -LiteralPath $cursor) {
                $item = Get-Item -LiteralPath $cursor -Force
                if (($item.Attributes -band [IO.FileAttributes]::ReparsePoint) -ne 0) {
                    Add-Problem "$Label traverses a reparse point: '$cursor'."
                    return $null
                }
            }
        }
        return $absolute
    } catch {
        Add-Problem ("Cannot resolve {0}: {1}" -f $Label, $_.Exception.Message)
        return $null
    }
}
function Read-JsonObject([string]$Path, [string]$Label) {
    try {
        if (-not (Test-Path -LiteralPath $Path -PathType Leaf)) { Add-Problem "$Label is missing: '$Path'."; return $null }
        $jsonText = [IO.File]::ReadAllText($Path)
        if ((Get-Command ConvertFrom-Json).Parameters.ContainsKey('DateKind')) { $value = $jsonText | ConvertFrom-Json -DateKind String }
        else { $value = $jsonText | ConvertFrom-Json }
        if (-not (Is-Object $value)) { Add-Problem "$Label must contain a JSON object."; return $null }
        return $value
    } catch {
        Add-Problem ("Cannot read {0}: {1}" -f $Label, $_.Exception.Message)
        return $null
    }
}
function Get-ActualHash([string]$Path, [string]$Label) {
    try { return (Get-FileHash -LiteralPath $Path -Algorithm SHA256 -ErrorAction Stop).Hash.ToLowerInvariant() }
    catch { Add-Problem ("Cannot hash {0} '{1}': {2}" -f $Label, $Path, $_.Exception.Message); return $null }
}
function Check-Whitelist([string]$Path, [string[]]$Directories, [string[]]$Files, [string]$Label) {
    try {
        foreach ($entry in @(Get-ChildItem -LiteralPath $Path -Force -ErrorAction Stop)) {
            if (($entry.Attributes -band [IO.FileAttributes]::ReparsePoint) -ne 0) {
                Add-Problem "$Label contains a reparse point: '$($entry.Name)'."
                continue
            }
            if ($entry.PSIsContainer) {
                if ($Directories -cnotcontains $entry.Name) { Add-Problem "$Label contains an unapproved directory: '$($entry.Name)'." }
            } elseif ($Files -cnotcontains $entry.Name) {
                Add-Problem "$Label contains an unapproved file: '$($entry.Name)'."
            }
        }
    } catch { Add-Problem ("Cannot list {0}: {1}" -f $Label, $_.Exception.Message) }
}
function Check-BinaryDescriptor($Descriptor, [string]$ExpectedPath, [string]$Label, [string]$ActualHash, $ActualSize) {
    if (-not (Is-Object $Descriptor)) { Add-Problem "$Label must be an object."; return }
    [void](Get-SafeSegments $Descriptor.path "$Label.path")
    if ($Descriptor.path -isnot [string] -or $Descriptor.path -cne $ExpectedPath) { Add-Problem "$Label.path must be '$ExpectedPath'." }
    if (Test-HashValue $Descriptor.sha256 "$Label.sha256") {
        if ($null -ne $ActualHash -and $Descriptor.sha256 -cne $ActualHash) { Add-Problem "$Label.sha256 does not match the actual root binary." }
    }
    if (-not (Is-Size $Descriptor.size)) { Add-Problem "$Label.size must be a non-negative integer." }
    elseif ($null -ne $ActualSize -and $Descriptor.size -ne $ActualSize) { Add-Problem "$Label.size is $($Descriptor.size); actual root binary size is $ActualSize." }
}
# Strong verification is opt-in so historical publications without files/sums remain readable by default.
function Get-PayloadRecords {
    $records = New-Object 'System.Collections.Generic.Dictionary[string,object]' ([StringComparer]::Ordinal)
    $seen = New-Object 'System.Collections.Generic.HashSet[string]' ([StringComparer]::OrdinalIgnoreCase)
    if (-not (Is-Object $manifest) -or $manifest.files -isnot [Array] -or $manifest.files.Count -eq 0) {
        Add-Problem 'release/current.json.files must be a non-empty array for -VerifyPayload.'
        return ,$records
    }
    $index = 0
    foreach ($record in $manifest.files) {
        $label = 'release/current.json.files[' + $index + ']'; $index++
        if (-not (Is-Object $record)) { Add-Problem "$label must be an object."; continue }
        $name = Get-SafeSegments $record.path "$label.path"
        if ($null -eq $name) { continue }
        if ($record.path -cne $name -or -not $name.StartsWith('MihomoLite/', [StringComparison]::Ordinal)) {
            Add-Problem "$label.path must be a canonical file path inside MihomoLite/."; continue
        }
        if (-not $seen.Add($name)) { Add-Problem "release/current.json.files contains a duplicate or case-colliding path: '$name'."; continue }
        $validHash = Test-HashValue $record.sha256 "$label.sha256"
        # ZIP lengths are signed Int64; reject booleans, strings, fractions and out-of-range JSON numbers.
        $validSize = (Is-Size $record.size) -and $record.size -le [long]::MaxValue -and
            ($record.size -isnot [double] -or $record.size -lt 9223372036854775808.0)
        if (-not $validSize) { Add-Problem "$label.size must be a non-negative Int64 integer." }
        if ($validHash -and $validSize) { $records.Add($name, $record) }
    }
    return ,$records
}
function Check-PayloadChecksums($Records) {
    $path = Get-SafeWorkspacePath 'release/SHA256SUMS.txt' 'release/SHA256SUMS.txt'
    if ($null -eq $path) { return }
    if (-not (Test-Path -LiteralPath $path -PathType Leaf)) { Add-Problem 'release/SHA256SUMS.txt is required for -VerifyPayload.'; return }
    $seen = New-Object 'System.Collections.Generic.HashSet[string]' ([StringComparer]::OrdinalIgnoreCase)
    $lineNumber = 0
    try {
        foreach ($line in [IO.File]::ReadLines($path)) {
            $lineNumber++
            if ([string]::IsNullOrWhiteSpace($line)) { continue }
            $match = [regex]::Match($line, '\A([0-9a-f]{64})[ \t]+\*?(.+)\z')
            if (-not $match.Success) { Add-Problem "release/SHA256SUMS.txt line $lineNumber must contain a lowercase SHA-256 and one file path."; continue }
            $hash = $match.Groups[1].Value
            $rawName = $match.Groups[2].Value
            $name = Get-SafeSegments $rawName 'release/SHA256SUMS.txt path'
            if ($null -eq $name) { continue }
            if ($name -cne $rawName) { Add-Problem 'release/SHA256SUMS.txt paths must use canonical forward slashes.'; continue }
            if (-not $seen.Add($name)) { Add-Problem "release/SHA256SUMS.txt contains a duplicate or case-colliding path: '$name'."; continue }
            if ($name -ceq $expectedZipName) {
                if ($null -ne $releaseHash -and $hash -cne $releaseHash) { Add-Problem 'release/SHA256SUMS.txt ZIP SHA-256 does not match the actual ZIP.' }
            } elseif ($Records.ContainsKey($name)) {
                if ($hash -cne $Records[$name].sha256) { Add-Problem "release/SHA256SUMS.txt SHA-256 does not match manifest.files: '$name'." }
            } else { Add-Problem "release/SHA256SUMS.txt contains an unknown path: '$name'." }
        }
        foreach ($name in @($expectedZipName) + @($Records.Keys)) {
            if (-not $seen.Contains($name)) { Add-Problem "release/SHA256SUMS.txt is missing an entry: '$name'." }
        }
    } catch { Add-Problem ("Cannot validate release/SHA256SUMS.txt: {0}" -f $_.Exception.Message) }
}
function Get-NoticeLicensePath($Value, [string]$Label) {
    $name = Get-SafeSegments $Value $Label
    if ($null -eq $name) { return $null }
    if ($Value -cne $name -or $name -cnotmatch '^LICENSES/(?:[A-Za-z0-9][A-Za-z0-9._-]*/)*[A-Za-z0-9][A-Za-z0-9._-]*\.(?:txt|md|json)$') {
        Add-Problem "$Label must be a canonical LICENSES/ text or JSON path."; return $null
    }
    return $name
}
function Get-NoticeRecords($PayloadRecords) {
    $records = New-Object 'System.Collections.Generic.Dictionary[string,object]' ([StringComparer]::Ordinal)
    $seen = New-Object 'System.Collections.Generic.HashSet[string]' ([StringComparer]::OrdinalIgnoreCase)
    if (-not (Is-Object $manifest) -or $manifest.noticeFiles -isnot [Array] -or $manifest.noticeFiles.Count -lt 2) {
        Add-Problem 'release/current.json.noticeFiles must contain notices and complete license records.'; return ,$records
    }
    foreach ($record in $manifest.noticeFiles) {
        if (-not (Is-Object $record)) { Add-Problem 'noticeFiles must contain objects.'; continue }
        $name = if ($record.path -ceq 'THIRD_PARTY_NOTICES.md') { 'THIRD_PARTY_NOTICES.md' } else { Get-NoticeLicensePath $record.path 'noticeFiles.path' }
        if ($null -eq $name) { continue }
        if (-not $seen.Add($name)) { Add-Problem "Duplicate or case-colliding noticeFiles path: '$name'."; continue }
        $validHash = Test-HashValue $record.sha256 'noticeFiles.sha256'
        $validSize = (Is-Size $record.size) -and $record.size -gt 0 -and $record.size -le [long]::MaxValue -and
            ($record.size -isnot [double] -or $record.size -lt 9223372036854775808.0)
        if (-not $validSize) { Add-Problem 'noticeFiles.size must be a positive Int64 integer.' }
        $payloadName = 'MihomoLite/' + $name
        if (-not $PayloadRecords.ContainsKey($payloadName)) { Add-Problem "noticeFiles entry is missing from manifest.files: '$name'." }
        elseif ($record.sha256 -cne $PayloadRecords[$payloadName].sha256 -or $record.size -ne $PayloadRecords[$payloadName].size) { Add-Problem "noticeFiles SHA-256/size does not match manifest.files: '$name'." }
        if ($validHash -and $validSize) { $records.Add($payloadName, $record) }
    }
    if (-not $records.ContainsKey('MihomoLite/LICENSES/manifest.json')) { Add-Problem 'noticeFiles must declare LICENSES/manifest.json.' }
    if (-not $records.ContainsKey('MihomoLite/THIRD_PARTY_NOTICES.md')) { Add-Problem 'noticeFiles must declare THIRD_PARTY_NOTICES.md.' }
    if (@($records.Keys | Where-Object { $_ -cmatch '^MihomoLite/LICENSES/.+\.(txt|md)$' }).Count -eq 0) { Add-Problem 'noticeFiles must declare non-empty full license text (.txt or .md).' }
    return ,$records
}
function Check-LicenseIndex($Archive, $NoticeRecords) {
    $entries = @($Archive.Entries | Where-Object { $_.FullName -ceq 'MihomoLite/LICENSES/manifest.json' })
    if ($entries.Count -ne 1 -or $entries[0].Length -le 0 -or $entries[0].Length -gt 4194304) { Add-Problem 'ZIP must contain one non-empty LICENSES/manifest.json (at most 4 MiB).'; return }
    $reader = $null
    try {
        $reader = New-Object IO.StreamReader ($entries[0].Open())
        $index = $reader.ReadToEnd() | ConvertFrom-Json
        if (-not (Is-Object $index) -or ($index.schemaVersion -isnot [int] -and $index.schemaVersion -isnot [long]) -or $index.schemaVersion -ne 1 -or $index.records -isnot [Array] -or $index.records.Count -eq 0) { Add-Problem 'LICENSES/manifest.json must have schemaVersion=1 and complete records excluding itself.'; return }
        $seenIndex = New-Object 'System.Collections.Generic.HashSet[string]' ([StringComparer]::OrdinalIgnoreCase)
        foreach ($entry in $index.records) {
            if (-not (Is-Object $entry)) { Add-Problem 'License index records must be objects.'; continue }
            $relative = Get-NoticeLicensePath $entry.path 'License index record.path'
            if ($null -eq $relative) { continue }
            if ($relative -ceq 'LICENSES/manifest.json' -or -not $seenIndex.Add($relative)) { Add-Problem 'License index contains self-reference or duplicate path.'; continue }
            $name = 'MihomoLite/' + $relative
            if (-not $NoticeRecords.ContainsKey($name)) { Add-Problem "License index entry is missing from noticeFiles: '$relative'." }
            elseif ($entry.sha256 -cne $NoticeRecords[$name].sha256 -or -not (Is-Size $entry.size) -or $entry.size -ne $NoticeRecords[$name].size) { Add-Problem "License index SHA-256/size does not match noticeFiles: '$relative'." }
        }
        foreach ($name in $NoticeRecords.Keys) {
            if ($name.StartsWith('MihomoLite/LICENSES/', [StringComparison]::Ordinal) -and $name -cne 'MihomoLite/LICENSES/manifest.json' -and -not $seenIndex.Contains($name.Substring(11))) { Add-Problem "License index is missing a noticeFiles entry: '$name'." }
        }
    } catch { Add-Problem ("Cannot validate ZIP license index: {0}" -f $_.Exception.Message) }
    finally { if ($null -ne $reader) { $reader.Dispose() } }
}
# Keep the cleanup capability local to this invocation. Never discover/delete old runs.
$script:TunScratch = $null
$script:TunNames = @('MihomoLite.exe','mihomo.exe','MihomoLite-TUN-Setup.exe','tun-release.json','tun-release.sig')
function Assert-PlainVerificationDirectory([string]$Path) {
    $cursor = [IO.DirectoryInfo]::new($Path)
    while ($null -ne $cursor) {
        $attr = [IO.File]::GetAttributes($cursor.FullName)
        if (-not ($attr -band [IO.FileAttributes]::Directory) -or ($attr -band [IO.FileAttributes]::ReparsePoint)) {
            throw "Not a plain verification directory: '$($cursor.FullName)'."
        }
        $cursor = $cursor.Parent
    }
}
function New-TunVerificationScratch {
    if ($null -ne $script:TunScratch) { throw 'A verification scratch directory was already allocated.' }
    $parent = $script:Root
    Assert-PlainVerificationDirectory $parent
    foreach ($part in @('.cache','tests','release-tun-verify')) {
        $parent = [IO.Path]::Combine($parent, $part)
        [void][IO.Directory]::CreateDirectory($parent)
        Assert-PlainVerificationDirectory $parent
    }
    $id = [guid]::NewGuid()
    $path = [IO.Path]::Combine($parent, ('run-' + $id.ToString('N')))
    # No -Force: fail on a pre-existing leaf, even if empty.
    $created = New-Item -Path $path -ItemType Directory -ErrorAction Stop
    if ($created.FullName -cne $path) { throw 'Unexpected verification scratch location.' }
    $script:TunScratch = [pscustomobject]@{ Id=$id; Path=$path; Hashes=@{}; Verified=$false }
    Assert-PlainVerificationDirectory $path
    return $path
}
function Complete-TunVerificationScratch {
    $run = $script:TunScratch
    if ($null -eq $run) { return }
    if ($script:Problems.Count -eq 0) {
        $handles = @{}
        try {
            $parent = [IO.Path]::GetFullPath((Join-Path $script:Root '.cache/tests/release-tun-verify'))
            $expected = [IO.Path]::Combine($parent, ('run-' + $run.Id.ToString('N')))
            if (-not $run.Verified -or $run.Path -cne $expected -or $run.Hashes.Count -ne $script:TunNames.Count) {
                throw 'Cannot establish ownership and completed verification of this run.'
            }
            Assert-PlainVerificationDirectory $expected
            $items = @(Get-ChildItem -LiteralPath $expected -Force -ErrorAction Stop)
            if ($items.Count -ne $script:TunNames.Count) { throw 'Unexpected verification scratch contents.' }
            foreach ($item in $items) {
                if ($item -isnot [IO.FileInfo] -or $item.Name -cnotin $script:TunNames -or
                    ($item.Attributes -band ([IO.FileAttributes]::ReparsePoint -bor [IO.FileAttributes]::ReadOnly))) {
                    throw 'Verification scratch contains an unexpected file, directory, link or read-only item.'
                }
                # Check all five before unlinking even one. Keep them locked against writes/renames.
                $stream = [IO.File]::Open($item.FullName, [IO.FileMode]::Open, [IO.FileAccess]::Read, [IO.FileShare]::None)
                $handles[$item.Name] = $stream
                if ((Get-FileHash -InputStream $stream -Algorithm SHA256).Hash.ToLowerInvariant() -cne $run.Hashes[$item.Name]) {
                    throw 'Verification scratch contents changed after extraction.'
                }
            }
            foreach ($name in $script:TunNames) {
                $target = [IO.Path]::Combine($expected, $name)
                Assert-PlainVerificationDirectory $expected
                if ([IO.File]::GetAttributes($target) -band [IO.FileAttributes]::ReparsePoint) { throw 'Verification scratch file became a link.' }
                $handles[$name].Dispose()
                [IO.File]::Delete($target)
            }
            Assert-PlainVerificationDirectory $expected
            [IO.Directory]::Delete($expected, $false) # empty only; never recursively remove anything
            $script:TunScratch = $null
            Write-Output 'TUN verification scratch reclaimed (5 files; current run only).'
            return
        } catch { Add-Problem ('Cannot reclaim this TUN verification scratch: ' + $_.Exception.Message) }
        finally { foreach ($stream in $handles.Values) { $stream.Dispose() } }
    }
    Write-Output ('TUN verification scratch retained for inspection: ' + $run.Path)
}
function Check-Zip([string]$Path, [string]$ExpectedHash, $ExpectedSize) {
    $archive = $null
    try {
        Add-Type -AssemblyName System.IO.Compression -ErrorAction Stop
        Add-Type -AssemblyName System.IO.Compression.FileSystem -ErrorAction Stop
        $archive = [IO.Compression.ZipFile]::OpenRead($Path)
        $seen = New-Object 'System.Collections.Generic.HashSet[string]' ([StringComparer]::OrdinalIgnoreCase)
        $executables = New-Object 'System.Collections.Generic.List[object]'
        $payloadSeen = New-Object 'System.Collections.Generic.HashSet[string]' ([StringComparer]::Ordinal)
        $launcherHash = $null
        $strongPayload = $VerifyPayload -or $noticePolicy
        if ($strongPayload) { $payloadRecords = Get-PayloadRecords; Check-PayloadChecksums $payloadRecords }
        $requiredFiles = @('MihomoLite/MihomoLite.exe', 'MihomoLite/runtime/mihomo.exe', 'MihomoLite/data/geoip.metadb', 'MihomoLite/data/ui/index.html', 'MihomoLite/example.yaml', 'MihomoLite/README.md')
        $publicDocs = @('MihomoLite/docs/DEVELOPMENT.md', 'MihomoLite/docs/RELEASE.md', 'MihomoLite/docs/CHANGELOG.md')
        $optionalPublicDocs = @('MihomoLite/docs/THIRD-PARTY.md')
        # Historical publications contain UPDATE.md; new public packages require the complete public docs set.
        $zipNames = @($archive.Entries | ForEach-Object { $_.FullName.Replace('\', '/') })
        if (-not $noticePolicy -and $zipNames -ccontains 'MihomoLite/UPDATE.md') { $requiredFiles += 'MihomoLite/UPDATE.md' }
        else { $requiredFiles += $publicDocs }
        # Preserve pre-policy historical ZIPs; every newly generated package
        # declares geoDataPolicy=1, even if an existing version is repackaged.
        $baseVersion = [regex]::Match([string]$version, '^\d+\.\d+\.\d+').Value
        if ($strongPayload -or $RequireGeoData -or (Has-Property $current.release 'geoDataPolicy') -or (Has-Property $manifest 'geoDataPolicy') -or
            ($baseVersion -and [version]$baseVersion -ge [version]'0.6.11')) {
            $requiredFiles += @('MihomoLite/data/geosite.dat', 'MihomoLite/data/geoip.dat')
        }
        # Local setup is optional only for historical ZIP compatibility; strong mode still hashes every entry.
        $tunFiles = @($script:TunNames | ForEach-Object { 'MihomoLite/tun-update/' + $_ })
        $hasTun = @($archive.Entries | Where-Object { $_.FullName.StartsWith('MihomoLite/tun-update/', [StringComparison]::Ordinal) }).Count -gt 0
        $fixedFiles = $requiredFiles + $publicDocs + $optionalPublicDocs + @('MihomoLite/setup.ps1', 'MihomoLite/UPDATE.md', 'MihomoLite/launcher.example.json', 'MihomoLite/LICENSE', 'MihomoLite/THIRD_PARTY_NOTICES.md', 'MihomoLite/data/geosite.dat', 'MihomoLite/data/geoip.dat', 'MihomoLite/data/Country.mmdb')
        if ($hasTun) { $fixedFiles += $tunFiles; $requiredFiles += $tunFiles }
        if ($noticePolicy) {
            $noticeRecords = Get-NoticeRecords $payloadRecords
            Check-LicenseIndex $archive $noticeRecords
            $requiredFiles += @('MihomoLite/THIRD_PARTY_NOTICES.md') + @($noticeRecords.Keys)
            $fixedFiles += @($noticeRecords.Keys)
            $noticeDirectories = @('MihomoLite/LICENSES')
            foreach ($noticeName in $noticeRecords.Keys) {
                $directory = $noticeName.Substring(0, $noticeName.LastIndexOf('/'))
                while ($directory.StartsWith('MihomoLite/LICENSES/', [StringComparison]::Ordinal)) {
                    $noticeDirectories += $directory; $directory = $directory.Substring(0, $directory.LastIndexOf('/'))
                }
            }
            $fixedFiles = @($fixedFiles | Where-Object { $_ -cnotin @('MihomoLite/setup.ps1', 'MihomoLite/UPDATE.md') })
        }
        $zipProblemsBefore = $script:Problems.Count
        foreach ($entry in $archive.Entries) {
            $entryHash = $null
            $isDirectory = $entry.FullName.EndsWith('/') -or $entry.FullName.EndsWith('\')
            $name = Get-SafeSegments $entry.FullName 'ZIP entry' -DirectoryEntry:$isDirectory
            if ($null -eq $name) { continue }
            if (-not $seen.Add($name)) { Add-Problem "ZIP contains a duplicate or case-colliding entry: '$name'." }
            if ($name -cne 'MihomoLite' -and -not $name.StartsWith('MihomoLite/', [StringComparison]::Ordinal)) {
                Add-Problem "ZIP entry is outside the MihomoLite/ naming root: '$name'."
                continue
            }
            if ($name -ceq 'MihomoLite' -and -not $isDirectory) { Add-Problem 'ZIP naming root MihomoLite must be a directory.' }
            $unixType = ($entry.ExternalAttributes -shr 16) -band 61440
            if ($unixType -eq 40960) { Add-Problem "ZIP contains a symbolic link: '$name'." }
            $parts = @($name.Split('/'))
            $leaf = $parts[$parts.Count - 1]
            foreach ($part in $parts) {
                if ($part -match '^(?i:\.cache|cache|logs|profiles|Crashpad|GPUCache|DawnWebGPUCache|DawnGraphiteCache|Code Cache|Local Storage|Session Storage|IndexedDB)$') { Add-Problem "ZIP contains a forbidden private/cache/log directory: '$name'."; break }
            }
            if ($leaf -match '^(?i:launcher\.json(?:\..*)?|profiles\.json(?:\..*)?|custom-rules\.json(?:\..*)?|source\.ya?ml(?:\..*)?|runtime\.ya?ml(?:\..*)?)$') {
                Add-Problem "ZIP contains a forbidden real configuration file: '$name'."
            }
            if ($leaf -match '^(?i:cache\.db(?:[.-].*)?|Cookies(?:[.-].*)?|History(?:[.-].*)?|Login Data(?:[.-].*)?|Web Data(?:[.-].*)?|Preferences|Secure Preferences|Local State)$') {
                Add-Problem "ZIP contains a forbidden browser/database file: '$name'."
            }
            if ($isDirectory) {
                if ($name -cnotin @('MihomoLite', 'MihomoLite/data', 'MihomoLite/runtime', 'MihomoLite/data/ui', 'MihomoLite/docs', 'MihomoLite/tun-update') -and -not ($noticePolicy -and $noticeDirectories -ccontains $name) -and -not $name.StartsWith('MihomoLite/data/ui/', [StringComparison]::Ordinal)) {
                    Add-Problem "ZIP contains a directory outside the payload whitelist: '$name'."
                }
            } else {
                $isUiAsset = $name.StartsWith('MihomoLite/data/ui/', [StringComparison]::Ordinal) -and $leaf -match '\.(?i:html|js|css|json|webmanifest|svg|png|jpg|jpeg|webp|gif|ico|woff|woff2|ttf|otf|txt|md|map|wasm|avif)$'
                if ($fixedFiles -cnotcontains $name -and -not $isUiAsset) { Add-Problem "ZIP contains a file outside the payload whitelist: '$name'." }
                if ($requiredFiles -ccontains $name -and $entry.Length -eq 0) { Add-Problem "ZIP required payload file is empty: '$name'." }
                if ($strongPayload) {
                    [void]$payloadSeen.Add($name)
                    if ($entry.FullName -cne $name) { Add-Problem "ZIP file path must use canonical forward slashes: '$name'." }
                    if (-not $payloadRecords.ContainsKey($name)) { Add-Problem "ZIP file is missing from manifest.files: '$name'." }
                    elseif ($payloadRecords[$name].size -ne $entry.Length) { Add-Problem "ZIP file size does not match manifest.files: '$name'." }
                }
                # Each selected stream is opened once. Strong mode reuses the launcher's digest below.
                if ($strongPayload -or $name -ceq 'MihomoLite/MihomoLite.exe' -or $name -ceq 'MihomoLite/tun-update/MihomoLite.exe') {
                    $stream = $null; $sha = $null
                    try {
                        $stream = $entry.Open()
                        $sha = [Security.Cryptography.SHA256]::Create()
                        $entryHash = ([BitConverter]::ToString($sha.ComputeHash($stream))).Replace('-', '').ToLowerInvariant()
                        if ($name -ceq 'MihomoLite/MihomoLite.exe') { $launcherHash = $entryHash }
                        if ($strongPayload -and $payloadRecords.ContainsKey($name) -and $entryHash -cne $payloadRecords[$name].sha256) {
                            Add-Problem "ZIP file SHA-256 does not match manifest.files: '$name'."
                        }
                    } catch { Add-Problem ("Cannot hash ZIP file '{0}': {1}" -f $name, $_.Exception.Message) }
                    finally { if ($null -ne $sha) { $sha.Dispose() }; if ($null -ne $stream) { $stream.Dispose() } }
                }
            }
            if (-not $isDirectory -and $leaf -ieq 'MihomoLite.exe') {
                if ($name -ceq 'MihomoLite/tun-update/MihomoLite.exe') { if ($entryHash -cne $ExpectedHash -or $entry.Length -ne $ExpectedSize) { Add-Problem 'TUN launcher differs from root launcher.' } }
                elseif ($name -cne 'MihomoLite/MihomoLite.exe') { Add-Problem "ZIP contains a launcher at an unexpected path: '$name'." }
                else { [void]$executables.Add($entry) }
            }
        }
        foreach ($required in $requiredFiles) {
            if (-not $seen.Contains($required) -or ($strongPayload -and -not $payloadSeen.Contains($required))) { Add-Problem "ZIP is missing required complete-package payload: '$required'." }
        }
        if ($strongPayload) {
            foreach ($name in $payloadRecords.Keys) {
                if (-not $payloadSeen.Contains($name)) { Add-Problem "manifest.files entry is missing from ZIP: '$name'." }
            }
        }
        if ($hasTun -and $script:Problems.Count -eq $zipProblemsBefore) {
            if (-not $strongPayload) { throw 'TUN release requires complete strong payload records.' }
            $verifyRoot = New-TunVerificationScratch
            $copyBuf = New-Object byte[] 65536
            foreach ($name in $script:TunNames) {
                $entry = $archive.GetEntry('MihomoLite/tun-update/' + $name)
                if ($null -eq $entry -or $entry.Length -le 0 -or $entry.Length -gt 99614720) { throw 'Invalid/missing TUN release entry.' }
                Assert-PlainVerificationDirectory $verifyRoot
                $target = [IO.Path]::Combine($verifyRoot, $name)
                $inStream = $entry.Open()
                try {
                    $outStream = [IO.File]::Open($target, [IO.FileMode]::CreateNew, [IO.FileAccess]::Write, [IO.FileShare]::None)
                    try {
                        [long]$written = 0
                        while (($read = $inStream.Read($copyBuf, 0, $copyBuf.Length)) -gt 0) {
                            $written += $read
                            if ($written -gt 99614720) { throw 'Extracted TUN payload exceeds maximum size.' }
                            $outStream.Write($copyBuf, 0, $read)
                        }
                    } finally { $outStream.Dispose() }
                } finally { $inStream.Dispose() }
                $verifiedHash = (Get-FileHash -LiteralPath $target -Algorithm SHA256).Hash.ToLowerInvariant()
                if ($verifiedHash -cne $payloadRecords['MihomoLite/tun-update/' + $name].sha256) { throw 'Extracted TUN payload hash mismatch.' }
                $script:TunScratch.Hashes[$name] = $verifiedHash
            }
            . (Join-Path $PSScriptRoot 'verify-release-tun.ps1')
            Assert-ReleaseTunBundle $verifyRoot $version $ExpectedHash $payloadRecords['MihomoLite/runtime/mihomo.exe'].sha256
            $script:TunScratch.Verified = $true
        }
        if ($executables.Count -ne 1) { Add-Problem "ZIP must contain exactly one MihomoLite/MihomoLite.exe; found $($executables.Count)." }
        else {
            $entry = $executables[0]
            if ($null -ne $ExpectedSize -and $entry.Length -ne $ExpectedSize) { Add-Problem "ZIP launcher size is $($entry.Length); root binary size is $ExpectedSize." }
            if ($null -ne $ExpectedHash -and $null -ne $launcherHash -and $launcherHash -cne $ExpectedHash) { Add-Problem 'ZIP launcher SHA-256 does not match the root binary.' }
        }
    } catch { Add-Problem ("Cannot validate ZIP '{0}': {1}" -f $Path, $_.Exception.Message) }
    finally { if ($null -ne $archive) { $archive.Dispose() } }
}

try {
    $script:Root = [IO.Path]::GetFullPath($WorkspaceRoot).TrimEnd([IO.Path]::DirectorySeparatorChar, [IO.Path]::AltDirectorySeparatorChar)
    if (-not (Test-Path -LiteralPath $script:Root -PathType Container)) { throw "Workspace directory does not exist: '$WorkspaceRoot'." }
    if (((Get-Item -LiteralPath $script:Root -Force).Attributes -band [IO.FileAttributes]::ReparsePoint) -ne 0) { throw 'WorkspaceRoot must not itself be a reparse point.' }
    $script:RootPrefix = $script:Root + [IO.Path]::DirectorySeparatorChar
} catch { Write-Error $_.Exception.Message; exit 1 }

if ($VerifyAdoptedRelease -and (-not $VerifyPayload -or $AllowUnpublished)) {
    throw '-VerifyAdoptedRelease requires -VerifyPayload and cannot be used with -AllowUnpublished.'
}
try {
    . (Join-Path $PSScriptRoot 'workspace-layout.ps1')
    $layout = Get-WorkspaceDailyLayout $script:Root
} catch { Write-Output ('Workspace layout FAILED: ' + $_.Exception.Message); exit 1 }
$rootDirectories = @('cmd', 'assets', 'tests', 'tools', 'docs', 'archive', '.cache', 'release', '.git', '.vscode', '.github', 'LICENSES')
$rootFiles = @('.gitignore', 'go.mod', 'go.sum', 'build.ps1', 'setup.ps1', 'example.yaml', 'README.md', 'UPDATE.md', 'AGENTS.md', 'WORKSPACE.md', 'CURRENT.json', 'THIRD_PARTY_NOTICES.md')
if ($layout.prefix) {
    $rootDirectories += 'app'
    Check-Whitelist (Join-Path $script:Root 'app') @('data','runtime','logs','tun-update','release','.cache','archive') @('MihomoLite.exe','launcher.json') 'app/'
    $mirrorDirectory = Get-SafeWorkspacePath 'app/release' 'App release identity directory'
    if ($mirrorDirectory -and (Test-Path -LiteralPath $mirrorDirectory -PathType Container)) {
        Check-Whitelist $mirrorDirectory @() @('current.json') 'app/release'
    }
} else {
    $rootDirectories += @('data','runtime','logs','tun-update')
    $rootFiles += @('MihomoLite.exe','launcher.json')
}
Check-Whitelist $script:Root $rootDirectories $rootFiles 'Workspace root'
$githubPath = Get-SafeWorkspacePath '.github' '.github'
if ($null -ne $githubPath -and (Test-Path -LiteralPath $githubPath -PathType Container)) {
    Check-Whitelist $githubPath @('workflows') @() '.github'
    $workflowPath = Get-SafeWorkspacePath '.github/workflows' '.github/workflows'
    if ($null -ne $workflowPath -and (Test-Path -LiteralPath $workflowPath -PathType Container)) { Check-Whitelist $workflowPath @() @('release.yml') '.github/workflows' }
}
$cachePath = Get-SafeWorkspacePath '.cache' '.cache'
if ($null -ne $cachePath -and (Test-Path -LiteralPath $cachePath -PathType Container)) {
    Check-Whitelist $cachePath @('build', 'tests', 'toolchain', 'downloads', 'package') @('README.md') '.cache'
}
$docsPath = Get-SafeWorkspacePath 'docs' 'docs'
if ($null -ne $docsPath -and (Test-Path -LiteralPath $docsPath -PathType Container)) {
    foreach ($docEntry in @(Get-ChildItem -LiteralPath $docsPath -Force -ErrorAction SilentlyContinue)) {
        if (($docEntry.Attributes -band [IO.FileAttributes]::ReparsePoint) -ne 0) {
            Add-Problem "docs/ contains a reparse point: '$($docEntry.Name)'."
        } elseif (-not $docEntry.PSIsContainer -and $docEntry.Name -match '\.(?i:ya?ml)$') {
            Add-Problem "docs/ contains a stray YAML configuration file (archive it instead): '$($docEntry.Name)'."
        }
    }
}

$binaryPath = Get-SafeWorkspacePath $layout.binary 'Daily launcher'
$rootHash = $null
$rootSize = $null
$binaryInfo = $null
if ($null -ne $binaryPath) {
    if (-not (Test-Path -LiteralPath $binaryPath -PathType Leaf)) { Add-Problem "The sole daily launcher $($layout.binary) is missing." }
    else {
        try { $binaryInfo = Get-Item -LiteralPath $binaryPath; $rootSize = $binaryInfo.Length }
        catch { Add-Problem ("Cannot inspect root binary: {0}" -f $_.Exception.Message) }
        $rootHash = Get-ActualHash $binaryPath 'root binary'
    }
}
$sourcePath = Get-SafeWorkspacePath 'cmd/mihomolite/types.go' 'AppVersion source'
$version = $null
if ($null -ne $sourcePath) {
    try {
        $source = [IO.File]::ReadAllText($sourcePath)
        $markers = [regex]::Matches($source, '(?m)^\s*const\s+AppVersion\s*=\s*"([^"\r\n]+)"')
        if ($markers.Count -ne 1) { Add-Problem "AppVersion source must contain exactly one const AppVersion marker; found $($markers.Count)." }
        else {
            $version = $markers[0].Groups[1].Value
            if ($version -notmatch '^\d+\.\d+\.\d+(?:[-+][0-9A-Za-z.-]+)?$') { Add-Problem "AppVersion is not a valid version marker: '$version'." }
        }
    } catch { Add-Problem ("Cannot read AppVersion source: {0}" -f $_.Exception.Message) }
}
$currentPath = Get-SafeWorkspacePath 'CURRENT.json' 'CURRENT.json'
$releasePath = Get-SafeWorkspacePath 'release' 'release'
$current = $null
if ($null -ne $currentPath -and (Test-Path -LiteralPath $currentPath -PathType Leaf)) { $current = Read-JsonObject $currentPath 'CURRENT.json' }
elseif (-not $AllowUnpublished) { Add-Problem 'CURRENT.json is required in strict mode; use -AllowUnpublished only before publication.' }

$sourceVersion = $version
$versionLabel = 'source AppVersion'
if ($VerifyAdoptedRelease) {
    if ($null -eq $current -or $current.version -isnot [string] -or $current.version -cnotmatch '^\d+\.\d+\.\d+(?:[-+][0-9A-Za-z.-]+)?$') {
        Add-Problem 'Verification of the adopted release requires a valid CURRENT.json.version.'
    } else {
        $version = $current.version
        $versionLabel = 'adopted version'
        if ($sourceVersion -cne $version) { Write-Output "Source AppVersion '$sourceVersion' differs; verifying the adopted '$version' release only (not a source-build comparison)." }
    }
}
if ($null -ne $binaryInfo -and $null -ne $version) {
    try {
        foreach ($field in @('ProductVersion', 'FileVersion')) {
            $value = [string]$binaryInfo.VersionInfo.$field
            if ($value.Trim() -cne $version) { Add-Problem "Root EXE $field '$value' does not match $versionLabel '$version'." }
        }
    } catch { Add-Problem ("Cannot read root EXE version resources: {0}" -f $_.Exception.Message) }
}

$localTunPath = Get-SafeWorkspacePath $layout.bundle 'Local TUN update bundle'
if ($null -ne $localTunPath -and (Test-Path -LiteralPath $localTunPath)) {
    try {
        $localCore = Get-SafeWorkspacePath $layout.core 'Local TUN core'
        if ($null -eq $localCore -or $null -eq $version -or $null -eq $rootHash) { throw 'Cannot bind local TUN bundle to the launcher/core.' }
        $localCoreHash = Get-ActualHash $localCore 'local TUN core'
        . (Join-Path $PSScriptRoot 'verify-release-tun.ps1')
        Assert-ReleaseTunBundle $localTunPath $version $rootHash $localCoreHash
    } catch { Add-Problem ('Local TUN bundle validation failed: ' + $_.Exception.Message) }
}

$expectedZipName = $null
if ($null -ne $version -and $null -ne $rootHash) { $expectedZipName = 'MihomoLite-v' + $version + '-' + $rootHash.Substring(0, 12) + '-win-x64.zip' }
$artifactPath = $null
$manifestPath = $null
$releaseHash = $null
$manifest = $null
$hasPublishedRelease = $false
if ($null -ne $current) {
    if (-not (Has-Property $current 'schemaVersion') -or ($current.schemaVersion -isnot [int] -and $current.schemaVersion -isnot [long]) -or $current.schemaVersion -ne 1) { Add-Problem 'CURRENT.json.schemaVersion must be the integer 1.' }
    if ($current.version -isnot [string] -or $current.version -cne $version) { Add-Problem 'CURRENT.json.version does not match source AppVersion.' }
    if ($null -ne $expectedZipName -and $current.buildId -cne ($version + '-' + $rootHash.Substring(0, 12))) { Add-Problem 'CURRENT.json.buildId must be <version>-<first 12 lowercase binary hash characters>.' }
    if ($current.provenance -cnotin @('adopted-existing-binary', 'source-build')) { Add-Problem 'CURRENT.json.provenance must be adopted-existing-binary or source-build.' }
    if ($current.sourceVerified -isnot [bool]) { Add-Problem 'CURRENT.json.sourceVerified must be a boolean.' }
    elseif ($current.provenance -ceq 'adopted-existing-binary' -and $current.sourceVerified) { Add-Problem 'An adopted-existing-binary must have sourceVerified=false.' }
    elseif ($current.provenance -ceq 'source-build' -and -not $current.sourceVerified) { Add-Problem 'A source-build must have sourceVerified=true.' }
    Test-IsoTime $current.recordedAt 'CURRENT.json.recordedAt'
    Check-BinaryDescriptor $current.binary $layout.binary 'CURRENT.json.binary' $rootHash $rootSize
    if (-not (Has-Property $current 'release')) { Add-Problem 'CURRENT.json.release is required (an object, or null before publication).' }
    elseif ($null -eq $current.release) {
        if (-not $AllowUnpublished) { Add-Problem 'CURRENT.json.release is null: run tools/package.ps1 before a strict publication check.' }
    }
    elseif (-not (Is-Object $current.release)) { Add-Problem 'CURRENT.json.release must be an object, or null before publication.' }
    else {
        $hasPublishedRelease = $true
        $artifactPath = Get-SafeWorkspacePath $current.release.path 'CURRENT.json.release.path'
        $manifestPath = Get-SafeWorkspacePath $current.release.manifest 'CURRENT.json.release.manifest'
        if ($null -ne $expectedZipName -and $current.release.path -cne ('release/' + $expectedZipName)) { Add-Problem "CURRENT.json.release.path must be 'release/$expectedZipName'." }
        if ($current.release.manifest -cne 'release/current.json') { Add-Problem "CURRENT.json.release.manifest must be 'release/current.json'." }
        [void](Test-HashValue $current.release.sha256 'CURRENT.json.release.sha256')
    }
    if ($null -ne $manifestPath) { $manifest = Read-JsonObject $manifestPath 'release/current.json' }
}

if ($layout.prefix) {
    $mirror = Get-SafeWorkspacePath 'app/release/current.json' 'App release identity mirror'
    if (-not $mirror -or -not (Test-Path -LiteralPath $mirror -PathType Leaf)) {
        Add-Problem 'The controlled app/ installation requires its local release identity mirror.'
    } elseif ($hasPublishedRelease -and $manifest) {
        if ((Get-ActualHash $mirror 'app release identity mirror') -cne (Get-ActualHash $manifestPath 'published release manifest')) {
            Add-Problem 'The app/ release identity mirror differs from release/current.json.'
        }
    }
}
if ($null -ne $releasePath -and (Test-Path -LiteralPath $releasePath -PathType Container)) {
    $allowedReleaseFiles = @('current.json', 'SHA256SUMS.txt', 'README.md')
    if ($hasPublishedRelease -and $null -ne $expectedZipName) { $allowedReleaseFiles += $expectedZipName }
    Check-Whitelist $releasePath @() $allowedReleaseFiles 'release'
    if (-not $hasPublishedRelease) {
        foreach ($entry in @(Get-ChildItem -LiteralPath $releasePath -Force)) {
            if ($entry.Name -ieq 'current.json') { Add-Problem 'release/current.json is present but is not referenced by CURRENT.json.' }
        }
    }
} elseif (-not $AllowUnpublished -or $hasPublishedRelease) { Add-Problem 'The release directory is required for the current publication.' }

$noticePolicy = (Has-Property $current.release 'releaseNoticePolicy') -or (Has-Property $manifest 'releaseNoticePolicy')
if ((Has-Property $current.release 'releaseNoticePolicy') -ne (Has-Property $manifest 'releaseNoticePolicy')) {
    Add-Problem 'CURRENT.json.release and release/current.json must agree on releaseNoticePolicy.'
}
if (-not $noticePolicy -and ((Has-Property $manifest 'noticeFiles') -or (Has-Property $manifest 'noticeManifest') -or (Has-Property $current.release 'noticeManifest'))) {
    Add-Problem 'Notice metadata requires releaseNoticePolicy=1 in both manifests.'
}
if ($noticePolicy) {
    foreach ($descriptor in @($current.release, $manifest)) {
        $source = $descriptor.noticeManifest
        if (-not (Is-Object $source) -or $source.path -isnot [string] -or $source.path -cnotmatch '^\.cache/downloads/release-notices-[A-Za-z0-9._-]+/notices\.json$') { Add-Problem 'noticeManifest must describe an explicit verified public notices cache path.' }
        else { [void](Get-SafeSegments $source.path 'noticeManifest.path') }
        [void](Test-HashValue $source.sha256 'noticeManifest.sha256')
        if (-not (Is-Size $source.size) -or $source.size -le 0) { Add-Problem 'noticeManifest.size must be a positive integer.' }
    }
    if ($manifest.sourceArchives -isnot [Array] -or $manifest.sourceArchives.Count -eq 0) { Add-Problem 'release/current.json.sourceArchives must be a non-empty array.' }
    $archiveSeen = New-Object 'System.Collections.Generic.HashSet[string]' ([StringComparer]::OrdinalIgnoreCase)
    $sourceBatch = [string]$manifest.noticeManifest.path
    if ($sourceBatch.LastIndexOf('/') -ge 0) { $sourceBatch = $sourceBatch.Substring(0, $sourceBatch.LastIndexOf('/') + 1) }
    foreach ($sourceArchive in @($manifest.sourceArchives)) {
        if (-not (Is-Object $sourceArchive)) { Add-Problem 'sourceArchives must contain objects.'; continue }
        $safeArchive = Get-SafeSegments $sourceArchive.path 'sourceArchives.path'
        if ($null -eq $safeArchive -or $sourceArchive.path -cne $safeArchive -or -not $safeArchive.StartsWith($sourceBatch, [StringComparison]::Ordinal) -or $safeArchive.Substring($sourceBatch.Length) -cnotmatch '^[A-Za-z0-9][A-Za-z0-9._-]*\.(?:tar\.gz|zip)$') { Add-Problem 'sourceArchives.path must be a same-batch public source archive.' }
        elseif (-not $archiveSeen.Add($safeArchive)) { Add-Problem 'sourceArchives contains duplicate or case-colliding paths.' }
        [void](Test-HashValue $sourceArchive.sha256 'sourceArchives.sha256')
        if (-not (Is-Size $sourceArchive.size) -or $sourceArchive.size -le 0) { Add-Problem 'sourceArchives.size must be a positive integer.' }
        if ($sourceArchive.repository -cnotin @('MetaCubeX/mihomo','Zephyruso/zashboard','MetaCubeX/meta-rules-dat') -or $sourceArchive.commit -isnot [string] -or $sourceArchive.commit -cnotmatch '^[0-9a-f]{40}$' -or $sourceArchive.url -cne ('https://github.com/' + $sourceArchive.repository + '/archive/' + $sourceArchive.commit + '.tar.gz')) { Add-Problem 'sourceArchives upstream identity is not approved.' }
    }
    if ($current.release.noticeManifest.path -cne $manifest.noticeManifest.path -or $current.release.noticeManifest.sha256 -cne $manifest.noticeManifest.sha256 -or $current.release.noticeManifest.size -ne $manifest.noticeManifest.size) { Add-Problem 'CURRENT.json.release and release/current.json must agree on noticeManifest.' }
}
foreach ($descriptor in @($current.release, $manifest)) {
    if (Has-Property $descriptor 'releaseNoticePolicy') {
        if (($descriptor.releaseNoticePolicy -isnot [int] -and $descriptor.releaseNoticePolicy -isnot [long]) -or $descriptor.releaseNoticePolicy -ne 1) {
            Add-Problem 'releaseNoticePolicy must be the integer 1 when present.'
        }
    }
    if (Has-Property $descriptor 'geoDataPolicy') {
        if (($descriptor.geoDataPolicy -isnot [int] -and $descriptor.geoDataPolicy -isnot [long]) -or $descriptor.geoDataPolicy -ne 1) {
            Add-Problem 'geoDataPolicy must be the integer 1 when present.'
        }
    }
}
if ((Has-Property $current.release 'geoDataPolicy') -ne (Has-Property $manifest 'geoDataPolicy')) {
    Add-Problem 'CURRENT.json.release and release/current.json must agree on geoDataPolicy.'
}
if ($VerifyPayload -and -not $hasPublishedRelease) { Add-Problem '-VerifyPayload requires an adopted published release, even with -AllowUnpublished.' }
if ($null -ne $artifactPath) {
    if (-not (Test-Path -LiteralPath $artifactPath -PathType Leaf)) { Add-Problem "Referenced release ZIP is missing: '$artifactPath'." }
    else {
        $releaseHash = Get-ActualHash $artifactPath 'release ZIP'
        if ($null -ne $current -and $null -ne $releaseHash -and $current.release.sha256 -cne $releaseHash) { Add-Problem 'CURRENT.json.release.sha256 does not match the actual ZIP.' }
        Check-Zip $artifactPath $rootHash $rootSize
    }
}
if ($null -ne $manifest) {
    if ($manifest.version -isnot [string] -or $manifest.version -cne $version) { Add-Problem 'release/current.json.version does not match source AppVersion.' }
    if ($null -ne $current -and $manifest.buildId -cne $current.buildId) { Add-Problem 'release/current.json.buildId does not match CURRENT.json.buildId.' }
    Check-BinaryDescriptor $manifest.binary 'MihomoLite/MihomoLite.exe' 'release/current.json.binary' $rootHash $rootSize
    Test-IsoTime $manifest.createdAt 'release/current.json.createdAt'
    if (-not (Is-Object $manifest.artifact)) { Add-Problem 'release/current.json.artifact must be an object.' }
    else {
        [void](Get-SafeSegments $manifest.artifact.path 'release/current.json.artifact.path')
        if ($manifest.artifact.path -isnot [string] -or $manifest.artifact.path -cne $expectedZipName) { Add-Problem "release/current.json.artifact.path must be the current ZIP filename '$expectedZipName'." }
        if (Test-HashValue $manifest.artifact.sha256 'release/current.json.artifact.sha256') {
            if ($null -ne $releaseHash -and $manifest.artifact.sha256 -cne $releaseHash) { Add-Problem 'release/current.json.artifact.sha256 does not match the actual ZIP.' }
        }
        if (-not (Is-Size $manifest.artifact.size)) { Add-Problem 'release/current.json.artifact.size must be a non-negative integer.' }
        elseif ($null -ne $artifactPath -and (Test-Path -LiteralPath $artifactPath -PathType Leaf)) {
            try { $size = (Get-Item -LiteralPath $artifactPath).Length; if ($manifest.artifact.size -ne $size) { Add-Problem "release/current.json.artifact.size is $($manifest.artifact.size); actual ZIP size is $size." } }
            catch { Add-Problem ("Cannot inspect release ZIP size: {0}" -f $_.Exception.Message) }
        }
    }
}

# A later manifest/ZIP problem must retain the same evidence as a signature failure.
Complete-TunVerificationScratch
if ($script:Problems.Count -gt 0) {
    Write-Output ("Workspace constraints FAILED ({0} problem(s)):" -f $script:Problems.Count)
    foreach ($problem in $script:Problems) { Write-Output (" - " + $problem) }
    exit 1
}
if ($VerifyAdoptedRelease) { Write-Output ('Adopted release constraints OK: {0}, binary {1}, release {2}.' -f $version, $rootHash.Substring(0, 12), $expectedZipName) }
elseif (-not $hasPublishedRelease) { Write-Output 'Workspace constraints OK (unpublished; no published release ZIP adopted).' }
else { Write-Output ("Workspace constraints OK: {0}, binary {1}, release {2}." -f $version, $rootHash.Substring(0, 12), $expectedZipName) }
exit 0
