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

- All read endpoints are `GET`. Two opt-in `PUT`/`DELETE` write endpoints exist under `/prompts/{filename}` — see the **Prompt-mutation API** section at the bottom — and are off by default.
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

For structured sessions the response also carries `work_structure` (forwarded
verbatim from `ride_metrics.work_segments`): `warmup`/`work`/`recovery`/`cooldown`
`segments`, each with `avg_power` and `avg_cadence` (work and recovery blocks also
carry `avg_hr`; work blocks add within-block `drift_pct`), timer-stop `pauses`
(minutes from start, only stops ≥ 60s), and `rep_to_rep_drift`. Blocks are cut at
the ride's own power steps rather than at timer stops, so an indoor ERG session
ridden without ever stopping still resolves into its reps; a `recovery` is an easy
stretch ridden *between* efforts, as opposed to a `pause`, where the timer stopped.
`rep_to_rep_drift` appears only when the first and last work blocks were ridden at
comparable power. The key is **omitted** for plain steady rides. For a
variable-power ride (terrain-driven, where power never settles onto held targets)
`segments` is empty and only `pauses` is reported — no blocks are labelled, since
the segment boundaries would be arbitrary. Top-level
`hr_drift_pct` covers the work efforts only (warm-up, recoveries and cool-down
excluded).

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

## Prompt-mutation API *(opt-in, off by default)*

Two write endpoints under `/api/mcp/v1/prompts/{filename}` let the MCP server
update or remove prompt override files. Both are off by default and gated by
**two** env vars on the app — fail closed:

| Env var | Behaviour |
|---------|-----------|
| `MCP_PROMPT_WRITES_ENABLED=false` (default) | Every write returns `403`. |
| `MCP_WRITABLE_PROMPTS` unset/empty | Every write returns `403` even if `MCP_PROMPT_WRITES_ENABLED=true`. |
| `MCP_WRITABLE_PROMPTS=report_user.md,plan_user.md` | Only the listed filenames accept writes; others get `403`. |
| `MCP_WRITABLE_PROMPTS=all` | Convenience sentinel — every registered template is writable. |

`{filename}` must match one of: `report_user.md`, `plan_user.md`,
`progress_system.md`, `progress_user.md`, `profile_evolve_user.md`,
`profile_patch_user.md`. Anything else returns `404`.

### PUT /api/mcp/v1/prompts/{filename}

Writes (or overwrites) the override file. Request body:

```json
{ "body": "<full markdown body>" }
```

The loader runs four validators before persisting; a failed write returns
`400` with every reason concatenated in `error`:

- trimmed body ≥ 200 characters
- every variable declared for the template appears as `{{name}}` at least once
- every `{{name}}` in the body matches a declared variable (no unknowns)
- required markers (set today for `report_user.md` and `plan_user.md` — the
  long templates) appear in the body

Success response:

```json
{
  "filename":    "report_user.md",
  "path":        "/data/prompts/report_user.md",
  "backup_path": "/data/prompts/report_user.2026-05-24T19-12.md",
  "sha256_old":  "<hex>",
  "sha256_new":  "<hex>",
  "action":      "update",
  "at":          "2026-05-24T19:12:03Z"
}
```

Side effects on success: previous override (if any) preserved as a
timestamped sibling, one JSON line appended to
`{PROMPTS_PATH}/prompts.history.jsonl` (the audit log).

### DELETE /api/mcp/v1/prompts/{filename}

Removes the live override, restoring the baked-in default. No request body.
Same gating and audit-log pattern; `404` when no override exists for the
filename.

```json
{
  "filename":    "report_user.md",
  "path":        "/data/prompts/report_user.md",
  "backup_path": "/data/prompts/report_user.2026-05-24T19-12.md",
  "sha256_old":  "<hex>",
  "action":      "reset",
  "at":          "2026-05-24T19:12:03Z"
}
```

The MCP server wraps these endpoints in a two-step `preview_prompt_change` →
`update_prompt` flow with a single-use token bound to `(filename, sha256(body))`,
plus a `reset_prompt` tool. See `mcp-server/README.md` → **Prompt-mutation tools**.

