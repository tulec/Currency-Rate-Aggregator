[CmdletBinding()]
param(
    [ValidatePattern('^\d+(\.\d+)?s$')]
    [string]$RefreshRatesBenchtime = '3s',
    [ValidatePattern('^\d+(\.\d+)?s$')]
    [string]$CacheBenchtime = '1s',
    [ValidateSet('4', '5')][string]$Grade = '4'
)

$ErrorActionPreference = 'Stop'
$repoRoot = Split-Path -Parent $PSScriptRoot
$timestamp = [DateTime]::UtcNow.ToString('yyyyMMddTHHmmssfffZ')
$workRoot = Join-Path $repoRoot '.tmp'
$originalLocation = Get-Location
$hadGoCache = Test-Path Env:GOCACHE
$originalGoCache = $env:GOCACHE
$bundleRoot = Join-Path $workRoot "grade$Grade-profile-bundles"
$stageRoot = Join-Path $workRoot "grade$Grade-profiles-$timestamp"
$bundlePath = Join-Path $bundleRoot "grade$Grade-profiles-$timestamp.zip"

try {
Set-Location -LiteralPath $repoRoot
$env:GOCACHE = Join-Path $repoRoot '.gocache'

New-Item -ItemType Directory -Force -Path $stageRoot, $bundleRoot | Out-Null
$profilesDir = Join-Path $stageRoot 'profiles'
$benchmarksDir = Join-Path $stageRoot 'benchmarks'
$metadataDir = Join-Path $stageRoot 'metadata'
$binDir = Join-Path $stageRoot 'bin'
New-Item -ItemType Directory -Force -Path $profilesDir, $benchmarksDir, $metadataDir, $binDir | Out-Null

function Invoke-NativeLog {
    param(
        [Parameter(Mandatory)] [string]$Executable,
        [Parameter(Mandatory)] [string[]]$Arguments,
        [Parameter(Mandatory)] [string]$LogPath
    )

    Write-Host "Running: $Executable $($Arguments -join ' ')"
    & $Executable @Arguments 2>&1 | Tee-Object -FilePath $LogPath | ForEach-Object { Write-Host $_ }
    if ($LASTEXITCODE -ne 0) {
        throw "Command failed with exit code $LASTEXITCODE. See $LogPath"
    }
}

Invoke-NativeLog -Executable 'go' -Arguments @('version') -LogPath (Join-Path $metadataDir 'go-version.txt')
Invoke-NativeLog -Executable 'go' -Arguments @('env', 'GOOS', 'GOARCH', 'GOVERSION') -LogPath (Join-Path $metadataDir 'go-env.txt')
$goOS = (& go env GOOS).Trim()
if ($LASTEXITCODE -ne 0) {
    throw "Could not read GOOS from go env (exit code $LASTEXITCODE)."
}
$binaryName = if ($goOS -eq 'windows') { 'service-profile.test.exe' } else { 'service-profile.test' }
$testBinary = Join-Path $binDir $binaryName

$hostLines = @(
    "Captured UTC: $([DateTime]::UtcNow.ToString('o'))",
    "OS: $([Environment]::OSVersion.VersionString)",
    "PowerShell: $($PSVersionTable.PSVersion)",
    "Logical processors: $([Environment]::ProcessorCount)",
    "GOMAXPROCS environment: $(if ($env:GOMAXPROCS) { $env:GOMAXPROCS } else { '(default)' })"
)
try {
    $processor = Get-CimInstance -ClassName Win32_Processor | Select-Object -First 1
    if ($processor) {
        $hostLines += "Processor: $($processor.Name)"
        $hostLines += "Processor logical processors: $($processor.NumberOfLogicalProcessors)"
    }
} catch {
    $hostLines += "Processor details unavailable: $($_.Exception.Message)"
}
$hostLines | Set-Content -Path (Join-Path $metadataDir 'host.txt') -Encoding utf8
"GOCACHE=$env:GOCACHE" | Set-Content -Path (Join-Path $metadataDir 'environment.txt') -Encoding utf8

Invoke-NativeLog -Executable 'go' -Arguments @('test', '-c', '-o', $testBinary, './internal/service') -LogPath (Join-Path $benchmarksDir 'build-service-test.log')

$cpuProfile = Join-Path $profilesDir 'refresh-rates.cpu.pprof'
$memoryProfile = Join-Path $profilesDir 'refresh-rates.memory.pprof'
Invoke-NativeLog -Executable $testBinary -Arguments @(
    '-test.run=^$',
    '-test.bench=^BenchmarkRefreshRates$',
    '-test.benchmem',
    "-test.benchtime=$RefreshRatesBenchtime",
    "-test.cpuprofile=$cpuProfile",
    "-test.memprofile=$memoryProfile"
) -LogPath (Join-Path $benchmarksDir 'refresh-rates.log')

Invoke-NativeLog -Executable 'go' -Arguments @(
    'test', './internal/cache', '-run', '^$', '-bench', '^BenchmarkTTLCacheGet$',
    '-benchmem', "-benchtime=$CacheBenchtime"
) -LogPath (Join-Path $benchmarksDir 'ttl-cache.log')

Invoke-NativeLog -Executable 'go' -Arguments @(
    'tool', 'pprof', '-top', '-nodecount=20', $testBinary, $cpuProfile
) -LogPath (Join-Path $profilesDir 'refresh-rates.cpu-top.txt')
Invoke-NativeLog -Executable 'go' -Arguments @(
    'tool', 'pprof', '-top', '-alloc_space', '-nodecount=20', $testBinary, $memoryProfile
) -LogPath (Join-Path $profilesDir 'refresh-rates.memory-alloc-space-top.txt')
Invoke-NativeLog -Executable 'go' -Arguments @(
    'tool', 'pprof', '-alloc_space', '-list', 'Aggregator.*fetchFreshRates', $testBinary, $memoryProfile
) -LogPath (Join-Path $profilesDir 'refresh-rates.memory-source.txt')

$readme = @'
# Grade __GRADE__ profile bundle

This bundle was generated on {GeneratedAt} UTC. It contains the benchmark output, Go/host metadata, CPU and memory profiles, and the exact service test binary used to generate those profiles.

## Workloads

- `BenchmarkRefreshRates` runs in parallel against two healthy local mock banks and one failing mock bank. It bypasses the cache and makes no network requests. Fixture construction is outside the timed benchmark loop.
- `BenchmarkTTLCacheGet` measures reads from a prepared TTL cache. Cache setup is outside the timed benchmark loop.
- Benchmark durations: RefreshRates `{RefreshRatesBenchtime}`; TTL cache `{CacheBenchtime}`.

## Results

See `benchmarks/refresh-rates.log` and `benchmarks/ttl-cache.log` for `ns/op`, `B/op`, and `allocs/op`. See the `profiles/*top.txt` files for the CPU and memory allocation summaries. These numbers describe this host and benchmark configuration; they are not production latency estimates.

## Reproduce / inspect

From the repository root, run `./scripts/Export-Grade4Profiles.ps1 -Grade __GRADE__`. Optional durations can be set with `-RefreshRatesBenchtime 5s -CacheBenchtime 2s`.

Use the bundled matching test binary when opening a profile, for example:

```powershell
go tool pprof ./bin/{BinaryName} ./profiles/refresh-rates.cpu.pprof
go tool pprof -top -alloc_space ./bin/{BinaryName} ./profiles/refresh-rates.memory.pprof
```

Profile symbol tables and file paths are specific to the build host. Keep `bin/{BinaryName}` beside the profiles; a separately rebuilt binary may not symbolize these profile samples correctly.
'@
$readme = $readme.Replace('__GRADE__', $Grade)
$readme = $readme.Replace('{GeneratedAt}', [DateTime]::UtcNow.ToString('yyyy-MM-dd HH:mm:ss'))
$readme = $readme.Replace('{RefreshRatesBenchtime}', $RefreshRatesBenchtime)
$readme = $readme.Replace('{CacheBenchtime}', $CacheBenchtime)
$readme = $readme.Replace('{BinaryName}', $binaryName)
$readme | Set-Content -Path (Join-Path $stageRoot 'README.md') -Encoding utf8

if (Test-Path -LiteralPath $bundlePath) {
    throw "Refusing to overwrite existing bundle: $bundlePath"
}
Compress-Archive -Path (Join-Path $stageRoot '*') -DestinationPath $bundlePath -CompressionLevel Optimal

$archive = [System.IO.Compression.ZipFile]::OpenRead($bundlePath)
try {
    $entryNames = @($archive.Entries | ForEach-Object { $_.FullName })
    foreach ($required in @(
        "bin/$binaryName",
        'profiles/refresh-rates.cpu.pprof',
        'profiles/refresh-rates.memory.pprof',
        'profiles/refresh-rates.cpu-top.txt',
        'profiles/refresh-rates.memory-alloc-space-top.txt',
        'benchmarks/refresh-rates.log',
        'benchmarks/ttl-cache.log',
        'metadata/go-version.txt',
        'metadata/host.txt',
        'README.md'
    )) {
        if ($entryNames -notcontains $required) {
            throw "Archive is missing required entry: $required"
        }
    }
} finally {
    $archive.Dispose()
}

Write-Host "Bundle created: $bundlePath"
Write-Output $bundlePath
} finally {
    Set-Location -LiteralPath $originalLocation.Path
    if ($hadGoCache) {
        $env:GOCACHE = $originalGoCache
    } else {
        Remove-Item Env:GOCACHE -ErrorAction SilentlyContinue
    }
}
