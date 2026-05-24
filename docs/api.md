# cycling-coach — HTTP API Reference

This document covers all HTTP endpoints exposed by the cycling-coach app. For the
high-level overview see [`../README.md`](../README.md). For the MCP-specific
endpoints see [`mcp-api.md`](mcp-api.md).

---

## Route summary

### Public / integration

| Method | Route | Description |
|--------|-------|-------------|
| `GET` | `/health` | Liveness check |
| `GET` | `/wahoo/authorize` | Start Wahoo OAuth flow |
| `GET` | `/wahoo/callback` | Wahoo OAuth callback |
| `POST` | `/wahoo/webhook` | Wahoo workout webhook receiver |

### Report pages

| Method | Route | Description |
|--------|-------|-------------|
| `GET` | `/reports/{id}` | Rendered HTML for a training report |
| `GET` | `/plans/{id}` | Rendered HTML for a training plan |

### Admin UI

| Method | Route | Description |
|--------|-------|-------------|
| `GET` | `/admin` | Admin UI |

### Sync and processing

| Method | Route | Description |
|--------|-------|-------------|
| `POST` | `/api/sync` | Trigger Wahoo workout sync |
| `POST` | `/api/process` | Trigger FIT file processing |
| `POST` | `/api/workout/reset-fit` | Reset FIT state for re-download |
| `POST` | `/api/workout/ignore` | Mark a workout as ignored for FIT processing |

### Reports and plans

| Method | Route | Description |
|--------|-------|-------------|
| `POST` | `/api/report` | Generate a report or plan directly |
| `POST` | `/api/report/close-block` | Close the current block and generate report + next plan (async, returns 202) |
| `POST` | `/api/report/send` | Send a generated report via Telegram |
| `DELETE` | `/api/report/{id}` | Delete a report row |
| `GET` | `/api/report/{id}/prompts` | View saved system/user prompts for a report |

### Progress

| Method | Route | Description |
|--------|-------|-------------|
| `GET` | `/api/progress` | KPI snapshot for a date range |
| `POST` | `/api/progress/interpret` | Generate and save an AI interpretation of the current KPIs |

### Prompts

| Method | Route | Description |
|--------|-------|-------------|
| `GET` | `/api/prompts` | List every registered prompt template with the active body, override status, override file path, declared variables, and the Anthropic model the capability will use |
| `POST` | `/api/prompts/reload` | Re-read override files from `PROMPTS_PATH` and return the freshly-resolved templates (same body shape as `GET /api/prompts`) |

Each item in the response carries:

```json
{
  "capability": "report",
  "kind": "user",
  "filename": "report_user.md",
  "source": "default",                // or "override"
  "path": "/data/prompts/report_user.md",  // present only when source == override
  "model": "claude-sonnet-4-20250514",
  "variables": ["period_from", "period_to", "..."],
  "body": "Generate a training report for the period from {{period_from}} to {{period_to}}..."
}
```

Both endpoints are powered by `internal/web/prompts.go` and are visible in the admin UI under the **Prompts** tab.

### Notes

| Method | Route | Description |
|--------|-------|-------------|
| `POST` | `/api/notes` | Create a note |
| `GET` | `/api/notes` | List notes with optional filters |
| `PUT` | `/api/notes/{id}` | Update a note |
| `DELETE` | `/api/notes/{id}` | Delete a note |

### Body metrics

| Method | Route | Description |
|--------|-------|-------------|
| `GET` | `/api/body-metrics` | Date-filtered body metrics list |

### Wyze sync

| Method | Route | Description |
|--------|-------|-------------|
| `POST` | `/api/wyze/sync` | Trigger Wyze scale sync for a date range |
| `GET` | `/api/wyze/records` | Mixed manual + Wyze body-metric table |
| `DELETE` | `/api/wyze/records/{id}` | Delete a manual or Wyze body-metric record |
| `GET` | `/api/wyze/conflicts` | List explicit manual-vs-Wyze conflicts |
| `DELETE` | `/api/wyze/conflicts/{id}` | Delete one side of a tracked conflict |

### Athlete profile

| Method | Route | Description |
|--------|-------|-------------|
| `POST` | `/api/profile/evolve` | Rewrite the athlete profile from recent report history |

### Workout data

| Method | Route | Description |
|--------|-------|-------------|
| `GET` | `/api/workouts/{id}/data` | Workout detail data for the admin modal |
| `GET` | `/api/workouts/{id}/timeseries.csv` | FIT-derived time-series data as CSV |

### Logs

| Method | Route | Description |
|--------|-------|-------------|
| `GET` | `/api/logs/stream` | SSE log stream |

### MCP integration (read-only, separate auth layer)

