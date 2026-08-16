# /api/mcp/v1 — Frozen Integration Contract

> **WP0 gate. Do not modify without bumping the version path and updating both tracks.**
> App track (WP1/WP2) must produce responses that match these shapes.
> MCP track (WP3–WP7) must stub against the fixtures in `fixtures/`.
> If a discrepancy exists between this document and the fixtures, the fixtures win.

## Conventions

- **Date params**: `YYYY-MM-DD` strings.
- **Timestamps**: RFC 3339 / ISO 8601, e.g. `"2025-11-04T07:12:33Z"`.
- **Nullability**: optional numeric/string fields are `null` in JSON when absent — never omitted.
- **Boolean params**: query string form is `"true"` / `"false"`.
- **Window defaults**: when no date range is given, the window is
  `[today − MCP_DEFAULT_WINDOW_DAYS, today]` (default 28 days).
- **Row cap**: list endpoints apply `MCP_MAX_ROWS` (default 200); when truncated,
  `"truncated": true` and `"hint": "Narrow the date range to see fewer results."` are added.
- **Authentication**: mTLS client certificate at the Cloudflare edge. No additional header.
- **Read-only**: all endpoints are `GET`. No mutations.
- **Excluded fields** (§8 of spec): `wahoo_tokens`, `wyze_scale_imports.raw_payload_json`,
  `system_prompt`, `user_prompt`, `full_html`, any credential or env value.
  The DTO layer must never select these columns.

## Error envelope

All non-2xx responses return:

```json
{ "error": "<message>" }
```

| HTTP status | `error` value       | Trigger                                             |
|-------------|---------------------|-----------------------------------------------------|
| 404         | `"not found"`       | Resource does not exist                             |
| 400         | `"bad request"`     | Invalid / conflicting query params                  |
| 500         | `"internal error"`  | App-side failure                                    |
| 502/503     | `"app unavailable"` | MCP server cannot reach the app (MCP layer only)    |

---

## Endpoints

### 1. GET /api/mcp/v1/profile

Returns the raw athlete profile markdown file.

**Query params**: none

**Response 200**:
```json
{
  "markdown": "<string — raw file contents>"
}
```

**Fixtures**: `profile-normal.json`, `profile-empty.json`

---

### 2. GET /api/mcp/v1/zone-config

Returns FTP, HR max, and zone boundary arrays derived from `athlete_config` via
`analysis.LoadZoneConfig` (fallback: `DefaultZoneConfig` for missing keys).

**Query params**: none

**Response 200**:
```json
{
  "ftp_w": <int>,
  "hr_max_bpm": <int>,
  "hr_zone_bounds": [<Z1Max>, <Z2Max>, <Z3Max>, <Z4Max>],
  "power_zone_bounds": [<Z1Max>, <Z2Max>, <Z3Max>, <Z4Max>]
}
```

`hr_zone_bounds[i]` = upper BPM of zone i+1. Zone 5 = above `hr_zone_bounds[3]`.
Same convention for `power_zone_bounds` (watts).

**Fixture**: `zone-config.json`

---

### 3. GET /api/mcp/v1/workouts

Returns a compact list of workouts with computed metrics, ordered by `started_at DESC`.

**Query params**:

| Param       | Type       | Default            | Notes                                                                      |
|-------------|------------|--------------------|----------------------------------------------------------------------------|
| `from`      | YYYY-MM-DD | today − 28 days    | Inclusive lower bound on `started_at`                                      |
| `to`        | YYYY-MM-DD | today              | Inclusive upper bound on `started_at`                                      |
| `last_days` | int        | —                  | Alternative to `from`/`to`; sets `from = today − last_days`, `to = today` |
| `type`      | string     | —                  | Case-insensitive substring match on resolved workout type name              |
| `wahoo_id`  | string     | —                  | Exact match on `wahoo_id` (used by MCP tool for internal-id resolution)    |
| `limit`     | int        | 200 (MCP_MAX_ROWS) | Max rows returned                                                          |

**Response 200**:
```json
{
  "items": [
    {
      "id": <int>,
      "wahoo_id": <string>,
      "date": <YYYY-MM-DD>,
      "type": <string|null>,
      "duration_min": <float|null>,
      "avg_power_w": <float|null>,
      "np_w": <float|null>,
      "if": <float|null>,
      "vi": <float|null>,
      "avg_hr": <float|null>,
      "tss": <float|null>,
      "processed": <bool>
    }
  ],
  "truncated": <bool>,
  "hint": <string|null>
}
```

