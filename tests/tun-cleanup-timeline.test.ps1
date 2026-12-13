# Offline OPT-012 probe tests: no launcher calls, elevation, or network writes.
$ErrorActionPreference = 'Stop'
$tool = Join-Path (Split-Path -Parent $PSScriptRoot) 'tools/inspect-tun-cleanup.ps1'
function Assert-True($Value,[string]$Message) { if (!$Value) { throw $Message } }

$tokens = $null; $errors = $null
$ast = [System.Management.Automation.Language.Parser]::ParseFile($tool,[ref]$tokens,[ref]$errors)
Assert-True ($errors.Count -eq 0) 'The probe must parse.'
foreach ($name in @('ConvertFrom-TunTimelineState','Get-TunTimelineState','Get-TunTimelineSample')) {
    $func = $ast.Find({ param($n) $n -is [System.Management.Automation.Language.FunctionDefinitionAst] -and $n.Name -ceq $name },$false)
    Assert-True ($null -ne $func) "Missing probe function: $name"
    . ([scriptblock]::Create($func.Extent.Text))
}

$fixture = [ordered]@{
    version='0.6.46'; connectionMode='tun'; pid=1234; busy=$false; running=$true; tunEnabled=$true
    canConnect=$false; canDisconnect=$true; connectionError=''; runningProfileName='SYNTHETIC_PROFILE_MUST_NOT_LEAK'
}
$projected = ConvertFrom-TunTimelineState ($fixture | ConvertTo-Json -Compress)
Assert-True ($projected.tunEnabled -and !$projected.canConnect -and $projected.pid -eq 1234) 'Ready state was misclassified.'
Assert-True (($projected | ConvertTo-Json -Compress) -notmatch 'SYNTHETIC_PROFILE') 'Raw state must not leak into observations.'
$fixture.pid=0; $fixture.running=$false; $fixture.tunEnabled=$false; $fixture.canDisconnect=$false
$fixture.connectionError='TUN 清理未获确认；停止诊断：曾尝试强制结束本次专属 Job；SYNTHETIC_ERROR_MUST_NOT_LEAK'
$projected = ConvertFrom-TunTimelineState ($fixture | ConvertTo-Json -Compress)
Assert-True ($projected.cleanupUnconfirmed -and $projected.forceAttempted -and !$projected.canConnect) 'Cleanup and force markers must be independent of the busy flag.'
Assert-True (($projected | ConvertTo-Json -Compress) -notmatch 'SYNTHETIC_ERROR') 'Raw connection errors must not leak into observations.'
$fixture.connectionError=''; $fixture.canConnect=$true
$projected = ConvertFrom-TunTimelineState ($fixture | ConvertTo-Json -Compress)
Assert-True ($projected.canConnect -and !$projected.cleanupUnconfirmed -and !$projected.forceAttempted) 'Confirmed idle state was misclassified.'
$fixture.canConnect='false'
Assert-True ($null -eq (ConvertFrom-TunTimelineState ($fixture | ConvertTo-Json -Compress))) 'A string must not be accepted as a boolean.'
$fixture.canConnect=$true
$fixture.pid=-1
Assert-True ($null -eq (ConvertFrom-TunTimelineState ($fixture | ConvertTo-Json -Compress))) 'An invalid process ID must not be accepted.'
$fixture.pid=0

$client = [pscustomobject]@{ Body=($fixture | ConvertTo-Json -Compress); Fail=$false; Requests=0 }
$client | Add-Member -MemberType ScriptMethod -Name GetStringAsync -Value {
    param([uri]$Endpoint)
    if ($Endpoint.AbsoluteUri -cne 'http://127.0.0.1:1/api/state') { throw 'Unexpected fixture URI.' }
    $this.Requests++
    if ($this.Fail) { throw 'Synthetic transport failure.' }
    [System.Threading.Tasks.Task]::FromResult([string]$this.Body)
}
$endpoint = [uri]'http://127.0.0.1:1/api/state'
Assert-True ((Get-TunTimelineState $client $endpoint).canConnect -and $client.Requests -eq 1) 'In-memory GET fixture was not sampled.'
$client.Fail=$true
Assert-True ($null -eq (Get-TunTimelineState $client $endpoint)) 'Transport failure must be unknown, not an idle state.'
$client.Fail=$false
$goodBody=$client.Body; $client.Body='{ invalid JSON }'
Assert-True ($null -eq (Get-TunTimelineState $client $endpoint)) 'Malformed JSON must be unknown.'
$client.Body=$goodBody

if ($IsWindows -and [IntPtr]::Size -eq 8) {
    $AdapterName = 'MihomoLite-0123456789ab' # deliberately not an active session
    try {
        & $tool -AdapterName $AdapterName -TimelinePort 1
        throw 'Expected the paired argument check to reject the input.'
    } catch { Assert-True ($_.Exception.Message -eq 'TimelinePort and LauncherSha256 must be supplied together.') 'Paired arguments must be checked before probing.' }
    # A non-launcher PID must be rejected before trying any local HTTP request.
    & {
        function Get-NetTCPConnection { [pscustomobject]@{ OwningProcess=$PID } }
        try {
            & $tool -AdapterName $AdapterName -TimelinePort 1 -LauncherSha256 ('0'*64)
            throw 'Expected the loopback owner check to reject the input.'
        } catch { Assert-True ($_.Exception.Message -eq 'The loopback listener is not owned by the expected launcher binary.') 'Wrong loopback owner must be rejected before GET.' }
    }
    $response = & $tool -AdapterName $AdapterName -Samples 1 | ConvertFrom-Json -ErrorAction Stop
    Assert-True ($response.samples -eq 1 -and $response.lastObservation.nativeAdapters.Error -eq 0 -and
        $response.lastObservation.nativeAdapters.Adapters.Count -eq 0 -and (Test-Path -LiteralPath $response.report -PathType Leaf)) 'The existing read-only snapshot mode regressed.'
    $self = [MihomoLiteTunCleanupReadOnlyV2]::Pin([uint32]$PID)
    $exited = [System.Threading.ManualResetEvent]::new($true)
    try {
        $clock = [Diagnostics.Stopwatch]::StartNew()
        # Use a signaled event in place of an exited process; no process is spawned or terminated.
        $sample = Get-TunTimelineSample $clock $client $endpoint $self $exited.SafeWaitHandle ([uint64]::MaxValue)
        Assert-True ($sample.launcherAlive -eq $true -and $sample.coreAlive -eq $false -and $sample.state.canConnect) 'Pinned handle observation did not distinguish live and signaled handles.'
        Assert-True ($sample.adapterPresent -eq $false -and $sample.routePresent -eq $false) 'The absent synthetic identity was not distinguished from a query error.'
        Assert-True ($sample.startMs -le $sample.coreAtMs -and $sample.coreAtMs -le $sample.adapterAtMs -and
            $sample.adapterAtMs -le $sample.routeAtMs -and $sample.routeAtMs -le $sample.stateAtMs) 'Observations must retain ordered, monotonic completion times.'
    } finally {
        $exited.Dispose(); $self.Dispose()
    }
    'PASS: state projection, unknown results, Windows read-only snapshot, handle timing and synthetic timeline sample. No live launcher API or TUN was used.'
} else {
    'PASS: state projection and unknown results. Windows native probes were skipped.'
}
