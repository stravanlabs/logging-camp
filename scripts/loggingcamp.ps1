<#
.SYNOPSIS
  Build and run the Logging Camp server on Windows.

.DESCRIPTION
  On first run this builds bin\loggingcamp.exe (needs Go), asks you to choose a
  dashboard username and password, generates an API key and prints it. The
  password and key are saved encrypted with Windows (DPAPI) under
  %LOCALAPPDATA%\LoggingCamp, readable only by your Windows user. After that it
  starts the server and opens the dashboard.

  The server listens on 127.0.0.1 only, so nothing else on the network can reach
  it. Pass -Listen ":8080" to open it to the network, ideally behind HTTPS.

.EXAMPLE
  .\run-windows.cmd
  .\run-windows.cmd -Rebuild
  .\run-windows.cmd -Listen 127.0.0.1:9090 -NoBrowser
  .\run-windows.cmd -Command show         # print the username and API key
  .\run-windows.cmd -Command reset-login  # choose a new username and password

  .\run-windows.cmd -Command status       # is everything running and sending data?
  .\run-windows.cmd -Command agent        # start only the background agent
  .\run-windows.cmd -Command stop-agent
  .\run-windows.cmd -Config C:\lc\loggingcamp.yaml
  .\run-windows.cmd -AgentLogs 'C:\inetpub\logs\*.log,C:\app\*.log'
  .\run-windows.cmd -EventLogs 'Application,System,Security' -EventLevel info
  .\run-windows.cmd -Services 'Spooler,W32Time'

  Run as Windows services instead, from an elevated terminal (start at boot,
  restart on a crash, no terminal needed):
  .\run-windows.cmd -Command install-service
  .\run-windows.cmd -Command uninstall-service

  "run" also starts the agent in the background if it isn't already running
  (skip that with -NoAgent). On Windows the agent reports CPU (total and per
  core), memory, page file, drive usage and throughput, network, process counts
  and any services you name with -Services. It ships the Event Log channels in
  -EventLogs (default Application and System; "off" stops it), at -EventLevel
  warning (default), info or all, and any log files matching -AgentLogs
  (comma-separated globs). The Security channel needs an elevated terminal.
  Agent output goes to agent.log in the data folder, which rotates at 5 MB. The
  agent keeps running after the server stops.

  -Config uses your own loggingcamp.yaml. The wrapper still supplies the login
  and API key. Pass -Listen as well when the file's listen address isn't what
  you want, and keep any relative paths in it in mind: the server runs from
  your current folder.
#>
[CmdletBinding()]
param(
    [ValidateSet('run', 'build', 'show', 'reset-login', 'status', 'agent', 'stop-agent', 'install-service', 'uninstall-service')]
    [string]$Command = 'run',
    [string]$Listen = '127.0.0.1:8080',
    [string]$DataDir = (Join-Path $env:LOCALAPPDATA 'LoggingCamp'),
    [string]$Config = '',
    [switch]$Rebuild,
    [string]$AgentLogs = '',
    [string]$EventLogs = 'Application,System',
    [ValidateSet('warning', 'info', 'all')]
    [string]$EventLevel = 'warning',
    [string]$Services = '',
    [switch]$NoAgent,
    [switch]$NoBrowser
)

$ErrorActionPreference = 'Stop'
$root = Split-Path -Parent $PSScriptRoot
$exe = Join-Path $root 'bin\loggingcamp.exe'
$credFile = Join-Path $DataDir 'credentials.json'
$ServiceRoot = Join-Path $env:ProgramData 'LoggingCamp'
$ListenGiven = $PSBoundParameters.ContainsKey('Listen')
$DataDirGiven = $PSBoundParameters.ContainsKey('DataDir')

# Pieces that live in their own files, so this one stays about the basics.
. (Join-Path $PSScriptRoot 'windows\logs.ps1')
. (Join-Path $PSScriptRoot 'windows\preflight.ps1')
. (Join-Path $PSScriptRoot 'windows\status.ps1')
. (Join-Path $PSScriptRoot 'windows\service.ps1')

