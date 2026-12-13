#requires -Version 7.2
[CmdletBinding()]
param(
    [Parameter(Mandatory)][string]$Executable,
    [Parameter(Mandatory)][string]$EvidenceDirectory,
    [switch]$ExpectExistingInstallation
)
$ErrorActionPreference = 'Stop'
$root = [IO.Path]::GetFullPath((Split-Path -Parent $PSScriptRoot))
$envPrincipal = [Security.Principal.WindowsPrincipal]::new([Security.Principal.WindowsIdentity]::GetCurrent())
if ($envPrincipal.IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)) { throw 'Run these diagnostics unprivileged. They never launch the GUI or an administrator process.' }
function Assert-Plain([string]$Path) {
    for ($part = $Path; $part; $part = [IO.Path]::GetDirectoryName($part)) {
        if ((Test-Path -LiteralPath $part) -and ((Get-Item -LiteralPath $part -Force).Attributes -band [IO.FileAttributes]::ReparsePoint)) { throw 'Fixture path traverses a link.' }
    }
}
$exe = [IO.Path]::GetFullPath($Executable, $root)
$evidence = [IO.Path]::GetFullPath($EvidenceDirectory, $root)
$testPrefix = (Join-Path $root '.cache/tests/tun-deploy') + '\'
$buildPrefix = (Join-Path $root '.cache/build') + '\'
if (-not $evidence.StartsWith($testPrefix, [StringComparison]::OrdinalIgnoreCase) -or
    -not $exe.StartsWith($buildPrefix, [StringComparison]::OrdinalIgnoreCase) -or
    (Test-Path -LiteralPath $evidence)) { throw 'Expected a new tests directory and a controlled helper build.' }
Assert-Plain $evidence
Assert-Plain $exe
$zip = Join-Path $root 'release/MihomoLite-v0.6.58-df4bbedcd050-win-x64.zip'
Assert-Plain $zip
if ((Get-FileHash -LiteralPath $zip -Algorithm SHA256).Hash -ine '49e3c1fde80a6ae9c47dd742dce3003b3b1663ad4a101f0c9c636b56f805d465') { throw 'The exact published v0.6.58 fixture is required.' }
$null = New-Item -ItemType Directory -Path $evidence
$results = [Collections.Generic.List[object]]::new()
$timer = [Diagnostics.Stopwatch]::StartNew()
function Run-Case([string]$Name, [string[]]$Arguments, [int]$Exit, [string]$Needle = '') {
    $si = [Diagnostics.ProcessStartInfo]::new($exe)
    $si.UseShellExecute = $false
    $si.WorkingDirectory = $evidence
    $si.RedirectStandardOutput = $true
    $si.RedirectStandardError = $true
    foreach ($arg in $Arguments) { $si.ArgumentList.Add($arg) }
    $proc = [Diagnostics.Process]::Start($si)
    try {
        $stdout = $proc.StandardOutput.ReadToEndAsync()
        $stderr = $proc.StandardError.ReadToEndAsync()
        if (-not $proc.WaitForExit(15000)) {
            $proc.Kill() # only the exact owned, unprivileged diagnostic process
            throw "Unprivileged test process timed out: $Name"
        }
        $message = $stdout.GetAwaiter().GetResult() + $stderr.GetAwaiter().GetResult()
        $passed = $proc.ExitCode -eq $Exit -and (!$Needle -or $message.Contains($Needle))
        $results.Add([pscustomobject]@{name=$Name; status=$(if($passed){'passed'}else{'failed'}); expectedExit=$Exit; actualExit=$proc.ExitCode; output=$message.Trim()})
    } finally { $proc.Dispose() }
}
try {
    $fixtures = Join-Path $evidence '中文 空格'
    $null = New-Item -ItemType Directory -Path $fixtures
    $unchanged = Join-Path $fixtures '重命名的完整包.zip'
    [IO.File]::Copy($zip, $unchanged, $false)
    Run-Case 'exact-published-archive' @('--verify-zip', $zip) 0 'components=5; read-only'
    Run-Case 'verified-copy-at-unicode-path-with-spaces' @('--verify-zip', $unchanged) 0 'components=5; read-only'
    Run-Case 'unsupported-flag' @('--skip-verification', $zip) 2
    Run-Case 'refuse-deployment-without-an-elevated-token' @('--deploy-verified', $zip) 5 'administrator token required'
    Run-Case 'missing-archive' @('--verify-zip', (Join-Path $fixtures 'missing.zip')) 2
    Run-Case 'not-a-file' @('--verify-zip', $fixtures) 2
    Run-Case 'refuse-alternate-data-stream' @('--verify-zip', ($unchanged + ':other')) 2
    if ($ExpectExistingInstallation) {
        Run-Case 'existing-protected-destinations-refuse-before-uac' @('--check-new-install', $zip) 6 'existing-tun-destination'
    }
    $empty = Join-Path $fixtures 'zero-length.zip'
    [IO.File]::WriteAllBytes($empty, [byte[]]@())
    Run-Case 'wrong-archive-size' @('--verify-zip', $empty) 3
    $tampered = Join-Path $fixtures 'modified-byte.zip'
    [IO.File]::Copy($zip, $tampered, $false)
    $edit = [IO.File]::Open($tampered, 'Open', 'ReadWrite', 'None')
    try { $edit.Position = 1024; $old = $edit.ReadByte(); $edit.Position = 1024; $edit.WriteByte([byte]($old -bxor 1)) } finally { $edit.Dispose() }
    if ((Get-Item -LiteralPath $zip).Length -ne (Get-Item -LiteralPath $tampered).Length) { throw 'Tamper fixture changed the size.' }
    Run-Case 'same-size-archive-with-modified-byte' @('--verify-zip', $tampered) 3
    $hold = [IO.File]::Open($unchanged, 'Open', 'ReadWrite', 'ReadWrite')
    try { Run-Case 'refuse-archive-open-by-a-writer' @('--verify-zip', $unchanged) 2 } finally { $hold.Dispose() }
    $alias = Join-Path $evidence 'hardlink.zip'
    $null = New-Item -ItemType HardLink -Path $alias -Target $tampered
    Run-Case 'refuse-hardlink-before-reading-archive' @('--verify-zip', $alias) 2
    $link = Join-Path $evidence 'junction-fixture'
    $null = New-Item -ItemType Junction -Path $link -Target $fixtures
    Run-Case 'refuse-junction-to-exact-archive' @('--verify-zip', (Join-Path $link '重命名的完整包.zip')) 2
} finally {
    $receipt = [ordered]@{
        executableSha256 = (Get-FileHash -LiteralPath $exe -Algorithm SHA256).Hash.ToLowerInvariant()
        elapsedSeconds = [math]::Round($timer.Elapsed.TotalSeconds,3)
        tests = @($results.ToArray())
        elevatedOrInteractiveInstallation = 'not run'
        writesOutsideFixtures = $false
    }
    $receipPath = Join-Path $evidence 'test-results.json'
    $receipt | ConvertTo-Json -Depth 6 | Set-Content -LiteralPath $receipPath -Encoding utf8
}
$results | Format-Table name, status, expectedExit, actualExit
if (@($results | Where-Object status -ne 'passed').Count) { throw "Deployment diagnostic did not pass; see $receipPath" }
Write-Output $receipPath