---

## Plan-edit API *(GET always; PUT/PATCH opt-in)*

The current open plan (latest `weekly_plan` whose `week_start` has no matching
`weekly_report`) can be inspected by any caller with the Bearer token; the
two mutation endpoints are off by default and gated by `MCP_PLAN_WRITES_ENABLED`.

### GET /api/mcp/v1/plans/current

Returns the current open plan together with the grounding bundle the MCP
server forwards to the calling model. `404` when no open plan exists.

```json
{
  "current_plan": {
    "id":         42,
    "week_start": "2026-05-04",
    "week_end":   "2026-05-10",
    "summary":    "<string|null>",
    "narrative":  "<string|null>"
  },
  "last_report_narrative":     "<string|null>",
  "rides_so_far": [
    { "date": "2026-05-04", "workout_type": "Cycling",
      "duration_min": 90, "avg_power_w": 168, "np_w": 184,
      "if": 0.73, "avg_hr": 142, "tss": 92, "hr_drift_pct": 4.1 }
  ],
  "athlete_profile_markdown": "<markdown>",
  "plan_instructions":        "<canonical BuildPrompt body for this period>"
}
```

### PUT /api/mcp/v1/plans/current

Applies a content edit to the current open plan. Body:

```json
{
  "summary":          "<string>",
  "narrative":        "<markdown>",
  "new_week_end":     "YYYY-MM-DD",     // optional, extend-only
  "change_rationale": "<string, REQUIRED>",
  "user_prompt":      "<string>",        // optional synthetic marker; server defaults one when omitted
  "source_note":      "<string>"         // optional short note recorded with plan_revisions row
}
```

Validators (every failed rule appears in the `error` field on a single 400):

- `summary` non-empty, ≤ 1000 chars
- `narrative` ≥ 300 chars (trimmed)
- Narrative must contain every ISO date in `[week_start, week_end]`
- `new_week_end` (when set) is strictly after the current `week_end` and within
  14 days of `week_start`
- `change_rationale` must be non-empty

On success: previous plan state snapshotted to `plan_revisions` (lazy v1+v2
on the first MCP edit), live row updated, HTML re-rendered. Response:

```json
{
  "plan_id":     42,
  "new_version": 2,
  "week_end":    "2026-05-10",
  "applied_at":  "2026-05-25T10:12:03Z",
  "source":      "mcp_update_content"
}
```

403 when `MCP_PLAN_WRITES_ENABLED=false`. 404 when no open plan.

### PATCH /api/mcp/v1/plans/current/end

Metadata-only extension of `week_end`. Body:

```json
{ "new_week_end": "YYYY-MM-DD", "source_note": "<string>" }
```

Extend-only. Shrinking belongs to the close-block flow.

Response shape is the same as `PUT` with `"source": "mcp_extend_end"`.

The MCP server wraps these endpoints in four tools — `get_plan_edit_context`,
`preview_plan_update`, `update_current_plan`, `extend_current_plan_end` —
with the preview/update flow guarded by a confirm token bound to
`(plan, "current", sha256(summary+narrative+week_end))`. See
`mcp-server/README.md` → **Plan-mutation tools**.

---

## Agent-driven close-block API *(GET always; PUT opt-in)*

Lets the **MCP-connected agent author** the close of a training block: it writes
the block report, the patched athlete profile, and the next plan. Unlike the
admin-UI close-block (`POST /api/report/close-block` → `GenerateCloseBlock`,
which calls Claude server-side), nothing here invokes Anthropic — the agent
supplies the content, the app only validates, renders, and persists. The three
writes are off by default and gated by `MCP_CLOSE_BLOCK_ENABLED`; the
close-context GET is always available (Bearer-gated only).

### GET /api/mcp/v1/block/close-context

Returns the block window plus everything the agent needs to author the writes.
Optional query params `block_end` (default today) and `initial_block_start`
(bootstrap, first close only) preview a specific window.

