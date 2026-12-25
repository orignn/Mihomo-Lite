#requires -Version 5.1
[CmdletBinding()]
param([Parameter(Mandatory=$true)][string]$ReleasePublicKeyBase64)
$ErrorActionPreference='Stop'
if ($ReleasePublicKeyBase64 -notmatch '^[A-Za-z0-9+/]{43}=$' -or [Convert]::FromBase64String($ReleasePublicKeyBase64).Length -ne 32) { throw 'Require independently confirmed 32-byte Ed25519 public key in canonical Base64.' }
$workspaceRoot = Split-Path -Parent $PSScriptRoot
$outputRoot = Join-Path $workspaceRoot ('.cache/build/tun-setup-' + [datetime]::UtcNow.ToString('yyyyMMddTHHmmssfffZ'))
New-Item -ItemType Directory -Path $outputRoot | Out-Null
$envNames = @('GOMODCACHE','GOCACHE','GOPROXY','GOSUMDB','GOTOOLCHAIN','CGO_ENABLED','GOOS','GOARCH','GOAMD64','GOFLAGS','GOENV','GOWORK')
$savedEnv = @{}
foreach ($name in $envNames) { $savedEnv[$name] = [Environment]::GetEnvironmentVariable($name, 'Process') }
$env:GOMODCACHE=Join-Path $workspaceRoot '.cache/toolchain/gomod'
$env:GOCACHE=Join-Path $workspaceRoot '.cache/toolchain/gobuild'
$env:GOPROXY='off';$env:GOSUMDB='off';$env:GOTOOLCHAIN='local';$env:CGO_ENABLED='0';$env:GOOS='windows';$env:GOARCH='amd64';$env:GOAMD64='v1'
Remove-Item Env:GOFLAGS, Env:GOENV, Env:GOWORK -ErrorAction SilentlyContinue
Push-Location $workspaceRoot
try {
    & go test ./tools/tun-setup
    if($LASTEXITCODE){throw 'Installer isolated tests failed.'}
    $binary=Join-Path $outputRoot 'MihomoLite-TUN-Setup.exe'
    & go build -trimpath -ldflags "-s -w -X main.releasePublicKeyBase64=$ReleasePublicKeyBase64" -o $binary ./tools/tun-setup
    if($LASTEXITCODE){throw 'Installer build failed.'}
    $manifestJson = ([ordered]@{schema=1;publicKey=$ReleasePublicKeyBase64;binary='MihomoLite-TUN-Setup.exe';sha256=(Get-FileHash -LiteralPath $binary -Algorithm SHA256).Hash.ToLowerInvariant();installed=$false;createdAt=[datetime]::UtcNow.ToString('o')} | ConvertTo-Json) + "`r`n"
    [IO.File]::WriteAllText((Join-Path $outputRoot 'build.json'), $manifestJson, (New-Object Text.UTF8Encoding($false)))
    Write-Output $outputRoot
} finally {
    Pop-Location
    foreach ($name in $envNames) { [Environment]::SetEnvironmentVariable($name, $savedEnv[$name], 'Process') }
}