Notes:
- `id`: internal SQLite row id — use this in `GET /api/mcp/v1/workouts/{id}`.
- `date`: date portion of `started_at`.
- `duration_min`: `duration_sec / 60.0`; null when `duration_sec` is null.
- `if`: Intensity Factor.
- `vi`: Variability Index (NP / AvgPower); null when either component is null.
- All metric fields are null when `processed = false`.
- `hint` is non-null only when `truncated = true`.
- For the truncated fixture the `items` array must contain exactly `MCP_MAX_ROWS` (200) entries.
  Test helpers should generate the full array programmatically rather than hand-crafting it.

**Fixtures**: `workouts-list-normal.json`, `workouts-list-empty.json`, `workouts-list-truncated.json`

---

### 4. GET /api/mcp/v1/workouts/{id}

Returns full detail for a single workout including power/HR zone percentages,
cadence bands, formatted zone-detail markdown, and linked notes.

**Path param**: `id` — internal integer SQLite row id (from list endpoint `id` field).

**Response 200**:
```json
{
  "id": <int>,
  "wahoo_id": <string>,
  "date": <YYYY-MM-DD>,
  "type": <string|null>,
  "duration_min": <float|null>,
  "avg_power_w": <float|null>,
  "normalized_power_w": <float|null>,
  "intensity_factor": <float|null>,
  "variability_index": <float|null>,
  "avg_hr": <float|null>,
  "max_hr": <float|null>,
  "avg_cadence_rpm": <float|null>,
  "tss": <float|null>,
  "efficiency_factor": <float|null>,
  "hr_drift_pct": <float|null>,
  "processed": <bool>,
  "power_zones": {
    "z1_pct": <float|null>,
    "z2_pct": <float|null>,
    "z3_pct": <float|null>,
    "z4_pct": <float|null>,
    "z5_pct": <float|null>
  },
  "hr_zones": {
    "z1_pct": <float|null>,
    "z2_pct": <float|null>,
    "z3_pct": <float|null>,
    "z4_pct": <float|null>,
    "z5_pct": <float|null>
  },
  "cadence_bands": {
    "lt70_pct": <float|null>,
    "z70_85_pct": <float|null>,
    "z85_100_pct": <float|null>,
    "ge100_pct": <float|null>
  },
  "zone_detail_markdown": <string|null>,
  "work_structure": {
    "segments": [
      { "kind": "warmup|work|recovery|cooldown", "start_min": <float>, "dur_min": <float>,
        "avg_power": <float?>, "avg_hr": <float?>, "avg_cadence": <float?>,
        "drift_pct": <float?> }
    ],
    "pauses": [ { "start_min": <float>, "dur_min": <float> } ],
    "rep_to_rep_drift": <float?>
  },
  "ride_notes": <string|null>,
  "general_notes": <string|null>
}
```

Notes:
- `power_zones`, `hr_zones`, `cadence_bands`: all inner fields null when `processed = false`.
- `zone_detail_markdown`: output of `reporting.FormatWorkoutZoneDetail` — null when no zone data.
- `work_structure`: structured-session breakdown forwarded verbatim from `ride_metrics.work_segments`. **Omitted entirely** (key absent) for plain steady rides with no structure. Blocks are cut at the ride’s own power steps, not at timer stops, so an indoor ERG session ridden without ever stopping still resolves into its reps. `segments` is **empty (or absent) while `pauses` is populated** for a variable-power ride that had a break: power that wanders with the terrain gives the segmenter nothing real to cut, so no blocks are labelled rather than inventing a session plan — the breaks are still reported, and top-level `hr_drift_pct` is then the classic whole-ride split. `segments` lists `warmup`/`work`/`recovery`/`cooldown` blocks, each carrying `avg_power`, `avg_cadence` and (except warm-up/cool-down) `avg_hr`; work blocks also carry within-block `drift_pct`. A `recovery` is an easy stretch *ridden between efforts* — pedalling continues — as distinct from `pauses`, which are timer stops (only those ≥ 60s; shorter blips are ignored so they cannot split a rep). `rep_to_rep_drift` is the avg-HR drift from the first work block to the last, and is **present only when those two blocks were ridden at comparable power** — omitted otherwise, since across different intensities the HR difference is an intensity step rather than drift. `hr_drift_pct` at the top level covers the work efforts only (warm-up, recoveries and cool-down excluded).
- `ride_notes`: `type='ride'` notes linked to this workout, concatenated with ` | `.
- `general_notes`: `type='note'` notes linked to this workout, concatenated with ` | `.

