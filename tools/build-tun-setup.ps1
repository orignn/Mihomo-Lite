#requires -Version 5.1
[CmdletBinding()]
param([Parameter(Mandatory=$true)][string]$ReleasePublicKeyBase64)
$ErrorActionPreference='Stop'
if ($ReleasePublicKeyBase64 -notmatch '^[A-Za-z0-9+/]{43}=$' -or [Convert]::FromBase64String($ReleasePublicKeyBase64).Length -ne 32) { throw 'Require independently confirmed 32-byte Ed25519 public key in canonical Base64.' }
$workspaceRoot = Split-Path -Parent $PSScriptRoot
$outputRoot = Join-Path $workspaceRoot ('.cache/build/tun-setup-' + [datetime]::UtcNow.ToString('yyyyMMddTHHmmssfffZ'))
New-Item -ItemType Directory -Path $outputRoot | Out-Null
$env:GOMODCACHE=Join-Path $workspaceRoot '.cache/toolchain/gomod'
$env:GOCACHE=Join-Path $workspaceRoot '.cache/toolchain/gobuild'
$env:GOPROXY='off';$env:GOSUMDB='off';$env:GOTOOLCHAIN='local';$env:CGO_ENABLED='0';$env:GOOS='windows';$env:GOARCH='amd64'
Push-Location $workspaceRoot
try {
    & go test ./tools/tun-setup
    if($LASTEXITCODE){throw 'Installer isolated tests failed.'}
    $binary=Join-Path $outputRoot 'MihomoLite-TUN-Setup.exe'
    & go build -trimpath -ldflags "-s -w -X main.releasePublicKeyBase64=$ReleasePublicKeyBase64" -o $binary ./tools/tun-setup
    if($LASTEXITCODE){throw 'Installer build failed.'}
    [ordered]@{schema=1;publicKey=$ReleasePublicKeyBase64;binary='MihomoLite-TUN-Setup.exe';sha256=(Get-FileHash -LiteralPath $binary -Algorithm SHA256).Hash.ToLowerInvariant();installed=$false;createdAt=[datetime]::UtcNow.ToString('o')} | ConvertTo-Json | Set-Content -LiteralPath (Join-Path $outputRoot 'build.json') -Encoding UTF8
    Write-Output $outputRoot
} finally {Pop-Location}