if ($Config) {
    $Config = [IO.Path]::GetFullPath($Config)
    # With a config file, its listen address decides where the dashboard is,
    # unless -Listen overrides it.
    if (-not $ListenGiven -and (Test-Path -PathType Leaf $Config)) {
        $m = Select-String -Path $Config -Pattern '^\s*listen:\s*["'']?([^"''\s#]+)' | Select-Object -First 1
        if ($m) { $Listen = $m.Matches[0].Groups[1].Value }
    }
}

function New-Secret([int]$bytes) {
    $buf = New-Object byte[] $bytes
    $rng = [Security.Cryptography.RandomNumberGenerator]::Create()
    $rng.GetBytes($buf)
    $rng.Dispose()
    ([BitConverter]::ToString($buf) -replace '-', '').ToLower()
}

function Build-Server {
    $go = Get-Command go -ErrorAction SilentlyContinue
    if (-not $go) {
        throw "Go is not installed, so the server can't be built. Install it from https://go.dev/dl/ (see go.mod for the version), open a new terminal, and run this again."
    }
    Test-GoVersion
    $version = 'dev'
    if (Get-Command git -ErrorAction SilentlyContinue) {
        $described = & git -C $root describe --tags --always --dirty 2>$null
        if ($LASTEXITCODE -eq 0 -and $described) { $version = $described }
    }
    Write-Host "Building Logging Camp $version ..."
    New-Item -ItemType Directory -Force (Split-Path $exe) | Out-Null
    $env:CGO_ENABLED = '0'
    Push-Location $root
    try {
        & go build -trimpath -ldflags "-s -w -X main.version=$version" -o $exe ./cmd/loggingcamp
        if ($LASTEXITCODE -ne 0) { throw "go build failed (exit code $LASTEXITCODE)." }
    } finally {
        Pop-Location
    }
}

# The password and API key are stored encrypted with Windows DPAPI, so only this
# Windows user, on this machine, can decrypt them. The file holds no plain text
# secrets.
function ConvertFrom-Secure([securestring]$s) {
    $b = [Runtime.InteropServices.Marshal]::SecureStringToBSTR($s)
    try { [Runtime.InteropServices.Marshal]::PtrToStringBSTR($b) }
    finally { [Runtime.InteropServices.Marshal]::ZeroFreeBSTR($b) }
}

function Read-NewLogin {
    if ([Console]::IsInputRedirected) {
        throw 'No login is set up yet, and there is no terminal to ask in. Run run-windows.cmd from a terminal once.'
    }
    Write-Host ''
    Write-Host 'Create the dashboard login.'
    $user = (Read-Host 'Username [admin]').Trim()
    if (-not $user) { $user = 'admin' }
    while ($true) {
        $p1 = Read-Host 'Password (at least 8 characters)' -AsSecureString
        $p2 = Read-Host 'Confirm password' -AsSecureString
        $plain = ConvertFrom-Secure $p1
        if ($plain.Length -lt 8) { Write-Host 'Too short. Try again.' -ForegroundColor Yellow; continue }
        if ($plain -cne (ConvertFrom-Secure $p2)) { Write-Host "The passwords don't match. Try again." -ForegroundColor Yellow; continue }
        break
    }
    @{ username = $user; password = $p1 }
}

function Save-Credentials([string]$user, [securestring]$password, [string]$apiKey) {
    New-Item -ItemType Directory -Force $DataDir | Out-Null
    @{
        username = $user
        password = ConvertFrom-SecureString $password
        api_key  = ConvertFrom-SecureString (ConvertTo-SecureString $apiKey -AsPlainText -Force)
    } | ConvertTo-Json | Set-Content -Path $credFile -Encoding ascii
    # Only this Windows user may read the file.
    & icacls $credFile /inheritance:r /grant:r "$($env:USERNAME):(R,W)" | Out-Null
}

