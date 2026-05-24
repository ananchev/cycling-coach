package internal

import (
	"context"
	"encoding/json"
	"net/url"
	"strconv"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// nowFn returns the current time; overridable in tests.
var nowFn = func() time.Time { return time.Now().UTC() }

// tomorrowISO returns tomorrow's date in YYYY-MM-DD (UTC). It's used as the
// `to` boundary so today's data is included: the app's SQL filter is
// `started_at <= to` parsed as midnight UTC, so to=today excludes anything
// that started after midnight today.
func tomorrowISO() string {
	t := nowFn()
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC).
		AddDate(0, 0, 1).Format("2006-01-02")
}

// fromDaysAgoISO returns (today - n) in YYYY-MM-DD (UTC).
func fromDaysAgoISO(n int) string {
	t := nowFn()
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC).
		AddDate(0, 0, -n).Format("2006-01-02")
}

// This file implements the 10 read-only tools (§6). Each tool is a thin proxy:
// it builds the app path + query from typed input, calls AppClient.Get, and
// returns the app's already-LLM-shaped JSON as a text result. No reshaping —
// the frozen contract (contract/api.md) defines the shapes; we forward them.

// toolResult wraps the app's JSON body as an MCP text result.
func toolResult(body []byte) (*mcp.CallToolResult, any, error) {
	return &mcp.CallToolResult{
		Content: []mcp.Content{&mcp.TextContent{Text: string(body)}},
	}, nil, nil
}

// proxyGet performs GET path and maps success/error to an MCP tool result.
func proxyGet(ctx context.Context, client *AppClient, path string) (*mcp.CallToolResult, any, error) {
	body, err := client.Get(ctx, path)
	if err != nil {
		return MapAppError(err)
	}
	return toolResult(body)
}

// setDateRange writes from/to query params, ensuring today's data is included.
//
// The app's date filter is inclusive on both bounds against a midnight-UTC `to`,
// so `to=today` excludes any record that started after midnight UTC today.
// To dodge that, we always send `to = today + 1` when the caller didn't pin it,
// and translate `last_days` locally (instead of forwarding it) so we can apply
// the same shift.
func setDateRange(q url.Values, from, to *string, lastDays *int) {
	switch {
	case lastDays != nil && *lastDays > 0:
		q.Set("from", fromDaysAgoISO(*lastDays))
		if to != nil {
			q.Set("to", *to)
		} else {
			q.Set("to", tomorrowISO())
		}
	case from != nil && to != nil:
		q.Set("from", *from)
		q.Set("to", *to)
	case from != nil:
		q.Set("from", *from)
		q.Set("to", tomorrowISO())
	case to != nil:
		q.Set("to", *to)
	}
}

func withQuery(path string, q url.Values) string {
	if len(q) == 0 {
		return path
	}
	return path + "?" + q.Encode()
}

// ── Grounding tools ───────────────────────────────────────────────────────────

func toolGetAthleteProfile(ctx context.Context, client *AppClient, _ noInput) (*mcp.CallToolResult, any, error) {
	return proxyGet(ctx, client, "/api/mcp/v1/profile")
}

func toolGetZoneConfig(ctx context.Context, client *AppClient, _ noInput) (*mcp.CallToolResult, any, error) {
	return proxyGet(ctx, client, "/api/mcp/v1/zone-config")
}

// ── Composed tools ────────────────────────────────────────────────────────────

func toolGetTrainingBlockContext(ctx context.Context, client *AppClient, in blockContextInput) (*mcp.CallToolResult, any, error) {
	q := url.Values{}
	if in.Current != nil && *in.Current {
		q.Set("block", "current")
	}
	setDateRange(q, in.From, in.To, in.LastDays)
	return proxyGet(ctx, client, withQuery("/api/mcp/v1/block-context", q))
}

func toolGetProgress(ctx context.Context, client *AppClient, in progressInput) (*mcp.CallToolResult, any, error) {
	q := url.Values{}
	if in.From != nil {
		q.Set("from", *in.From)
	}
	// Always send to=tomorrow so today's workouts feed into the snapshot
	// (see setDateRange comment for the same boundary issue).
	q.Set("to", tomorrowISO())
	if in.AerobicOnlyEF != nil {
		q.Set("aerobic_only_ef", strconv.FormatBool(*in.AerobicOnlyEF))
	}
	return proxyGet(ctx, client, withQuery("/api/mcp/v1/progress", q))
}

// ── Granular drill-down tools ─────────────────────────────────────────────────

func toolListWorkouts(ctx context.Context, client *AppClient, in listWorkoutsInput) (*mcp.CallToolResult, any, error) {
	q := url.Values{}
	setDateRange(q, in.From, in.To, in.LastDays)
	if in.Type != nil {
		q.Set("type", *in.Type)
	}
	if in.Limit != nil {
		q.Set("limit", strconv.Itoa(*in.Limit))
	}
	return proxyGet(ctx, client, withQuery("/api/mcp/v1/workouts", q))
}

