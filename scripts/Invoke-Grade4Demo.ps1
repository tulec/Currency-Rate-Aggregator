[CmdletBinding()]
param([switch]$SkipBuild)

$ErrorActionPreference = 'Stop'
$projectRoot = Split-Path $PSScriptRoot -Parent
$runID = [Guid]::NewGuid().ToString('N')
$reportDir = Join-Path $projectRoot ".tmp/grade4-demo/$runID"
$compose = @('compose', '-f', 'docker-compose.yml', '-f', 'docker-compose.kafka.yml', '-f', 'docker-compose.demo.yml')
New-Item -ItemType Directory -Force $reportDir | Out-Null

function Invoke-Docker {
    param([string[]]$DockerArgs, [string]$InputText)
    if ($PSBoundParameters.ContainsKey('InputText')) {
        $result = $InputText | & docker @DockerArgs
    } else {
        $result = & docker @DockerArgs
    }
    if ($LASTEXITCODE -ne 0) { throw "docker failed ($LASTEXITCODE): $($DockerArgs -join ' ')" }
    return ($result -join "`n")
}

function Save-Evidence {
    param([string]$Name, [string]$Value)
    [IO.File]::WriteAllText((Join-Path $reportDir $Name), $Value, [Text.UTF8Encoding]::new($false))
}

function Get-Offsets {
    $raw = Invoke-Docker -DockerArgs ($compose + @('exec', '-T', 'kafka', '/opt/kafka/bin/kafka-consumer-groups.sh', '--bootstrap-server', 'kafka:19092', '--group', 'currency-history', '--describe'))
    $rows = @(
        foreach ($line in ($raw -split "`n")) {
            $fields = $line.Trim() -split '\s+'
            if ($fields.Count -ge 9 -and $fields[0] -eq 'currency-history' -and $fields[1] -eq 'currency-rates' -and $fields[3] -match '^(\d+|-)$' -and $fields[4] -match '^\d+$') {
                # Fresh partitions may have no committed offset yet ('-').
                $offset = if ($fields[3] -eq '-') { 0L } else { [long]$fields[3] }
                $lag = if ($fields[5] -match '^\d+$') { [long]$fields[5] } else { [long]$fields[4] - $offset }
                [PSCustomObject]@{ Partition = [int]$fields[2]; Offset = $offset; Lag = $lag; Consumer = $fields[6] }
            }
        }
    )
    return [PSCustomObject]@{ Raw = $raw; Rows = $rows }
}

