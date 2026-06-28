package internal

import (
	"context"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// NewServer builds and returns the MCP server with all tools and prompts registered.
// Capability registration happens here (§6 tools, §7 prompts).
// Tool implementations are stubs — replaced by real mTLS calls in WP6.
// Prompt implementations are stubs — replaced by real grounding logic in WP7.
func NewServer(cfg *Config, client *AppClient) *mcp.Server {
	s := mcp.NewServer(&mcp.Implementation{
		Name:    "cycling-coach-mcp",
		Version: "1.0.0",
	}, &mcp.ServerOptions{
		Instructions: "Read-only MCP server for a personal cycling training assistant. " +
			"Provides access to the athlete's workouts, metrics, zone data, notes, " +
			"body metrics, training reports, progress KPIs, and athlete profile.",
	})

	registerTools(s, client)
	// One token store backs every two-step preview/update flow; kinds in the
	// store discriminate prompts vs plans so cross-flow replay is rejected.
	tokens := newPromptTokenStore(cfg.PromptPreviewTokenTTL)
	if cfg.PromptWritesEnabled {
		registerPromptWriteTools(s, client, tokens)
	}
	// get_plan_edit_context is read-only and available even without writes
	// — the calling model may want to inspect plan context regardless.
	registerPlanReadTools(s, client)
	if cfg.PlanWritesEnabled {
		registerPlanWriteTools(s, client, tokens)
	}
	// get_close_block_context is read-only and registered unconditionally; the
	// six preview/write tools register only when close-block writes are on.
	registerCloseBlockReadTools(s, client)
	if cfg.CloseBlockEnabled {
		registerCloseBlockWriteTools(s, client, tokens)
	}
	registerPrompts(s)
	return s
}

// registerCloseBlockReadTools wires get_close_block_context. Pure read —
// registered unconditionally so the agent can inspect the close-block window
// and grounding without requiring MCP_CLOSE_BLOCK_ENABLED.
func registerCloseBlockReadTools(s *mcp.Server, client *AppClient) {
	addTool(s, client, &mcp.Tool{
		Name:        "get_close_block_context",
		Description: "Returns everything needed to close the current training block as the authoring agent: the inferred block window (and whether a bootstrap initial_block_start is required on a first-ever close), overwrite warnings for the report/plan windows, the assembled block grounding (same view the report generator uses), the up-to-3 most recent report narratives for continuity, and the athlete profile markdown. Call this first, reason over it, then author the report, the patched profile, and the next plan.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, IdempotentHint: true},
	}, toolGetCloseBlockContext)
}

// registerCloseBlockWriteTools wires the three preview→write pairs for the
// agent-authored close-block flow. Only called when MCP_CLOSE_BLOCK_ENABLED=true
// so claude.ai's connector cannot toggle them on otherwise. The destructive
// writes carry destructiveHint so the client prompts the user before executing.
func registerCloseBlockWriteTools(s *mcp.Server, client *AppClient, store *promptTokenStore) {
	addTool(s, client, &mcp.Tool{
		Name:        "preview_block_report",
		Description: "Step 1 of writing the closed-block report. Validates the proposed summary + narrative and returns a single-use confirm token (withheld when validation fails, with the reasons inline). Read-only — nothing is persisted.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, IdempotentHint: true},
	}, func(ctx context.Context, c *AppClient, in previewBlockReportInput) (*mcp.CallToolResult, any, error) {
		return toolPreviewBlockReport(ctx, c, store, in)
	})

	addTool(s, client, &mcp.Tool{
		Name:        "submit_block_report",
		Description: "Step 2: persists the agent-authored weekly_report for the closed block after validating the confirm_token (bound to block_end + content) and a non-empty change_rationale. The window start is inferred from the latest saved report. If a report already exists for the window the write is rejected with a conflict unless overwrite=true — set that ONLY after the athlete explicitly confirms replacing it.",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: ptrBool(true), IdempotentHint: true, ReadOnlyHint: false},
	}, func(ctx context.Context, c *AppClient, in submitBlockReportInput) (*mcp.CallToolResult, any, error) {
		return toolSubmitBlockReport(ctx, c, store, in)
	})

	addTool(s, client, &mcp.Tool{
		Name:        "preview_profile_update",
		Description: "Step 1 of patching the athlete profile. Validates the proposed full markdown (length floor + all 8 protected section headings present) and returns a single-use confirm token. Read-only.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, IdempotentHint: true},
	}, func(ctx context.Context, c *AppClient, in previewProfileUpdateInput) (*mcp.CallToolResult, any, error) {
		return toolPreviewProfileUpdate(ctx, c, store, in)
	})

	addTool(s, client, &mcp.Tool{
		Name:        "update_athlete_profile",
		Description: "Step 2: overwrites the athlete profile with the agent-authored markdown after validating the confirm_token and change_rationale. The previous profile is preserved as a timestamped backup. The app re-validates the 8 protected sections before writing.",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: ptrBool(true), IdempotentHint: true, ReadOnlyHint: false},
	}, func(ctx context.Context, c *AppClient, in updateProfileInput) (*mcp.CallToolResult, any, error) {
		return toolUpdateAthleteProfile(ctx, c, store, in)
	})

	addTool(s, client, &mcp.Tool{
		Name:        "preview_next_plan",
		Description: "Step 1 of creating the next plan. Validates the proposed summary + narrative + window (per-day ISO date anchors, ≤14-day forward window) and returns a single-use confirm token. Read-only.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, IdempotentHint: true},
	}, func(ctx context.Context, c *AppClient, in previewNextPlanInput) (*mcp.CallToolResult, any, error) {
		return toolPreviewNextPlan(ctx, c, store, in)
	})

	addTool(s, client, &mcp.Tool{
		Name:        "create_next_plan",
		Description: "Step 2: persists the agent-authored weekly_plan for the supplied window after validating the confirm_token and change_rationale. If a plan already exists for week_start the write is rejected with a conflict unless overwrite=true — set that ONLY after the athlete explicitly confirms replacing it. This creates a fresh plan — use update_current_plan to edit an already-open one.",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: ptrBool(true), IdempotentHint: true, ReadOnlyHint: false},
	}, func(ctx context.Context, c *AppClient, in createNextPlanInput) (*mcp.CallToolResult, any, error) {
		return toolCreateNextPlan(ctx, c, store, in)
	})
}

