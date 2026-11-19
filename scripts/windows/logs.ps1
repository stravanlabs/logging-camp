# Log file housekeeping for the Windows wrapper. Loaded by ..\loggingcamp.ps1.

# Move a log that has grown past $MaxMB to <name>.1 (replacing the last one), so
# the agent's output can't fill the disk. Call it while nothing writes to the
# file, such as just before the agent starts.
function Invoke-LogRotation([string]$Path, [int]$MaxMB = 5) {
    if (-not (Test-Path $Path)) { return }
    if ((Get-Item $Path).Length -le ($MaxMB * 1MB)) { return }
    Remove-Item "$Path.1" -Force -ErrorAction SilentlyContinue
    Move-Item $Path "$Path.1" -Force
}
