# Read-only OPT-012 diagnostics. No elevation, payload execution, adapter/route
# writes, process termination, subscription reads, or registry writes. Timeline
# mode additionally observes a digest-verified launcher's loopback GET state.
param(
    [Parameter(Mandatory=$true)][ValidatePattern('^MihomoLite-[0-9a-f]{12}$')][string]$AdapterName,
    [ValidatePattern('^(0|[1-9][0-9]{0,19})$')][string]$SessionLuid = '0',
    [ValidateRange(1,120)][int]$Samples = 3,
    [ValidateRange(100,1000)][int]$IntervalMilliseconds = 1000,
    [ValidateRange(1,65535)][int]$TimelinePort,
    [ValidatePattern('^[0-9a-fA-F]{64}$')][string]$LauncherSha256
)
$ErrorActionPreference = 'Stop'
if($PSBoundParameters.ContainsKey('TimelinePort') -ne $PSBoundParameters.ContainsKey('LauncherSha256')) {
    throw 'TimelinePort and LauncherSha256 must be supplied together.'
}
if(-not $IsWindows -or [IntPtr]::Size -ne 8) { throw 'Run this diagnostic with 64-bit PowerShell 7 on Windows.' }
[UInt64]$expectedLuid = 0
if(-not [UInt64]::TryParse($SessionLuid,[ref]$expectedLuid)) { throw 'SessionLuid must fit in an unsigned 64-bit integer.' }
$workspace = [IO.Path]::GetFullPath((Split-Path -Parent $PSScriptRoot))
$outputRoot = Join-Path $workspace '.cache/tests/opt012/tun-cleanup-probe'
# Never follow an existing junction/symlink while creating the evidence directory.
$check = $outputRoot
while($check) {
    if(Test-Path -LiteralPath $check) {
        if(((Get-Item -LiteralPath $check -Force).Attributes -band [IO.FileAttributes]::ReparsePoint) -ne 0) { throw 'Diagnostic output path contains a reparse point.' }
    }
    $parent = Split-Path -Parent $check
    if($parent -eq $check) {break}
    $check = $parent
}
if(-not ('MihomoLiteTunCleanupReadOnlyV2' -as [type])) {
    Add-Type -TypeDefinition @'
using System;
using System.Collections.Generic;
using System.Runtime.InteropServices;
using Microsoft.Win32.SafeHandles;
public static class MihomoLiteTunCleanupReadOnlyV2 {
    [DllImport("kernel32.dll", ExactSpelling=true)] private static extern SafeWaitHandle OpenProcess(uint access, bool inherit, uint pid);
    [DllImport("kernel32.dll", ExactSpelling=true)] private static extern uint WaitForSingleObject(SafeWaitHandle process, uint milliseconds);
    public static SafeWaitHandle Pin(uint pid) {
        var process=OpenProcess(0x00100000, false, pid); // SYNCHRONIZE only
        if(!process.IsInvalid) return process;
        process.Dispose();
        throw new InvalidOperationException("Process observation unavailable.");
    }
    public static bool Alive(SafeWaitHandle process) {
        uint result=WaitForSingleObject(process, 0);
        if(result==258) return true;
        if(result==0) return false;
        throw new InvalidOperationException("Process observation failed.");
    }
    [StructLayout(LayoutKind.Sequential)]
    private struct AdapterPrefix {
        public uint Length, Index;
        public IntPtr Next, AdapterName, FirstUnicast, FirstAnycast, FirstMulticast, FirstDnsServer, DnsSuffix, Description, FriendlyName;
        [MarshalAs(UnmanagedType.ByValArray, SizeConst=8)] public byte[] PhysicalAddress;
        public uint PhysicalAddressLength, Flags, Mtu, IfType, OperStatus, Ipv6Index;
        [MarshalAs(UnmanagedType.ByValArray, SizeConst=16)] public uint[] ZoneIndices;
        public IntPtr FirstPrefix;
        public ulong TransmitLinkSpeed, ReceiveLinkSpeed;
        public IntPtr FirstWinsServer, FirstGateway;
        public uint Ipv4Metric, Ipv6Metric;
        public ulong Luid;
    }
    public sealed class AdapterRecord { public string Name, Luid; public uint Index, OperStatus, Flags; }
    public sealed class AdapterResult { public uint Error; public AdapterRecord[] Adapters; }
    public sealed class RouteRecord { public string Luid; public uint Index; public int Count; public bool OwnedDefaultV4; }
    public sealed class RouteResult { public uint Error; public RouteRecord[] Routes; }
    [DllImport("iphlpapi.dll", ExactSpelling=true)] private static extern uint GetAdaptersAddresses(uint family,uint flags,IntPtr reserved,IntPtr addresses,ref uint size);
    [DllImport("iphlpapi.dll", ExactSpelling=true)] private static extern uint GetIpForwardTable2(ushort family,out IntPtr table);
    [DllImport("iphlpapi.dll", ExactSpelling=true)] private static extern void FreeMibTable(IntPtr table);
    public static AdapterResult Adapters(string name, ulong expected) {
        if(IntPtr.Size!=8 || Marshal.OffsetOf(typeof(AdapterPrefix),"Luid").ToInt32()!=224 || Marshal.SizeOf(typeof(AdapterPrefix))!=232) throw new InvalidOperationException("Unexpected Windows adapter ABI.");
        uint size=16384;
        for(int attempt=0; attempt<4 && size>0 && size<=4194304; attempt++) {
            int capacity=checked((int)size); IntPtr memory=Marshal.AllocHGlobal(capacity);
            try {
                uint result=GetAdaptersAddresses(0,0x10f,IntPtr.Zero,memory,ref size);
                if(result==111) continue;
                if(result==232) return new AdapterResult {Error=0,Adapters=new AdapterRecord[0]};
                if(result!=0) return new AdapterResult {Error=result,Adapters=new AdapterRecord[0]};
                var records=new List<AdapterRecord>(); IntPtr item=memory; int count=0;
                while(item!=IntPtr.Zero) {
                    long offset=item.ToInt64()-memory.ToInt64();
                    if(++count>65536 || offset<0 || offset>capacity-232 || (uint)Marshal.ReadInt32(item)<232) throw new InvalidOperationException("Unexpected Windows adapter record.");
                    var row=(AdapterPrefix)Marshal.PtrToStructure(item,typeof(AdapterPrefix));
                    string friendly=row.FriendlyName==IntPtr.Zero?"":Marshal.PtrToStringUni(row.FriendlyName);
                    if(String.Equals(friendly,name,StringComparison.OrdinalIgnoreCase) || (expected!=0 && row.Luid==expected)) records.Add(new AdapterRecord{Name=friendly,Luid=row.Luid.ToString(System.Globalization.CultureInfo.InvariantCulture),Index=row.Index,OperStatus=row.OperStatus,Flags=row.Flags});
                    item=row.Next;
                }
                return new AdapterResult {Error=0,Adapters=records.ToArray()};
            } finally {Marshal.FreeHGlobal(memory);}
        }
        return new AdapterResult {Error=111,Adapters=new AdapterRecord[0]};
    }
    public static RouteResult Routes(ulong[] luids) {
        IntPtr table; uint result=GetIpForwardTable2(0,out table);
        if(result!=0) return new RouteResult {Error=result,Routes=new RouteRecord[0]};
        if(table==IntPtr.Zero) return new RouteResult {Error=13,Routes=new RouteRecord[0]};
        try {
            uint count=(uint)Marshal.ReadInt32(table);
            if(count>1048576) throw new InvalidOperationException("Unexpected Windows route count.");
            var wanted=new HashSet<ulong>(luids); var records=new Dictionary<ulong,RouteRecord>();
            for(uint n=0;n<count;n++) {
                IntPtr row=IntPtr.Add(table,checked(8+(int)n*104));
                ulong luid=unchecked((ulong)Marshal.ReadInt64(row));
                bool fingerprint=Marshal.ReadInt16(row,12)==2 && Marshal.ReadInt32(row,16)==0 && Marshal.ReadByte(row,40)==0 && Marshal.ReadInt16(row,44)==2 && Marshal.ReadByte(row,48)==198 && Marshal.ReadByte(row,49)==18 && Marshal.ReadByte(row,50)==0 && Marshal.ReadByte(row,51)==2;
                if(!wanted.Contains(luid) && !fingerprint) continue;
                RouteRecord entry;
                if(!records.TryGetValue(luid,out entry)) {entry=new RouteRecord {Luid=luid.ToString(System.Globalization.CultureInfo.InvariantCulture),Index=(uint)Marshal.ReadInt32(row,8)};records.Add(luid,entry);}
                entry.Count++; entry.OwnedDefaultV4 |= fingerprint;
            }
            var output=new List<RouteRecord>(records.Values);
            output.Sort((left,right)=>StringComparer.Ordinal.Compare(left.Luid,right.Luid));
            return new RouteResult {Error=0,Routes=output.ToArray()};
        } finally {FreeMibTable(table);}
    }
}
'@
}
function Write-TunCleanupReport($Report) {
    $run = Join-Path $outputRoot ('run-'+[DateTime]::UtcNow.ToString('yyyyMMddTHHmmssfffZ')+'-'+[Guid]::NewGuid().ToString('N').Substring(0,8))
    [void](New-Item -ItemType Directory -Path $run)
    $path = Join-Path $run 'report.json'
    $stream = [IO.File]::Open($path,[IO.FileMode]::CreateNew,[IO.FileAccess]::Write,[IO.FileShare]::Read)
    try { $writer=[IO.StreamWriter]::new($stream,[Text.UTF8Encoding]::new($false)); try { $writer.Write(($Report | ConvertTo-Json -Depth 12)) } finally { $writer.Dispose() } } finally { $stream.Dispose() }
    return $path
}

