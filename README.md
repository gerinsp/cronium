<p align="center">
  <img src="assets/cronium-logo.svg" alt="Cronium" width="310">
</p>

<p align="center">
  A lightweight HTTP callback scheduler built with Go and PostgreSQL.
</p>

<p align="center">
  <a href="https://github.com/gerinsp/cronium/actions/workflows/ci.yml"><img src="https://github.com/gerinsp/cronium/actions/workflows/ci.yml/badge.svg" alt="CI"></a>
  <a href="https://github.com/gerinsp/cronium/pkgs/container/cronium"><img src="https://img.shields.io/badge/GHCR-ghcr.io%2Fgerinsp%2Fcronium-2496ED?logo=docker" alt="GHCR image"></a>
  <a href="LICENSE"><img src="https://img.shields.io/badge/license-Apache--2.0-blue.svg" alt="Apache-2.0 license"></a>
</p>

Cronium is a lightweight general scheduler service built with Go and PostgreSQL. Client applications register schedules, and Cronium dispatches HTTP callbacks when those schedules are due.

The service is intentionally not an execution engine. For a data platform, the flow can be:

```text
Web App -> Cronium: register/update/delete schedule
Cronium -> Web App: callback when due
Web App -> Runner App -> Spark
```

## Run

Run the published image with PostgreSQL:

```bash
docker network create cronium
docker run -d --name cronium-postgres --network cronium \
  -e POSTGRES_USER=cronium \
  -e POSTGRES_DB=cronium \
  -e POSTGRES_HOST_AUTH_METHOD=trust \
  -v cronium_pgdata:/var/lib/postgresql/data \
  postgres:16-alpine

docker run --rm --name cronium --network cronium -p 8091:8090 \
  -e CRONIUM_DATABASE_URL='postgres://cronium@cronium-postgres:5432/cronium?sslmode=disable' \
  ghcr.io/gerinsp/cronium:latest
```

Or build and run the source checkout:

```bash
docker compose up --build
```

Open the dashboard:

```text
http://localhost:8091
```

Run without Docker:

```bash
export CRONIUM_DATABASE_URL='postgres://cronium@localhost:5432/cronium?sslmode=disable'
go run ./cmd/cronium -addr :8090
```

The Compose file is a local development setup. It intentionally uses local
database credentials and does not enable API authentication.

## Production Configuration

Set `CRONIUM_ENV=production` to enable configuration validation. Production
startup fails unless the API key and callback signing secret each contain at
least 32 characters and, when the dashboard is enabled, Basic Auth credentials
are configured.

```bash
cp .env.example .env
openssl rand -hex 32 # generate once for the API key and once for callback signing
docker compose --env-file .env up --build -d
```

Before starting production, fill every empty credential field in `.env` and
set `CRONIUM_DATABASE_URL` to the TLS-enabled connection string supplied by
your PostgreSQL provider. Never commit the populated `.env` file.

Use a PostgreSQL connection with TLS in production. The application container
runs as a non-root user, supports a read-only root filesystem, includes CA and
timezone data, and exposes `/health` for liveness and `/ready` for database
readiness.

Important environment variables:

| Variable | Purpose |
| --- | --- |
| `CRONIUM_ENV` | Use `production` to enforce secure startup validation. |
| `CRONIUM_PUBLIC_PORT` | Host port published by Docker Compose; defaults to `8091`. |
| `CRONIUM_API_KEY` | Bearer or `X-API-Key` credential used by web-app services. |
| `CRONIUM_CALLBACK_SIGNING_SECRET` | HMAC-SHA256 secret used to sign callback requests. |
| `CRONIUM_DASHBOARD_USERNAME` | Basic Auth username for the embedded dashboard. |
| `CRONIUM_DASHBOARD_PASSWORD` | Basic Auth password for the embedded dashboard. |
| `CRONIUM_ALLOWED_ORIGINS` | Comma-separated exact browser origins allowed by CORS. |
| `CRONIUM_PUBLIC_API_BASE_URL` | Optional dashboard API prefix or absolute base URL. |
| `CRONIUM_DASHBOARD_ENABLED` | Set to `false` for API-only deployments. |
| `CRONIUM_CALLBACK_TIMEOUT` | Maximum duration of one callback request. |
| `CRONIUM_MAX_REQUEST_BODY_BYTES` | Maximum API request body size; defaults to 1 MiB. |

Terminate TLS at a trusted ingress or reverse proxy. Prefer serving the web app
and Cronium API through the same origin, for example:

```text
https://app.example.com/scheduler/  -> Cronium dashboard
https://app.example.com/scheduler/v1/ -> Cronium API
```

