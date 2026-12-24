# Publishes the Docker Compose demo stack through a Cloudflare Quick Tunnel.
# Quick Tunnels require no Cloudflare account, but the URL is temporary and
# changes every time cloudflared is restarted.
#
# Start:  .\scripts\demo-up.ps1
# Local only (no tunnel): .\scripts\demo-up.ps1 -NoTunnel -Port 18081

param(
    [int]$Port = 18080,
    [switch]$NoTunnel
)

$ErrorActionPreference = 'Stop'
$repoRoot = Split-Path -Parent $PSScriptRoot

if (-not (Get-Command docker -ErrorAction SilentlyContinue)) {
    throw 'Docker is required. Install Docker Desktop and make sure the docker CLI is on PATH.'
}

$env:APP_PORT = "$Port"
Push-Location $repoRoot
try {
    Write-Host "Building and starting the EcoLedger demo stack on port $Port ..."
    docker compose -f docker-compose.demo.yml up -d --build
    if ($LASTEXITCODE -ne 0) { throw 'docker compose failed.' }

    $healthUrl = "http://localhost:$Port/health"
    $ready = $false
    for ($i = 0; $i -lt 60; $i++) {
        try {
            $resp = Invoke-WebRequest -Uri $healthUrl -UseBasicParsing -TimeoutSec 3
            if ($resp.StatusCode -eq 200) { $ready = $true; break }
        } catch { }
        Start-Sleep -Seconds 2
    }
    if (-not $ready) { throw "App did not become healthy at $healthUrl." }

    Write-Host ''
    Write-Host "Local demo:  http://localhost:$Port"
    Write-Host 'Demo login:  demo@ecoledger.local / ecoledger2026'
    Write-Host ''

    if ($NoTunnel) { return }

    $cloudflaredCmd = Get-Command cloudflared -ErrorAction SilentlyContinue
    $cloudflared = if ($cloudflaredCmd) {
        $cloudflaredCmd.Source
    } else {
        Join-Path $env:LOCALAPPDATA 'Programs\cloudflared\cloudflared.exe'
    }

    if (-not (Test-Path $cloudflared)) {
        $dir = Split-Path -Parent $cloudflared
        New-Item -ItemType Directory -Force -Path $dir | Out-Null
        Write-Host 'Downloading cloudflared ...'
        Invoke-WebRequest -Uri 'https://github.com/cloudflare/cloudflared/releases/latest/download/cloudflared-windows-amd64.exe' -OutFile $cloudflared
    }

    $logDir = Join-Path $env:TEMP 'ecoledger-tunnel'
    New-Item -ItemType Directory -Force -Path $logDir | Out-Null
    $logFile = Join-Path $logDir "tunnel-$Port.log"
    Remove-Item $logFile -ErrorAction SilentlyContinue

    Start-Process -FilePath $cloudflared `
        -ArgumentList @('tunnel', '--no-autoupdate', '--url', "http://localhost:$Port", '--logfile', $logFile) `
        -WindowStyle Hidden | Out-Null

    $publicUrl = $null
    for ($i = 0; $i -lt 45; $i++) {
        Start-Sleep -Seconds 1
        if (Test-Path $logFile) {
            $match = Select-String -Path $logFile -Pattern 'https://[a-z0-9-]+\.trycloudflare\.com' -ErrorAction SilentlyContinue |
                Select-Object -First 1
            if ($match) { $publicUrl = $match.Matches[0].Value; break }
        }
    }

    if ($publicUrl) {
        Write-Host "Public demo URL: $publicUrl"
        Write-Host 'DNS can take a minute. Keep this computer awake and Docker running while sharing the link.'
    } else {
        Write-Warning "cloudflared started but no URL was found in $logFile yet. Check the log file."
    }
} finally {
    Pop-Location
}