**Response 404**: `{ "error": "not found" }`

**Fixtures**: `workout-detail-normal.json`, `workout-detail-notfound.json`

---

### 5. GET /api/mcp/v1/block-context

Returns the assembled coaching markdown for a training window — the same grounding
text the report generator feeds to Claude, produced by `reporting.AssembleInput`.

**Query params**:

| Param       | Type       | Default                    | Notes                                                                                           |
|-------------|------------|----------------------------|-------------------------------------------------------------------------------------------------|
| `from`      | YYYY-MM-DD | —                          | Explicit window start                                                                           |
| `to`        | YYYY-MM-DD | —                          | Explicit window end                                                                             |
| `last_days` | int        | MCP_DEFAULT_WINDOW_DAYS    | Sets `from = today − last_days`, `to = today`                                                  |
| `block`     | `current`  | —                          | Infers window as day-after-latest-saved-report through today; mutually exclusive with date params |

When none of `from`/`to`/`last_days`/`block` are given, defaults to `last_days = MCP_DEFAULT_WINDOW_DAYS`.

**Response 200**:
```json
{
  "period": {
    "from": <YYYY-MM-DD>,
    "to": <YYYY-MM-DD>
  },
  "markdown": <string>,
  "truncated_chars": <bool>
}
```

Notes:
- `markdown`: capped at `MCP_BLOCK_CONTEXT_MAX_CHARS` (60000). Older rides are summarized
  when cap is hit; most-recent rides keep full per-ride detail.
- `truncated_chars: true` when the character cap was applied.

**Fixtures**: `block-context-normal.json`, `block-context-capped.json`

---

### 6. GET /api/mcp/v1/progress

Returns KPI snapshot (selected vs. prior equal-length window), weekly load series,
and the saved AI narrative if present.

**Query params**:

| Param              | Type       | Default     | Notes                               |
|--------------------|------------|-------------|-------------------------------------|
| `from`             | YYYY-MM-DD | today − 28  | Start of selected range (inclusive) |
| `aerobic_only_ef`  | bool       | `true`      | Filter EF to rides with IF < 0.8    |

`to` is always today. Prior range = equal-length window immediately before `from`.

**Response 200**:
```json
{
  "selected_range": { "from": <YYYY-MM-DD>, "to": <YYYY-MM-DD>, "days": <int> },
  "prior_range":    { "from": <YYYY-MM-DD>, "to": <YYYY-MM-DD>, "days": <int> },
  "aerobic_only_ef": <bool>,
  "kpis": {
    "aerobic_efficiency":   <ProgressMetric>,
    "endurance_durability": <ProgressMetric>,
    "cumulative_tss":       <ProgressMetric>,
    "cumulative_trimp":     <ProgressMetric>,
    "average_if":           <ProgressMetric>,
    "completion_rate":      <ProgressMetric>,
    "average_weight_kg":    <ProgressMetric>
  },
  "weekly_load": [
    { "week_start": <YYYY-MM-DD>, "tss": <float>, "trimp": <float> }
  ],
  "saved_narrative": <string|null>
}
```

**ProgressMetric shape**:
```json
{
  "current":   <float|null>,
  "prior":     <float|null>,
  "delta":     <float|null>,
  "delta_pct": <float|null>,
  "trend":     "up" | "down" | "steady"
}
```

Notes:
- `delta` and `delta_pct` are null when either `current` or `prior` is null.
- `delta_pct` is additionally null when `prior == 0`.
- `saved_narrative`: the stored `ProgressAnalysis.Narrative`; null if no analysis has been saved.
- `weekly_load` contains one entry per ISO week (Monday-anchored) in the selected range.

**Fixtures**: `progress-normal.json`, `progress-empty.json`

---

### 7. GET /api/mcp/v1/notes

