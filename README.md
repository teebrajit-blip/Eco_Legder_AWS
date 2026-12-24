# EcoLedger AWS

EcoLedger AWS is a demo application for factory-level energy, water, and carbon accounting by production batch. It imports batch schedules and 15-minute meter readings, validates and normalizes them, allocates shared consumption, calculates batch footprints, detects statistical outliers, and suggests lower-carbon start times. Results are saved by calculation run and can be inspected through a React dashboard or exported as CSV. An optional **Amazon Bedrock** advisor answers questions about the latest run in natural language.

The AWS deployment path uses a minimal stack: **Amazon Bedrock** (AI advisor), **Amazon RDS for PostgreSQL** (database), and **AWS App Runner** (single container serving the API and frontend), with optional low-effort integrations for **Amazon S3** (audit archive), **Amazon SNS** (alerts), and **CloudWatch** custom metrics. See [docs/AWS_DEPLOYMENT.md](docs/AWS_DEPLOYMENT.md) for step-by-step deployment.

## Live demo

**Demo URL:** https://arnold-gas-movements-heights.trycloudflare.com — sign in with `demo@ecoledger.local` / `ecoledger2026`.

The demo runs the single production container from the root `Dockerfile` (Go API serving the built React SPA) with PostgreSQL 16, published through a temporary **Cloudflare Quick Tunnel**. It needs no AWS account: the advisor uses its local deterministic summary, and the optional S3/SNS/CloudWatch integrations stay disabled until configured. The demo database is preloaded with the sample upload and a completed calculation run. The Quick Tunnel URL is temporary and changes when `cloudflared` restarts. See [docs/DEMO_DEPLOYMENT.md](docs/DEMO_DEPLOYMENT.md) for setup and limitations.

> **Scope:** This repository is a single-factory demonstration, not a production-ready multi-tenant accounting service. Emission factors and hourly grid multipliers are illustrative. Scheduling is advisory and does not control equipment.

## Architecture

The backend is a Go modular monolith. Gin handlers coordinate the domain packages and PostgreSQL store; the React/Vite frontend calls the JSON and CSV API. `cmd/seed` generates the example CSV files; it does not load them into the database automatically.

```mermaid
flowchart LR
    subgraph Inputs
        SAMPLE["data/sample\nbatches.csv + readings.csv"]
        GEN["backend/cmd/seed\nsynthetic data generator"]
        UPLOAD["Browser CSV upload"]
        GEN --> SAMPLE
        SAMPLE --> UPLOAD
    end

    subgraph Web["Frontend · React + TypeScript + Vite"]
        UI["Login + dashboard pages\nReact Query · Recharts"]
        CLIENT["Typed API client\ncookie credentials"]
        UI --> CLIENT
    end

    subgraph API["Backend · Go + Gin"]
        AUTH["Auth middleware"]
        HANDLERS["REST handlers"]
        INGEST["ingest → validate"]
        RUN["Synchronous calculation run"]
        DOMAIN["allocation → footprint\nanalytics → scheduler → ledger"]
        REPORT["CSV report writer"]
        CLIENT -->|"JSON / multipart / CSV"| AUTH
        AUTH --> HANDLERS
        HANDLERS --> INGEST
        HANDLERS --> RUN
        RUN --> DOMAIN
        HANDLERS --> REPORT
    end

    subgraph DB["PostgreSQL 16"]
        INPUTS["Factory, machines, products\nmeter_readings, production_batches\nbatch_machine_usage, quality flags"]
        OUTPUTS["calculation_runs\nallocation_slices, batch_footprints\nanomaly_records, recommendations"]
        USERS["users, sessions"]
    end

    INGEST --> INPUTS
    DOMAIN --> OUTPUTS
    HANDLERS <--> INPUTS
    HANDLERS <--> OUTPUTS
    AUTH <--> USERS
```

### Calculation run

`POST /api/runs` loads the requested (or available) batch time range and runs the following steps synchronously:

```mermaid
flowchart TD
    A["Load batches, usages, readings,\nfactors and grid profile"] --> B["Allocate each 15-minute slice"]
    B --> C{"Conservation check"}
    C -->|"Pass"| D["Calculate energy, water, gas\nand batch CO₂e"]
    C -->|"Fail"| X["Save failed run metadata;\ndo not save derived results"]
    D --> E["Analyze energy and water\nby product"]
    E --> F["Recommend lower-carbon starts\nfor flexible batches"]
    F --> G["Hash run metadata and\nsorted batch totals"]
    G --> H["Save run and derived outputs\nin a PostgreSQL transaction"]
```

