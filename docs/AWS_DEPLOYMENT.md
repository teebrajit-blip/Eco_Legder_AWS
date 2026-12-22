# Deploying EcoLedger AWS (minimal stack)

This is the smallest AWS footprint that keeps the hackathon submission genuinely cloud-native:

| AWS service | Role | What changes in code |
| --- | --- | --- |
| **Amazon Bedrock** | AI sustainability advisor (`POST /api/advisor`) | `backend/internal/advisor`, new "Ask the Ledger" card on the **AI Insights** page |
| **Amazon RDS for PostgreSQL** | Managed database | None — the API already reads `DATABASE_URL` and runs embedded migrations at startup |
| **AWS App Runner** | One container that serves the Go API **and** the built React app | Root `Dockerfile` + `WEB_DIST` static serving in `backend/cmd/api/main.go` |

Everything else (calculation engine, hash chain, anomaly detection, scheduler, reports, auth) stays as-is. There is no VPC/ALB/ECS/S3/CloudFront configuration to maintain.

```
Browser ──HTTPS──> App Runner (Go API + React static bundle, port 8080)
                      │  ├──> Amazon RDS for PostgreSQL (DATABASE_URL)
                      │  └──> Amazon Bedrock Converse API (BEDROCK_MODEL_ID)
                      └──> CloudWatch Logs (automatic)
```

## Prerequisites

- An AWS account.
- The repository pushed to GitHub (App Runner can build from a GitHub repo) **or** Amazon ECR if you prefer to push the image yourself.
- A region where your chosen Bedrock model is available (for example `us-east-1`).

## 1. Enable an Amazon Bedrock model

1. Open **Amazon Bedrock → Model access** in your region and request access to a lightweight model such as **Amazon Nova Lite** (`amazon.nova-lite-v1:0`).
2. Copy the exact model ID (or cross-region inference profile ID, e.g. `us.amazon.nova-lite-v1:0`, if shown in the console).
3. Create an IAM role for App Runner's **instance role** with this trust policy:

```json
{
  "Version": "2012-10-17",
  "Statement": [
    {
      "Effect": "Allow",
      "Principal": { "Service": "tasks.apprunner.amazonaws.com" },
      "Action": "sts:AssumeRole"
    }
  ]
}
```

Attach this permissions policy (narrow the resource ARNs to the single model for production):

```json
{
  "Version": "2012-10-17",
  "Statement": [
    {
      "Effect": "Allow",
      "Action": ["bedrock:InvokeModel"],
      "Resource": [
        "arn:aws:bedrock:*::foundation-model/*",
        "arn:aws:bedrock:*:*:inference-profile/*"
      ]
    },
    {
      "Effect": "Allow",
      "Action": ["s3:PutObject"],
      "Resource": "arn:aws:s3:::YOUR_AUDIT_BUCKET/*"
    },
    {
      "Effect": "Allow",
      "Action": ["sns:Publish"],
      "Resource": "arn:aws:sns:YOUR_REGION:YOUR_ACCOUNT_ID:YOUR_TOPIC_NAME"
    },
    {
      "Effect": "Allow",
      "Action": ["cloudwatch:PutMetricData"],
      "Resource": "*",
      "Condition": {
        "StringEquals": { "cloudwatch:namespace": "EcoLedger" }
      }
    }
  ]
}
```

Replace the S3/SNS ARNs if you enable the optional integrations below; delete statements for services you don't use. If you don't want to edit the role later, keep all four statements now.

> If `BEDROCK_MODEL_ID` is not set, or the call fails, the advisor automatically returns a deterministic local briefing built from the latest run — the demo still works. The S3/SNS/CloudWatch integrations are also optional and no-op when their env vars are unset.

## 2. Create the RDS for PostgreSQL database

1. Open **RDS → Databases → Create database**.
2. Engine: **PostgreSQL**, version 16, template **Free tier** (or Dev/Test), instance `db.t4g.micro`.
3. DB instance identifier: `ecoledger-db`. Master username: `ecoledger`. Set a strong master password.
4. Initial database name: `ecoledger`.
5. Connectivity — pick one:
   - **Quick hackathon path:** Public access **Yes**, default VPC security group with inbound PostgreSQL (5432) from `0.0.0.0/0`. Use a strong password and keep `sslmode=require` in the connection string. App Runner can reach the public endpoint directly, no VPC connector needed.
   - **Recommended path:** Public access **No**, RDS in private subnets. Create an App Runner **VPC connector** in the same VPC (private subnets + NAT gateway for Bedrock egress) and allow PostgreSQL (5432) inbound on the RDS security group from the connector's security group.