Returns athlete notes (ride RPE, general notes, body weight entries) filtered by
date range, type, workout, or text query.

**Query params**:

| Param        | Type       | Default            | Notes                                              |
|--------------|------------|--------------------|----------------------------------------------------|
| `from`       | YYYY-MM-DD | today − 28 days    | Inclusive lower bound on `timestamp`               |
| `to`         | YYYY-MM-DD | today              | Inclusive upper bound on `timestamp`               |
| `last_days`  | int        | —                  | Alternative to from/to                             |
| `type`       | string     | —                  | One of `ride`, `note`, `weight`                    |
| `workout_id` | int        | —                  | Filter to notes linked to this internal workout id |
| `query`      | string     | —                  | Case-insensitive substring match on `note` text    |
| `limit`      | int        | 200 (MCP_MAX_ROWS) | Max rows returned                                  |

**Response 200**:
```json
{
  "items": [
    {
      "timestamp": <RFC3339>,
      "type": "ride" | "note" | "weight",
      "rpe": <int|null>,
      "text": <string|null>,
      "weight_kg": <float|null>,
      "body_fat_pct": <float|null>,
      "muscle_mass_kg": <float|null>,
      "body_water_pct": <float|null>,
      "bmr_kcal": <float|null>,
      "workout_id": <int|null>
    }
  ],
  "truncated": <bool>,
  "hint": <string|null>
}
```

Notes:
- `rpe`: meaningful for `type=ride`; null for other types.
- `text`: the `note` field; null for weight-only entries.
- Body metric fields: meaningful for `type=weight`; null for other types.
- `workout_id`: null for standalone notes not linked to a workout.
- `hint` is non-null only when `truncated = true`.

**Fixtures**: `notes-list-normal.json`, `notes-list-empty.json`, `notes-list-truncated.json`

---

### 8. GET /api/mcp/v1/body-metrics

Returns the body weight measurement series with first-to-last deltas. Applies the
Wyze-dedup logic from `storage.ListBodyMetrics` (explicit conflict exclusion plus
same-day manual-vs-Wyze dedup).

**Query params**:

| Param       | Type       | Default            | Notes                  |
|-------------|------------|--------------------|------------------------|
| `from`      | YYYY-MM-DD | today − 28 days    | Inclusive lower bound  |
| `to`        | YYYY-MM-DD | today              | Inclusive upper bound  |
| `last_days` | int        | —                  | Alternative to from/to |
| `limit`     | int        | 200 (MCP_MAX_ROWS) | Max rows returned      |

**Response 200**:
```json
{
  "items": [
    {
      "date": <YYYY-MM-DD>,
      "weight_kg": <float|null>,
      "body_fat_pct": <float|null>,
      "muscle_mass_kg": <float|null>,
      "body_water_pct": <float|null>,
      "bmr_kcal": <float|null>
    }
  ],
  "deltas": {
    "weight_kg": <float|null>,
    "body_fat_pct": <float|null>,
    "muscle_mass_kg": <float|null>,
    "body_water_pct": <float|null>,
    "bmr_kcal": <float|null>
  },
  "truncated": <bool>
}
```

Notes:
- `date`: date portion of the `timestamp` column.
- `deltas`: `last.field − first.field`; null when fewer than 2 data points or either endpoint is null.
- Items ordered by `timestamp ASC`.
- No `hint` field on this endpoint (body metrics do not benefit from the narrow-range prompt).

**Fixtures**: `body-metrics-normal.json`, `body-metrics-empty.json`

---

### 9. GET /api/mcp/v1/reports

Returns report/plan metadata. Three invocation forms share the same list-item shape.

| Invocation form                              | Effect                                                    |
|----------------------------------------------|-----------------------------------------------------------|
| `?type=all&limit=N` (default)                | Both types interleaved, ordered by `ListReportsWithDelivery` |
| `?type=weekly_report&limit=N`                | Weekly reports only, newest first                         |
| `?type=weekly_plan&limit=N`                  | Weekly plans only, newest first                           |
| `?latest=weekly_report`                      | Single most-recent weekly report (list with 1 item)       |
| `?latest=weekly_plan`                        | Single most-recent weekly plan (list with 1 item)         |
| `?type=weekly_report&week_start=YYYY-MM-DD`  | Single report by type + week_start (list with 0 or 1 item)|