function ConvertFrom-TunTimelineState([string]$Body) {
    $s = ConvertFrom-Json -InputObject $Body -AsHashtable -ErrorAction Stop
    if ($s -isnot [System.Collections.IDictionary] -or $s.version -isnot [string] -or $s.version -cnotmatch '^\d+\.\d+\.\d+$' -or
        $s.connectionMode -cnotin @('tun','system') -or ($s.pid -isnot [int] -and $s.pid -isnot [long]) -or $s.pid -lt 0 -or $s.pid -gt [uint32]::MaxValue -or $s.connectionError -isnot [string]) { return $null }
    foreach ($field in @('busy','running','tunEnabled','canConnect','canDisconnect')) {
        if ($s[$field] -isnot [bool]) { return $null }
    }
    # The real state also contains profile names and errors. Keep only known flags.
    return [ordered]@{
        version=$s.version; mode=$s.connectionMode; pid=$s.pid; busy=$s.busy; running=$s.running; tunEnabled=$s.tunEnabled
        canConnect=$s.canConnect; canDisconnect=$s.canDisconnect
        cleanupUnconfirmed=$s.connectionError.StartsWith('TUN 清理未获确认',[StringComparison]::Ordinal)
        forceAttempted=$s.connectionError.Contains('停止诊断：曾尝试强制结束本次专属 Job',[StringComparison]::Ordinal)
    }
}