// registerPromptWriteTools wires the preview / update / reset tools used to
// mutate prompt overrides via MCP. Only called when the server is configured
// with MCP_PROMPT_WRITES_ENABLED=true so claude.ai's connector cannot toggle
// them on at all when the operator hasn't opted in. tool annotations carry
// destructiveHint/idempotentHint/readOnlyHint so the client surfaces these
// as write operations and prompts the user before execution.
func registerPromptWriteTools(s *mcp.Server, client *AppClient, store *promptTokenStore) {
	addTool(s, client, &mcp.Tool{
		Name:        "preview_prompt_change",
		Description: "Step 1 of the two-step prompt update flow. Returns the currently-active body, the proposed body, any validation errors, and a short-lived confirm token. Call this first so the operator can review the diff before any write happens. Read-only — no file is touched.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, IdempotentHint: true},
	}, func(ctx context.Context, c *AppClient, in previewPromptInput) (*mcp.CallToolResult, any, error) {
		return toolPreviewPromptChange(ctx, c, store, in)
	})

	addTool(s, client, &mcp.Tool{
		Name:        "update_prompt",
		Description: "Step 2 of the two-step flow. Writes the proposed body to the override file after validating the confirm_token returned by preview_prompt_change. The token is bound to the exact filename + body hash so a stale plan cannot substitute different content. The previous override is preserved as a timestamped backup.",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: ptrBool(true), IdempotentHint: true, ReadOnlyHint: false},
	}, func(ctx context.Context, c *AppClient, in updatePromptInput) (*mcp.CallToolResult, any, error) {
		return toolUpdatePrompt(ctx, c, store, in)
	})

	addTool(s, client, &mcp.Tool{
		Name:        "reset_prompt",
		Description: "Removes the live override file for filename, restoring the baked-in default. The current override body is preserved as a timestamped backup so the change is fully recoverable. No confirm token required — the backup chain is the safety net.",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: ptrBool(true), IdempotentHint: true, ReadOnlyHint: false},
	}, func(ctx context.Context, c *AppClient, in resetPromptInput) (*mcp.CallToolResult, any, error) {
		return toolResetPrompt(ctx, c, in)
	})
}

