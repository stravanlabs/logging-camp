# Checks the Windows wrapper runs before it starts anything. Loaded by
# ..\loggingcamp.ps1.

function Get-ListenPort {
    ($Listen -split ':(?=[^:]*$)')[-1]
}

# Go has to be at least the version go.mod asks for, or the build fails with a
# confusing message.
function Test-GoVersion {
    $want = (Select-String -Path (Join-Path $root 'go.mod') -Pattern '^go\s+(\d+\.\d+(\.\d+)?)').Matches.Groups[1].Value
    $have = (& go env GOVERSION) -replace '^go', '' -replace '[^\d.].*$', ''
    if (-not $want -or -not $have) { return }
    $pad = { param($v) [version]($(if (($v -split '\.').Count -eq 2) { "$v.0" } else { $v })) }
    if ((& $pad $have) -lt (& $pad $want)) {
        throw "This code needs Go $want or newer, and you have Go $have. Update it from https://go.dev/dl/ and try again."
    }
}

# Returns $true when it's fine to go on. Returns $false when there's nothing to
# do, such as a server that is already running. Throws when something stops it.
function Invoke-Preflight {
    $problems = @()

    if ($Config) {
        if (-not (Test-Path -PathType Leaf $Config)) { $problems += "The config file $Config doesn't exist." }
    }

    $running = @(Get-ServerProcess)
    if ($running) {
        Write-Host "The server is already running (PID $($running[0].ProcessId)) at $(Get-Url)."
        Write-Host 'Use -Command status to see how it is doing.'
        return $false
    }

    $port = [int](Get-ListenPort)
    $owner = Get-NetTCPConnection -State Listen -LocalPort $port -ErrorAction SilentlyContinue | Select-Object -First 1
    if ($owner) {
        $name = (Get-Process -Id $owner.OwningProcess -ErrorAction SilentlyContinue).ProcessName
        $problems += "Port $port is already in use by $(if ($name) { $name } else { 'another program' }) (PID $($owner.OwningProcess)). Free it, or pass -Listen 127.0.0.1:<another port>."
    }
    # S > Z
    if ($problems) { throw ($problems -join [Environment]::NewLine) }

    # Warnings: worth knowing, but not worth stopping for.
    if ((Test-Path $exe) -and (Get-Item $exe -Stream Zone.Identifier -ErrorAction SilentlyContinue)) {
        Write-Host "Warning: Windows marked $exe as downloaded, so SmartScreen may block it. Run Unblock-File '$exe' if it won't start." -ForegroundColor Yellow
    }
    $drive = Get-PSDrive -Name ([IO.Path]::GetPathRoot((Join-Path $DataDir 'x'))[0]) -ErrorAction SilentlyContinue
    if ($drive -and $drive.Free -lt 1GB) {
        Write-Host ("Warning: only {0:N1} GB is free on {1}:, where the data is kept." -f ($drive.Free / 1GB), $drive.Name) -ForegroundColor Yellow
    }
    if (Get-Service -Name LoggingCampAgent -ErrorAction SilentlyContinue) {
        Write-Host 'Note: the agent runs as the LoggingCampAgent service, so no second agent will be started.'
    }
    $true
}