function Get-TunTimelineState($Client,[uri]$Endpoint) {
    try { ConvertFrom-TunTimelineState ($Client.GetStringAsync($Endpoint).GetAwaiter().GetResult()) } catch { return $null }
}

function Get-TunTimelineSample($Clock,$Client,[uri]$Endpoint,$Launcher,$Core,[UInt64]$Luid) {
    $sample = [ordered]@{ startMs=$Clock.ElapsedMilliseconds; coreAlive=$null; adapterPresent=$null; routePresent=$null; state=$null; launcherAlive=$null }
    try { $sample.coreAlive = [MihomoLiteTunCleanupReadOnlyV2]::Alive($Core) } catch {}
    $sample.coreAtMs = $Clock.ElapsedMilliseconds
    try {
        $a = [MihomoLiteTunCleanupReadOnlyV2]::Adapters($AdapterName,$Luid)
        if ($a.Error -eq 0) { $sample.adapterPresent = $a.Adapters.Length -ne 0 }
    } catch {}
    $sample.adapterAtMs = $Clock.ElapsedMilliseconds
    try {
        $r = [MihomoLiteTunCleanupReadOnlyV2]::Routes([UInt64[]]@($Luid))
        if ($r.Error -eq 0) { $sample.routePresent = @($r.Routes | Where-Object { $_.Luid -ceq $Luid.ToString() }).Count -ne 0 }
    } catch {}
    $sample.routeAtMs = $Clock.ElapsedMilliseconds
    try {
        if ([MihomoLiteTunCleanupReadOnlyV2]::Alive($Launcher)) { $sample.state = Get-TunTimelineState $Client $Endpoint }
        $sample.launcherAlive = [MihomoLiteTunCleanupReadOnlyV2]::Alive($Launcher)
    } catch {}
    if ($sample.launcherAlive -ne $true) { $sample.state = $null }
    $sample.stateAtMs = $Clock.ElapsedMilliseconds
    return $sample
}

