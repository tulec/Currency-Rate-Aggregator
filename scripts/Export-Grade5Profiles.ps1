[CmdletBinding()]
param(
    [ValidatePattern('^\d+(\.\d+)?s$')][string]$RefreshRatesBenchtime = '3s',
    [ValidatePattern('^\d+(\.\d+)?s$')][string]$CacheBenchtime = '1s'
)
& (Join-Path $PSScriptRoot 'Export-Grade4Profiles.ps1') -Grade 5 -RefreshRatesBenchtime $RefreshRatesBenchtime -CacheBenchtime $CacheBenchtime