// ptrBool is a tiny helper to take the address of a bool literal so the MCP
// SDK's optional-bool fields can be set inline.
func ptrBool(b bool) *bool { return &b }

// registerPlanReadTools wires get_plan_edit_context. Pure read — registered
// unconditionally so the calling model can pull plan context without
// requiring MCP_PLAN_WRITES_ENABLED.
func registerPlanReadTools(s *mcp.Server, client *AppClient) {
	addTool(s, client, &mcp.Tool{
		Name:        "get_plan_edit_context",
		Description: "Returns the current open plan together with the grounding bundle the calling model should use when proposing an edit: athlete profile, canonical plan-generation instructions, last weekly_report narrative, and rides done so far in this plan window. Single call replaces a chain of 3-4 read tools. Returns 'no open plan' when there's no weekly_plan without a matching weekly_report.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, IdempotentHint: true},
	}, toolGetPlanEditContext)
}

// registerPlanWriteTools wires the two preview→update tools and the
// metadata-only extend tool. Only called when MCP_PLAN_WRITES_ENABLED=true
// so claude.ai's connector cannot toggle them on otherwise.
func registerPlanWriteTools(s *mcp.Server, client *AppClient, store *promptTokenStore) {
	addTool(s, client, &mcp.Tool{
		Name:        "preview_plan_update",
		Description: "Step 1 of the two-step plan-edit flow. Returns the current plan, the proposed new content (summary + narrative + optional new_week_end), a grounding bundle (athlete profile, canonical plan-generation instructions, last weekly_report, rides done so far), validation errors if any, and a single-use confirm token. Read-only — no plan row is modified.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, IdempotentHint: true},
	}, func(ctx context.Context, c *AppClient, in previewPlanUpdateInput) (*mcp.CallToolResult, any, error) {
		return toolPreviewPlanUpdate(ctx, c, store, in)
	})

	addTool(s, client, &mcp.Tool{
		Name:        "update_current_plan",
		Description: "Step 2 of the two-step flow. Persists the proposed plan content after validating the confirm_token (bound to filename='current' + sha256(summary+narrative+week_end)) and the required non-empty change_rationale. Snapshots the previous plan state to plan_revisions before writing. The optional new_week_end must be strictly after the current week_end (extend-only) and within 14 days of week_start.",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: ptrBool(true), IdempotentHint: true, ReadOnlyHint: false},
	}, func(ctx context.Context, c *AppClient, in updatePlanInput) (*mcp.CallToolResult, any, error) {
		return toolUpdateCurrentPlan(ctx, c, store, in)
	})

	addTool(s, client, &mcp.Tool{
		Name:        "extend_current_plan_end",
		Description: "Metadata-only extension of the current open plan's week_end. Extend-only: rejects any value at or before the current week_end. Snapshots the prior state to plan_revisions; no content re-render. Use for 'I'm not closing the block yet — keep training another N days under the same plan'.",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: ptrBool(true), IdempotentHint: true, ReadOnlyHint: false},
	}, func(ctx context.Context, c *AppClient, in extendPlanEndInput) (*mcp.CallToolResult, any, error) {
		return toolExtendCurrentPlanEnd(ctx, c, in)
	})
}

// ── Tool input types (§6) ─────────────────────────────────────────────────────
// All optional fields use pointer types so the SDK schema marks them as not required.

type noInput struct{}

type windowInput struct {
	From     *string `json:"from,omitempty"     jsonschema:"Start date (YYYY-MM-DD). Defaults to today minus MCP_DEFAULT_WINDOW_DAYS."`
	To       *string `json:"to,omitempty"       jsonschema:"End date (YYYY-MM-DD). Defaults to today."`
	LastDays *int    `json:"last_days,omitempty" jsonschema:"Convenience shorthand: from = today minus last_days, to = today."`
	Limit    *int    `json:"limit,omitempty"    jsonschema:"Maximum number of rows to return (max 200)."`
}

