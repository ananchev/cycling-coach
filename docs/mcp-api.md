# cycling-coach — MCP Integration API

This document covers the `/api/mcp/v1/*` read-only endpoints that the cycling-coach
app exposes for the MCP server. These endpoints are the only coupling between the two
components.

For the MCP server itself — OAuth, tools, prompts, deployment — see
[`../mcp-server/README.md`](../mcp-server/README.md).

For the full frozen contract with request/response shapes, query params, and test
fixtures see [`../mcp-server/contract/api.md`](../mcp-server/contract/api.md).

---

## Access control

The `/api/mcp/v1/*` surface is protected by two independent layers:

| Layer | Mechanism | Where enforced |
|-------|-----------|----------------|
| 1 — Cloudflare mTLS | Client certificate on every TLS handshake | Cloudflare edge — rejects requests without a valid cert before they reach the app |
| 2 — Bearer token | `Authorization: Bearer <MCP_API_KEY>` | App middleware — rejects requests with a missing or wrong key |

Both layers must pass. A `403` from Cloudflare means Layer 1 is active and the cert
is wrong or absent. A `401` from the app means Layer 2 is active and the Bearer token
is wrong or absent.

`MCP_API_KEY` on the app side must match `MCP_APP_API_KEY` on the MCP server side.

---

## Conventions

- All endpoints are `GET`. No mutations.
- Date params: `YYYY-MM-DD` strings.
- Timestamps: RFC 3339, e.g. `"2025-11-04T07:12:33Z"`.
- Optional numeric/string fields are `null` in JSON when absent — never omitted.
- Default window when no date range is given: `[today − MCP_DEFAULT_WINDOW_DAYS, today]` (default 28 days).
- List endpoints apply a `MCP_MAX_ROWS` cap (default 200); truncated responses include `"truncated": true` and `"hint"`.

### Error envelope

All non-2xx responses return:

```json
{ "error": "<message>" }
```

| Status | Trigger |
|--------|---------|
| `400` | Invalid or conflicting query params |
| `401` | Missing or wrong Bearer token |
| `403` | mTLS client cert rejected by Cloudflare |
| `404` | Resource does not exist |
| `500` | App-side failure |

---

## Endpoints

### GET /api/mcp/v1/profile

Returns the raw athlete profile markdown file.

```json
{ "markdown": "<string>" }
```

---

### GET /api/mcp/v1/zone-config

Returns FTP, HR max, and zone boundary arrays from `athlete_config`.

```json
{
  "ftp_w": 270,
  "hr_max_bpm": 185,
  "hr_zone_bounds": [120, 140, 155, 165],
  "power_zone_bounds": [162, 216, 270, 324]
}
```

`hr_zone_bounds[i]` / `power_zone_bounds[i]` = upper bound of zone i+1. Zone 5 = above index 3.

---

### GET /api/mcp/v1/workouts

Compact workout list ordered by `started_at DESC`.

**Query params:** `from`, `to`, `last_days`, `type` (substring match), `wahoo_id`
(exact), `limit`

```json
{
  "items": [
    {
      "id": 1421,
      "wahoo_id": "abc123",
      "date": "2026-04-14",
      "type": "Cycling",
      "duration_min": 87.3,
      "avg_power_w": 211.0,
      "np_w": 228.0,
      "if": 0.84,
      "vi": 1.08,
      "avg_hr": 148.0,
      "tss": 103.5,
      "processed": true
    }
  ],
  "truncated": false,
  "hint": null
}
```

All metric fields are `null` when `processed = false`.

---

### GET /api/mcp/v1/workouts/{id}

Full detail for a single workout. `id` = internal SQLite row id from the list
endpoint.

Includes power/HR zone percentages, cadence bands, formatted zone-detail markdown,
and linked notes. All zone fields are `null` when `processed = false`.

**Response 404:** `{ "error": "not found" }`

---

### GET /api/mcp/v1/block-context

Assembled coaching markdown for a training window — the same grounding text the
report generator feeds to Claude via `reporting.AssembleInput`.

**Query params:** `from`, `to`, `last_days`, `block=current` (infers window from
day after latest saved report through today; mutually exclusive with date params)

```json
{
  "period": { "from": "2026-03-17", "to": "2026-04-14" },
  "markdown": "...",
  "truncated_chars": false
}
```