```json
{
  "window":             { "from": "2026-05-11", "to": "2026-05-17" },
  "bootstrap_required": false,
  "report_exists":      false,
  "suggested_plan_window": { "from": "2026-05-18", "to": "2026-05-24" },
  "plan_exists":        false,
  "block_context_markdown":   "<assembled BuildPrompt grounding for the block>",
  "recent_report_narratives": [
    { "week_start": "2026-04-27", "week_end": "2026-05-03", "narrative": "<markdown>" }
  ],
  "athlete_profile_markdown": "<markdown>"
}
```

`bootstrap_required` is `true` when no prior `weekly_report` exists (the write
must then supply `initial_block_start`; `window.from` is a 28-day hint).
`report_exists`/`plan_exists` warn that a submit would overwrite that window's
row (`UpsertReport` keys on `type + week_start`).

### PUT /api/mcp/v1/block/report

Persists the agent-authored `weekly_report` for the closed block. The start is
inferred from the latest saved report (or `initial_block_start`). Body:

```json
{
  "block_end":           "YYYY-MM-DD",
  "initial_block_start": "YYYY-MM-DD",  // first-ever close only
  "summary":             "<string>",
  "narrative":           "<markdown>",
  "change_rationale":    "<string, REQUIRED>",
  "user_prompt":         "<string>",     // optional synthetic marker
  "source_note":         "<string>",     // optional
  "overwrite":           false           // optional; required to replace an existing report
}
```

Validators follow the app's report convention (the same `output_format_block`
the generator uses): `summary` non-empty and ≤ 5 lines (compact, Telegram-style
plain text), `narrative` ≥ 300 chars, `change_rationale` non-empty. The
window-inference errors (no prior report without `initial_block_start`; end
before inferred start) return `400`. When a report already exists for the
resolved window and `overwrite` is not `true`, the write returns `409` with a
message instructing to confirm and pass `overwrite=true`. Response:

```json
{ "report_id": 51, "type": "weekly_report", "week_start": "2026-05-11", "week_end": "2026-05-17", "applied_at": "2026-05-18T07:30:00Z" }
```

### PUT /api/mcp/v1/block/plan

Creates the next `weekly_plan` for an explicit window (the agent picks it).
Distinct from `PUT /plans/current`, which edits an *already-open* plan. Body:

```json
{
  "week_start":       "YYYY-MM-DD",
  "week_end":         "YYYY-MM-DD",
  "summary":          "<string>",
  "narrative":        "<markdown>",
  "change_rationale": "<string, REQUIRED>",
  "user_prompt":      "<string>",   // optional
  "source_note":      "<string>",   // optional
  "overwrite":        false         // optional; required to replace an existing plan
}
```

Validators: `summary` ≤ 1000, `narrative` ≥ 300, **plus** every ISO date in
`[week_start, week_end]` present in the narrative and a sane forward window
(`week_end ≥ week_start`, ≤ 14 days). An existing plan for `week_start` without
`overwrite=true` returns `409`. Response shape matches the report write
(`"type": "weekly_plan"`). The overwrite gate is the realistic collision case
here, since the agent supplies `week_start` directly.

### PUT /api/mcp/v1/block/profile

Overwrites the athlete profile with agent-authored markdown, after the same
8-protected-section + length validation `EvolveProfile` uses, preserving a
timestamped backup. Body:

```json
{ "markdown": "<full profile markdown>", "change_rationale": "<string, REQUIRED>" }
```

`400` when a protected section is missing or the body is under 500 chars.
Response:

```json
{ "backup_path": "/data/athlete-profile.2026-05-18T07-31.md", "applied_at": "2026-05-18T07:31:00Z" }
```

All three PUTs return `403` when `MCP_CLOSE_BLOCK_ENABLED=false`. The MCP server
wraps these in seven tools — `get_close_block_context` plus a
preview→confirm-token→write pair for each of report, profile, and plan — with
each token bound to `(close_block, target, sha256(content))`. See
`mcp-server/README.md` → **Close-block tools**.

---

## Excluded fields

The DTO layer must never select or return these fields regardless of the query:

- `wahoo_tokens` (all columns)
- `wyze_scale_imports.raw_payload_json`
- `reports.system_prompt`, `reports.user_prompt`, `reports.full_html`
- Any credential or environment value