type blockContextInput struct {
	From     *string `json:"from,omitempty"     jsonschema:"Start date (YYYY-MM-DD)."`
	To       *string `json:"to,omitempty"       jsonschema:"End date (YYYY-MM-DD)."`
	LastDays *int    `json:"last_days,omitempty" jsonschema:"Convenience shorthand for date range."`
	Current  *bool   `json:"current,omitempty"  jsonschema:"When true, infer the window from the day after the latest saved report to today."`
}

type progressInput struct {
	From          *string `json:"from,omitempty"            jsonschema:"Start date for the selected period (YYYY-MM-DD)."`
	AerobicOnlyEF *bool   `json:"aerobic_only_ef,omitempty" jsonschema:"When true, compute efficiency factor only for aerobic rides (IF < 0.8). Default true."`
}

type listWorkoutsInput struct {
	From     *string `json:"from,omitempty"     jsonschema:"Start date (YYYY-MM-DD)."`
	To       *string `json:"to,omitempty"       jsonschema:"End date (YYYY-MM-DD)."`
	LastDays *int    `json:"last_days,omitempty" jsonschema:"Convenience shorthand for date range."`
	Type     *string `json:"type,omitempty"     jsonschema:"Filter by workout type (e.g. Cycling, Running)."`
	Limit    *int    `json:"limit,omitempty"    jsonschema:"Maximum number of rows to return (max 200)."`
}

type getWorkoutInput struct {
	ID      *int64  `json:"id,omitempty"       jsonschema:"Internal workout row ID."`
	WahooID *string `json:"wahoo_id,omitempty" jsonschema:"Wahoo external workout ID (exact match)."`
}

type listNotesInput struct {
	From      *string `json:"from,omitempty"       jsonschema:"Start date (YYYY-MM-DD)."`
	To        *string `json:"to,omitempty"         jsonschema:"End date (YYYY-MM-DD)."`
	LastDays  *int    `json:"last_days,omitempty"  jsonschema:"Convenience shorthand for date range."`
	Type      *string `json:"type,omitempty"       jsonschema:"Filter by note type: ride, note, or weight."`
	WorkoutID *int64  `json:"workout_id,omitempty" jsonschema:"Filter notes linked to a specific workout ID."`
	Query     *string `json:"query,omitempty"      jsonschema:"Case-insensitive substring filter on note text."`
	Limit     *int    `json:"limit,omitempty"      jsonschema:"Maximum number of rows to return (max 200)."`
}

type listReportsInput struct {
	Type  *string `json:"type,omitempty"  jsonschema:"Filter by report type: weekly_report, weekly_plan, or all (default all)."`
	Limit *int    `json:"limit,omitempty" jsonschema:"Maximum number of rows to return. Default 10."`
}

type getReportInput struct {
	ID         *int64  `json:"id,omitempty"          jsonschema:"Internal report row ID."`
	Type       *string `json:"type,omitempty"        jsonschema:"Report type (weekly_report or weekly_plan). Used with week_start."`
	WeekStart  *string `json:"week_start,omitempty"  jsonschema:"Week start date (YYYY-MM-DD). Used with type."`
	LatestType *string `json:"latest_type,omitempty" jsonschema:"Return the most recent report of this type (weekly_report or weekly_plan)."`
}

// ── Tool registration (§6) ────────────────────────────────────────────────────