`markdown` is capped at `MCP_BLOCK_CONTEXT_MAX_CHARS` (60 000 chars).

---

### GET /api/mcp/v1/progress

KPI snapshot for the selected period vs the equal-length prior period.

**Query params:** `from` (start of selected range, defaults to today − 28 days),
`aerobic_only_ef` (bool, default `true`)

`to` is always today. Prior range = equal-length window immediately before `from`.

```json
{
  "selected_range": { "from": "2026-03-17", "to": "2026-04-14", "days": 28 },
  "prior_range":    { "from": "2026-02-17", "to": "2026-03-16", "days": 28 },
  "aerobic_only_ef": true,
  "kpis": {
    "aerobic_efficiency":   { "current": 1.23, "prior": 1.19, "delta": 0.04, "delta_pct": 3.4, "trend": "up" },
    "cumulative_tss":       { "current": 612,  "prior": 540,  "delta": 72,   "delta_pct": 13.3, "trend": "up" }
  },
  "weekly_load": [
    { "week_start": "2026-03-17", "tss": 142.0, "trimp": 310.0 }
  ],
  "saved_narrative": null
}
```

---

### GET /api/mcp/v1/notes

Athlete notes filtered by date range, type, workout, or text query.

**Query params:** `from`, `to`, `last_days`, `type` (`ride`|`note`|`weight`),
`workout_id`, `query` (substring), `limit`

```json
{
  "items": [
    {
      "timestamp": "2026-04-14T09:30:00Z",
      "type": "ride",
      "rpe": 7,
      "text": "Legs felt heavy in Z4 intervals",
      "weight_kg": null,
      "body_fat_pct": null,
      "muscle_mass_kg": null,
      "body_water_pct": null,
      "bmr_kcal": null,
      "workout_id": 1421
    }
  ],
  "truncated": false,
  "hint": null
}
```

---

### GET /api/mcp/v1/body-metrics

Body weight measurement series with first-to-last deltas. Applies
Wyze-deduplication from `storage.ListBodyMetrics`.

**Query params:** `from`, `to`, `last_days`, `limit`

```json
{
  "items": [
    {
      "date": "2026-04-14",
      "weight_kg": 74.2,
      "body_fat_pct": 14.8,
      "muscle_mass_kg": 59.1,
      "body_water_pct": 58.3,
      "bmr_kcal": 1820.0
    }
  ],
  "deltas": {
    "weight_kg": -0.8,
    "body_fat_pct": -0.3,
    "muscle_mass_kg": 0.2,
    "body_water_pct": 0.1,
    "bmr_kcal": 15.0
  },
  "truncated": false
}
```

Items ordered by `timestamp ASC`. `deltas` are `last − first`; null when fewer than
2 data points or either endpoint is null.

---

### GET /api/mcp/v1/reports

Report/plan metadata list.

**Query params:** `type` (`weekly_report`|`weekly_plan`|`all`), `limit` (default 10),
`latest` (`weekly_report`|`weekly_plan`), `week_start`

```json
{
  "items": [
    {
      "id": 42,
      "type": "weekly_report",
      "week_start": "2026-04-07",
      "week_end": "2026-04-14",
      "created_at": "2026-04-14T18:22:00Z",
      "has_summary": true,
      "has_narrative": true,
      "delivery_status": "sent"
    }
  ]
}
```

No `truncated` field; `limit` is a hard cap.

---

### GET /api/mcp/v1/reports/{id}

Full report content. `id` = integer row id from the list endpoint.

```json
{
  "id": 42,
  "type": "weekly_report",
  "week_start": "2026-04-07",
  "week_end": "2026-04-14",
  "created_at": "2026-04-14T18:22:00Z",
  "summary_markdown": "...",
  "narrative_markdown": "..."
}
```

`full_html`, `system_prompt`, and `user_prompt` are never returned by this endpoint.

**Response 404:** `{ "error": "not found" }`

---

## Excluded fields

The DTO layer must never select or return these fields regardless of the query:

- `wahoo_tokens` (all columns)
- `wyze_scale_imports.raw_payload_json`
- `reports.system_prompt`, `reports.user_prompt`, `reports.full_html`
- Any credential or environment value