The per-slice conservation tolerance is `1e-6`. Calculation runs are serialized with a PostgreSQL advisory lock so concurrent requests cannot fork the hash chain. Successful runs persist allocations, footprints, anomalies, and recommendations under a `run_id`. If conservation fails, the run is recorded with failed status and its derived outputs are not published. Each digest is SHA-256 and includes the previous completed run hash, method version, range, conservation status, and sorted batch energy/water/gas/CO₂e totals. It is **not** a cryptographic digest of every allocation slice, anomaly, recommendation, or database row.

### Allocation and footprint rules

```mermaid
flowchart TD
    S["For each 15-minute interval and resource"] --> M{"Machine meter exists?"}
    M -->|"Yes: electricity or water"| MM["Measured amount split over active\nmachine usages by overlap × weight"]
    MM --> MI["Uncovered part of the machine\nreading is recorded as idle"]
    M -->|"No / remaining factory total"| F{"Factory meter exists?"}
    F -->|"Yes"| R["Subtract available machine meters;\nallocate residual to active usages"]
    R -->|electricity| RW["Split by rated kW × overlap"]
    R -->|water or gas| RT["Split by active overlap"]
    F -->|"No"| EST{"Electricity on an\nunmetered machine?"}
    EST -->|"Yes"| ES["Estimate rated kW × load factor\n× overlap × 0.25 h"]
    EST -->|"No"| NONE["No estimate for this resource"]
    MI --> OUT["Batch slices feed footprint totals"]
    RW --> OUT
    RT --> OUT
    ES --> OUT
```

An interval overlap is divided by 15 minutes. Machine-meter allocations use overlap and batch `weight`; factory residual electricity uses rated machine power and overlap, while residual water and gas use active overlap. The fallback estimate applies only to electricity when there is no factory reading and the active machine has no electricity meter. The default load factor is `0.70`.

For each batch:

- Electricity CO₂e = sum of electricity slices × applicable electricity factor × multiplier for the slice-end UTC hour.
- Gas CO₂e = gas volume × applicable gas factor. Water is tracked but has no CO₂e term in this version.
- Per-unit values divide the batch totals by quantity (a non-positive quantity uses `1` as the divisor).
- `measured_share` is the directly measured portion of batch electricity, not a general quality score.

The seeded factors are `0.70 kgCO₂e/kWh` for electricity and `2.00 kgCO₂e/m³` for gas. The seeded 24-hour grid profile is illustrative; replace both factor data and profile with authoritative, region- and time-appropriate data before using results for reporting.

### Anomalies and scheduling

- The analytics package fits separate energy and water OLS baselines by product: `actual = a × quantity + b × runtime_hours + c`. Products with fewer than 15 batches receive a skip note. A first fit removes residuals with `|z| > 3` before a second fit; a batch is flagged when its residual meets the z-score threshold (at least `2.5`) **and** lies beyond the `1.5 × IQR` bounds. High severity starts at `|z| >= 3`.
- The scheduler searches flexible batches' allowed windows in 30-minute increments, rejects overlaps with other bookings on the same machine, and recommends positive electricity-carbon savings meeting the 2% threshold. It reports a ±10% sensitivity range. Recommendations are estimates based on average batch power and the configured hourly grid profile, not operational instructions.

## Data model

Migrations in `backend/migrations/` are embedded in the API binary and executed at startup, tracked in a `schema_migrations` table so each file is applied once. The schema contains factory and reference data, uploaded inputs, and run-scoped outputs:

```mermaid
erDiagram
    FACTORIES ||--o{ MACHINES : contains
    FACTORIES ||--o{ PRODUCTION_BATCHES : schedules
    FACTORIES ||--o{ METER_READINGS : records
    PRODUCTS ||--o{ PRODUCTION_BATCHES : classifies
    PRODUCTION_BATCHES ||--o{ BATCH_MACHINE_USAGE : uses
    MACHINES ||--o{ BATCH_MACHINE_USAGE : assigned_to
    MACHINES ||--o{ METER_READINGS : measures

    CALCULATION_RUNS ||--o{ ALLOCATION_SLICES : produces
    CALCULATION_RUNS ||--o{ BATCH_FOOTPRINTS : produces
    CALCULATION_RUNS ||--o{ ANOMALY_RECORDS : produces
    CALCULATION_RUNS ||--o{ RECOMMENDATIONS : produces
    PRODUCTION_BATCHES ||--o{ BATCH_FOOTPRINTS : summarized_by
    PRODUCTION_BATCHES ||--o{ ANOMALY_RECORDS : evaluated
    PRODUCTION_BATCHES ||--o{ RECOMMENDATIONS : considered_for
    EMISSION_FACTORS ||--o{ BATCH_FOOTPRINTS : referenced_by
    USERS ||--o{ SESSIONS : owns
```

`001_schema.sql` defines the accounting tables, `002_seed_factors.sql` inserts the demo factory, machines, products, factors, and hourly multipliers, `003_auth_sessions.sql` adds server-side sessions, and `004_quality_flags_unique.sql` prevents duplicate quality flags on re-upload. `data_quality_flags` records validation issues. Raw rows are upserted by their database keys (and re-uploaded batches replace their machine-usage rows); calculation outputs are associated with a run rather than overwriting earlier run results.

## Repository layout

```text
.
├── Dockerfile                   # Single production image: built SPA + Go API
├── docker-compose.yml           # Dev stack: PostgreSQL, API, Vite dev server
├── docker-compose.demo.yml      # Single-container demo stack + PostgreSQL
├── scripts/demo-up.ps1          # Build demo stack and open a Quick Tunnel
├── docs/
│   ├── AWS_DEPLOYMENT.md        # Manual App Runner + RDS + Bedrock setup
│   └── DEMO_DEPLOYMENT.md       # Docker + Cloudflare Quick Tunnel deployment
├── data/sample/                 # 144 demo batches, 7,198 meter readings, labels
├── backend/
│   ├── cmd/api/                 # API startup, migrations, default demo user
│   ├── cmd/seed/                # Deterministic synthetic CSV generator
│   ├── internal/
│   │   ├── api/                 # Gin routes, handlers, auth middleware
│   │   ├── auth/                # Password hashing and opaque session tokens
│   │   ├── ingest/              # CSV parsing
│   │   ├── validate/            # Input normalization, validation, quality flags
│   │   ├── allocation/          # Time-slice allocation and conservation check
│   │   ├── footprint/           # Batch resource and CO₂e calculations
│   │   ├── analytics/           # OLS baselines and anomaly explanations
│   │   ├── scheduler/           # Shift recommendations and what-if calculation
│   │   ├── ledger/              # Deterministic run digest
│   │   ├── report/              # CSV serialization
│   │   ├── store/               # PostgreSQL queries and result persistence
│   │   └── *_test.go            # Unit, auth lifecycle, and golden pipeline tests
│   └── migrations/
└── frontend/
    ├── src/
    │   ├── api/client.ts        # Typed fetch client; includes session cookies
    │   ├── components/          # Tables, charts, audit drawer, what-if panel
    │   └── pages/               # Dashboard, upload, ledger, analytics, reports
    ├── package.json
    └── vite.config.ts           # Tailwind plugin, API proxy, vendor chunks
```

## Run locally with Docker Compose

Requirements: Docker with the Compose plugin.

```powershell
docker compose up --build -d
```

