package reporting

// This file holds the baked-in prompt templates. Each Template here is the
// fallback used when the override directory does not contain a matching file.
//
// Variable placeholders use {{name}} substitution (no loops/conditionals). The
// pre-rendered values are produced by the caller — see assembler.go, progress.go,
// profile_evolver.go, profile_patcher.go.
//
// When you change a default body, update the Variables slice for the same
// promptDef so the admin UI documents the new variable surface.

func builtinPromptDefs() []promptDef {
	return []promptDef{
		{
			Capability: CapReport,
			Kind:       KindUser,
			Filename:   "report_user.md",
			Variables: []string{
				"period_from", "period_to",
				"period_calendar", "rides_block",
				"body_metrics_block", "notes_block",
				"prior_plan_block", "output_format_block",
			},
			// Load-bearing markers — a rewrite that drops these silently
			// breaks coaching quality: the calendar anchors weekday names,
			// the rides block is the structured-data backbone, and the
			// output_format block is the JSON contract Claude must follow.
			RequiredMarkers: []string{
				"## Exact calendar for this period",
				"{{rides_block}}",
				"{{output_format_block}}",
			},
			Default: defaultReportUserPrompt,
		},
		{
			Capability: CapPlan,
			Kind:       KindUser,
			Filename:   "plan_user.md",
			Variables: []string{
				"period_from", "period_to",
				"period_calendar", "rides_block",
				"body_metrics_block", "notes_block",
				"preceding_reports_block", "user_prompt_block",
				"output_format_block",
			},
			RequiredMarkers: []string{
				"## Exact calendar for this period",
				"{{rides_block}}",
				"{{output_format_block}}",
			},
			Default: defaultPlanUserPrompt,
		},
		{
			Capability: CapProgress,
			Kind:       KindSystem,
			Filename:   "progress_system.md",
			Variables:  nil,
			Default:    defaultProgressSystemPrompt,
		},
		{
			Capability: CapProgress,
			Kind:       KindUser,
			Filename:   "progress_user.md",
			Variables:  []string{"athlete_profile", "kpi_data"},
			Default:    defaultProgressUserPrompt,
		},
		{
			Capability: CapProfileEvolve,
			Kind:       KindUser,
			Filename:   "profile_evolve_user.md",
			Variables:  []string{"n", "current_profile", "reports_section"},
			Default:    defaultProfileEvolveUserPrompt,
		},
		{
			Capability: CapProfilePatch,
			Kind:       KindUser,
			Filename:   "profile_patch_user.md",
			Variables: []string{
				"current_profile", "report_narrative",
				"week_ending", "total_tss", "key_session", "avg_drift",
			},
			Default: defaultProfilePatchUserPrompt,
		},
	}
}

// ── report (user) ─────────────────────────────────────────────────────────────

const defaultReportUserPrompt = `Generate a training report for the period from {{period_from}} to {{period_to}}.

Analyse what actually happened in this period. Where the athlete followed the plan, confirm it. Where they deviated, explain the implications. Highlight key metrics (HR drift/decoupling, TSS, power trends).

When evaluating structured sessions against a plan target (e.g. '45 min at 200W'), use the power zone timeline to find the main block duration and average — not the AvgP(W) column, which is the session-wide average diluted by warm-up and cool-down. A Z1 block at the start and end of a structured ride is a planned component, not a deviation.

The AvgHR column is also the session-wide average including warm-up and cool-down. Never cite it as HR compliance evidence for structured sessions — it will always read lower than actual working-block HR. To check an HR constraint: (1) find the main working block(s) in the power zone timeline by their start/end minutes, (2) read the HR zone timeline for those same minutes, (3) report the working-block HR average and peak zone. For example: if power shows two 15-min Z2 blocks at 10–25 min and 30–45 min, the relevant HR is what the HR zone timeline shows for those windows — not the session average.

When a session prescription includes an explicit success criterion, treat it as the primary pass/fail gate. Conditional in-session adjustments in the plan (e.g. 'reduce power if HR exceeds X') are coaching guidance — use your judgment to decide whether failing to apply them represents a meaningful deviation or simply a harder-than-expected execution. The answer depends on context: a minor HR overshoot on an otherwise successful block is different from a session where the HR constraint was the whole point.

## Exact calendar for this period

Use the exact weekday/date mappings below when naming days in the output. Do not infer or rename weekdays separately from these dates.

{{period_calendar}}
{{rides_block}}{{body_metrics_block}}{{notes_block}}{{prior_plan_block}}{{output_format_block}}`

// ── plan (user) ───────────────────────────────────────────────────────────────

const defaultPlanUserPrompt = `Generate a training plan for the period from {{period_from}} to {{period_to}}.

Based on the athlete profile and recent training load, prescribe specific sessions for each day. Include target zones, duration, and the coaching rationale for each session.

## Exact calendar for this period

Use the exact weekday/date mappings below when naming days in the output. Do not infer or rename weekdays separately from these dates.

{{period_calendar}}
{{rides_block}}{{body_metrics_block}}{{notes_block}}{{preceding_reports_block}}{{user_prompt_block}}{{output_format_block}}`

