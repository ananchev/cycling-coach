# Wyze Sidecar

A tiny Python HTTP service that fetches body-composition readings from a Wyze
smart scale and hands them to the cycling-coach app as clean JSON.

## Why this exists

The cycling-coach app is written in Go, but the only maintained Wyze client is
the Python [`wyze-sdk`](https://github.com/shauntarves/wyze-sdk). Rather than
reimplement Wyze's auth and API in Go, the app talks to this sidecar over plain
HTTP on the internal Docker network. The Go app **never** talks to Wyze directly
— this service is the only thing that holds Wyze credentials and speaks the Wyze
API.

```
cycling-coach (Go)  ──HTTP──▶  wyze-sidecar (Python)  ──▶  Wyze cloud
```

## API

### `GET /health`

Liveness probe.

```json
{ "status": "ok" }
```

### `POST /v1/scale-records/query`

Fetch normalized scale records in a time range.

**Request body:**

```json
{ "from": "2026-04-01T00:00:00Z", "to": "2026-04-09T23:59:59Z" }
```

`from` and `to` accept ISO-8601 strings, epoch seconds, or epoch milliseconds.

**Response 200:**

```json
{
  "records": [
    {
      "external_id": "wyze:scale_record:<id-or-hash>",
      "measured_at": "2026-04-07T06:31:00Z",
      "device_id": "<mac>",
      "weight_kg": 74.2,
      "body_fat_pct": 14.8,
      "muscle_mass_kg": 59.1,
      "body_water_pct": 58.3,
      "bmr_kcal": 1820.0,
      "raw_source": "wyze"
    }
  ],
  "meta": { "from": "...", "to": "...", "count": 1 }
}
```

Each record carries a stable `external_id` — a Wyze record id when one is
available, otherwise a SHA-1 fingerprint of the measurement — so the Go app can
import idempotently. Records outside the requested window are filtered out
before returning.

**Error envelope:**

| Status | `error.code` | Trigger |
|--------|--------------|---------|
| `400` | `invalid_time_range` | Missing or unparseable `from` / `to` |
| `404` | `not_found` | Unknown path |
| `502` | `wyze_unavailable` | Wyze login or query failed |

## Configuration

Environment variables (shared with the main app's `.env`):

| Variable | Required | Description |
|----------|----------|-------------|
| `WYZE_EMAIL` | yes | Wyze account email |
| `WYZE_PASSWORD` | yes | Wyze account password |
| `WYZE_KEY_ID` | recommended | Wyze API key id (newer SDK auth) |
| `WYZE_API_KEY` | recommended | Wyze API key |
| `WYZE_TOTP_KEY` | if 2FA on | TOTP seed for accounts with 2FA enabled. Keep secret. |
| `PORT` | no | Listen port (default `8090`) |

The login layer adapts to the installed `wyze-sdk` version: it inspects the
client/login signature and passes only the parameters that version accepts.

## Running

Via the root `docker-compose.yml` (recommended — the app reaches it as
`http://wyze-sidecar:8090` on the internal network):

```sh
docker compose up -d wyze-sidecar
```

Standalone for local development:

```sh
cd wyze_sidecar
pip install -r requirements.txt
WYZE_EMAIL=... WYZE_PASSWORD=... python app.py
```

## Tests

```sh
cd wyze_sidecar
python -m pytest test_app.py
```

Tests cover datetime coercion, record normalization, external-id derivation, and
the login-kwargs adapter — none of them hit the real Wyze API.

## Stack

- Python 3.12
- Standard-library `http.server` (no web framework)
- [`wyze-sdk`](https://pypi.org/project/wyze-sdk/)

## Related docs

- [`../README.md`](../README.md) — main cycling-coach app
- [`../ARCHITECTURE.md`](../ARCHITECTURE.md) — how Wyze data flows into reports