function Invoke-TunCleanupTimeline {
    $owners = @(Get-NetTCPConnection -LocalAddress '127.0.0.1' -LocalPort $TimelinePort -State Listen -ErrorAction SilentlyContinue)
    if ($owners.Count -ne 1) { throw 'Expected one launcher listener on the supplied IPv4 loopback port.' }
    $process = Get-Process -Id $owners[0].OwningProcess
    if ($process.ProcessName -ine 'MihomoLite' -or !$process.Path -or (Get-FileHash -LiteralPath $process.Path -Algorithm SHA256).Hash -ine $LauncherSha256) {
        throw 'The loopback listener is not owned by the expected launcher binary.'
    }
    $launcher = [MihomoLiteTunCleanupReadOnlyV2]::Pin([uint32]$process.Id)
    $core = $null
    $handler = [System.Net.Http.HttpClientHandler]::new()
    $handler.UseProxy = $false; $handler.AllowAutoRedirect = $false; $handler.UseCookies = $false
    $client = [System.Net.Http.HttpClient]::new($handler)
    $client.Timeout = [TimeSpan]::FromMilliseconds(400)
    $client.MaxResponseContentBufferSize = 65536
    try {
        $endpoint = [uri]"http://127.0.0.1:$TimelinePort/api/state"
        $ready = Get-TunTimelineState $client $endpoint
        if ($null -eq $ready -or $ready.mode -cne 'tun' -or !$ready.tunEnabled -or !$ready.running -or $ready.busy -or !$ready.canDisconnect -or $ready.pid -eq 0) {
            throw 'The verified launcher must be idle with exactly one ready TUN session before sampling.'
        }
        if ((Get-Process -Id $ready.pid).ProcessName -ine 'mihomo') { throw 'The ready TUN core identity could not be verified.' }
        $core = [MihomoLiteTunCleanupReadOnlyV2]::Pin([uint32]$ready.pid)
        $adapter = [MihomoLiteTunCleanupReadOnlyV2]::Adapters($AdapterName,$expectedLuid)
        if ($adapter.Error -ne 0 -or $adapter.Adapters.Length -ne 1 -or $adapter.Adapters[0].Name -ine $AdapterName) { throw 'No unique exact session adapter could be verified.' }
        $luid = [UInt64]::Parse($adapter.Adapters[0].Luid)
        if ($luid -eq 0 -or ($expectedLuid -ne 0 -and $luid -ne $expectedLuid)) { throw 'The session adapter LUID is unavailable or differs from the supplied value.' }
        $routes = [MihomoLiteTunCleanupReadOnlyV2]::Routes([UInt64[]]@($luid))
        if ($routes.Error -ne 0 -or @($routes.Routes | Where-Object { $_.Luid -ceq $luid.ToString() -and $_.OwnedDefaultV4 }).Count -ne 1) { throw 'The session IPv4 default route could not be verified.' }

        $trace = [System.Collections.Generic.List[object]]::new()
        $start = [DateTimeOffset]::UtcNow
        $clock = [Diagnostics.Stopwatch]::StartNew()
        $stopReason = 'sample-limit'
        for ($i = 0; $i -lt $Samples; $i++) {
            $sample = Get-TunTimelineSample $clock $client $endpoint $launcher $core $luid
            if ($i -eq 0 -and ($sample.coreAlive -ne $true -or $sample.adapterPresent -ne $true -or $sample.routePresent -ne $true -or
                $sample.state.mode -cne 'tun' -or $sample.state.version -cne $ready.version -or $sample.state.pid -ne $ready.pid -or !$sample.state.tunEnabled -or $sample.state.busy)) {
                throw 'The original ready session was not observed in the baseline sample.'
            }
            if ($null -ne $sample.state -and ($sample.state.mode -cne 'tun' -or $sample.state.version -cne $ready.version -or ($sample.state.pid -ne 0 -and $sample.state.pid -ne $ready.pid))) {
                $stopReason = 'launcher-session-changed'
                break
            }
            $trace.Add($sample)
            if ($sample.launcherAlive -ne $true) { $stopReason = 'launcher-unavailable'; break }
            if ($i -eq 0) { Write-Host 'BASELINE READY: click Disconnect TUN once now; leave the launcher open.' }
            if ($i + 1 -lt $Samples) {
                $pause = $IntervalMilliseconds - ($clock.ElapsedMilliseconds - $sample.startMs)
                if ($pause -gt 0) { Start-Sleep -Milliseconds $pause }
            }
        }
        $path = Write-TunCleanupReport ([ordered]@{
            schemaVersion=1; mode='stop-timeline'; utcAtStart=$start.ToString('o'); windowsVersion=[Environment]::OSVersion.Version.ToString()
            launcherSha256=$LauncherSha256.ToLowerInvariant(); launcherVersion=$ready.version; baselineCorePid=$ready.pid
            intervalMilliseconds=$IntervalMilliseconds; stopReason=$stopReason; observations=$trace.ToArray()
            scope='Polling bounds only; null is unavailable, not absent. Only loopback launcher GET state and read-only same-session Windows probes.'
        })
        [ordered]@{ report=$path; samples=$trace.Count; stopReason=$stopReason } | ConvertTo-Json
    } finally {
        $client.Dispose()
        if ($null -ne $core) { $core.Dispose() }
        $launcher.Dispose()
    }
}

