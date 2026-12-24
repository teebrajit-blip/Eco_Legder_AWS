# Demo deployment: Docker + Cloudflare Quick Tunnel

The current hackathon demo is deployed as the single production container from the root `Dockerfile` plus PostgreSQL 16, exposed publicly through a **Cloudflare Quick Tunnel**. This path requires no AWS account or cloud credentials, while the AWS integrations in the application remain optional and env-gated.

> The Quick Tunnel URL is temporary: it works only while this computer, Docker, and the `cloudflared` process stay running. Restarting `cloudflared` produces a new random `trycloudflare.com` hostname. For a permanent AWS-hosted URL, see [AWS_DEPLOYMENT.md](AWS_DEPLOYMENT.md).

## Current live demo

| Item | Value |
| --- | --- |
| Public URL | https://arnold-gas-movements-heights.trycloudflare.com |
| Demo login | `demo@ecoledger.local` / `ecoledger2026` |
| Advisor mode | Local deterministic summary (Amazon Bedrock not configured in this demo) |
| Optional AWS exports/alerts/metrics | Disabled (S3, SNS, CloudWatch env vars unset) |

The demo database is preloaded with a sample upload and completed calculation run. To reproduce from an empty database, sign in, open **Upload & Quality**, upload `data/sample/batches.csv` and `data/sample/readings.csv`, then click **Run Calculation**.

## What runs

| Component | Image / build | Host port | Notes |
| --- | --- | --- | --- |
| `app` | Root `Dockerfile` | `APP_PORT` (default `18080`) → 8080 | Multi-stage image: Node builds the React SPA, Go builds the API; the Go binary serves both the SPA and `/api` from one origin |
| `postgres` | `postgres:16-alpine` | internal only | Data persisted in the named Docker volume `demo_postgres_data` |
| `cloudflared` | Cloudflare Quick Tunnel | outbound only | No Cloudflare account required; public HTTPS URL forwards to `http://localhost:18080` |

Migrations in `backend/migrations/` run automatically when the API starts. The default demo user is created on first start from `DEFAULT_USER_EMAIL` / `DEFAULT_USER_PASSWORD`.

## One-command start

Requirements: Docker Desktop with Compose v2 and PowerShell.

```powershell
# Build and start app + PostgreSQL, then open a public Quick Tunnel URL
.\scripts\demo-up.ps1

# Local-only stack without a public tunnel (useful for offline demos)
.\scripts\demo-up.ps1 -NoTunnel -Port 18081
```

The script waits for `GET /health` to return 200, prints the local URL and demo login, downloads `cloudflared.exe` to `%LOCALAPPDATA%\Programs\cloudflared` if necessary, starts the tunnel in the background, and prints the public `https://*.trycloudflare.com` URL. Cloudflare DNS can take a minute to resolve a new hostname.

Stop the stack with:

```powershell
docker compose -f docker-compose.demo.yml down
```

Add `-v` only if you also want to erase the demo database volume.

## Manual start

```powershell
# 1. Build and start the app and database
docker compose -f docker-compose.demo.yml up -d --build

# 2. Check health
curl.exe http://localhost:18080/health

# 3. Install cloudflared if not already present
New-Item -ItemType Directory -Force "$env:LOCALAPPDATA\Programs\cloudflared" | Out-Null
curl.exe -L --fail -o "$env:LOCALAPPDATA\Programs\cloudflared\cloudflared.exe" `
  "https://github.com/cloudflare/cloudflared/releases/latest/download/cloudflared-windows-amd64.exe"

# 4. Start the Quick Tunnel (leaves a log file for reading the URL)
$log = "$env:TEMP\ecoledger-tunnel\tunnel.log"
New-Item -ItemType Directory -Force (Split-Path $log) | Out-Null
Start-Process "$env:LOCALAPPDATA\Programs\cloudflared\cloudflared.exe" `
  -ArgumentList @('tunnel', '--no-autoupdate', '--url', 'http://localhost:18080', '--logfile', $log) `
  -WindowStyle Hidden
Select-String -Path $log -Pattern 'https://[a-z0-9-]+\.trycloudflare\.com' | Select-Object -First 1
```

## Optional AWS integrations

The demo works with the local fallback advisor and without any AWS services. To enable them, set the environment variables before starting Compose and provide AWS credentials to the container (for example an instance/task role on AWS, or a local AWS profile mounted into the container):

```powershell
$env:BEDROCK_MODEL_ID = 'amazon.nova-lite-v1:0'
$env:BEDROCK_REGION = 'us-east-1'
$env:AUDIT_S3_BUCKET = 'your-audit-bucket'
$env:SNS_TOPIC_ARN = 'arn:aws:sns:us-east-1:123456789012:ecoledger-alerts'
$env:CLOUDWATCH_METRICS_NAMESPACE = 'EcoLedger'
docker compose -f docker-compose.demo.yml up -d --build
```

All optional integrations fail soft: if client initialization or an SDK call fails, the request still succeeds and a warning is logged. See `docs/AWS_DEPLOYMENT.md` for the full IAM policy, RDS/App Runner setup, and verification checklist.

## Verification checklist

- `GET /health` returns `{"service":"ecoledger-api","status":"ok"}` locally and through the public URL.
- `GET /` and deep links such as `/insights` return the built SPA.
- `POST /api/auth/login` with the demo account sets a session cookie; `/api/auth/me` and `/api/summary` work with it.
- `GET /api/runs/latest` shows the seeded run (144 batches, 5 anomalies, 13 recommendations after the sample upload).
- `POST /api/advisor` returns `source: "local"` with the deterministic briefing when Bedrock is not configured, or `source: "bedrock"` when it is.

## Security notes for the public demo

- Change `DEFAULT_USER_PASSWORD` and `POSTGRES_PASSWORD` before exposing any non-demo data; the values in `docker-compose.demo.yml` are development defaults.
- This deployment serves over HTTPS through Cloudflare, but the local container connection is plain HTTP and `COOKIE_SECURE` defaults to `false` so the local preview still works. Set `COOKIE_SECURE=true` when terminating TLS directly in front of the app.
- Accounts do not partition factory data; every signed-in user works with the same single demo factory (`factory_id = 1`).
- Emission factors and hourly grid multipliers are illustrative, and scheduling recommendations are advisory only.