| Method | Route | Description |
|--------|-------|-------------|
| `GET` | `/api/mcp/v1/profile` | Athlete profile markdown |
| `GET` | `/api/mcp/v1/zone-config` | FTP / HR max / zone bounds |
| `GET` | `/api/mcp/v1/workouts` | Compact workout list |
| `GET` | `/api/mcp/v1/workouts/{id}` | Full workout detail |
| `GET` | `/api/mcp/v1/block-context` | Assembled coaching context markdown |
| `GET` | `/api/mcp/v1/progress` | KPI snapshot with period comparison |
| `GET` | `/api/mcp/v1/notes` | Filtered notes list |
| `GET` | `/api/mcp/v1/body-metrics` | Body metrics with deltas |
| `GET` | `/api/mcp/v1/reports` | Report/plan metadata list |
| `GET` | `/api/mcp/v1/reports/{id}` | Full report content |

See [`mcp-api.md`](mcp-api.md) for details on these endpoints.

---

## Examples

### Sync workouts

```bash
curl -X POST http://localhost:8080/api/sync
```

With date range:

```bash
curl -X POST http://localhost:8080/api/sync \
  -H 'Content-Type: application/json' \
  -d '{"from":"2026-03-01","to":"2026-03-31"}'
```

### Process FIT files

```bash
curl -X POST http://localhost:8080/api/process
```

Reprocess everything:

```bash
curl -X POST http://localhost:8080/api/process \
  -H 'Content-Type: application/json' \
  -d '{"reprocess_all":true}'
```

### Close block and generate report + next plan

The close-block endpoint validates inputs synchronously and returns `202 Accepted`
immediately. The multi-minute Claude chain runs in the background. Watch the live
Logs tab in the admin UI for progress.

```bash
curl -X POST http://localhost:8080/api/report/close-block \
  -H 'Content-Type: application/json' \
  -d '{"week_end":"2026-04-14"}'
```

### Generate a report or plan directly

```bash
curl -X POST http://localhost:8080/api/report \
  -H 'Content-Type: application/json' \
  -d '{"type":"weekly_report","week_start":"2026-03-23","week_end":"2026-04-04"}'
```

```bash
curl -X POST http://localhost:8080/api/report \
  -H 'Content-Type: application/json' \
  -d '{"type":"weekly_plan","week_start":"2026-04-05","week_end":"2026-04-11","user_prompt":"Travelling Tuesday, keep Wednesday short"}'
```

### Send a generated report via Telegram

```bash
curl -X POST http://localhost:8080/api/report/send \
  -H 'Content-Type: application/json' \
  -d '{"report_id":1}'
```

### Create a note

```bash
curl -X POST http://localhost:8080/api/notes \
  -H 'Content-Type: application/json' \
  -d '{"type":"note","note":"Travel day, skipped training","workout_id":1421}'
```

### Filter body metrics by date

```bash
curl "http://localhost:8080/api/body-metrics?from=2026-03-01&to=2026-03-31"
```

### Progress KPI snapshot

```bash
curl "http://localhost:8080/api/progress?from=2026-03-17"
```

### Sync Wyze body metrics

```bash
curl -X POST http://localhost:8080/api/wyze/sync \
  -H 'Content-Type: application/json' \
  -d '{"from":"2026-04-01","to":"2026-04-09"}'
```

### Wyze records and conflicts

```bash
curl "http://localhost:8080/api/wyze/records?from=2026-04-01&to=2026-04-09"
curl http://localhost:8080/api/wyze/conflicts
```

Delete a duplicate manual row:

```bash
curl -X DELETE "http://localhost:8080/api/wyze/records/14?source=manual"
```

Delete one side of a tracked conflict:

```bash
curl -X DELETE "http://localhost:8080/api/wyze/conflicts/1?side=manual"
curl -X DELETE "http://localhost:8080/api/wyze/conflicts/1?side=wyze"
```

### Download workout FIT time-series CSV

```bash
curl -O http://localhost:8080/api/workouts/1421/timeseries.csv
```

---

## Notes on specific routes

### Wahoo webhook vs. polling payloads

The polling API and webhook payloads use different shapes:

- **Polling:** top-level `id`, `starts`, `workout_type_id`; nested `workout_summary`
- **Webhook:** nested `workout_summary.workout.{id,starts,workout_type_id}` and `workout_summary.file.url`

The webhook handler converts the nested webhook shape into the shared internal ingestion
shape before inserting/downloading, so sync and webhook share the same downstream path.

### Close-block async behavior

`POST /api/report/close-block` returns `202 Accepted` immediately. The report generation,
profile patch, and plan generation chain runs in a background goroutine with a 15-minute
timeout. A `409 Conflict` is returned if a run is already in progress. Use the live
Logs tab in the admin UI to follow progress.
