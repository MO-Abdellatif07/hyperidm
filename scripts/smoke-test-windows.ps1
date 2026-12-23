param(
    [string]$BinaryPath = "dist\HyperIDM.exe",
    [string]$ExpectedVersion = ""
)

$ErrorActionPreference = "Stop"

if (-not (Test-Path $BinaryPath)) {
    throw "Binary not found: $BinaryPath"
}

$listener = [System.Net.Sockets.TcpListener]::new([System.Net.IPAddress]::Loopback, 0)
$listener.Start()
$port = $listener.LocalEndpoint.Port
$listener.Stop()

$dataDir = Join-Path $env:TEMP ("hyperidm-smoke-" + [guid]::NewGuid().ToString("N"))
New-Item -ItemType Directory -Force -Path $dataDir | Out-Null

$proc = Start-Process -FilePath $BinaryPath -ArgumentList @("--headless", "--port", "$port", "--data-dir", $dataDir) -PassThru -WindowStyle Hidden
$baseUrl = "http://127.0.0.1:$port"

try {
    $health = $null
    $deadline = (Get-Date).AddSeconds(15)
    while ((Get-Date) -lt $deadline) {
        if ($proc.HasExited) {
            throw "HyperIDM exited prematurely with code $($proc.ExitCode)"
        }
        try {
            $health = Invoke-RestMethod -Uri "$baseUrl/api/health" -Method Get -TimeoutSec 2
            break
        } catch {
            Start-Sleep -Milliseconds 250
        }
    }
    if (-not $health) {
        throw "Timed out waiting for $baseUrl/api/health"
    }
    if ($health.ok -ne $true -or $health.app -ne "HyperIDM") {
        throw "Unexpected health payload: $($health | ConvertTo-Json -Compress)"
    }
    if ($ExpectedVersion -and $health.version -ne $ExpectedVersion) {
        throw "Health version mismatch: got '$($health.version)', want '$ExpectedVersion'"
    }

    $uiResp = Invoke-WebRequest -Uri "$baseUrl/" -Method Get -UseBasicParsing -TimeoutSec 5
    if ($uiResp.StatusCode -ne 200 -or $uiResp.Content -notmatch "HyperIDM") {
        throw "Embedded UI check failed (status=$($uiResp.StatusCode))"
    }

    $state = Invoke-RestMethod -Uri "$baseUrl/api/state" -Method Get -TimeoutSec 5
    if ($state.settings.closeToTray -ne $true) {
        throw "Expected default settings.closeToTray to be true"
    }
    if ($state.settings.autoCheckUpdates -ne $true) {
        throw "Expected default settings.autoCheckUpdates to be true"
    }
    if ($state.queues.Count -lt 2) {
        throw "Expected at least 2 default queues, got $($state.queues.Count)"
    }

    $updates = Invoke-RestMethod -Uri "$baseUrl/api/updates" -Method Get -TimeoutSec 5
    if (-not $updates.currentVersion) {
        throw "Expected non-empty updates.currentVersion"
    }

    $plBody = @{
        playlistTitle = "Smoke Test Playlist"
        formatId      = "height:720"
        createSubdir  = $true
        prefixIndex   = $true
        startQueue    = $false
        items         = @(
            @{ index = 1; url = "https://www.youtube.com/watch?v=smoke1"; title = "Smoke One"; durationSec = 30 },
            @{ index = 2; url = "https://www.youtube.com/watch?v=smoke2"; title = "Smoke Two"; durationSec = 45 }
        )
    } | ConvertTo-Json -Depth 5

    $plResp = Invoke-RestMethod -Uri "$baseUrl/api/downloads/playlist" -Method Post -ContentType "application/json" -Body $plBody -TimeoutSec 10
    if ($plResp.count -ne 2) {
        throw "Expected 2 queued playlist tasks, got $($plResp.count)"
    }
    foreach ($task in $plResp.added) {
        Invoke-RestMethod -Uri "$baseUrl/api/downloads/$($task.id)?deleteFile=true" -Method Delete -TimeoutSec 5 | Out-Null
    }

    Invoke-RestMethod -Uri "$baseUrl/api/app/shutdown" -Method Post -ContentType "application/json" -Body "{}" -TimeoutSec 5 | Out-Null
    if (-not $proc.WaitForExit(10000)) {
        throw "HyperIDM did not exit cleanly within 10s after /api/app/shutdown"
    }
    if ($proc.ExitCode -ne 0) {
        throw "HyperIDM exited with non-zero exit code $($proc.ExitCode)"
    }

    $stateFile = Join-Path $dataDir "state.json"
    if (-not (Test-Path $stateFile)) {
        throw "Expected persisted state.json at $stateFile"
    }

    Write-Host "Windows headless smoke test PASSED (version=$($health.version), port=$port)"
}
finally {
    if ($proc -and -not $proc.HasExited) {
        Stop-Process -Id $proc.Id -Force -ErrorAction SilentlyContinue
    }
    if (Test-Path $dataDir) {
        Remove-Item -Path $dataDir -Recurse -Force -ErrorAction SilentlyContinue
    }
}