if ($TimelinePort -ne 0) { Invoke-TunCleanupTimeline; return }

$observations = [System.Collections.Generic.List[object]]::new()
$knownLuids = [System.Collections.Generic.HashSet[UInt64]]::new()
if($expectedLuid -ne 0) {[void]$knownLuids.Add($expectedLuid)}
for($sample=0;$sample -lt $Samples;$sample++) {
    $queryErrors = [System.Collections.Generic.List[string]]::new()
    $native = $null; $nativeRoutes = $null; $cimAdapters = $null; $processes = $null; $pnp = $null
    try {
        $native=[MihomoLiteTunCleanupReadOnlyV2]::Adapters($AdapterName,$expectedLuid)
        foreach($adapter in $native.Adapters) {[void]$knownLuids.Add([UInt64]::Parse($adapter.Luid))}
        if($native.Error -ne 0) {$queryErrors.Add('GetAdaptersAddresses:'+ $native.Error)}
    } catch {$queryErrors.Add('GetAdaptersAddresses:unavailable')}
    try {
        $cimAdapters=@(Get-NetAdapter -IncludeHidden | Where-Object { $_.Name -ieq $AdapterName -or ($expectedLuid -ne 0 -and $_.NetLuid -eq $expectedLuid) } | ForEach-Object {
            [void]$knownLuids.Add([UInt64]$_.NetLuid)
            [ordered]@{name=$_.Name;luid=([UInt64]$_.NetLuid).ToString();index=$_.InterfaceIndex;guid=[string]$_.InterfaceGuid;status=[string]$_.Status;operationalStatus=$_.InterfaceOperationalStatus;adminStatus=$_.InterfaceAdminStatus;mediaState=$_.MediaConnectState;hidden=$_.Hidden;pnpInstance=$_.PnPDeviceID}
        })
    } catch {$queryErrors.Add('Get-NetAdapter:unavailable')}
    try {
        $nativeRoutes=[MihomoLiteTunCleanupReadOnlyV2]::Routes([UInt64[]]@($knownLuids))
        if($nativeRoutes.Error -ne 0) {$queryErrors.Add('GetIpForwardTable2:'+ $nativeRoutes.Error)}
    } catch {$queryErrors.Add('GetIpForwardTable2:unavailable')}
    try {
        $processes=@(Get-CimInstance Win32_Process -Filter "Name='MihomoLite.exe' OR Name='mihomo.exe' OR Name='MihomoLite-TUN-Setup.exe'" | ForEach-Object {
            $digest='';$version='';$binaryReadable=$false
            if($_.ExecutablePath) {try {$digest=(Get-FileHash -LiteralPath $_.ExecutablePath -Algorithm SHA256).Hash.ToLowerInvariant();$version=(Get-Item -LiteralPath $_.ExecutablePath).VersionInfo.FileVersion;$binaryReadable=$true} catch {}}
            [ordered]@{name=$_.Name;pid=$_.ProcessId;parentPid=$_.ParentProcessId;startedAt=$_.CreationDate;binaryReadable=$binaryReadable;sha256=$digest;fileVersion=$version}
        })
    } catch {$queryErrors.Add('Win32_Process:unavailable')}
    try {
        $pnp=@(foreach($adapter in @($cimAdapters)) {
            if($adapter.pnpInstance) {Get-PnpDevice -InstanceId $adapter.pnpInstance -ErrorAction Stop | Select-Object Status,Problem,Class,InstanceId}
        })
    } catch {$queryErrors.Add('Get-PnpDevice:unavailable')}
    $observations.Add([ordered]@{at=[DateTimeOffset]::Now.ToString('o');queryErrors=@($queryErrors);nativeAdapters=$native;nativeRoutes=$nativeRoutes;windowsAdapters=$cimAdapters;pnp=$pnp;processes=$processes})
    if($sample+1 -lt $Samples) {Start-Sleep -Milliseconds $IntervalMilliseconds}
}
$report=[ordered]@{schemaVersion=1;adapterName=$AdapterName;expectedLuid=$expectedLuid.ToString();scope='read-only Windows network/process diagnostics; no raw configuration, command line, subscription URL, key, packet, remote address or log contents';observations=@($observations)}
$path = Write-TunCleanupReport $report
[ordered]@{report=$path;samples=$observations.Count;queryErrorCount=(@($observations | ForEach-Object {$_.queryErrors}).Count);lastObservation=$observations[$observations.Count-1];note='Observation only. This script does not clear a launcher lock, prove adapter ownership, or remove any device.'} | ConvertTo-Json -Depth 10
