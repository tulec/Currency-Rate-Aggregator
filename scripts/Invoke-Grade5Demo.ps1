[CmdletBinding()]
param([switch]$SkipBuild)

$ErrorActionPreference = 'Stop'
$projectRoot = Split-Path $PSScriptRoot -Parent
$runID = [Guid]::NewGuid().ToString('N')
$eventID = "grade5-$runID"
$bank = "Demo5-$runID"
$reportDir = Join-Path $projectRoot ".tmp/grade5-demo/$runID"
$compose = @('compose', '-f', 'docker-compose.yml', '-f', 'docker-compose.kafka.yml', '-f', 'docker-compose.demo.yml')
$invalidEvent = @{ id = $eventID; rates = @() } | ConvertTo-Json -Depth 6 -Compress
$invalidEventPath = Join-Path $reportDir 'invalid-event.json'
$correctedEventPath = Join-Path $reportDir 'corrected-event.json'
$containerPayloadPath = "/tmp/grade5-$runID.json"
New-Item -ItemType Directory -Force -Path $reportDir | Out-Null

function Invoke-Docker {
    param([Parameter(Mandatory)] [string[]]$DockerArgs, [string]$InputText)
    if ($PSBoundParameters.ContainsKey('InputText')) {
        $output = $InputText | & docker @DockerArgs 2>&1
    } else {
        $output = & docker @DockerArgs 2>&1
    }
    if ($LASTEXITCODE -ne 0) {
        throw "docker failed ($LASTEXITCODE): $($DockerArgs -join ' ')"
    }
    return (($output | ForEach-Object { [string]$_ }) -join "`n").Trim()
}

function Save-Evidence {
    param([Parameter(Mandatory)] [string]$Name, [Parameter(Mandatory)] [AllowEmptyString()] [string]$Value)
    [IO.File]::WriteAllText((Join-Path $reportDir $Name), $Value, [Text.UTF8Encoding]::new($false))
}

function Get-DLQEndOffsets {
    $raw = Invoke-Docker -DockerArgs ($compose + @(
        'exec', '-T', 'kafka', '/opt/kafka/bin/kafka-get-offsets.sh',
        '--bootstrap-server', 'kafka:19092', '--topic', 'currency-rates.dlq', '--time', '-1'
    ))
    $offsets = @{}
    foreach ($line in ($raw -split "`n")) {
        if ($line.Trim() -match '^currency-rates\.dlq:(\d+):(\d+)$') {
            $offsets[[int]$Matches[1]] = [long]$Matches[2]
        }
    }
    if ($offsets.Count -eq 0) { throw "Could not parse DLQ end offsets: $raw" }
    return [PSCustomObject]@{ Raw = $raw; Offsets = $offsets }
}

function Get-GroupOffsets {
    $raw = Invoke-Docker -DockerArgs ($compose + @(
        'exec', '-T', 'kafka', '/opt/kafka/bin/kafka-consumer-groups.sh',
        '--bootstrap-server', 'kafka:19092', '--group', 'currency-history', '--describe'
    ))
    $rows = @(
        foreach ($line in ($raw -split "`n")) {
            $fields = $line.Trim() -split '\s+'
            if ($fields.Count -ge 9 -and $fields[0] -eq 'currency-history' -and $fields[1] -eq 'currency-rates' -and $fields[2] -match '^\d+$') {
                [PSCustomObject]@{
                    Partition = [int]$fields[2]
                    CurrentOffset = if ($fields[3] -match '^\d+$') { [long]$fields[3] } else { 0L }
                    EndOffset = if ($fields[4] -match '^\d+$') { [long]$fields[4] } else { 0L }
                    Lag = if ($fields[5] -match '^\d+$') { [long]$fields[5] } else { 0L }
                }
            }
        }
    )
    return [PSCustomObject]@{ Raw = $raw; Rows = $rows }
}

