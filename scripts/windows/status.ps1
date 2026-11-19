# -Command status: one screen showing whether everything is working. Loaded by
# ..\loggingcamp.ps1.

function Format-Age([TimeSpan]$t) {
    if ($t.TotalSeconds -lt 90) { return '{0:N0}s' -f $t.TotalSeconds }
    if ($t.TotalMinutes -lt 90) { return '{0:N0}m' -f $t.TotalMinutes }
    if ($t.TotalHours -lt 48) { return '{0:N1}h' -f $t.TotalHours }
    '{0:N0}d' -f $t.TotalDays
}

function Write-StatusLine([string]$label, [string]$text, [string]$color = 'Gray') {
    Write-Host ('  {0,-10}' -f $label) -NoNewline
    Write-Host $text -ForegroundColor $color
}

function Show-ProcessStatus([string]$label, $procs, [string]$serviceName) {
    $svc = Get-Service -Name $serviceName -ErrorAction SilentlyContinue
    if ($procs) {
        $p = $procs[0]
        $mode = if ($p.CommandLine -match 'service-run') { 'service' } else { 'foreground' }
        Write-StatusLine $label ("running as $mode, PID $($p.ProcessId), up $(Format-Age ((Get-Date) - $p.CreationDate))") Green
    } elseif ($svc) {
        Write-StatusLine $label "service $serviceName is $($svc.Status)" Yellow
    } else {
        Write-StatusLine $label 'not running' Red
    }
}

function Get-LastLogLine([string]$path) {
    if (-not (Test-Path $path)) { return $null }
    $tail = @(Get-Content $path -Tail 50 | Where-Object { $_.Trim() })
    if (-not $tail) { return $null }
    $bad = @($tail | Where-Object { $_ -match 'level=(WARN|ERROR)' }).Count
    $last = $tail[-1]
    if ($last.Length -gt 110) { $last = $last.Substring(0, 107) + '...' }
    [pscustomobject]@{ Last = $last; Problems = $bad; Path = $path }
}

function Show-Status {
    $url = Get-Url
    Write-Host ''
    Write-Host 'Logging Camp status' -ForegroundColor Cyan

    Show-ProcessStatus 'Server' @(Get-ServerProcess) 'LoggingCampServer'
    $port = [int](Get-ListenPort)
    $listener = Get-NetTCPConnection -State Listen -LocalPort $port -ErrorAction SilentlyContinue | Select-Object -First 1
    if ($listener) { Write-StatusLine 'Port' "$($listener.LocalAddress):$port is listening" Green }
    else { Write-StatusLine 'Port' "nothing is listening on $port" Red }

    $hosts = $null
    if (-not (Test-Path $credFile)) {
        Write-StatusLine 'Login' 'not set up yet (run run-windows.cmd once)' Yellow
    } else {
        $cred = Read-StoredCredentials
        $auth = 'Basic ' + [Convert]::ToBase64String([Text.Encoding]::UTF8.GetBytes("$($cred.username):$($cred.password)"))
        try {
            # Windows PowerShell 5.1 may hand back a JSON array as one object; flatten it.
            $resp = Invoke-RestMethod "$url/api/v1/hosts" -Headers @{ Authorization = $auth } -TimeoutSec 5
            $hosts = @($resp | ForEach-Object { $_ })
            Write-StatusLine 'Dashboard' "$url answers, login accepted" Green
        } catch {
            $code = $_.Exception.Response.StatusCode.value__
            if ($code -eq 401) { Write-StatusLine 'Dashboard' "$url rejected the saved login (the server may be using an older one; restart it)" Red }
            else { Write-StatusLine 'Dashboard' "$url is not reachable" Red }
        }
    }

    Show-ProcessStatus 'Agent' @(Get-AgentProcess) 'LoggingCampAgent'

    if ($null -ne $hosts) {
        if ($hosts.Count -eq 0) { Write-StatusLine 'Host' 'no host has sent data yet' Yellow }
        foreach ($h in $hosts) {
            $age = (Get-Date) - [DateTimeOffset]::FromUnixTimeSeconds($h.last_seen).LocalDateTime
            $ok = $age.TotalSeconds -lt 45
            Write-StatusLine 'Host' ("{0}: {1}, last data {2} ago{3}" -f $h.name, $h.status, (Format-Age $age), $(if ($ok) { '' } else { ' (stale)' })) $(if ($ok) { 'Green' } else { 'Yellow' })
        }
    }

    foreach ($log in @(@('Agent log', (Join-Path $DataDir 'agent.log')), @('Agent log', (Join-Path $ServiceRoot 'logs\agent.log')),
                       @('Server log', (Join-Path $ServiceRoot 'logs\server.log')))) {
        $info = Get-LastLogLine $log[1]
        if (-not $info) { continue }
        $color = if ($info.Problems) { 'Yellow' } else { 'Gray' }
        Write-StatusLine $log[0] ("{0} problem line(s) in the last 50. Last: {1}" -f $info.Problems, $info.Last) $color
    }
    Write-Host ''
}