**Query params**:

| Param        | Type                                    | Default | Notes                                   |
|--------------|-----------------------------------------|---------|-----------------------------------------|
| `type`       | `weekly_report`\|`weekly_plan`\|`all`   | `all`   | Filter by type                          |
| `limit`      | int                                     | 10      | Max rows (hard cap, not a budget guard) |
| `latest`     | `weekly_report`\|`weekly_plan`          | —       | Returns single most-recent of that type |
| `week_start` | YYYY-MM-DD                              | —       | Lookup by type + week_start             |

**Response 200**:
```json
{
  "items": [
    {
      "id": <int>,
      "type": "weekly_report" | "weekly_plan",
      "week_start": <YYYY-MM-DD>,
      "week_end": <YYYY-MM-DD>,
      "created_at": <RFC3339>,
      "has_summary": <bool>,
      "has_narrative": <bool>,
      "delivery_status": "sent" | "failed" | null
    }
  ]
}
```

Notes:
- No `truncated` field; `limit` is a hard cap, not a budget guard.
- `delivery_status`: null when no delivery record exists.
- `has_summary`: `summary_text IS NOT NULL AND summary_text != ''`.
- `has_narrative`: `narrative_text IS NOT NULL AND narrative_text != ''`.

**Fixtures**: `reports-list-normal.json`, `reports-list-empty.json`

---

### 10. GET /api/mcp/v1/reports/{id}

Returns full report content including narrative markdown.

**Path param**: `id` — integer row id.

The same response shape is returned by the query-param forms of endpoint 9:
- `GET /api/mcp/v1/reports?latest=weekly_report` → most-recent report detail
- `GET /api/mcp/v1/reports?type=weekly_report&week_start=2025-10-27` → lookup by type+week_start

The router distinguishes the list form (no `{id}`, returns `{ "items": [...] }`) from
the detail form (`{id}` present, or `?latest=` / `?type=&week_start=` present, returns the
detail shape directly — no wrapping `items` array).

**Response 200**:
```json
{
  "id": <int>,
  "type": "weekly_report" | "weekly_plan",
  "week_start": <YYYY-MM-DD>,
  "week_end": <YYYY-MM-DD>,
  "created_at": <RFC3339>,
  "summary_markdown": <string|null>,
  "narrative_markdown": <string|null>
}
```

Notes:
- `summary_markdown`: the `summary_text` column (compact 5-line Telegram summary).
- `narrative_markdown`: the `narrative_text` column (full coaching narrative).
- **Never returned**: `full_html`, `system_prompt`, `user_prompt`.

**Response 404**: `{ "error": "not found" }`

**Fixtures**: `report-detail-normal.json`, `report-detail-notfound.json`

---

### 11. PUT /api/mcp/v1/prompts/{filename}  *(write — opt-in)*

Writes (or overwrites) a prompt override file. Disabled by default; both
`MCP_PROMPT_WRITES_ENABLED=true` and a matching entry in `MCP_WRITABLE_PROMPTS`
(or the literal `all`) must be set on the app for any write to land.

**Path**: `/api/mcp/v1/prompts/{filename}` where `{filename}` is one of the
registered template filenames (`report_user.md`, `plan_user.md`,
`progress_system.md`, `progress_user.md`, `profile_evolve_user.md`,
`profile_patch_user.md`).

**Request body** (`application/json`):

```json
{ "body": "<full markdown body of the proposed override>" }
```

**Validation** (server-side, runs before any file is touched):
- length floor: trimmed body ≥ 200 characters
- every variable declared for the template must appear as `{{name}}` at least once
- any `{{name}}` whose name isn't in the declared list is rejected
- required markers (set today for `report_user.md` and `plan_user.md`) must appear

A failing write returns 400 with every reason concatenated in the `error`
field — single round-trip diagnosis.

**Response 200**:

```json
{
  "filename":    "<string>",
  "path":        "<absolute path of the live override file>",
  "backup_path": "<absolute path of the timestamped backup; empty when no prior override existed>",
  "sha256_old":  "<hex sha256 of the previous body; empty when no prior override existed>",
  "sha256_new":  "<hex sha256 of the new body>",
  "action":      "update",
  "at":          "<RFC3339 timestamp>"
}
```

