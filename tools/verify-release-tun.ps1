# Shared, explicit release-bundle verification; never installs or starts TUN.
function Assert-ReleaseTunBundle {
    param([string]$Root, [string]$Version, [string]$LauncherHash, [string]$CoreHash)
    $names = @('MihomoLite.exe','mihomo.exe','MihomoLite-TUN-Setup.exe','tun-release.json','tun-release.sig')
    $rootPath = [IO.Path]::GetFullPath($Root)
    $cursor = $rootPath
    while ($cursor) {
        if ((Get-Item -LiteralPath $cursor -Force).Attributes -band [IO.FileAttributes]::ReparsePoint) { throw 'TUN bundle traverses a reparse point.' }
        $cursor = [IO.Path]::GetDirectoryName($cursor)
    }
    $items = @(Get-ChildItem -LiteralPath $rootPath -Force)
    if ($items.Count -ne 5) { throw 'TUN bundle requires exactly five fixed files.' }
    foreach ($item in $items) {
        if ($item.PSIsContainer -or $item.Name -cnotin $names -or ($item.Attributes -band [IO.FileAttributes]::ReparsePoint) -or $item.Length -le 0 -or $item.Length -gt 99614720) { throw 'Invalid TUN release payload.' }
    }
    $setup = Join-Path $rootPath 'MihomoLite-TUN-Setup.exe'
    # Verify the old official archive with its original trust anchor. New
    # releases take the independently reviewed retention-enabled installer.
    if ($Version -cnotmatch '^([0-9]+\.[0-9]+\.[0-9]+)(?:-[A-Za-z0-9._-]+)?$') { throw 'Invalid TUN release version format.' }
    $baseVersion = [version]$Matches[1]
    $trustedSetup = if ($baseVersion -ge [version]'0.6.72') {
        'ea7151a7bae7fbf6baa5d10d1e9822ddc91a07cb9c86a7f9c8216c09741ebccc'
    } elseif ($baseVersion -ge [version]'0.6.68') {
        '6a19b377cfa08540672da4a055a3e0c54a4ea46aa974186aa9dbe972920286b0'
    } elseif ($baseVersion -ge [version]'0.6.58') {
        'a13129f3590820efb65e93d7a1195b6ae81f58e73b1fe7a2418b6ba4ff847f6b'
    } else {
        '430b5432e8c3c02d9a6d5b5073af877706e374ed730f2fc748939c8c98f16a21'
    }
    if ((Get-FileHash -LiteralPath $setup -Algorithm SHA256).Hash.ToLowerInvariant() -cne $trustedSetup) { throw 'TUN verifier is not the independently trusted installer for this release.' }
    if ((Get-Item -LiteralPath (Join-Path $rootPath 'tun-release.sig')).Length -ne 64 -or (Get-Item -LiteralPath (Join-Path $rootPath 'tun-release.json')).Length -gt 16384) { throw 'Invalid TUN signature/manifest size.' }
    $manifest = Get-Content -LiteralPath (Join-Path $rootPath 'tun-release.json') -Raw | ConvertFrom-Json
    if ($manifest.version -cne $Version) { throw 'TUN release version mismatch.' }
    foreach ($pair in @(@{name='MihomoLite.exe';sha=$LauncherHash},@{name='mihomo.exe';sha=$CoreHash})) {
        if ((Get-FileHash -LiteralPath (Join-Path $rootPath $pair.name) -Algorithm SHA256).Hash.ToLowerInvariant() -cne $pair.sha) { throw 'TUN bundle differs from release launcher/core.' }
    }
    & $setup -verify-bundle $rootPath | Out-Host
    if ($LASTEXITCODE -ne 0) { throw 'TUN release signature verification failed.' }
}