function Show-ApiKey([string]$key) {
    Write-Host ''
    Write-Host 'API key (agents and OpenTelemetry senders use this to send data):' -ForegroundColor Cyan
    Write-Host ''
    Write-Host $key -ForegroundColor Green
    Write-Host ''
    Write-Host "  PowerShell:   `$env:LOGGINGCAMP_API_KEY = '$key'"
    Write-Host "  bash / curl:  export LOGGINGCAMP_API_KEY='$key'"
    Write-Host ''
}

function Read-StoredCredentials {
    $j = Get-Content $credFile -Raw | ConvertFrom-Json
    try {
        @{
            username = $j.username
            password = ConvertFrom-Secure (ConvertTo-SecureString $j.password)
            api_key  = ConvertFrom-Secure (ConvertTo-SecureString $j.api_key)
        }
    } catch {
        throw "Can't decrypt $credFile. It only opens for the Windows user and machine that created it. Delete it to set up a new login."
    }
}

function Get-Credentials {
    if (-not (Test-Path $credFile)) {
        $apiKey = New-Secret 24
        # An older version of this script kept a plain-text file. Keep its API
        # key so agents don't need changing, ask for a new password, and delete it.
        $legacy = Join-Path $DataDir 'credentials.txt'
        if (Test-Path $legacy) {
            foreach ($line in Get-Content $legacy) {
                $k, $v = $line -split '=', 2
                if ($k.Trim() -eq 'api_key' -and $v) { $apiKey = $v.Trim() }
            }
            Write-Host "Moving the login from $legacy to encrypted storage."
        }
        $login = Read-NewLogin
        Save-Credentials $login.username $login.password $apiKey
        if (Test-Path $legacy) { Remove-Item $legacy -Force }
        Write-Host 'Saved. The password and API key are encrypted for this Windows user.'
        Show-ApiKey $apiKey
    }
    Read-StoredCredentials
}

function Get-Url {
    $hostPart, $port = $Listen -split ':(?=[^:]*$)'
    if (-not $hostPart -or $hostPart -in '0.0.0.0', '[::]', '::') { $hostPart = 'localhost' }
    "http://${hostPart}:$port"
}

# These find the program whether it was started from a terminal or as a service.
function Get-AgentProcess {
    Get-CimInstance Win32_Process -Filter "Name = 'loggingcamp.exe'" |
        Where-Object { $_.CommandLine -match '\sagent(\s|$)' }
}

function Get-ServerProcess {
    Get-CimInstance Win32_Process -Filter "Name = 'loggingcamp.exe'" |
        Where-Object { $_.CommandLine -match '\sserver(\s|$)' }
}

# The agent's settings, as environment variables. Both the background agent and
# the Windows service use them, so the two behave the same.
function Get-AgentSettings($cred, [string]$url, [string]$stateDir) {
    $s = [ordered]@{
        LOGGINGCAMP_API_KEY   = $cred.api_key
        LOGGINGCAMP_SERVER    = $url
        LOGGINGCAMP_STATE_DIR = $stateDir
        LOGGINGCAMP_WIN_EVENTS      = $(if ($EventLogs) { $EventLogs } else { 'off' })
        LOGGINGCAMP_WIN_EVENT_LEVEL = $EventLevel
    }
    if ($AgentLogs) { $s.LOGGINGCAMP_LOGS = $AgentLogs }
    if ($Services) { $s.LOGGINGCAMP_WIN_SERVICES = $Services }
    $s
}

