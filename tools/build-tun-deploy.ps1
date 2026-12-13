#requires -Version 7.2
[CmdletBinding()]
param()
$ErrorActionPreference = 'Stop'
$PSNativeCommandUseErrorActionPreference = $false
$root = [IO.Path]::GetFullPath((Split-Path -Parent $PSScriptRoot))
$runID = [datetime]::UtcNow.ToString('yyyyMMddTHHmmssfffZ') + '-' + [guid]::NewGuid().ToString('N').Substring(0,8)
$run = '.cache/build/tun-deploy-' + $runID
$out = Join-Path $root $run
function Assert-Plain([string]$Path) {
    for ($p = $Path; $p; $p = [IO.Path]::GetDirectoryName($p)) {
        if ((Test-Path -LiteralPath $p) -and ((Get-Item -LiteralPath $p -Force).Attributes -band [IO.FileAttributes]::ReparsePoint)) { throw 'Helper build path traverses a link.' }
    }
}
Assert-Plain $out
if (Test-Path -LiteralPath $out) { throw 'Helper build path must be new.' }
$null = New-Item -ItemType Directory -Path $out
$go = Get-Command go -CommandType Application | Select-Object -First 1 -ExpandProperty Source
$gofmt = Join-Path (Split-Path -Parent $go) 'gofmt.exe'
$sourceDir = Join-Path $root 'cmd/tun-deploy'
$fileNames = @(Get-ChildItem -LiteralPath $sourceDir -File -Force | Sort-Object Name | ForEach-Object Name)
if (!$fileNames.Count -or ($fileNames | Where-Object { $_ -cnotmatch '^[a-z][a-z0-9]*_windows_amd64\.go$' })) { throw 'Unexpected helper source file set.' }
$sourcePaths = @($fileNames | ForEach-Object { 'cmd/tun-deploy/' + $_ })
function Measure-Inputs {
    foreach ($relative in $sourcePaths + @('go.mod','go.sum','tools/build-tun-deploy.ps1')) {
        $p = Join-Path $root $relative
        Assert-Plain $p
        [ordered]@{path=$relative;sha256=(Get-FileHash -LiteralPath $p -Algorithm SHA256).Hash.ToLowerInvariant();size=(Get-Item -LiteralPath $p).Length}
    }
}
$inputs = @(Measure-Inputs)
$cfg = [ordered]@{GOOS='windows'; GOARCH='amd64'; GOAMD64='v1'; CGO_ENABLED='0'; GOTOOLCHAIN='local'; GOENV='off'; GOFLAGS=''; GOWORK='off'; GOPROXY='off'; GOSUMDB='off'; GOCACHE=(Join-Path $root '.cache/toolchain/gobuild'); GOMODCACHE=(Join-Path $root '.cache/toolchain/gomod'); GOPATH=(Join-Path $root '.cache/toolchain/gopath'); TEMP=$out; TMP=$out; GOTMPDIR=$out}
foreach ($p in @($cfg.GOCACHE,$cfg.GOMODCACHE,$cfg.GOPATH)) { Assert-Plain $p }
$saved = @{}
$bin = Join-Path $out 'MihomoLite-TUN-Deploy.exe'
$clock = [Diagnostics.Stopwatch]::StartNew()
Push-Location -LiteralPath $root
try {
    foreach ($key in $cfg.Keys) { $saved[$key] = [Environment]::GetEnvironmentVariable($key); [Environment]::SetEnvironmentVariable($key,$cfg[$key]) }
    $version = & $go version
    if ($LASTEXITCODE -ne 0) { throw 'Cannot identify local Go toolchain.' }
    $format = @(& $gofmt -l @sourcePaths)
    if ($LASTEXITCODE -ne 0 -or $format.Count) { throw 'Helper source is not formatted.' }
    $vet = @(& $go vet -mod=readonly ./cmd/tun-deploy 2>&1)
    $code = $LASTEXITCODE
    $vet | Set-Content -LiteralPath (Join-Path $out 'go-vet.log') -Encoding utf8
    if ($code -ne 0) { $vet | Out-Host; throw 'Deployment helper vet failed.' }
    $flags = '-s -w -H=windowsgui'
    $build = @(& $go build -mod=readonly -trimpath -buildvcs=false -ldflags $flags -o $bin ./cmd/tun-deploy 2>&1)
    $code = $LASTEXITCODE
    $build | Set-Content -LiteralPath (Join-Path $out 'go-build.log') -Encoding utf8
    if ($code -ne 0) { $build | Out-Host; throw 'Deployment helper build failed.' }
    $after = @(Measure-Inputs)
    if ((ConvertTo-Json -InputObject $inputs -Compress) -cne (ConvertTo-Json -InputObject $after -Compress) -or
        ($fileNames -join '/') -cne ((Get-ChildItem -LiteralPath $sourceDir -File -Force | Sort-Object Name | ForEach-Object Name) -join '/')) { throw 'Helper source changed during build.' }
    $report = [ordered]@{schemaVersion=1;status='built';target='windows/amd64';package='mihomolite/cmd/tun-deploy';toolchain=$version;ldflags=$flags;offline=$true;inputs=$inputs;binary=($run+'/MihomoLite-TUN-Deploy.exe');sha256=(Get-FileHash -LiteralPath $bin -Algorithm SHA256).Hash.ToLowerInvariant();size=(Get-Item -LiteralPath $bin).Length;elapsedSeconds=[math]::Round($clock.Elapsed.TotalSeconds,3)}
    $report | ConvertTo-Json -Depth 6 | Set-Content -LiteralPath (Join-Path $out 'build.json') -Encoding utf8
    [pscustomobject]@{binary=$report.binary;sha256=$report.sha256;manifest=($run+'/build.json');elapsedSeconds=$report.elapsedSeconds}
} finally {
    foreach ($key in $saved.Keys) { [Environment]::SetEnvironmentVariable($key,$saved[$key]) }
    Pop-Location
}
