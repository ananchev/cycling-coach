# MCP Plan-Update — Design (not yet implemented)

This is a forward-looking design captured before the build starts. Decisions
listed under "Locked decisions" were already negotiated and are not open for
re-debate during implementation — only revisit them with evidence from the
build that they were wrong.

## Goal

Let the MCP-connected model modify the **current open plan** (the latest
`weekly_plan` whose period has no matching `weekly_report` yet), without
going through `GenerateCloseBlock`.

Two use cases:

- **A — Content update from chat.** The operator discusses the plan with
  Claude; Claude proposes a revised plan; the tool persists it.
- **B — Lifecycle edits.** "Travelling Wed–Fri, swap those sessions"
  (content) and "extend the active period before I close it" (just
  `week_end`).

## What stays the same

- `Orchestrator.GenerateCloseBlock`, `Orchestrator.Generate`, the assembler,
  the prompt templates — untouched. App-driven plans render exactly as today.
- The plan's storage row (`reports` table with `type=weekly_plan`) — same
  shape, gains a sibling `plan_revisions` table.

## Locked decisions

| # | Decision | Why |
|--|--|--|
| 1 | **Lazy snapshotting** | Most plans are never MCP-edited. First MCP write captures `v1=original` + `v2=edit` to `plan_revisions`. Keeps the table empty for operators who never use the feature. |
| 2 | **Extend-only `week_end`** | `extend_current_plan_end` rejects `new_week_end <= current week_end`. Shrinking ("closing earlier than planned") routes to the existing close-block flow. |
| 3 | **Reuse the prompt-write token store, with a `kind` field** | One in-memory store, one mutex, one TTL sweep. `kind = "prompt" \| "plan"`. `take()` enforces kind match so a prompt token can't be replayed as a plan token. Plan tokens get a `PLT_` prefix to be visually distinct from `PCT_` (prompt) tokens in logs. |
| 4 | **Preview returns the grounding bundle; update requires a non-empty `change_rationale`** | The calling model sees what a fresh app-generation would have been grounded on (athlete profile, plan instructions, last report narrative, rides done so far) so it can self-conform. The required rationale field forces the model to articulate why the change is being made — that text is the conversation-context capture. |
| 5 | **Add a composed `get_plan_edit_context` read tool** | Saves a 3–4 read-tool chain before the first preview. Mirrors the existing `get_training_block_context` convenience. |

## Storage — new table

```sql
CREATE TABLE plan_revisions (
  id             INTEGER PRIMARY KEY,
  plan_id        INTEGER NOT NULL REFERENCES reports(id),
  version        INTEGER NOT NULL,       -- monotonic per plan_id; 1 = original, 2+ = edits
  summary_text   TEXT,
  narrative_text TEXT,
  full_html      TEXT,
  system_prompt  TEXT,
  user_prompt    TEXT,                   -- for MCP edits: marker + rationale + grounding sha256
  week_end       DATE NOT NULL,          -- captured here too so extends are recoverable
  source         TEXT NOT NULL,          -- "app_generate" | "mcp_update_content" | "mcp_extend_end"
  source_note    TEXT,                   -- optional free-text (e.g. brief change_rationale excerpt)
  created_at     DATETIME NOT NULL,
  UNIQUE(plan_id, version)
);
CREATE INDEX idx_plan_revisions_plan_id ON plan_revisions(plan_id);
```

Pure-additive migration; no existing query needs to change.

## MCP server — four new tools

All four are registered only when `MCP_PLAN_WRITES_ENABLED=true`. Tool
annotations are noted next to each name.

### 1. `get_plan_edit_context` — read-only

Annotations: `readOnlyHint: true`, `idempotentHint: true`.

Input: none.

Output:

```json
{
  "current_plan": {
    "id":             <int>,
    "week_start":     "YYYY-MM-DD",
    "week_end":       "YYYY-MM-DD",
    "summary":        "<string>",
    "narrative":      "<string>"
  },
  "last_report_narrative": "<string|null>",
  "rides_so_far": [
    { "date": "YYYY-MM-DD", "type": "<string>", "duration_min": <num>,
      "tss": <num>, "if": <num>, "avg_hr": <num>, "avg_power": <num> }
  ],
  "athlete_profile_excerpt": {
    "zones":            { "ftp_w": <int>, "hr_max_bpm": <int>, "hr_zones": [...], "power_zones": [...] },
    "current_phase":    "<string>",
    "warning_flags":    "<string>",
    "weekly_template":  "<string>"
  },
  "plan_instructions": "<canonical body the app would produce via BuildPrompt for the same period>"
}
```

Returns a 404-shaped tool error when no open plan exists.

### 2. `preview_plan_update` — read-only

Annotations: `readOnlyHint: true`, `idempotentHint: true`.

Input:

```json
{
  "new_summary":   "<string>",
  "new_narrative": "<string>",
  "new_week_end":  "YYYY-MM-DD"    // optional — extend-only rules apply if present
}
```

Output:

```json
{
  "current_plan":       { "summary": "...", "narrative": "...", "week_end": "..." },
  "proposed_plan":      { "summary": "...", "narrative": "...", "week_end": "..." },
  "proposed_sha256":    "<hex>",
  "grounding_context":  { /* same shape as get_plan_edit_context */ },
  "validation_ok":      true | false,
  "validation_errors":  ["..."],
  "confirm_token":      "PLT_<hex>",      // only present when validation_ok = true
  "expires_at":         "<RFC3339>"
}
```

The token binds `(plan_id, sha256(new_summary + "\n" + new_narrative + "\n" + new_week_end))`.

### 3. `update_current_plan` — destructive

Annotations: `destructiveHint: true`, `idempotentHint: true`,
`readOnlyHint: false`.

Input:

```json
{
  "new_summary":      "<string>",
  "new_narrative":    "<string>",
  "new_week_end":     "YYYY-MM-DD",   // optional
  "change_rationale": "<string, REQUIRED, non-empty>",
  "confirm_token":    "PLT_<hex>"
}
```

Validates token → snapshots current `reports` row to `plan_revisions`
(lazy: also writes `v1` snapshot when none exists yet) → updates `reports`
row content + optional `week_end` → re-renders `full_html` via the existing
`RenderHTML` → returns:

```json
{
  "plan_id":          <int>,
  "new_version":      <int>,
  "week_end":         "YYYY-MM-DD",
  "applied_at":       "<RFC3339>",
  "source":           "mcp_update_content"
}
```

The snapshot's `user_prompt` field carries:

```
[mcp:update_current_plan at=2026-05-24T19:12:03Z]
rationale: <full change_rationale verbatim>
grounding_sha256: <hex of the grounding payload returned by the matching preview>
```

### 4. `extend_current_plan_end` — destructive

Annotations: `destructiveHint: true`, `idempotentHint: true`,
`readOnlyHint: false`.

Input:

```json
{ "new_week_end": "YYYY-MM-DD" }
```

No confirm token — single-field change, fully reversible from
`plan_revisions`. Snapshots → updates `week_end` → returns:

```json
{
  "plan_id":     <int>,
  "new_version": <int>,
  "old_week_end": "YYYY-MM-DD",
  "new_week_end": "YYYY-MM-DD",
  "applied_at":  "<RFC3339>",
  "source":      "mcp_extend_end"
}
```

## App — three new endpoints

Thin proxies behind the same `mcpBearerAuth` middleware:

| Method | Path | Body | Returns |
|--|--|--|--|
| `GET` | `/api/mcp/v1/plans/current` | — | current open plan + grounding bundle (used by `get_plan_edit_context` and `preview_plan_update`) |
| `PUT` | `/api/mcp/v1/plans/current` | `{summary, narrative, week_end?, change_rationale}` | snapshot + content update; returns new revision metadata |
| `PATCH` | `/api/mcp/v1/plans/current/end` | `{week_end}` | snapshot + week_end update only |