**Response 400**: validation failed; `error` lists every reason.
**Response 403**: writes disabled (`MCP_PROMPT_WRITES_ENABLED=false`) or the
filename is not in `MCP_WRITABLE_PROMPTS`.
**Response 404**: filename does not match any registered template.

Side effects on success:
- live file `{PROMPTS_PATH}/{filename}` updated.
- previous body (if any) preserved as `{PROMPTS_PATH}/{basename}.YYYY-MM-DDTHH-MM.{ext}`.
- one JSON line appended to `{PROMPTS_PATH}/prompts.history.jsonl` (audit log).

---

### 12. DELETE /api/mcp/v1/prompts/{filename}  *(write — opt-in)*

Removes the live override file, restoring the baked-in default. Same gating
and audit-log behaviour as PUT. No request body.

**Response 200**:

```json
{
  "filename":    "<string>",
  "path":        "<absolute path that was removed>",
  "backup_path": "<absolute path of the timestamped backup of the removed body>",
  "sha256_old":  "<hex sha256 of the removed body>",
  "action":      "reset",
  "at":          "<RFC3339 timestamp>"
}
```

**Response 403**: writes disabled or filename not in allowlist.
**Response 404**: no override file present for the filename (already at default), or filename is not a registered template.

---

### 13. GET /api/mcp/v1/plans/current

Returns the **current open plan** — the latest `weekly_plan` row whose
`week_start` is not matched by any `weekly_report` row — together with the
grounding bundle the calling model uses to draft an edit. Pure read; always
available regardless of `MCP_PLAN_WRITES_ENABLED`.

**Response 200**:

```json
{
  "current_plan": {
    "id":         <int>,
    "week_start": "<YYYY-MM-DD>",
    "week_end":   "<YYYY-MM-DD>",
    "summary":    "<string|null>",
    "narrative":  "<string|null>"
  },
  "last_report_narrative":    "<string|null>",
  "rides_so_far": [
    { "date": "<YYYY-MM-DD>", "workout_type": "<string>",
      "duration_min": <num|null>, "avg_power_w": <num|null>,
      "np_w": <num|null>, "if": <num|null>, "avg_hr": <num|null>,
      "tss": <num|null>, "hr_drift_pct": <num|null> }
  ],
  "athlete_profile_markdown": "<markdown>",
  "plan_instructions":        "<canonical BuildPrompt body for this plan period>"
}
```

**Response 404**: `{ "error": "no open plan" }`

---

### 14. PUT /api/mcp/v1/plans/current  *(write — opt-in)*

Applies a content edit to the current open plan. Disabled by default; the
app's `MCP_PLAN_WRITES_ENABLED=true` is required to expose this endpoint.

**Request body** (`application/json`):

```json
{
  "summary":          "<string>",
  "narrative":        "<markdown>",
  "new_week_end":     "<YYYY-MM-DD>",   // optional, extend-only
  "change_rationale": "<string>",        // REQUIRED, non-empty
  "user_prompt":      "<string>",        // optional synthetic marker; server defaults one
  "source_note":      "<string>"         // optional short note recorded with plan_revisions row
}
```

**Validation** (server-side, before persistence):
- `change_rationale` non-empty (trimmed).
- `summary` non-empty AND ≤ 1000 chars.
- `narrative` ≥ 300 chars (trimmed).
- Narrative must contain every ISO date in `[week_start, effective_week_end]`.
- `new_week_end` (when supplied) is strictly after current `week_end` AND
  within 14 days of `week_start`.

A failing write returns `400` with every reason concatenated in `error`.

**Response 200**:

```json
{
  "plan_id":     <int>,
  "new_version": <int>,
  "week_end":    "<YYYY-MM-DD>",
  "applied_at":  "<RFC3339>",
  "source":      "mcp_update_content"
}
```

Side effects on success:
- Previous reports-row state snapshotted to `plan_revisions` (lazy `v1` of the
  app-generated original is written first the first time we touch this plan
  via MCP, then `v_next`).
- Live `reports` row updated (`summary_text`, `narrative_text`, `full_html`,
  `user_prompt`, and `week_end` when `new_week_end` was provided).
- `system_prompt` is **preserved** — content edits don't refresh the athlete
  profile snapshot taken at plan-origination time.