Push-Location $projectRoot
try {
    Write-Host 'Starting application, Kafka, PostgreSQL and two consumer processes...'
    $startArgs = $compose + @('up', '-d', '--scale', 'consumer=2')
    if (-not $SkipBuild) { $startArgs += '--build' }
    $startArgs += @('postgres', 'kafka', 'kafka-init', 'app', 'consumer')
    Save-Evidence 'compose-start.txt' (Invoke-Docker -DockerArgs $startArgs)

    $deadline = [DateTime]::UtcNow.AddSeconds(90)
    do {
        $before = Get-Offsets
        $members = @($before.Rows.Consumer | Where-Object { $_ -ne '-' } | Sort-Object -Unique)
        if ($before.Rows.Count -eq 3 -and $members.Count -eq 2) { break }
        if ([DateTime]::UtcNow -gt $deadline) { throw 'Two consumers did not acquire all three partitions.' }
        Start-Sleep -Seconds 1
    } while ($true)
    Save-Evidence 'offsets-before.txt' $before.Raw
    Save-Evidence 'members.txt' (Invoke-Docker -DockerArgs ($compose + @('exec', '-T', 'kafka', '/opt/kafka/bin/kafka-consumer-groups.sh', '--bootstrap-server', 'kafka:19092', '--group', 'currency-history', '--describe', '--members', '--verbose')))

    Write-Host 'Checking HTTP -> Kafka -> PostgreSQL history...'
    # The demo overlay sets CACHE_TTL=1s. Force a fresh HTTP source fetch.
    Start-Sleep -Milliseconds 1100
    $rates = Invoke-RestMethod 'http://localhost:8080/rates?currency=USD' -TimeoutSec 10
    Save-Evidence 'rates.json' ($rates | ConvertTo-Json -Depth 12)
    if (@($rates.data.sources).Count -ne 2) { throw 'Expected two healthy mock sources.' }
    $deadline = [DateTime]::UtcNow.AddSeconds(30)
    do {
        $history = Invoke-RestMethod 'http://localhost:8080/rates/history?currency=USD&limit=50' -TimeoutSec 10
        $matched = 0
        foreach ($source in $rates.data.sources) {
            # PowerShell versions differ: JSON timestamps can be strings or DateTime.
            # Casting directly preserves fractional seconds in either representation.
            $sourceTime = [DateTimeOffset]$source.fetched_at
            $found = @($history.data | Where-Object {
                $_.bank -eq $source.bank -and $_.buy -eq $source.buy -and $_.sell -eq $source.sell -and
                [Math]::Abs(([DateTimeOffset]$_.fetched_at - $sourceTime).TotalMilliseconds) -lt 1
            })
            if ($found.Count -gt 0) { $matched++ }
        }
        if ($matched -eq 2) { break }
        if ([DateTime]::UtcNow -gt $deadline) { throw 'Fresh HTTP rates did not reach PostgreSQL history.' }
        Start-Sleep -Seconds 1
    } while ($true)
    Save-Evidence 'history.json' ($history | ConvertTo-Json -Depth 12)

    Write-Host 'Delivering one event 60 times with different partition keys...'
    $eventID = "demo-$runID"
    $bank = "Demo-$runID"
    $event = @{ id = $eventID; rates = @(@{ currency = 'USD'; buy = 90; sell = 91; bank = $bank; fetched_at = [DateTime]::UtcNow.ToString('o') }) } | ConvertTo-Json -Depth 6 -Compress
    $lines = 1..60 | ForEach-Object { "${runID}-$_`t$event" }
    Invoke-Docker -DockerArgs ($compose + @('exec', '-T', 'kafka', '/opt/kafka/bin/kafka-console-producer.sh', '--bootstrap-server', 'kafka:19092', '--topic', 'currency-rates', '--property', 'parse.key=true')) -InputText ($lines -join "`n") | Out-Null
    Save-Evidence 'replayed-event.json' $event
    $deadline = [DateTime]::UtcNow.AddSeconds(45)
    do {
        $after = Get-Offsets
        $advanced = @($after.Rows | Where-Object {
            $row = $_
            $previous = @($before.Rows | Where-Object { $_.Partition -eq $row.Partition })
            $previous.Count -eq 1 -and $row.Offset -gt $previous[0].Offset
        })
        if ($after.Rows.Count -eq 3 -and $advanced.Count -eq 3 -and @($after.Rows | Where-Object { $_.Lag -ne 0 }).Count -eq 0) { break }
        if ([DateTime]::UtcNow -gt $deadline) { throw 'Both consumers did not finish processing the demonstration messages.' }
        Start-Sleep -Seconds 1
    } while ($true)
    Save-Evidence 'offsets-after.txt' $after.Raw
    if (@($advanced.Consumer | Sort-Object -Unique).Count -ne 2) { throw 'Expected progress from both consumer processes.' }
    $rowCount = Invoke-Docker -DockerArgs ($compose + @('exec', '-T', 'postgres', 'psql', '-U', 'currency', '-d', 'currency_rates', '-At', '-c', "SELECT COUNT(*) FROM rates WHERE bank = '$bank'"))
    $markerCount = Invoke-Docker -DockerArgs ($compose + @('exec', '-T', 'postgres', 'psql', '-U', 'currency', '-d', 'currency_rates', '-At', '-c', "SELECT COUNT(*) FROM processed_rate_events WHERE event_id = '$eventID'"))
    if ([int]$rowCount -ne 1 -or [int]$markerCount -ne 1) { throw "Duplicate business effect: rows=$rowCount markers=$markerCount" }
    Save-Evidence 'summary.json' (@{
        run_id = $runID; checked_at = [DateTimeOffset]::Now.ToString('o'); http_history_sources = $matched
        consumers_with_progress = 2; partitions_with_progress = $advanced.Count; group_lag = 0
        replayed_event_id = $eventID; deliveries = 60; history_rows = [int]$rowCount; processed_markers = [int]$markerCount
    } | ConvertTo-Json)
    Save-Evidence 'compose-ps.json' (Invoke-Docker -DockerArgs ($compose + @('ps', '--format', 'json')))
    Write-Host "PASS: two consumers, three partitions, HTTP history, 60 deliveries -> one row."
    Write-Host "Evidence: $reportDir"
    Write-Host 'Services remain running. The demonstration adds one identifiable Demo-* history row.'
} finally {
    Pop-Location
}
