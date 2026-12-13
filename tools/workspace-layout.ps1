# Two non-overlapping layouts: migrated daily workspace (app/) or legacy / dedicated
# CI staging (flat). Archive and portable ZIP paths are deliberately not inferred here.
function Get-WorkspaceLayoutAttributes([string]$Path) {
    try { $value = [IO.File]::GetAttributes($Path) }
    catch [IO.FileNotFoundException] { return $null }
    catch [IO.DirectoryNotFoundException] { return $null }
    if ([int]$value -band (0x400 -bor 0x40 -bor 0x1000 -bor 0x40000 -bor 0x400000)) {
        throw 'A workspace layout path is a reparse point or special file.'
    }
    return $value
}

function Assert-WorkspaceLayoutAncestors([string]$Root) {
    $chain = [Collections.Generic.Stack[string]]::new()
    for ($p = [IO.DirectoryInfo]::new($Root); $null -ne $p; $p = $p.Parent) { $chain.Push($p.FullName) }
    while ($chain.Count) {
        $value = Get-WorkspaceLayoutAttributes ($chain.Pop())
        if ($null -eq $value -or -not ($value -band [IO.FileAttributes]::Directory)) { throw 'Workspace layout requires an existing plain directory chain.' }
    }
}

function Get-WorkspaceDailyLayout([string]$Root) {
    Assert-WorkspaceLayoutAncestors $Root
    $archive = Get-WorkspaceLayoutAttributes (Join-Path $Root 'archive')
    if ($null -ne $archive) {
        if (-not ($archive -band [IO.FileAttributes]::Directory)) { throw 'The workspace archive path is not a directory.' }
        $migration = Get-WorkspaceLayoutAttributes (Join-Path $Root 'archive/layout-migrations')
        if ($null -ne $migration) {
            if (-not ($migration -band [IO.FileAttributes]::Directory)) { throw 'Invalid layout migration evidence path.' }
            if ($null -ne (Get-WorkspaceLayoutAttributes (Join-Path $Root 'archive/layout-migrations/pending.json'))) { throw 'Daily directory migration is pending; review its evidence before running maintenance.' }
        }
    }
    $prefix = ''
    $app = Get-WorkspaceLayoutAttributes (Join-Path $Root 'app')
    if ($null -ne $app) {
        if (-not ($app -band [IO.FileAttributes]::Directory)) { throw 'The reserved app path must be a directory.' }
        foreach ($name in @('MihomoLite.exe','data','runtime','logs','launcher.json','tun-update')) {
            if ($null -ne (Get-WorkspaceLayoutAttributes (Join-Path $Root $name))) { throw "Mixed daily layouts: old root path $name exists beside app/." }
        }
        $prefix = 'app/'
    }
    return [pscustomobject]@{
        prefix = $prefix
        binary = $prefix + 'MihomoLite.exe'
        core = $prefix + 'runtime/mihomo.exe'
        bundle = $prefix + 'tun-update'
        runtime = @($prefix + 'data'; $prefix + 'runtime'; $prefix + 'logs'; $prefix + 'launcher.json')
    }
}

function Assert-WorkspaceCurrentLayout([string]$Root, $Layout) {
    $path = Join-Path $Root 'CURRENT.json'
    if ($null -eq (Get-WorkspaceLayoutAttributes $path)) { return }
    $current = [IO.File]::ReadAllText($path) | ConvertFrom-Json
    if ($current.binary.path -cne $Layout.binary) { throw "Current binary path does not match the daily layout: expected $($Layout.binary)." }
}