func registerTools(s *mcp.Server, client *AppClient) {
	addTool(s, client, &mcp.Tool{
		Name:        "get_athlete_profile",
		Description: "Returns the athlete's profile as markdown. Primary grounding for climb, equipment, and fitness-level advice.",
	}, toolGetAthleteProfile)

	addTool(s, client, &mcp.Tool{
		Name:        "get_zone_config",
		Description: "Returns FTP, HR max, and all HR/power zone upper bounds. Use before any power- or HR-zone interpretation.",
	}, toolGetZoneConfig)

	addTool(s, client, &mcp.Tool{
		Name:        "get_training_block_context",
		Description: "Returns a full assembled coaching view of the requested training period — the same grounding the report generator uses. Default tool for block-quality discussion and planning. Pass current=true to get the in-progress block since the last report.",
	}, toolGetTrainingBlockContext)

	addTool(s, client, &mcp.Tool{
		Name:        "get_progress",
		Description: "Returns KPIs for the selected period vs the equal-length prior period (aerobic efficiency, TSS, TRIMP, IF, completion rate, weight), plus weekly load series and any saved AI narrative.",
	}, toolGetProgress)

	addTool(s, client, &mcp.Tool{
		Name:        "list_workouts",
		Description: "Returns a compact list of workouts in the requested date range with key summary metrics. Truncates at MCP_MAX_ROWS with a hint to narrow the range.",
	}, toolListWorkouts)

	addTool(s, client, &mcp.Tool{
		Name:        "get_workout",
		Description: "Returns full detail for a single workout: aggregates, power/HR zone percentages, cadence bands, zone timeline markdown, and any linked ride or general notes.",
	}, toolGetWorkout)

	addTool(s, client, &mcp.Tool{
		Name:        "list_notes",
		Description: "Returns athlete notes (ride RPE, general notes, body metrics) filtered by date range, type, workout linkage, or text substring.",
	}, toolListNotes)

	addTool(s, client, &mcp.Tool{
		Name:        "get_body_metrics",
		Description: "Returns body metric readings (weight, body fat, muscle mass, body water, BMR) for the requested period, with first-to-last deltas. Wyze-deduplication aware.",
	}, toolGetBodyMetrics)

	addTool(s, client, &mcp.Tool{
		Name:        "list_reports",
		Description: "Returns a list of training reports and plans with metadata (type, dates, has_summary, has_narrative, delivery status). Default limit 10.",
	}, toolListReports)

	addTool(s, client, &mcp.Tool{
		Name:        "get_report",
		Description: "Returns the full summary and narrative markdown for a single training report or plan. Lookup by id, by type+week_start, or by latest_type.",
	}, toolGetReport)
}

// ── Prompt registration (§7) ──────────────────────────────────────────────────

func registerPrompts(s *mcp.Server) {
	s.AddPrompt(&mcp.Prompt{
		Name:        "review-recent-training",
		Description: "Analyse a recent training block: what went well, what deviated, key metrics, and risks going forward.",
		Arguments: []*mcp.PromptArgument{
			{Name: "last_days", Description: "Number of days to look back (default 28).", Required: false},
		},
	}, promptReviewRecentTraining)

	s.AddPrompt(&mcp.Prompt{
		Name:        "plan-outdoor-ride",
		Description: "Discuss pacing, fuelling, and climb strategy for an upcoming outdoor ride given the athlete's current fitness.",
		Arguments: []*mcp.PromptArgument{
			{Name: "terrain", Description: "Terrain type or route description.", Required: true},
			{Name: "duration_min", Description: "Expected ride duration in minutes.", Required: true},
			{Name: "date", Description: "Planned date (YYYY-MM-DD).", Required: false},
			{Name: "notes", Description: "Any extra context (weather, goals, concerns).", Required: false},
		},
	}, promptPlanOutdoorRide)

	s.AddPrompt(&mcp.Prompt{
		Name:        "equipment-advice",
		Description: "Get equipment and gear advice grounded in the athlete's profile, goals, and typical terrain.",
		Arguments: []*mcp.PromptArgument{
			{Name: "topic", Description: "Topic to discuss (e.g. tyres, gearing, bike fit, nutrition products).", Required: true},
		},
	}, promptEquipmentAdvice)

	s.AddPrompt(&mcp.Prompt{
		Name:        "explain-workout",
		Description: "Explain the physiology and coaching intent behind a specific workout.",
		Arguments: []*mcp.PromptArgument{
			{Name: "workout_ref", Description: "Workout ID or date (YYYY-MM-DD) to look up.", Required: true},
		},
	}, promptExplainWorkout)
}