**Response 400**: validation failed.
**Response 403**: writes disabled (`MCP_PLAN_WRITES_ENABLED=false`).
**Response 404**: no open plan exists.

---

### 15. PATCH /api/mcp/v1/plans/current/end  *(write — opt-in)*

Metadata-only extension of `week_end`. Same gating as PUT. **Extend-only** —
rejects any value at or before the current `week_end` (shrinking routes
through the close-block flow). No content re-render.

**Request body**:

```json
{ "new_week_end": "<YYYY-MM-DD>", "source_note": "<string>" }
```

**Response 200**:

```json
{
  "plan_id":     <int>,
  "new_version": <int>,
  "week_end":    "<YYYY-MM-DD>",
  "applied_at":  "<RFC3339>",
  "source":      "mcp_extend_end"
}
```

**Response 400**: new_week_end is not strictly after current, or beyond
the 14-day-from-`week_start` window, or not parseable as YYYY-MM-DD.
**Response 403**: writes disabled.
**Response 404**: no open plan exists.

### 16. GET /api/mcp/v1/block/close-context

Read-only. Returns the inferred block window plus the agent-authoring grounding
bundle. Optional query params `block_end` (default today) and
`initial_block_start` preview a specific window. Always available (Bearer-gated).

**Response 200**:

```json
{
  "window":             { "from": "<YYYY-MM-DD>", "to": "<YYYY-MM-DD>" },
  "bootstrap_required": <bool>,
  "report_exists":      <bool>,
  "suggested_plan_window": { "from": "<YYYY-MM-DD>", "to": "<YYYY-MM-DD>" },
  "plan_exists":        <bool>,
  "block_context_markdown":   "<string>",
  "recent_report_narratives": [ { "week_start": "<YYYY-MM-DD>", "week_end": "<YYYY-MM-DD>", "narrative": "<string>" } ],
  "athlete_profile_markdown": "<string>"
}
```

### 17. PUT /api/mcp/v1/block/report  *(write — opt-in)*

Persists an agent-authored `weekly_report` for the closed block. Gated by
`MCP_CLOSE_BLOCK_ENABLED`. Window start inferred from the latest saved report.

**Request body**:

```json
{
  "block_end": "<YYYY-MM-DD>", "initial_block_start": "<YYYY-MM-DD>",
  "summary": "<string>", "narrative": "<string>",
  "change_rationale": "<string>", "user_prompt": "<string>", "source_note": "<string>",
  "overwrite": <bool>
}
```

**Response 200**:

```json
{ "report_id": <int>, "type": "weekly_report", "week_start": "<YYYY-MM-DD>", "week_end": "<YYYY-MM-DD>", "applied_at": "<RFC3339>" }
```

**Response 400**: content convention (summary non-empty ≤ 5 lines, narrative ≥
300, change_rationale non-empty) or window inference (no prior report without
`initial_block_start`; end before start). **403**: writes disabled.
**409**: a report already exists for the window and `overwrite` is not `true`.

### 18. PUT /api/mcp/v1/block/plan  *(write — opt-in)*

Creates a `weekly_plan` for the supplied window (distinct from PUT
/plans/current, which edits an open plan). Same gating.

**Request body**:

```json
{
  "week_start": "<YYYY-MM-DD>", "week_end": "<YYYY-MM-DD>",
  "summary": "<string>", "narrative": "<string>",
  "change_rationale": "<string>", "user_prompt": "<string>", "source_note": "<string>",
  "overwrite": <bool>
}
```

**Response 200**: same shape as endpoint 17 with `"type": "weekly_plan"`.
**Response 400**: summary ≤ 1000, narrative ≥ 300, per-day ISO date anchors
across `[week_start, week_end]`, and a sane forward window (≤ 14 days).
**403**: disabled. **409**: a plan already exists for `week_start` and
`overwrite` is not `true`.

### 19. PUT /api/mcp/v1/block/profile  *(write — opt-in)*

Overwrites the athlete profile with agent-authored markdown after the
8-protected-section + ≥500-char validation, preserving a timestamped backup.
Same gating.

**Request body**:

```json
{ "markdown": "<string>", "change_rationale": "<string>" }
```

**Response 200**:

```json
{ "backup_path": "<string>", "applied_at": "<RFC3339>" }
```

**Response 400**: missing protected section or under the length floor.
**403**: writes disabled.