This starts PostgreSQL 16, the Go API, and the Vite development server. Open [http://localhost:5173](http://localhost:5173). The API is available at [http://localhost:8080](http://localhost:8080), and `GET /health` is public.

The API creates the schema and default demo account at startup. Sign in with `demo@ecoledger.local` / `ecoledger2026`, or create another account. Upload `data/sample/batches.csv` and `data/sample/readings.csv` from **Upload & Quality**, then select **Run Calculation**. The seed CSVs are not automatically imported.

If host port 8080 is occupied, set the Compose host mapping before starting:

```powershell
$env:API_PORT = "8081"
docker compose up --build -d
```

Then open `http://localhost:5173`; Compose also configures the frontend's API URL using `API_PORT`. Stop the services with `docker compose down`. The named PostgreSQL volume persists between starts.

## Run the production container demo

`docker-compose.demo.yml` builds the root `Dockerfile` so the Go binary serves both the API and the built React SPA from one origin on [http://localhost:18080](http://localhost:18080):

```powershell
docker compose -f docker-compose.demo.yml up -d --build
```

To also publish it through a temporary public Cloudflare Quick Tunnel:

```powershell
.\scripts\demo-up.ps1        # builds/starts stack, prints local + public URL
.\scripts\demo-up.ps1 -NoTunnel -Port 18081
```

`docker-compose.demo.yml` defaults to the development demo credentials and leaves all optional AWS integrations disabled. Set `DEFAULT_USER_PASSWORD`, `POSTGRES_PASSWORD`, `BEDROCK_MODEL_ID`, `BEDROCK_REGION`, `AUDIT_S3_BUCKET`, `SNS_TOPIC_ARN`, or `CLOUDWATCH_METRICS_NAMESPACE` to override. See [docs/DEMO_DEPLOYMENT.md](docs/DEMO_DEPLOYMENT.md) for details.

## CSV input formats

Upload each file as the multipart form field `file`.

`batches.csv` requires `batch_code,product_code,machine_code,start,end,quantity`. Optional columns are `flexible`, `window_start`, `window_end`, and `weight`.

```csv
batch_code,product_code,machine_code,start,end,quantity,flexible,window_start,window_end,weight
B0001,WIDGET-A,M1,2026-12-01T08:00:00Z,2026-12-01T10:00:00Z,400,false,,,1.00
```

`readings.csv` requires `ts,machine_code,resource,value,unit`; `cumulative` is optional. Timestamps identify the **end** of the 15-minute interval. An empty `machine_code` denotes the factory meter.

```csv
ts,machine_code,resource,value,unit
2026-12-01T08:15:00Z,M1,electricity,6.8,kWh
2026-12-01T08:15:00Z,,water,310,L
```

The parser accepts RFC3339 timestamps and timestamps without a timezone in `YYYY-MM-DDTHH:MM:SS` or `YYYY-MM-DD HH:MM:SS` form. Supported unit conversions include Wh/MWh to kWh, m³/mL to L for water, and L to m³ for gas. Validation rejects unknown resources, units, machines/products, negative meter values, and invalid batch windows. It flags converted units, suspicious electricity readings, overlapping batches, duplicate readings, counter resets, and missing intervals. Missing gaps are linearly interpolated and marked estimated when the gap is greater than 15 minutes and no more than 24 hours; rejected rows are not upserted.

Uploads atomically upsert accepted input rows together with their quality flags. Identical quality flags are deduplicated, while genuinely new flags from a changed upload are still recorded.

## API

All `/api` endpoints below require a valid session unless marked public. Authentication accepts the `ecoledger_session` cookie or an `Authorization: Bearer <token>` header.

| Method | Path | Access | Purpose |
| --- | --- | --- | --- |
| `GET` | `/health` | Public | Health response |
| `POST` | `/api/auth/register` | Public | Register and create a session |
| `POST` | `/api/auth/login` | Public | Authenticate and create a session |
| `POST` | `/api/auth/logout` | Public | Revoke session and clear cookie |
| `GET` | `/api/auth/me` | Session | Current user and session expiry |
| `POST` | `/api/ingest/batches` | Session | Validate and upsert batch CSV |
| `POST` | `/api/ingest/readings` | Session | Validate and upsert readings CSV |
| `GET` | `/api/quality` | Session | Recent flags and daily quality scores |
| `POST` | `/api/runs` | Session | Run the pipeline; optional RFC3339 `from` / `to` |
| `GET` | `/api/runs/latest` | Session | Latest run metadata and conservation status |
| `GET` | `/api/summary` | Session | Totals for the latest completed run |
| `GET` | `/api/batches` | Session | Latest-run ledger; optional `product` and `anomalous=true` |
| `GET` | `/api/batches/:id` | Session | Latest-run batch totals |
| `GET` | `/api/batches/:id/explain` | Session | Allocation and footprint audit trace |
| `GET` | `/api/waterfall?resource=electricity` | Session | Batch, idle, overhead, and conservation totals |
| `GET` | `/api/trends` | Session | Daily latest-run totals |
| `GET` | `/api/products/compare` | Session | Latest-run product intensity comparison |
| `GET` | `/api/anomalies` | Session | Anomalies, explanations, scatter data, idle share |
| `GET` | `/api/recommendations` | Session | Latest-run proposed shifts |
| `POST` | `/api/whatif` | Session | Compare a proposed batch start and check conflict |
| `GET` | `/api/factors` | Session | Factors and hourly grid profile |
| `GET` | `/api/products` | Session | Available products for ledger filtering |
| `POST` | `/api/advisor` | Session | Ask the Bedrock sustainability advisor about the latest run (falls back to a local briefing) |
| `GET` | `/api/reports/batch/:id.csv` | Session | Export one batch |
| `GET` | `/api/reports/summary.csv` | Session | Export the latest run's batches |

## Configuration

| Variable | Used by | Default | Description |
| --- | --- | --- | --- |
| `DATABASE_URL` | API | `postgres://ecoledger:ecoledger_dev_password@localhost:5432/ecoledger?sslmode=disable` | PostgreSQL connection string; Compose points to its `postgres` service |
| `PORT` | API | `8080` | API listen port |
| `CORS_ORIGIN` | API | `http://localhost:5173` | Comma-separated allowed browser origins |
| `COOKIE_SECURE` | API | `false` | Set `true` when serving over HTTPS; TLS requests also set Secure |
| `DEFAULT_USER_EMAIL` | API | `demo@ecoledger.local` | Email for the startup demo account |
| `DEFAULT_USER_PASSWORD` | API | `ecoledger2026` | Password for the startup demo account |
| `API_PORT` | Compose | `8080` | Host port mapped to the API container and used by the web service |
| `VITE_API_URL` | Frontend | `''` (same origin; Vite proxies `/api` in dev) | API base URL |
| `BEDROCK_MODEL_ID` | API | unset (local summary only) | Bedrock model or inference-profile ID, e.g. `amazon.nova-lite-v1:0` |
| `BEDROCK_REGION` | API | AWS default region | Region for the Bedrock client when it differs from the database region |
| `WEB_DIST` | API | unset | Directory of a built React bundle to serve from the same origin (set to `/app/web` in the root `Dockerfile`) |
| `AUDIT_S3_BUCKET` | API | unset (disabled) | Optional S3 bucket for raw CSV upload archive and run manifests |
| `AUDIT_S3_PREFIX` | API | unset | Optional key prefix inside `AUDIT_S3_BUCKET` |
| `SNS_TOPIC_ARN` | API | unset (disabled) | Optional SNS topic for high-severity anomaly / conservation alerts |
| `CLOUDWATCH_METRICS_NAMESPACE` | API | unset (disabled) | Optional CloudWatch namespace (e.g. `EcoLedger`) for custom run metrics |

## Development and tests

The backend requires Go 1.25 or newer. The frontend uses Node.js and npm; the Docker image is based on Node 22.

```powershell
# From the repository root: regenerate the deterministic sample files
Set-Location backend
go run ./cmd/seed -out ..\data\sample

# Run backend unit, auth, allocation, validation, and pipeline tests
go test ./...

# Compile all backend packages
go build -mod=readonly -buildvcs=false ./...

# Build and type-check the frontend
Set-Location ..\frontend
npm ci
npm run build
```

The frontend's `npm run dev` starts Vite on port 5173; Vite proxies `/api` to `http://localhost:8080`. `npm run build` runs TypeScript project checks and produces a Vite production bundle in `frontend/dist`. The Compose frontend service intentionally runs the Vite development server.

## Security and known limitations

- Passwords use bcrypt. Sessions use random opaque tokens; only SHA-256 token digests are stored in PostgreSQL. Browser cookies are HttpOnly and SameSite=Lax, with a 24-hour lifetime.
- User accounts authenticate access but do **not** partition factory data. API ingestion and calculation handlers currently use factory ID `1`; every signed-in account works with the same demo plant.
- The default Compose database password and seeded demo credentials are development defaults. Change them, configure HTTPS and `COOKIE_SECURE`, and review deployment security before exposing this application.
- Sample factors and hourly multipliers are illustrative. Carbon totals include electricity and gas; water is reported as volume only.
- Anomaly detection is a statistical heuristic and skips products with fewer than 15 batches. Recommendations use average power and the configured grid profile, check machine bookings, and require operator review.
- The seed dataset is synthetic and includes labeled anomalies and injected meter-quality issues for demonstration and tests; it is not operational plant data.
