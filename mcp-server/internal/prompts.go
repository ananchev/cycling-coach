package internal

import (
	"context"
	"fmt"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// This file implements the 4 prompt templates (§7). Each returns a single
// user-role message that frames the coaching task from the supplied arguments
// and instructs the model to ground itself by calling the named WP6 tools
// first. The server stays a thin stateless proxy: prompt rendering performs no
// app calls and cannot fail on app downtime — the grounding happens when the
// model invokes the referenced tools mid-conversation.

// argOr returns the trimmed prompt argument for key, or def when absent/blank.
func argOr(req *mcp.GetPromptRequest, key, def string) string {
	if req != nil && req.Params != nil {
		if v, ok := req.Params.Arguments[key]; ok {
			if v = strings.TrimSpace(v); v != "" {
				return v
			}
		}
	}
	return def
}

// userPrompt builds a single user-message prompt result.
func userPrompt(description, text string) *mcp.GetPromptResult {
	return &mcp.GetPromptResult{
		Description: description,
		Messages: []*mcp.PromptMessage{
			{Role: "user", Content: &mcp.TextContent{Text: text}},
		},
	}
}

func promptReviewRecentTraining(_ context.Context, req *mcp.GetPromptRequest) (*mcp.GetPromptResult, error) {
	lastDays := argOr(req, "last_days", "28")
	text := fmt.Sprintf(
		"Review my recent training block (last %s days).\n\n"+
			"First ground yourself in real data: call the `get_training_block_context` tool "+
			"with last_days=%s, then call the `get_progress` tool for the same window. "+
			"Use only what those tools return — do not assume numbers.\n\n"+
			"Then give me:\n"+
			"1. What went well and what deviated from the plan\n"+
			"2. The key metrics that moved (cite the actual values)\n"+
			"3. Fatigue / over-reaching risk signals\n"+
			"4. Concrete, specific recommendations for the next block",
		lastDays, lastDays,
	)
	return userPrompt("Review a recent training block grounded in real metrics.", text), nil
}

func promptPlanOutdoorRide(_ context.Context, req *mcp.GetPromptRequest) (*mcp.GetPromptResult, error) {
	terrain := argOr(req, "terrain", "(unspecified terrain)")
	duration := argOr(req, "duration_min", "(unspecified)")
	date := argOr(req, "date", "")
	notes := argOr(req, "notes", "")

	var b strings.Builder
	b.WriteString("Help me plan an upcoming outdoor ride.\n\n")
	fmt.Fprintf(&b, "- Terrain: %s\n", terrain)
	fmt.Fprintf(&b, "- Duration: ~%s min\n", duration)
	if date != "" {
		fmt.Fprintf(&b, "- Date: %s\n", date)
	}
	if notes != "" {
		fmt.Fprintf(&b, "- Extra context: %s\n", notes)
	}
	b.WriteString(
		"\nFirst ground yourself: call the `get_athlete_profile`, `get_zone_config`, " +
			"and `get_progress` tools. Use my real zones, goals, and current fitness — " +
			"not generic defaults.\n\n" +
			"Then give me a pacing plan with power/HR targets per zone, a fuelling strategy " +
			"(carbs per hour, hydration), and a climb strategy specific to this terrain and " +
			"my current shape.")
	return userPrompt("Plan pacing, fuelling, and climb strategy for an upcoming ride.", b.String()), nil
}

func promptEquipmentAdvice(_ context.Context, req *mcp.GetPromptRequest) (*mcp.GetPromptResult, error) {
	topic := argOr(req, "topic", "(unspecified topic)")
	text := fmt.Sprintf(
		"I want equipment / gear advice on: %s.\n\n"+
			"First call the `get_athlete_profile` tool and ground your advice in my actual "+
			"goals, constraints, typical terrain, and rider profile — avoid generic advice.\n\n"+
			"Then give specific recommendations with trade-offs, and flag anything in my "+
			"profile that changes the usual default choice.",
		topic,
	)
	return userPrompt("Equipment advice grounded in the athlete profile.", text), nil
}

func promptExplainWorkout(_ context.Context, req *mcp.GetPromptRequest) (*mcp.GetPromptResult, error) {
	ref := argOr(req, "workout_ref", "")
	target := ref
	if target == "" {
		target = "the workout I will identify"
	}
	text := fmt.Sprintf(
		"Explain the physiology and coaching intent behind this workout: %s.\n\n"+
			"First call the `get_workout` tool to ground yourself in the real ride data: "+
			"pass id=%q if it is numeric, otherwise pass wahoo_id, or list workouts for that "+
			"date to resolve it. Use the actual zones, intensity, duration, and linked notes.\n\n"+
			"Then explain what the session targeted physiologically, how well it was executed "+
			"versus intent, and what adaptation it drives.",
		target, ref,
	)
	return userPrompt("Explain the physiology and intent of a specific workout.", text), nil
}
