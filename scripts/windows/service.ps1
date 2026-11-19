# -Command install-service / uninstall-service: run the server and the agent as
# Windows services, so they start at boot and survive closing the terminal.
# Loaded by ..\loggingcamp.ps1.
#
# Layout, under C:\ProgramData\LoggingCamp (readable by everyone except the two
# secret .env files):
#   bin\loggingcamp.exe   a copy, so rebuilding in the repo never hits a locked file
#   data\                 the server's database and logs
#   agent-state\          where the agent remembers how far it has read
#   logs\                 server.log and agent.log
#   server.env, agent.env settings and secrets, readable only by SYSTEM and Administrators

$ServiceNames = @{ Server = 'LoggingCampServer'; Agent = 'LoggingCampAgent' }

function Test-Admin {
    $id = [Security.Principal.WindowsIdentity]::GetCurrent()
    (New-Object Security.Principal.WindowsPrincipal $id).IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)
}

# Write KEY=VALUE lines to a file only SYSTEM and Administrators can read. The
# file is locked down before any secret goes in it.
function Write-SecretEnvFile([string]$Path, [System.Collections.IDictionary]$Values) {
    if (Test-Path $Path) { Remove-Item $Path -Force }
    New-Item -ItemType File -Path $Path | Out-Null
    & icacls $Path /inheritance:r /grant:r '*S-1-5-18:(F)' '*S-1-5-32-544:(F)' | Out-Null  # SYSTEM, Administrators
    $text = ($Values.GetEnumerator() | ForEach-Object { "$($_.Key)=$($_.Value)" }) -join "`r`n"
    [IO.File]::WriteAllText($Path, $text + "`r`n", (New-Object Text.UTF8Encoding $false))
}

function Stop-ServiceAndWait([string]$Name) {
    $s = Get-Service -Name $Name -ErrorAction SilentlyContinue
    if ($s -and $s.Status -ne 'Stopped') {
        Stop-Service -Name $Name -Force
        $s.WaitForStatus('Stopped', [TimeSpan]::FromSeconds(30))
    }
}

function Install-LcService {
    if (-not (Test-Admin)) {
        throw "Installing services needs an elevated terminal. Open PowerShell with 'Run as administrator', cd to $root, and run: .\run-windows.cmd -Command install-service"
    }
    if (-not (Test-Path $exe) -or $Rebuild) { Build-Server }
    $cred = Get-Credentials

    $bin = Join-Path $ServiceRoot 'bin'
    $data = Join-Path $ServiceRoot 'data'
    $logs = Join-Path $ServiceRoot 'logs'
    New-Item -ItemType Directory -Force $bin, $data, $logs | Out-Null
    $svcExe = Join-Path $bin 'loggingcamp.exe'

    # Anything running in a terminal would hold the port and the files.
    foreach ($p in @(Get-ServerProcess) + @(Get-AgentProcess)) {
        if ($p.CommandLine -notmatch 'service-run') { Stop-Process -Id $p.ProcessId -Force }
    }
    foreach ($n in $ServiceNames.Values) { Stop-ServiceAndWait $n }
    Copy-Item $exe $svcExe -Force

    $serverEnv = [ordered]@{
        LOGGINGCAMP_API_KEY = $cred.api_key
        LOGGINGCAMP_UI_USERNAME = $cred.username
        LOGGINGCAMP_UI_PASSWORD = $cred.password
        LOGGINGCAMP_LOG_FILE = Join-Path $logs 'server.log'
    }
    if ($Config) { $serverEnv.LOGGINGCAMP_CONFIG = [IO.Path]::GetFullPath($Config) }
    $agentEnv = Get-AgentSettings $cred (Get-Url) (Join-Path $ServiceRoot 'agent-state')
    $agentEnv.LOGGINGCAMP_LOG_FILE = Join-Path $logs 'agent.log'
    $serverEnvFile = Join-Path $ServiceRoot 'server.env'
    $agentEnvFile = Join-Path $ServiceRoot 'agent.env'
    Write-SecretEnvFile $serverEnvFile $serverEnv
    Write-SecretEnvFile $agentEnvFile $agentEnv

    $serverArgs = "service-run `"$serverEnvFile`" server"
    if (-not $Config -or $ListenGiven) { $serverArgs += " --listen $Listen" }
    if (-not $Config) { $serverArgs += " --db `"$(Join-Path $data 'loggingcamp.db')`"" }
    $defs = @(
        @{ Name = $ServiceNames.Server; Display = 'Logging Camp server'; Args = $serverArgs; Depends = $null;
           Desc = 'Logging Camp dashboard and ingest server.' },
        @{ Name = $ServiceNames.Agent; Display = 'Logging Camp agent'; Args = "service-run `"$agentEnvFile`" agent"; Depends = $ServiceNames.Server;
           Desc = 'Sends this machine''s metrics and logs to the Logging Camp server.' }
    )
    foreach ($d in $defs) {
        $binPath = "`"$svcExe`" $($d.Args)"
        if (Get-Service -Name $d.Name -ErrorAction SilentlyContinue) {
            & sc.exe config $d.Name binPath= $binPath | Out-Null
        } else {
            $p = @{ Name = $d.Name; BinaryPathName = $binPath; DisplayName = $d.Display; Description = $d.Desc; StartupType = 'Automatic' }
            if ($d.Depends) { $p.DependsOn = $d.Depends }
            New-Service @p | Out-Null
        }
        # Start a little after boot, and restart on a crash: 5s, 5s, then 30s.
        & sc.exe config $d.Name start= delayed-auto | Out-Null
        & sc.exe failure $d.Name reset= 86400 actions= restart/5000/restart/5000/restart/30000 | Out-Null
        Start-Service -Name $d.Name
    }
    Write-Host ''
    Write-Host 'Installed and started two Windows services:' -ForegroundColor Green
    Get-Service -Name @($ServiceNames.Values) | Format-Table Name, Status, StartType -AutoSize | Out-String | Write-Host
    Write-Host "Files:     $ServiceRoot"
    Write-Host "Dashboard: $(Get-Url)"
    Write-Host 'The services run as SYSTEM and keep their own database. Existing data from run-windows.cmd stays where it was.'
    Write-Host 'Run -Command install-service again after changing the login, config or options, or after rebuilding.'
}

function Uninstall-LcService {
    if (-not (Test-Admin)) {
        throw "Removing services needs an elevated terminal. Open PowerShell with 'Run as administrator', cd to $root, and run: .\run-windows.cmd -Command uninstall-service"
    }
    $found = $false
    foreach ($n in @($ServiceNames.Agent, $ServiceNames.Server)) {   # the agent first: it depends on the server
        if (Get-Service -Name $n -ErrorAction SilentlyContinue) {
            $found = $true
            Stop-ServiceAndWait $n
            & sc.exe delete $n | Out-Null
            Write-Host "Removed the $n service."
        }
    }
    if (-not $found) { Write-Host 'No Logging Camp services are installed.'; return }
    Remove-Item (Join-Path $ServiceRoot 'server.env'), (Join-Path $ServiceRoot 'agent.env'), (Join-Path $ServiceRoot 'bin') -Recurse -Force -ErrorAction SilentlyContinue
    Write-Host "Deleted the saved settings and the program copy. The data, logs and agent state are still in $ServiceRoot; delete that folder to remove them too."
}
