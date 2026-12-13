param([Parameter(Mandatory=$true)][string]$BundleRoot)
$ErrorActionPreference = 'Stop'
$workspace = Split-Path -Parent $PSScriptRoot
$bundle = [IO.Path]::GetFullPath((Join-Path $workspace $BundleRoot))
# Import only the two existing utility function definitions, not the build pipeline.
$tokens = $null; $parseErrors = $null
$ast = [Management.Automation.Language.Parser]::ParseFile((Join-Path $workspace 'tools/build-release.ps1'), [ref]$tokens, [ref]$parseErrors)
if ($parseErrors.Count) { throw 'Build pipeline parse failed.' }
foreach ($name in @('Get-PipelinePath','Write-PipelineReport')) {
    $definition = $ast.Find({param($node) $node -is [Management.Automation.Language.FunctionDefinitionAst] -and $node.Name -ceq $name}, $true)
    Invoke-Expression $definition.Extent.Text
}
. (Join-Path $workspace 'tools/publish-tun-bundle.ps1')
$run = '.cache/tests/release/local-tun-publish-' + [datetime]::UtcNow.ToString('yyyyMMddTHHmmssfffZ') + '-' + [guid]::NewGuid().ToString('N').Substring(0,8)
$script:PipelineRoot = [IO.Path]::GetFullPath((Join-Path $workspace $run))
New-Item -ItemType Directory -Path $script:PipelineRoot -ErrorAction Stop | Out-Null
foreach ($relative in @('tools','runtime','.cache/package/input')) { New-Item -ItemType Directory -Path (Get-PipelinePath $relative) -ErrorAction Stop | Out-Null }
Copy-Item -LiteralPath (Join-Path $workspace 'tools/verify-release-tun.ps1') -Destination (Get-PipelinePath 'tools/verify-release-tun.ps1')
Copy-Item -LiteralPath (Join-Path $bundle 'MihomoLite.exe') -Destination (Get-PipelinePath 'MihomoLite.exe')
Copy-Item -LiteralPath (Join-Path $bundle 'mihomo.exe') -Destination (Get-PipelinePath 'runtime/mihomo.exe')
foreach ($name in @('MihomoLite.exe','mihomo.exe','MihomoLite-TUN-Setup.exe','tun-release.json','tun-release.sig')) { Copy-Item -LiteralPath (Join-Path $bundle $name) -Destination (Get-PipelinePath ('.cache/package/input/' + $name)) }
$release = Get-Content -LiteralPath (Join-Path $bundle 'tun-release.json') -Raw | ConvertFrom-Json
$launcherHash = (Get-FileHash -LiteralPath (Get-PipelinePath 'MihomoLite.exe') -Algorithm SHA256).Hash.ToLowerInvariant()
$current = [ordered]@{version=$release.version;binary=@{sha256=$launcherHash}}
Write-PipelineReport (Get-PipelinePath 'CURRENT.json') $current
$first = Publish-PipelineTunBundle '.cache/package/input'
if (-not $first.signatureVerified -or $first.archive -or $first.installed) { throw 'First publication failed.' }
Write-Output 'PASS: verified bundle published beside isolated launcher without installation.'
$second = Publish-PipelineTunBundle '.cache/package/input'
if (-not $second.archive -or -not (Test-Path -LiteralPath (Get-PipelinePath ($second.archive + '/archive.json')))) { throw 'Prior bundle was not archived.' }
foreach ($name in @('MihomoLite.exe','mihomo.exe','MihomoLite-TUN-Setup.exe','tun-release.json','tun-release.sig')) {
    $beforeHash = (Get-FileHash -LiteralPath (Join-Path $bundle $name) -Algorithm SHA256).Hash
    $archiveHash = (Get-FileHash -LiteralPath (Get-PipelinePath ($second.archive + '/tun-update/' + $name)) -Algorithm SHA256).Hash
    if ($beforeHash -cne $archiveHash) { throw 'Archive does not preserve previous bytes.' }
}
Write-Output 'PASS: repeat publication archives and verifies all five prior files.'
$current.version = '0.6.999'
Write-PipelineReport (Get-PipelinePath 'CURRENT.json') $current
$rejected = $false
try { $null = Publish-PipelineTunBundle '.cache/package/input' } catch { if ($_.Exception.Message -like '*version mismatch*') { $rejected = $true } else { throw } }
if (-not $rejected) { throw 'Wrong release version accepted.' }
$current.version = $release.version
Write-PipelineReport (Get-PipelinePath 'CURRENT.json') $current
Write-Output 'PASS: mismatched version rejected before modifying the live bundle.'
[IO.File]::WriteAllText((Get-PipelinePath 'tun-update/unknown.txt'), 'isolated rejection fixture')
$rejected = $false
try { $null = Publish-PipelineTunBundle '.cache/package/input' } catch { if ($_.Exception.Message -like '*exactly five fixed files*') { $rejected = $true } else { throw } }
if (-not $rejected) { throw 'Unknown previous bundle files accepted.' }
Write-Output 'PASS: unknown prior files rejected without moving the directory.'
Write-Output ('Isolated evidence: ' + $run)
