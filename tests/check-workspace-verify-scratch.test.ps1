#requires -Version 5.1
# Exercise the actual scratch helpers against tiny inert files. No launcher or core is run.
[CmdletBinding()] param()
$ErrorActionPreference = 'Stop'
$workspace = Split-Path -Parent $PSScriptRoot
$checker = Join-Path $workspace 'tools/check-workspace.ps1'
$tokens=$null; $errors=$null
$ast=[Management.Automation.Language.Parser]::ParseFile($checker,[ref]$tokens,[ref]$errors)
if ($errors.Count) { throw $errors[0] }
$helpers=@('Assert-PlainVerificationDirectory','New-TunVerificationScratch','Complete-TunVerificationScratch','Add-Problem')
$definitions=@($ast.FindAll({param($node) $node -is [Management.Automation.Language.FunctionDefinitionAst] -and $node.Name -in $helpers},$true))
if ($definitions.Count -ne $helpers.Count) { throw 'Missing checker helpers.' }
foreach ($definition in $definitions) { . ([scriptblock]::Create($definition.Extent.Text)) }
$parent=$workspace
foreach ($name in @('.cache','tests','workspace-storage')) {
    Assert-PlainVerificationDirectory $parent
    $parent=[IO.Path]::Combine($parent,$name); [void][IO.Directory]::CreateDirectory($parent)
}
Assert-PlainVerificationDirectory $parent
$runName='verify-'+[guid]::NewGuid().ToString('N')
$script:Root=(New-Item -ItemType Directory -Path ([IO.Path]::Combine($parent,$runName))).FullName
Assert-PlainVerificationDirectory $script:Root
$script:TunNames=@('MihomoLite.exe','mihomo.exe','MihomoLite-TUN-Setup.exe','tun-release.json','tun-release.sig')
$script:Problems=[Collections.Generic.List[string]]::new(); $script:TunScratch=$null
$passed=[Collections.Generic.List[string]]::new()
function Assert-Case([bool]$Ok,[string]$Message) { if (-not $Ok) { throw "$Message; problems: $($script:Problems -join '; ')" }; $passed.Add($Message) }
function New-Fixture {
    $script:Problems.Clear(); $script:TunScratch=$null
    $d=New-TunVerificationScratch
    foreach ($name in $script:TunNames) {
        $p=[IO.Path]::Combine($d,$name); [IO.File]::WriteAllText($p,'inert fixture: '+$name)
        $script:TunScratch.Hashes[$name]=(Get-FileHash -LiteralPath $p -Algorithm SHA256).Hash.ToLowerInvariant()
    }
    $script:TunScratch.Verified=$true; return $d
}
$base=[IO.Path]::Combine($script:Root,'.cache','tests','release-tun-verify')
Complete-TunVerificationScratch
Assert-Case (-not [IO.Directory]::Exists($base)) 'No TUN allocation: no directory or other side effect'
$d=New-Fixture
$old=[IO.Path]::Combine($base,[guid]::NewGuid().ToString('N')); $other=[IO.Path]::Combine($base,('run-'+[guid]::NewGuid().ToString('N')))
foreach ($p in @($old,$other)) { [void][IO.Directory]::CreateDirectory($p); [IO.File]::WriteAllText([IO.Path]::Combine($p,'sentinel'),'keep') }
$rejected=$false; try { New-TunVerificationScratch | Out-Null } catch { $rejected=$true }
Assert-Case $rejected 'One invocation cannot adopt a second scratch directory'
$message=Complete-TunVerificationScratch
Assert-Case ($script:Problems.Count -eq 0 -and -not [IO.Directory]::Exists($d) -and $message -like '*reclaimed*') 'Whole-check success reclaims exactly the owned run'
foreach ($case in @('failed validation','late manifest problem','changed bytes','unexpected item','locked file','wrong owner')) {
    $d=New-Fixture; $lock=$null
    try {
        switch ($case) {
            'failed validation' { $script:TunScratch.Verified=$false }
            'late manifest problem' { Add-Problem 'Synthetic manifest mismatch after bundle verification.' }
            'changed bytes' { [IO.File]::WriteAllText([IO.Path]::Combine($d,'mihomo.exe'),'inert fixture: changed!!!') }
            'unexpected item' { [void][IO.Directory]::CreateDirectory([IO.Path]::Combine($d,'extra')) }
            'locked file' { $lock=[IO.File]::Open([IO.Path]::Combine($d,'tun-release.sig'),'Open','Read','None') }
            'wrong owner' { $script:TunScratch.Path=$other }
        }
        $message=Complete-TunVerificationScratch
        Assert-Case ($script:Problems.Count -gt 0 -and $message -like '*retained*' -and [IO.Directory]::GetFiles($d).Length -eq 5) ("Fail closed, retain five files: "+$case)
    } finally { if ($null -ne $lock) { $lock.Dispose() } }
}
Assert-Case (([IO.File]::ReadAllText([IO.Path]::Combine($old,'sentinel')) -ceq 'keep') -and ([IO.File]::ReadAllText([IO.Path]::Combine($other,'sentinel')) -ceq 'keep')) 'Historical and concurrent runs remain intact'
# Both ends of the junction are within this new synthetic fixture.
$testRoot=$script:Root; $linked=[IO.Path]::Combine($testRoot,'linked-workspace'); $target=[IO.Path]::Combine($testRoot,'junction-target')
[void][IO.Directory]::CreateDirectory($linked); [void][IO.Directory]::CreateDirectory($target)
$link=[IO.Path]::Combine($linked,'.cache'); $junction=New-Item -ItemType Junction -Path $link -Target $target
try {
    $script:Root=$linked; $script:TunScratch=$null; $refused=$false
    try { New-TunVerificationScratch | Out-Null } catch { $refused=$_.Exception.Message -like '*Not a plain verification directory*' }
    Assert-Case ($refused -and [IO.Directory]::GetFileSystemEntries($target).Length -eq 0) 'Refuses a junction before writing through it'
} finally {
    $script:Root=$testRoot
    if ($junction.FullName -ceq $link -and ([IO.File]::GetAttributes($link) -band [IO.FileAttributes]::ReparsePoint)) { [IO.Directory]::Delete($link,$false) }
}
# End-to-end failure: matched ZIP/manifest bytes but a deliberately inert, unsigned
# TUN fixture. The real checker must reject the installer before trying to run it.
$fx=[IO.Path]::Combine($testRoot,'unsigned-workspace'); $release=[IO.Path]::Combine($fx,'release')
[void][IO.Directory]::CreateDirectory($release); [void][IO.Directory]::CreateDirectory([IO.Path]::Combine($fx,'cmd','mihomolite'))
[IO.File]::WriteAllText([IO.Path]::Combine($fx,'cmd','mihomolite','types.go'),'const AppVersion = "0.0.0"')
$bytes=[Text.Encoding]::UTF8.GetBytes('inert test data, never execute'); $exe=[IO.Path]::Combine($fx,'MihomoLite.exe')
[IO.File]::WriteAllBytes($exe,$bytes); $hex=(Get-FileHash -LiteralPath $exe -Algorithm SHA256).Hash.ToLowerInvariant()
$id='0.0.0-'+$hex.Substring(0,12); $zipName='MihomoLite-v'+$id+'-win-x64.zip'; $zipPath=[IO.Path]::Combine($release,$zipName)
Add-Type -AssemblyName System.IO.Compression; Add-Type -AssemblyName System.IO.Compression.FileSystem
$zip=[IO.Compression.ZipFile]::Open($zipPath,[IO.Compression.ZipArchiveMode]::Create)
$paths=@('MihomoLite.exe','runtime/mihomo.exe','data/geoip.metadb','data/geosite.dat','data/geoip.dat','data/ui/index.html','README.md','example.yaml','docs/DEVELOPMENT.md','docs/RELEASE.md','docs/CHANGELOG.md')+@($script:TunNames | ForEach-Object { 'tun-update/'+$_ })
try { $records=@(foreach ($p in $paths) {
    $n='MihomoLite/'+$p; $s=$zip.CreateEntry($n).Open(); try { $s.Write($bytes,0,$bytes.Length) } finally { $s.Dispose() }
    [ordered]@{path=$n;size=$bytes.Length;sha256=$hex}
}) } finally { $zip.Dispose() }
$zipHash=(Get-FileHash -LiteralPath $zipPath -Algorithm SHA256).Hash.ToLowerInvariant(); $when=[datetime]::UtcNow.ToString('o')
$current=@{schemaVersion=1;version='0.0.0';buildId=$id;binary=@{path='MihomoLite.exe';sha256=$hex;size=$bytes.Length};provenance='adopted-existing-binary';sourceVerified=$false;recordedAt=$when;release=@{path='release/'+$zipName;manifest='release/current.json';sha256=$zipHash}}
$manifest=@{version='0.0.0';buildId=$id;binary=@{path='MihomoLite/MihomoLite.exe';sha256=$hex;size=$bytes.Length};artifact=@{path=$zipName;sha256=$zipHash;size=([IO.FileInfo]::new($zipPath)).Length};createdAt=$when;files=$records}
[IO.File]::WriteAllText([IO.Path]::Combine($fx,'CURRENT.json'),($current | ConvertTo-Json -Depth 8)); [IO.File]::WriteAllText([IO.Path]::Combine($release,'current.json'),($manifest | ConvertTo-Json -Depth 8))
[IO.File]::WriteAllLines([IO.Path]::Combine($release,'SHA256SUMS.txt'),[string[]](@($zipHash+'  '+$zipName)+@($records | ForEach-Object { $_.sha256+'  '+$_.path })))
$engine=(Get-Process -Id $PID).Path
$output=@(& $engine -NoProfile -NonInteractive -ExecutionPolicy Bypass -File $checker -WorkspaceRoot $fx -VerifyPayload); $code=$LASTEXITCODE
[IO.File]::WriteAllLines([IO.Path]::Combine($testRoot,'unsigned-check.log'),[string[]]$output)
$failureRuns=@([IO.Directory]::GetDirectories([IO.Path]::Combine($fx,'.cache','tests','release-tun-verify'),'run-*'))
Assert-Case ($code -ne 0 -and ($output -join "`n").Contains('TUN verifier is not the independently trusted installer') -and ($output -join "`n").Contains('scratch retained for inspection') -and $failureRuns.Count -eq 1 -and [IO.Directory]::GetFiles($failureRuns[0]).Length -eq 5) 'Full checker rejects inert installer and keeps its five extracted files'
$result="PASS: $($passed.Count) scratch assertions (PowerShell $($PSVersionTable.PSVersion))."
[IO.File]::WriteAllLines([IO.Path]::Combine($testRoot,'results.log'),[string[]](@($result)+$passed.ToArray()))
Write-Output "$result Evidence: $testRoot/results.log"