6. Wait until status is **Available**, then copy the endpoint.

Connection string (URL-encode any special characters in the password):

```text
postgres://ecoledger:YOUR_PASSWORD@YOUR_RDS_ENDPOINT:5432/ecoledger?sslmode=require
```

Migrations run automatically when the API starts; no manual schema step is needed.

## 3. Deploy with AWS App Runner

### Option A — build straight from GitHub (fewest steps)

1. Open **AWS App Runner → Create service**.
2. Source: **Repository** → connect your GitHub account → select this repository and the branch you want to deploy.
3. Deployment settings: **Manual** (or Automatic if you want every push to redeploy).
4. Build settings: choose **Configure all settings here** and use the repository root `Dockerfile`, runtime **Docker**, port **8080**.
5. Configure service:
   - **Health check:** HTTP, path `/health`.
   - **Environment variables:**

| Variable | Example value |
| --- | --- |
| `DATABASE_URL` | `postgres://ecoledger:...@....rds.amazonaws.com:5432/ecoledger?sslmode=require` |
| `BEDROCK_MODEL_ID` | `amazon.nova-lite-v1:0` (or the inference-profile ID from step 1) |
| `BEDROCK_REGION` | `us-east-1` (same region as the model) |
| `COOKIE_SECURE` | `true` (App Runner terminates HTTPS) |
| `DEFAULT_USER_EMAIL` | your demo login email (optional; defaults to `demo@ecoledger.local`) |
| `DEFAULT_USER_PASSWORD` | a strong demo password (optional; change from default) |
| `AUDIT_S3_BUCKET` | optional — bucket name for the S3 audit archive (see below) |
| `AUDIT_S3_PREFIX` | optional — key prefix inside the bucket, e.g. `ecoledger` |
| `SNS_TOPIC_ARN` | optional — SNS topic for anomaly/conservation alerts |
| `CLOUDWATCH_METRICS_NAMESPACE` | optional — e.g. `EcoLedger` to publish custom run metrics |

   - **Security → Instance role:** select the IAM role from step 1 so the container can call Bedrock.
   - **Networking:** skip the VPC connector if RDS is publicly accessible; otherwise attach the connector from step 2.
6. Create and deploy. When status is **Running**, open the service URL (HTTPS). The React app is served from the same origin as `/api`, so cookies work without extra CORS setup.

### Option B — build locally, push to Amazon ECR, deploy from ECR

```powershell
# From the repository root
$region = "us-east-1"
$account = (aws sts get-caller-identity --query Account --output text)
$repo = "ecoledger-aws"

docker build -t $repo .
aws ecr create-repository --repository-name $repo --region $region
aws ecr get-login-password --region $region | docker login --username AWS --password-stdin "$account.dkr.ecr.$region.amazonaws.com"
docker tag "${repo}:latest" "$account.dkr.ecr.$region.amazonaws.com/${repo}:latest"
docker push "$account.dkr.ecr.$region.amazonaws.com/${repo}:latest"
```

Then create the App Runner service with source **Container registry → Amazon ECR**, pick the image, port `8080`, health check `/health`, and the same environment variables, instance role, and networking settings as Option A.

Local smoke test of the same image (needs a local PostgreSQL):

```powershell
docker build -t ecoledger-aws .
docker run --rm -p 8080:8080 -e DATABASE_URL="postgres://ecoledger:ecoledger_dev_password@host.docker.internal:5432/ecoledger?sslmode=disable" ecoledger-aws
# open http://localhost:8080
```

## Optional low-effort AWS integrations (already wired in the app)

These three were added as low-risk, optional integrations. Leave their env vars unset and the app behaves exactly as before.

### S3 audit archive (`AUDIT_S3_BUCKET`)

1. Create an S3 bucket (Block Public Access on, encryption on). Optionally enable **Object Lock** at creation time for a WORM-style audit trail.
2. Add env vars `AUDIT_S3_BUCKET=<bucket>` and optionally `AUDIT_S3_PREFIX=ecoledger` to App Runner.
3. What gets written (best-effort; failures only log a warning):
   - Raw CSV uploads: `<prefix>/uploads/batches/<timestamp>-<filename>` and `<prefix>/uploads/readings/...`
   - Completed run manifest: `<prefix>/runs/run-000001.json` containing run ID, range, hash chain links, conservation result, totals, and batch footprints.
