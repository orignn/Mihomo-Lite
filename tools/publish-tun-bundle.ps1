# Explicit local publication only. Never installs or executes TUN components.
function Publish-PipelineTunBundle {
    param([string]$BundleRoot)
    if (-not $BundleRoot.Replace('\','/').StartsWith('.cache/package/', [StringComparison]::Ordinal)) { throw 'Local TUN inputs must be explicit .cache/package files.' }
    . (Get-PipelinePath 'tools/verify-release-tun.ps1')
    $current = Get-Content -LiteralPath (Get-PipelinePath 'CURRENT.json') -Raw | ConvertFrom-Json
    $layout = Get-WorkspaceDailyLayout $script:PipelineRoot
    Assert-WorkspaceCurrentLayout $script:PipelineRoot $layout
    $launcherHash = (Get-FileHash -LiteralPath (Get-PipelinePath $layout.binary) -Algorithm SHA256).Hash.ToLowerInvariant()
    if ($current.binary.sha256 -cne $launcherHash) { throw 'Local TUN publication requires the adopted launcher identity.' }
    $coreHash = (Get-FileHash -LiteralPath (Get-PipelinePath $layout.core) -Algorithm SHA256).Hash.ToLowerInvariant()
    $source = Get-PipelinePath $BundleRoot
    Assert-ReleaseTunBundle $source $current.version $launcherHash $coreHash
    $target = Get-PipelinePath $layout.bundle
    $oldRecords = @()
    if (Test-Path -LiteralPath $target) {
        # Preserve only a fully verified prior bundle; unknown files need review.
        $oldManifest = Get-Content -LiteralPath (Get-PipelinePath ($layout.bundle + '/tun-release.json')) -Raw | ConvertFrom-Json
        $oldLauncherHash = (Get-FileHash -LiteralPath (Get-PipelinePath ($layout.bundle + '/MihomoLite.exe')) -Algorithm SHA256).Hash.ToLowerInvariant()
        $oldCoreHash = (Get-FileHash -LiteralPath (Get-PipelinePath ($layout.bundle + '/mihomo.exe')) -Algorithm SHA256).Hash.ToLowerInvariant()
        Assert-ReleaseTunBundle $target $oldManifest.version $oldLauncherHash $oldCoreHash
        $oldRecords = @(Get-ChildItem -LiteralPath $target -File | ForEach-Object { [ordered]@{name=$_.Name;size=$_.Length;sha256=(Get-FileHash -LiteralPath $_.FullName -Algorithm SHA256).Hash.ToLowerInvariant()} })
    }
    $stamp = [datetime]::UtcNow.ToString('yyyyMMddTHHmmssfffZ') + '-' + [guid]::NewGuid().ToString('N').Substring(0,8)
    $stageRelative = '.cache/package/local-tun-' + $stamp
    $stage = Get-PipelinePath $stageRelative
    if (Test-Path -LiteralPath $stage) { throw 'Local TUN staging already exists.' }
    New-Item -ItemType Directory -Path $stage -ErrorAction Stop | Out-Null
    foreach ($name in @('MihomoLite.exe','mihomo.exe','MihomoLite-TUN-Setup.exe','tun-release.json','tun-release.sig')) {
        [IO.File]::Copy((Get-PipelinePath ($BundleRoot + '/' + $name)), (Get-PipelinePath ($stageRelative + '/' + $name)), $false)
    }
    Assert-ReleaseTunBundle $stage $current.version $launcherHash $coreHash
    $archiveRelative = $null
    if ($oldRecords.Count) {
        $archiveRelative = 'archive/tun-updates/' + $stamp
        $archive = Get-PipelinePath $archiveRelative
        if (Test-Path -LiteralPath $archive) { throw 'Local TUN archive already exists.' }
        New-Item -ItemType Directory -Path $archive -ErrorAction Stop | Out-Null
        Write-PipelineReport (Get-PipelinePath ($archiveRelative + '/archive.json')) ([ordered]@{source=$layout.bundle;destination=($archiveRelative + '/tun-update');files=$oldRecords;createdAt=[datetime]::UtcNow.ToString('o')})
        Move-Item -LiteralPath (Get-PipelinePath $layout.bundle) -Destination (Get-PipelinePath ($archiveRelative + '/tun-update')) -ErrorAction Stop
        foreach ($record in $oldRecords) {
            $archived = Get-PipelinePath ($archiveRelative + '/tun-update/' + $record.name)
            if ((Get-Item -LiteralPath $archived).Length -ne $record.size -or (Get-FileHash -LiteralPath $archived -Algorithm SHA256).Hash.ToLowerInvariant() -cne $record.sha256) { throw 'Archived TUN payload mismatch.' }
        }
    }
    try {
        $moveSrc = Get-PipelinePath $stageRelative
        $moveDst = Get-PipelinePath $layout.bundle
        for ($attempt = 1; $attempt -le 10; $attempt++) {
            try {
                Move-Item -LiteralPath $moveSrc -Destination $moveDst -ErrorAction Stop
                break
            } catch [IO.IOException] {
                if ($attempt -eq 10 -or (Test-Path -LiteralPath $moveDst) -or -not (Test-Path -LiteralPath $moveSrc)) { throw }
                Start-Sleep -Milliseconds 500
            }
        }
        Assert-ReleaseTunBundle (Get-PipelinePath $layout.bundle) $current.version $launcherHash $coreHash
    } catch {
        if ($archiveRelative) {
            $bundlePath = Get-PipelinePath $layout.bundle
            if (Test-Path -LiteralPath $bundlePath) {
                $failedPath = Get-PipelinePath ('.cache/package/local-tun-failed-' + $stamp)
                Move-Item -LiteralPath $bundlePath -Destination $failedPath -ErrorAction Stop
            }
            if (-not (Test-Path -LiteralPath $bundlePath)) {
                Move-Item -LiteralPath (Get-PipelinePath ($archiveRelative + '/tun-update')) -Destination $bundlePath -ErrorAction Stop
            }
        }
        throw
    }
    [ordered]@{path=$layout.bundle;signatureVerified=$true;launcherSha256=$launcherHash;archive=$archiveRelative;installed=$false}
}