function Invoke-ReadDLQRecord {
    param([int]$Partition, [long]$Offset)
    return Invoke-Docker -DockerArgs ($compose + @(
        'exec', '-T', 'kafka', '/opt/kafka/bin/kafka-console-consumer.sh',
        '--bootstrap-server', 'kafka:19092', '--topic', 'currency-rates.dlq',
        '--partition', "$Partition", '--offset', "$Offset", '--max-messages', '1', '--timeout-ms', '10000'
    ))
}

function Get-DatabaseCount {
    param([string]$Query)
    $raw = Invoke-Docker -DockerArgs ($compose + @(
        'exec', '-T', 'postgres', 'psql', '-U', 'currency', '-d', 'currency_rates', '-At', '-c', $Query
    ))
    if ($raw -notmatch '^\s*\d+\s*$') { throw "Unexpected psql count output: $raw" }
    return [int]$raw.Trim()
}

Push-Location $projectRoot
try {
    Write-Host 'Running the Grade 4 proof first...'
    $grade4Script = Join-Path $projectRoot 'scripts/Invoke-Grade4Demo.ps1'
    $grade4Output = @()
    if ($SkipBuild) {
        $grade4Output = & $grade4Script -SkipBuild 2>&1
    } else {
        $grade4Output = & $grade4Script 2>&1
    }
    $grade4Text = ($grade4Output | ForEach-Object { [string]$_ }) -join "`n"
    Save-Evidence 'grade4-output.txt' $grade4Text
    Write-Host $grade4Text

    $before = Get-DLQEndOffsets
    Save-Evidence 'dlq-offsets-before.txt' $before.Raw
    [IO.File]::WriteAllText($invalidEventPath, $invalidEvent, [Text.UTF8Encoding]::new($false))
    Save-Evidence 'invalid-event.json' $invalidEvent

    Write-Host "Publishing invalid event $eventID to the main topic..."
    Invoke-Docker -DockerArgs ($compose + @(
        'exec', '-T', 'kafka', '/opt/kafka/bin/kafka-console-producer.sh',
        '--bootstrap-server', 'kafka:19092', '--topic', 'currency-rates'
    )) -InputText $invalidEvent | Out-Null

    $deadline = [DateTime]::UtcNow.AddSeconds(60)
    $record = $null
    $selectedPartition = -1
    $selectedOffset = -1L
    do {
        $after = Get-DLQEndOffsets
        foreach ($partition in @($after.Offsets.Keys | Sort-Object)) {
            $startOffset = if ($before.Offsets.ContainsKey([int]$partition)) { $before.Offsets[[int]$partition] } else { 0L }
            $endOffset = $after.Offsets[[int]$partition]
            for ($offset = $startOffset; $offset -lt $endOffset; $offset++) {
                $rawRecord = Invoke-ReadDLQRecord -Partition ([int]$partition) -Offset $offset
                foreach ($line in ($rawRecord -split "`n")) {
                    try { $candidate = $line | ConvertFrom-Json -ErrorAction Stop } catch { continue }
                    if (-not $candidate.value) { continue }
                    try {
                        $originalBytes = [Convert]::FromBase64String([string]$candidate.value)
                        $originalJSON = [Text.Encoding]::UTF8.GetString($originalBytes)
                        $originalEvent = $originalJSON | ConvertFrom-Json -ErrorAction Stop
                    } catch { continue }
                    if ($originalEvent.id -eq $eventID) {
                        $record = $candidate
                        $recordRaw = $line
                        $selectedPartition = [int]$partition
                        $selectedOffset = [long]$offset
                        $recordOriginalJSON = $originalJSON
                        break
                    }
                }
                if ($null -ne $record) { break }
            }
            if ($null -ne $record) { break }
        }
        if ($null -ne $record) { break }
        if ([DateTime]::UtcNow -gt $deadline) { throw "Timed out waiting for invalid event $eventID in the DLQ." }
        Start-Sleep -Seconds 1
    } while ($true)

    Save-Evidence 'dlq-record.json' $recordRaw
    Save-Evidence 'dlq-original-event.json' $recordOriginalJSON
    Save-Evidence 'dlq-failure.json' (@{
        id = $record.id; cause = $record.cause; source_topic = $record.topic
        source_partition = $record.partition; source_offset = $record.offset
        dlq_partition = $selectedPartition; dlq_offset = $selectedOffset
        original_payload_base64 = $record.value
    } | ConvertTo-Json -Depth 5)
    if ($record.topic -ne 'currency-rates' -or $record.cause -notmatch 'rate event|rate|empty|no rates') {
        throw "DLQ record had unexpected source/cause: topic=$($record.topic), cause=$($record.cause)"
    }
    if ($originalEvent.id -ne $eventID) { throw 'Decoded original payload ID did not match the sent event.' }

    $correctedEvent = @{
        id = $eventID
        rates = @(@{
            currency = 'USD'; bank = $bank; buy = 93.17; sell = 94.28
            fetched_at = [DateTimeOffset]::UtcNow.ToString('o')
        })
    } | ConvertTo-Json -Depth 6 -Compress
    [IO.File]::WriteAllText($correctedEventPath, $correctedEvent, [Text.UTF8Encoding]::new($false))
    Save-Evidence 'corrected-event.json' $correctedEvent

    Write-Host "Replaying DLQ partition $selectedPartition offset $selectedOffset twice with preserved ID $eventID..."
    $copyOutput = Invoke-Docker -DockerArgs ($compose + @('cp', $correctedEventPath, "consumer:$containerPayloadPath"))
    Save-Evidence 'copy-payload.txt' $copyOutput
    for ($attempt = 1; $attempt -le 2; $attempt++) {
        $replayOutput = Invoke-Docker -DockerArgs ($compose + @(
            'exec', '-T', '--index', '1', 'consumer', '/app/replay',
            '-topic', 'currency-rates.dlq', '-partition', "$selectedPartition",
            '-offset', "$selectedOffset", '-payload', $containerPayloadPath
        ))
        Save-Evidence "replay-$attempt.txt" $replayOutput
    }

    $queryRates = "SELECT COUNT(*) FROM rates WHERE bank = '$bank'"
    $queryMarkers = "SELECT COUNT(*) FROM processed_rate_events WHERE event_id = '$eventID'"
    $deadline = [DateTime]::UtcNow.AddSeconds(60)
    do {
        $rateCount = Get-DatabaseCount -Query $queryRates
        $markerCount = Get-DatabaseCount -Query $queryMarkers
        $groupOffsets = Get-GroupOffsets
        if ($rateCount -eq 1 -and $markerCount -eq 1 -and $groupOffsets.Rows.Count -eq 3 -and @($groupOffsets.Rows | Where-Object { $_.Lag -ne 0 }).Count -eq 0) { break }
        if ([DateTime]::UtcNow -gt $deadline) { throw "Replay did not converge: rate rows=$rateCount, markers=$markerCount, group lag rows=$(@($groupOffsets.Rows | Where-Object { $_.Lag -ne 0 }).Count)." }
        Start-Sleep -Seconds 1
    } while ($true)

    Save-Evidence 'group-offsets-after-replay.txt' $groupOffsets.Raw
    Save-Evidence 'summary.json' (@{
        run_id = $runID; checked_at = [DateTimeOffset]::Now.ToString('o')
        event_id = $eventID; demo_bank = $bank
        invalid_event_quarantined = $true; dlq_record_id = $record.id
        failure_cause = $record.cause; source_topic = $record.topic
        source_partition = $record.partition; source_offset = $record.offset
        dlq_partition = $selectedPartition; dlq_offset = $selectedOffset
        replay_attempts = 2; history_rows = $rateCount; processed_markers = $markerCount
        consumer_group_lag = 0
    } | ConvertTo-Json -Depth 6)
    Save-Evidence 'compose-ps.json' (Invoke-Docker -DockerArgs ($compose + @('ps', '--format', 'json')))
    Write-Host "PASS: event $eventID was quarantined, corrected and replayed twice with one database effect."
    Write-Host "Evidence: $reportDir"
    Write-Host 'Services remain running. One uniquely identified Demo5-* history row was added.'
} finally {
    Pop-Location
}