// ── progress (system + user) ──────────────────────────────────────────────────

const defaultProgressSystemPrompt = `You are an expert cycling coach analyzing a physiological progress snapshot for your athlete.

You communicate clearly, directly, and objectively. Ground your interpretation in sports science concepts such as TSS, TRIMP, intensity factor, aerobic efficiency, durability, and consistency.

Trend direction is raw only:
- "up" means the current period value is higher than the prior period value
- "down" means the current period value is lower than the prior period value
- "steady" means the change is small enough to be treated as stable

Do not assume that every up or down movement is automatically good or bad. Judge it in the context of the athlete profile, training phase, and the metric itself.`

const defaultProgressUserPrompt = `Please analyze the following long-term KPI trends.

Use the athlete profile as the primary coaching context. The profile describes the athlete's current phase, goals, constraints, warning flags, and coaching expectations.

KPI quick reference:
- Aerobic Efficiency (EF): power produced per unit of heart-rate cost. Higher is usually better.
- Endurance Durability (Decoupling): cardiovascular drift over long rides. Lower is usually better.
- Active Calorie Burn: total recorded workout calories across the selected period.
- Cumulative TSS: external training load across the selected period.
- Cumulative TRIMP: internal cardiovascular load across the selected period.
- Average IF: average workout intensity relative to threshold.
- Completion Rate: percentage of days that contained a real workout rather than only a placeholder day.
- Average Weight: average recorded body weight in the selected period.

Here is the athlete's current profile and coaching context:
<athlete_profile>
{{athlete_profile}}
</athlete_profile>

Here is the aggregated KPI data for the selected period compared to the prior period:
<kpi_data>
{{kpi_data}}
</kpi_data>

Provide a concise, 3-part analysis formatted in Markdown:
1. **Executive Summary:** A 2-sentence overview of how the athlete is responding to the training load.
2. **Key Physiological Shifts:** Explain what the KPI changes suggest about aerobic engine, durability, consistency, and load balance.
3. **Coaching Recommendation:** Suggest 1-2 macro adjustments for the upcoming block based on the athlete's phase and the observed trends.

Do not invent metrics that are not present. Keep the analysis practical and specific.`

// ── profile_evolve (user) ─────────────────────────────────────────────────────

const defaultProfileEvolveUserPrompt = `You are a cycling coach maintaining an athlete profile that serves as the system prompt for generating weekly training reports and plans.

Below is the current athlete profile followed by the last {{n}} weekly training reports (oldest first). Based on the training trends, performance progression, and patterns in these reports, produce an UPDATED version of the athlete profile.

Rules:
- Output ONLY the updated profile markdown — no preamble, no explanation, no code fences
- Preserve the exact markdown structure and ALL section headings of the original
- The following sections MUST appear verbatim in the output (you may update their content but never remove or rename them):
  - "Heart Rate Zones"
  - "Power Zones"
  - "How to interpret the pre-computed metrics"
  - "Your role as coach"
  - "Weekly structure template"
  - "Warning flags"
  - "Recent training weeks"
  - "Stelvio readiness milestones"
- Update numeric values (FTP, HR zones, power zones, weight) ONLY when there is clear evidence of sustained change across multiple reports
- Update "Training history and current phase" to reflect recent progression from the reports
- Update "Last Updated" to today's date
- Keep coaching philosophy and personal goals intact unless the reports clearly indicate a shift

## Current athlete profile

{{current_profile}}

## Last {{n}} weekly training reports (oldest first)
{{reports_section}}`

// ── profile_patch (user) ──────────────────────────────────────────────────────

const defaultProfilePatchUserPrompt = `You are updating a cycling athlete profile after a weekly training block was closed.

Your task is to produce a small JSON patch for exactly three sections of the profile. Do NOT output the full profile — only the JSON object described below.

## Current athlete profile

{{current_profile}}

## Just-generated weekly report narrative

{{report_narrative}}

## Raw week metrics

- Week ending: {{week_ending}}
- Total TSS: {{total_tss}}
- Key session: {{key_session}}
- Average HR drift (steady rides only; interval/variable rides excluded): {{avg_drift}}

## Instructions

Produce a JSON object with exactly three fields:

1. "recent_weeks_row": A single markdown table row to append to the "## Recent training weeks" table.
   Format: "| <week ending date> | <TSS> | <key session summary> | <steady-ride avg drift> | <brief note> |"
   Use the "Average HR drift" value verbatim (it already carries "%" or "n/a"); it reflects steady rides only, so do not treat it as characterising an interval session.
   Keep the key session summary under 30 characters. The note should be a short forward-looking comment.

2. "milestones": An object mapping milestone numbers (as strings "1" through "7") to their updated status.
   Use "✅ Met" when the report data shows the milestone criteria were clearly achieved this week.
   Use "⬜ Not yet" for milestones not yet met.
   Use "🟡 Close" when the data shows the athlete is within reach but hasn't definitively hit the criterion.
   Be conservative — only mark "✅ Met" when the evidence is unambiguous.

3. "last_updated": Today's date in YYYY-MM-DD format.

Respond with ONLY the JSON object. No explanation, no code fences, no preamble.`
