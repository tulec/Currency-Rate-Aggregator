[CmdletBinding()]
param(
    [ValidatePattern('^\d+(ms|s)$')][string]$Benchtime = '500ms',
    [ValidateRange(1, 10)][int]$Repeats = 3
)
$ErrorActionPreference = 'Stop'
$repoRoot = Split-Path $PSScriptRoot -Parent
$outputDir = Join-Path $repoRoot ('.tmp/grade5-experiment/' + [DateTimeOffset]::Now.ToString('yyyyMMdd-HHmmss'))
$previousCache = $env:GOCACHE
Push-Location $repoRoot
try {
    $env:GOCACHE = Join-Path $repoRoot '.gocache'
    New-Item -ItemType Directory -Force $outputDir | Out-Null
    $goOS = (& go env GOOS).Trim()
    if ($LASTEXITCODE -ne 0) { throw 'go env failed' }
    $binary = Join-Path $outputDir $(if ($goOS -eq 'windows') { 'scheduler.test.exe' } else { 'scheduler.test' })
    & go test -c -o $binary ./internal/service
    if ($LASTEXITCODE -ne 0) { throw 'Build experiment binary failed' }
    @((& go version), (& go env GOOS GOARCH), "Logical CPUs: $([Environment]::ProcessorCount)", "Repeats: $Repeats", "Benchtime: $Benchtime", 'Offered concurrency: 8 requests; source count: 8') | Set-Content (Join-Path $outputDir 'environment.txt') -Encoding utf8
    & $binary '-test.run=^$' '-test.bench=^BenchmarkSchedulerExperiment$' '-test.benchmem' "-test.benchtime=$Benchtime" "-test.count=$Repeats" | Tee-Object -FilePath (Join-Path $outputDir 'raw.log') | ForEach-Object { Write-Host $_ }
    if ($LASTEXITCODE -ne 0) { throw 'Experiment failed' }
    $measurements = @(
        foreach ($line in Get-Content (Join-Path $outputDir 'raw.log')) {
            if ($line -match '^BenchmarkSchedulerExperiment/(cpu|io)/P(\d+)/W(\d+)(?:-\d+)?\s+(\d+)\s+(.+)$') {
                $row = [ordered]@{ Workload=$Matches[1]; Procs=[int]$Matches[2]; Workers=[int]$Matches[3]; Iterations=[long]$Matches[4] }
                $tokens = $Matches[5] -split '\s+'
                for ($i=0; $i -lt $tokens.Count-1; $i+=2) { $row[$tokens[$i+1]] = [double]::Parse($tokens[$i], [Globalization.CultureInfo]::InvariantCulture) }
                [PSCustomObject]$row
            }
        }
    )
    if ($measurements.Count -ne 32*$Repeats) { throw "Expected $(32*$Repeats) samples, got $($measurements.Count)" }
    $measurements | Export-Csv -Path (Join-Path $outputDir 'samples.csv') -NoTypeInformation -Encoding utf8
    function Get-Median([double[]]$Values) {
        $sorted = @($Values | Sort-Object)
        $middle = [int][Math]::Floor($sorted.Count/2)
        if ($sorted.Count%2) { return $sorted[$middle] }
        return ($sorted[$middle-1]+$sorted[$middle])/2
    }
    $summary = @(
        foreach ($group in ($measurements | Group-Object Workload,Procs,Workers)) {
            $first = $group.Group[0]
            [PSCustomObject]@{
                Workload=$first.Workload; Procs=$first.Procs; Workers=$first.Workers
                RequestsPerSecond=Get-Median $group.Group.'requests/s'
                NsPerOp=Get-Median $group.Group.'ns/op'
                BytesPerOp=Get-Median $group.Group.'B/op'
                AllocsPerOp=Get-Median $group.Group.'allocs/op'
            }
        }
    )
    $summary | Export-Csv -Path (Join-Path $outputDir 'summary.csv') -NoTypeInformation -Encoding utf8
    $markdown = @('# Scheduler experiment', '', "Median of $Repeats runs, $Benchtime per case; 8 concurrent requests, 8 sources.", '', '| Workload | GOMAXPROCS | Workers | requests/s | ns/op | B/op | allocs/op |', '| --- | ---: | ---: | ---: | ---: | ---: | ---: |')
    foreach ($row in $summary) {
        $markdown += [string]::Format([Globalization.CultureInfo]::InvariantCulture, '| {0} | {1} | {2} | {3:F1} | {4:F0} | {5:F0} | {6:F0} |', $row.Workload,$row.Procs,$row.Workers,$row.RequestsPerSecond,$row.NsPerOp,$row.BytesPerOp,$row.AllocsPerOp)
    }
    $markdown | Set-Content (Join-Path $outputDir 'results.md') -Encoding utf8
    Write-Host "Experiment saved: $outputDir"
    Write-Output $outputDir
} finally {
    $env:GOCACHE = $previousCache
    Pop-Location
}