For that prefix layout, configure `CRONIUM_PUBLIC_API_BASE_URL=/scheduler` and
strip `/scheduler` at the proxy before forwarding requests to Cronium.

For a separate browser origin, add the exact origin to
`CRONIUM_ALLOWED_ORIGINS`. Wildcard CORS is rejected in production.

## API

Web-app services should authenticate with a Bearer token:

```bash
curl http://localhost:8091/v1/schedules \
  -H "Authorization: Bearer ${CRONIUM_API_KEY}"
```

Create a cron schedule:

```bash
curl -X POST http://localhost:8091/v1/schedules \
  -H "Authorization: Bearer ${CRONIUM_API_KEY}" \
  -H 'Content-Type: application/json' \
  -d '{
    "namespace": "data-platform",
    "external_id": "webapp-job-123",
    "name": "Daily Lakehouse Sync",
    "enabled": true,
    "schedule": {
      "type": "cron",
      "expression": "0 2 * * *",
      "timezone": "Asia/Jakarta"
    },
    "callback": {
      "method": "POST",
      "url": "http://web-app/api/scheduler/callbacks/cronium"
    },
    "payload": {
      "job_definition_id": 123
    },
    "retry": {
      "max_attempts": 3,
      "backoff_seconds": [30, 120, 300]
    }
  }'
```

Useful endpoints:

```text
GET    /health
GET    /v1/overview
GET    /v1/schedules
POST   /v1/schedules
GET    /v1/schedules/{id}
PUT    /v1/schedules/{id}
DELETE /v1/schedules/{id}
POST   /v1/schedules/{id}/pause
POST   /v1/schedules/{id}/resume
POST   /v1/schedules/{id}/trigger
GET    /v1/schedules/{id}/runs
GET    /v1/runs
GET    /v1/runs/{id}
```

Replacing a schedule with the same type, expression, timezone, interval/run
time, and enabled state preserves its current `next_run_at`. This makes
idempotent reconciliation safe even when an occurrence is already due. A real
timing or enabled-state change recalculates the next occurrence.

The OpenAPI 3.0 contract is available at `/openapi.yaml` when the dashboard is
enabled. API errors contain a stable code and request ID:

```json
{
  "detail": "authentication required",
  "error": {
    "code": "unauthorized",
    "message": "authentication required",
    "request_id": "req-..."
  }
}
```

Send `X-Request-ID` from the web app to correlate API calls with Cronium's JSON
access logs. Invalid or missing IDs are replaced automatically.

## Callback Payload

Cronium sends:

```json
{
  "event": "schedule.due",
  "run_id": "run_abc",
  "schedule_id": "sch_abc",
  "namespace": "data-platform",
  "external_id": "webapp-job-123",
  "scheduled_at": "2026-07-08T19:00:00Z",
  "idempotency_key": "cronium|schedule=sch_abc|scheduled_at=2026-07-08T19:00:00Z",
  "payload": {
    "job_definition_id": 123
  }
}
```

Callbacks include these headers:

```text
X-Cronium-Event: schedule.due
X-Cronium-Run-ID: run_abc
X-Cronium-Timestamp: 1783576800
X-Cronium-Signature: v1=<hex-hmac-sha256>
Idempotency-Key: cronium|schedule=...
```

Callback handlers should treat `Idempotency-Key` as a unique operation key and
return a 2xx response only after accepting or completing the operation.
Cronium retries non-2xx responses and network failures according to the
schedule retry policy.

Verify `X-Cronium-Signature` using HMAC-SHA256 over
`<X-Cronium-Timestamp>.<raw-request-body>` and
`CRONIUM_CALLBACK_SIGNING_SECRET`. Use a constant-time comparison and reject
timestamps outside a short replay window. Callback delivery is at-least-once;
stale dispatch locks are retried after five minutes with the same idempotency
key.

## Container images

Images are published to `ghcr.io/gerinsp/cronium` for `linux/amd64` and
`linux/arm64`:

- `latest` tracks the latest release tag.
- `main` tracks the default branch.
- `v1.2.3`, `1.2`, and `1` are created from a `v1.2.3` Git tag.
- `sha-<commit>` identifies an exact source revision.

For reproducible deployments, pin a release or digest instead of `latest`.
Public images can be pulled without authentication.

The dashboard sidebar displays the image's build tag and abbreviated Git
commit. Source builds show `dev` and `unknown` unless `VERSION` and `COMMIT`
Docker build arguments are supplied.

## Development

Run the checks used in CI:

```bash
go test -race ./...
go vet ./...
docker build -t cronium:dev .
```

See [CONTRIBUTING.md](CONTRIBUTING.md) before opening a pull request. Report
security issues privately as described in [SECURITY.md](SECURITY.md).

## License

Licensed under the [Apache License 2.0](LICENSE).