function Start-Agent($cred, $url) {
    if (Get-Service -Name LoggingCampAgent -ErrorAction SilentlyContinue) {
        Write-Host 'The agent runs as the LoggingCampAgent service. Use Get-Service / Restart-Service to manage it.'
        return
    }
    $running = @(Get-AgentProcess)
    if ($running) {
        # An agent that started before the login was saved or changed may hold
        # an old API key, and the server would answer it with 401. Restart it.
        $stale = $running | Where-Object { $_.CreationDate -lt (Get-Item $credFile).LastWriteTime }
        if (-not $stale) {
            Write-Host 'The agent is already running.'
            return
        }
        $running | ForEach-Object { Stop-Process -Id $_.ProcessId -Force }
        Write-Host 'Restarting the agent so it uses the current API key.'
    }
    New-Item -ItemType Directory -Force $DataDir | Out-Null
    # The agent reads its settings from the environment, which keeps the API
    # key off the command line where other programs could see it.
    foreach ($kv in (Get-AgentSettings $cred $url (Join-Path $DataDir 'agent-state')).GetEnumerator()) {
        Set-Item -Path "Env:$($kv.Key)" -Value $kv.Value
    }
    $log = Join-Path $DataDir 'agent.log'
    $out = Join-Path $DataDir 'agent.out.log'
    Invoke-LogRotation $log
    Invoke-LogRotation $out
    $p = Start-Process -FilePath $exe -ArgumentList 'agent' -WindowStyle Hidden -PassThru `
        -RedirectStandardError $log -RedirectStandardOutput $out
    Write-Host "Started the agent in the background (PID $($p.Id)). Log: $log"
}

if ($Command -eq 'stop-agent') {
    $found = @(Get-AgentProcess)
    if (-not $found) { Write-Host 'The agent is not running.'; return }
    $found | ForEach-Object { Stop-Process -Id $_.ProcessId -Force }
    Write-Host 'Stopped the agent.'
    return
}

$url = Get-Url

if ($Command -eq 'status') { Show-Status; return }
if ($Command -eq 'uninstall-service') { Uninstall-LcService; return }

if ($Command -eq 'show') {
    if (-not (Test-Path $credFile)) {
        Write-Host 'No login yet. Run run-windows.cmd once to create it.'
        return
    }
    $cred = Read-StoredCredentials
    Write-Host "Dashboard: $url"
    Write-Host "Username:  $($cred.username)   (the password isn't shown; use -Command reset-login to change it)"
    Show-ApiKey $cred.api_key
    return
}

if ($Command -eq 'reset-login') {
    if (-not (Test-Path $credFile)) { Write-Host 'No login yet. Run run-windows.cmd once to create it.'; return }
    $cred = Read-StoredCredentials
    $login = Read-NewLogin
    Save-Credentials $login.username $login.password $cred.api_key
    Write-Host 'Saved. Restart the server for the new login to apply.'
    if (Get-Service -Name LoggingCampServer -ErrorAction SilentlyContinue) {
        Write-Host 'The services keep their own copy of the login: run -Command install-service (elevated) to update them.'
    }
    return
}

if ($Command -eq 'build' -or $Rebuild -or -not (Test-Path $exe)) { Build-Server }
if ($Command -eq 'build') { return }

$cred = Get-Credentials

if ($Command -eq 'install-service') { Install-LcService; return }

if ($Command -eq 'agent') {
    Start-Agent $cred $url
    return
}

if (-not (Invoke-Preflight)) { return }

$env:LOGGINGCAMP_API_KEY = $cred.api_key
$env:LOGGINGCAMP_UI_USERNAME = $cred.username
$env:LOGGINGCAMP_UI_PASSWORD = $cred.password

New-Item -ItemType Directory -Force $DataDir | Out-Null
Write-Host "Logging Camp is starting at $url  (Ctrl+C stops it)"
Write-Host "Login: $($cred.username)  (-Command reset-login changes it, -Command show prints the API key)"
Write-Host "Data:  $DataDir"

if (-not $NoAgent) { Start-Agent $cred $url }

if (-not $NoBrowser) {
    # Give the server a moment to bind, without blocking it.
    Start-Job -ArgumentList $url -ScriptBlock { param($u) Start-Sleep 2; Start-Process $u } | Out-Null
}

$serverArgs = @('server')
if ($Config) { $serverArgs += @('--config', $Config) }
# With your own config file, its listen address and database path win unless
# you pass -Listen or -DataDir.
if (-not $Config -or $ListenGiven) { $serverArgs += @('--listen', $Listen) }
if (-not $Config -or $DataDirGiven) { $serverArgs += @('--db', (Join-Path $DataDir 'loggingcamp.db')) }
& $exe @serverArgs
exit $LASTEXITCODE