func toolGetWorkout(ctx context.Context, client *AppClient, in getWorkoutInput) (*mcp.CallToolResult, any, error) {
	hasID := in.ID != nil
	hasWahoo := in.WahooID != nil && *in.WahooID != ""
	if hasID == hasWahoo { // both set or neither set
		return ToolError("get_workout requires exactly one of id or wahoo_id")
	}
	if hasID {
		return proxyGet(ctx, client, "/api/mcp/v1/workouts/"+strconv.FormatInt(*in.ID, 10))
	}
	// Resolve wahoo_id → internal id via the list endpoint, then fetch detail.
	// This two-step is sanctioned by the contract (workouts?wahoo_id= exists
	// specifically for MCP internal-id resolution).
	q := url.Values{}
	q.Set("wahoo_id", *in.WahooID)
	q.Set("limit", "1")
	body, err := client.Get(ctx, withQuery("/api/mcp/v1/workouts", q))
	if err != nil {
		return MapAppError(err)
	}
	var env struct {
		Items []struct {
			ID int64 `json:"id"`
		} `json:"items"`
	}
	if jerr := json.Unmarshal(body, &env); jerr != nil {
		return AppUnavailableError(jerr)
	}
	if len(env.Items) == 0 {
		return NotFoundError("workout")
	}
	return proxyGet(ctx, client, "/api/mcp/v1/workouts/"+strconv.FormatInt(env.Items[0].ID, 10))
}

func toolListNotes(ctx context.Context, client *AppClient, in listNotesInput) (*mcp.CallToolResult, any, error) {
	q := url.Values{}
	setDateRange(q, in.From, in.To, in.LastDays)
	if in.Type != nil {
		q.Set("type", *in.Type)
	}
	if in.WorkoutID != nil {
		q.Set("workout_id", strconv.FormatInt(*in.WorkoutID, 10))
	}
	if in.Query != nil {
		q.Set("query", *in.Query)
	}
	if in.Limit != nil {
		q.Set("limit", strconv.Itoa(*in.Limit))
	}
	return proxyGet(ctx, client, withQuery("/api/mcp/v1/notes", q))
}

func toolGetBodyMetrics(ctx context.Context, client *AppClient, in windowInput) (*mcp.CallToolResult, any, error) {
	q := url.Values{}
	setDateRange(q, in.From, in.To, in.LastDays)
	if in.Limit != nil {
		q.Set("limit", strconv.Itoa(*in.Limit))
	}
	return proxyGet(ctx, client, withQuery("/api/mcp/v1/body-metrics", q))
}

func toolListReports(ctx context.Context, client *AppClient, in listReportsInput) (*mcp.CallToolResult, any, error) {
	q := url.Values{}
	if in.Type != nil {
		q.Set("type", *in.Type)
	}
	if in.Limit != nil {
		q.Set("limit", strconv.Itoa(*in.Limit))
	}
	return proxyGet(ctx, client, withQuery("/api/mcp/v1/reports", q))
}

func toolGetReport(ctx context.Context, client *AppClient, in getReportInput) (*mcp.CallToolResult, any, error) {
	byID := in.ID != nil
	byTypeWeek := in.Type != nil && in.WeekStart != nil
	byLatest := in.LatestType != nil

	forms := 0
	for _, set := range []bool{byID, byTypeWeek, byLatest} {
		if set {
			forms++
		}
	}
	if forms != 1 {
		return ToolError("get_report requires exactly one of: id, (type and week_start), or latest_type")
	}

	switch {
	case byID:
		return proxyGet(ctx, client, "/api/mcp/v1/reports/"+strconv.FormatInt(*in.ID, 10))
	case byTypeWeek:
		q := url.Values{}
		q.Set("type", *in.Type)
		q.Set("week_start", *in.WeekStart)
		return proxyGet(ctx, client, withQuery("/api/mcp/v1/reports", q))
	default: // byLatest
		q := url.Values{}
		q.Set("latest", *in.LatestType)
		return proxyGet(ctx, client, withQuery("/api/mcp/v1/reports", q))
	}
}

// addTool registers a typed tool whose handler closes over the shared AppClient.
func addTool[In any](s *mcp.Server, client *AppClient, t *mcp.Tool,
	fn func(context.Context, *AppClient, In) (*mcp.CallToolResult, any, error)) {
	mcp.AddTool(s, t, func(ctx context.Context, _ *mcp.CallToolRequest, in In) (*mcp.CallToolResult, any, error) {
		return fn(ctx, client, in)
	})
}