All three return 404 when no open plan exists, 403 when
`MCP_PLAN_WRITES_ENABLED=false`.

The snapshot + render logic lives in a new
`internal/reporting/plan_editor.go` so the existing `Orchestrator.Generate`
codepath does not have to learn about MCP-originated writes.

## Always-on validators

These run server-side on every write regardless of the calling model's
self-validation:

- `summary` ≤ 1000 chars (matches the existing Telegram-summary expectation)
- `narrative` ≥ 300 chars (catches truncated/refused responses; mirrors the
  spirit of `validateEvolvedProfile`'s 500-char floor, scaled to plans)
- Narrative must contain every ISO date in `[week_start, week_end]` as a
  substring (anchors per-day structure — a model that drops days fails this
  check)
- `new_week_end` for extend: must be `>` current `week_end` AND within
  14 days of `week_start`

The MCP server runs the same validators client-side during preview so the
model gets fast feedback (purely UX — the app re-enforces every check before
persisting).

## Gating — new env pair

| Env var | Default | Notes |
|--|--|--|
| `MCP_PLAN_WRITES_ENABLED` (MCP server) | `false` | When false, none of the four tools above are registered — claude.ai's connector can't even toggle them on. |
| `MCP_PLAN_WRITES_ENABLED` (app) | `false` | When false, the three write endpoints return 403. |

No allowlist needed — there's only ever one "current open plan" target. The
fail-closed semantics come from: writes off by default, claude.ai per-tool
approval, preview-then-confirm flow for content updates.

## Out of scope (schema supports it for later)

- `rollback_current_plan(version)` tool — trivial against `plan_revisions`.
- Editing closed plans — would need a separate "reopen" design.
- Diff-style content updates (only full-replace is supported in the first
  cut). Adding patch-style edits later is non-breaking.

## Build checklist (when usage resets)

1. Add the `plan_revisions` schema migration (`internal/storage/db.go`)
   plus `storage.GetCurrentOpenPlan`, `storage.SnapshotPlan`,
   `storage.UpdatePlanContent`, `storage.UpdatePlanWeekEnd`,
   `storage.LatestPlanRevisionVersion`.
2. New `internal/reporting/plan_editor.go` — snapshot + content update +
   week_end update + HTML re-render via existing `RenderHTML`.
3. New `internal/web/mcp_plans.go` — `GET/PUT/PATCH /plans/current` handlers
   gated by `MCPPlanWritesEnabled` config.
4. Extend `internal/config/config.go` with `MCPPlanWritesEnabled`.
5. Extend `mountMCPRoutes` to accept a `MCPPlanWriteOptions` arg parallel to
   `MCPWriteOptions`.
6. MCP server: extend `Config` with `PlanWritesEnabled`. Generalize
   `promptTokenStore` to carry a `kind` field; rename `PCT_` token type
   internally to `previewToken{Kind: "prompt"}`; new helper to mint
   `PLT_`-prefixed plan tokens.
7. MCP server: new `internal/plans_write.go` implementing the four tools.
   `validatePlanLocally` mirrors the app's validators.
8. MCP server: `registerPlanWriteTools` in `server.go`, called only when
   `cfg.PlanWritesEnabled`.
9. Tests:
   - App: storage CRUD on `plan_revisions`; handler tests for each gate
     (writes disabled, no open plan, lazy v1 snapshot, content update,
     week_end extend, week_end shrink rejected, length floors, date
     anchor check).
   - MCP server: tool flow tests mirroring the prompt-write test layout
     (preview ok / preview validation failure / token bound to body hash /
     expired token / kind mismatch rejected / app 403 surfaces verbatim).
10. Docs: `CLAUDE.md`, `.env.example`, `docs/mcp-api.md`,
    `mcp-server/README.md`, `mcp-server/.env.example`,
    `mcp-server/contract/api.md` (§13–15), `MCP_SERVER_SPEC.md` (§7b).
11. When the build is done, delete this file (it's a build-plan, not
    long-lived design doc — the implementation lands in the canonical
    references above).