4. Ensure the App Runner instance role has `s3:PutObject` on `arn:aws:s3:::<bucket>/*`.

### SNS alerts (`SNS_TOPIC_ARN`)

1. Create a **Standard** SNS topic, e.g. `ecoledger-alerts`, and add an email subscription (confirm the email).
2. Set `SNS_TOPIC_ARN=arn:aws:sns:<region>:<account>:ecoledger-alerts` on App Runner.
3. An alert is published after a run when conservation fails or at least one **high-severity** anomaly is found. Message includes run ID, range, counts, totals, and run hash.
4. Ensure the instance role has `sns:Publish` on the topic ARN.

### CloudWatch custom metrics (`CLOUDWATCH_METRICS_NAMESPACE`)

1. Set `CLOUDWATCH_METRICS_NAMESPACE=EcoLedger` on App Runner.
2. Each completed run publishes metrics under namespace `EcoLedger`: `RunCompleted`, `BatchesComputed`, `AnomaliesFound`, `HighSeverityAnomalies`, `Recommendations`, `ConservationPassed`, `TotalEnergyKWh`, `TotalWaterL`, `TotalCO2eKg`.
3. View them in **CloudWatch → Metrics → EcoLedger**. Optional demo alarm: `HighSeverityAnomalies > 0` or `ConservationPassed < 1`.
4. App Runner already streams container stdout/stderr to **CloudWatch Logs**; startup logs show `advisor: Amazon Bedrock enabled...` and `cloudops: optional AWS integrations active...`.
5. Ensure the instance role has `cloudwatch:PutMetricData` (scoped to namespace `EcoLedger`).

> All three integrations use the standard `AWS_REGION` and the App Runner instance role; `BEDROCK_REGION` only affects the advisor client. When testing locally, leave these env vars unset to keep the app fully offline.

## After deployment checklist

- [ ] `GET https://<service-url>/health` returns `{"status":"ok","service":"ecoledger-api"}`.
- [ ] Sign in with the demo account (change `DEFAULT_USER_PASSWORD` before sharing the URL).
- [ ] Upload `data/sample/batches.csv` and `data/sample/readings.csv`, select **Run Calculation**.
- [ ] Open **AI Insights → Ask the Ledger**, ask a question, and confirm the response badge says **Amazon Bedrock** (not "Local deterministic summary").
- [ ] Optional S3: confirm objects under `uploads/` and `runs/run-000001.json` appear in the bucket.
- [ ] Optional SNS: confirm an alert email arrives after a run with high-severity anomalies.
- [ ] Optional CloudWatch: confirm `EcoLedger` metrics appear under CloudWatch → Metrics.
- [ ] Verify CloudWatch Logs show `advisor: Amazon Bedrock enabled (...)` and `cloudops: optional AWS integrations active (...)` at startup.

## Cost notes (demo/hackathon)

- **App Runner:** billed per second while the service runs, with a small minimum for provisioned instances; pause or delete the service after judging.
- **RDS:** `db.t4g.micro` is small but not always free tier depending on account age/region; delete the instance when done.
- **Bedrock:** pay per input/output token; the advisor sends a compact JSON snapshot (top 5 batches, anomalies, recommendations, machine idle, product totals) and caps output at 800 tokens.
- Use a budget/billing alarm if you have credits you do not want to exceed.

## Troubleshooting

| Symptom | Fix |
| --- | --- |
| Advisor badge says "Local deterministic summary" and notice says Bedrock unavailable | Check `BEDROCK_MODEL_ID`/`BEDROCK_REGION` values, model access in that region, and that the App Runner **instance role** has `bedrock:InvokeModel`. See CloudWatch Logs for the underlying AWS error. |
| Container exits at startup with `connect db` / `migrate db` errors | Check `DATABASE_URL`, RDS security group / VPC connector, and that RDS status is Available. |
| Login works but requests return 401 | Ensure `COOKIE_SECURE=true` and you are using the HTTPS App Runner URL (not plain HTTP). |
| First request to Bedrock is slow | Cold start of the App Runner instance; subsequent requests are faster. |
