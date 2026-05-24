package internal

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// pinNow fixes nowFn to a known UTC instant for the duration of the test, so
// the date arithmetic in setDateRange / tomorrowISO is deterministic.
func pinNow(t *testing.T, iso string) {
	t.Helper()
	parsed, err := time.Parse("2006-01-02", iso)
	if err != nil {
		t.Fatalf("pinNow: %v", err)
	}
	prev := nowFn
	nowFn = func() time.Time { return parsed }
	t.Cleanup(func() { nowFn = prev })
}

// ── helpers ───────────────────────────────────────────────────────────────────

func sp(s string) *string { return &s }
func ip(i int) *int       { return &i }
func i64p(i int64) *int64 { return &i }
func bp(b bool) *bool     { return &b }

func resultText(t *testing.T, r *mcp.CallToolResult) string {
	t.Helper()
	if r == nil {
		t.Fatal("nil CallToolResult")
	}
	if len(r.Content) != 1 {
		t.Fatalf("expected 1 content block, got %d", len(r.Content))
	}
	tc, ok := r.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatalf("expected *mcp.TextContent, got %T", r.Content[0])
	}
	return tc.Text
}

func sameQuery(a, b url.Values) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		bv, ok := b[k]
		if !ok || !slices.Equal(v, bv) {
			return false
		}
	}
	return true
}

type capture struct {
	path  string
	query url.Values
	calls int
}

// mockApp returns an AppClient pointed at a TLS mock that records the request
// and replies with the given status + body.
func mockApp(t *testing.T, status int, body string) (*AppClient, *capture) {
	t.Helper()
	c := &capture{}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c.path = r.URL.Path
		c.query = r.URL.Query()
		c.calls++
		if status != 0 && status != http.StatusOK {
			w.WriteHeader(status)
		}
		fmt.Fprint(w, body)
	}))
	t.Cleanup(srv.Close)
	return newAppClientWithHTTPClient(srv.URL, srv.Client()), c
}

// ── path / query building (the thin-proxy core) ──────────────────────────────

func TestTools_PathAndQuery(t *testing.T) {
	const okBody = `{"ok":true}`
	pinNow(t, "2026-05-24")

	cases := []struct {
		name      string
		invoke    func(ctx context.Context, cl *AppClient) (*mcp.CallToolResult, any, error)
		wantPath  string
		wantQuery url.Values
	}{
		{
			"get_athlete_profile",
			func(ctx context.Context, cl *AppClient) (*mcp.CallToolResult, any, error) {
				return toolGetAthleteProfile(ctx, cl, noInput{})
			},
			"/api/mcp/v1/profile", url.Values{},
		},
		{
			"get_zone_config",
			func(ctx context.Context, cl *AppClient) (*mcp.CallToolResult, any, error) {
				return toolGetZoneConfig(ctx, cl, noInput{})
			},
			"/api/mcp/v1/zone-config", url.Values{},
		},
		{
			"get_training_block_context/current",
			func(ctx context.Context, cl *AppClient) (*mcp.CallToolResult, any, error) {
				return toolGetTrainingBlockContext(ctx, cl, blockContextInput{Current: bp(true)})
			},
			"/api/mcp/v1/block-context", url.Values{"block": {"current"}},
		},
		{
			"get_training_block_context/dates",
			func(ctx context.Context, cl *AppClient) (*mcp.CallToolResult, any, error) {
				return toolGetTrainingBlockContext(ctx, cl, blockContextInput{From: sp("2026-01-01"), To: sp("2026-02-01")})
			},
			"/api/mcp/v1/block-context", url.Values{"from": {"2026-01-01"}, "to": {"2026-02-01"}},
		},
		{
			"get_progress",
			func(ctx context.Context, cl *AppClient) (*mcp.CallToolResult, any, error) {
				return toolGetProgress(ctx, cl, progressInput{From: sp("2026-03-01"), AerobicOnlyEF: bp(false)})
			},
			"/api/mcp/v1/progress", url.Values{"from": {"2026-03-01"}, "to": {"2026-05-25"}, "aerobic_only_ef": {"false"}},
		},
		{
			"list_workouts",
			func(ctx context.Context, cl *AppClient) (*mcp.CallToolResult, any, error) {
				return toolListWorkouts(ctx, cl, listWorkoutsInput{
					From: sp("2026-01-01"), To: sp("2026-02-01"), Type: sp("Cycling"), Limit: ip(5),
				})
			},
			"/api/mcp/v1/workouts",
			url.Values{"from": {"2026-01-01"}, "to": {"2026-02-01"}, "type": {"Cycling"}, "limit": {"5"}},
		},
		{
			"get_workout/by_id",
			func(ctx context.Context, cl *AppClient) (*mcp.CallToolResult, any, error) {
				return toolGetWorkout(ctx, cl, getWorkoutInput{ID: i64p(42)})
			},
			"/api/mcp/v1/workouts/42", url.Values{},
		},
		{
			"list_notes",
			func(ctx context.Context, cl *AppClient) (*mcp.CallToolResult, any, error) {
				return toolListNotes(ctx, cl, listNotesInput{
					LastDays: ip(7), Type: sp("ride"), WorkoutID: i64p(5), Query: sp("legs"), Limit: ip(10),
				})
			},
			"/api/mcp/v1/notes",
			url.Values{"from": {"2026-05-17"}, "to": {"2026-05-25"}, "type": {"ride"}, "workout_id": {"5"}, "query": {"legs"}, "limit": {"10"}},
		},
		{
			"get_body_metrics",
			func(ctx context.Context, cl *AppClient) (*mcp.CallToolResult, any, error) {
				return toolGetBodyMetrics(ctx, cl, windowInput{LastDays: ip(14), Limit: ip(50)})
			},
			"/api/mcp/v1/body-metrics", url.Values{"from": {"2026-05-10"}, "to": {"2026-05-25"}, "limit": {"50"}},
		},
		{
			"list_reports",
			func(ctx context.Context, cl *AppClient) (*mcp.CallToolResult, any, error) {
				return toolListReports(ctx, cl, listReportsInput{Type: sp("weekly_plan"), Limit: ip(5)})
			},
			"/api/mcp/v1/reports", url.Values{"type": {"weekly_plan"}, "limit": {"5"}},
		},
		{
			"get_report/by_id",
			func(ctx context.Context, cl *AppClient) (*mcp.CallToolResult, any, error) {
				return toolGetReport(ctx, cl, getReportInput{ID: i64p(11)})
			},
			"/api/mcp/v1/reports/11", url.Values{},
		},
		{
			"get_report/by_type_week",
			func(ctx context.Context, cl *AppClient) (*mcp.CallToolResult, any, error) {
				return toolGetReport(ctx, cl, getReportInput{Type: sp("weekly_report"), WeekStart: sp("2026-01-05")})
			},
			"/api/mcp/v1/reports", url.Values{"type": {"weekly_report"}, "week_start": {"2026-01-05"}},
		},
		{
			"get_report/by_latest",
			func(ctx context.Context, cl *AppClient) (*mcp.CallToolResult, any, error) {
				return toolGetReport(ctx, cl, getReportInput{LatestType: sp("weekly_plan")})
			},
			"/api/mcp/v1/reports", url.Values{"latest": {"weekly_plan"}},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cl, cap := mockApp(t, http.StatusOK, okBody)
			res, _, err := tc.invoke(t.Context(), cl)
			if err != nil {
				t.Fatalf("handler returned Go error: %v", err)
			}
			if res.IsError {
				t.Fatalf("unexpected tool error: %s", resultText(t, res))
			}
			if got := resultText(t, res); got != okBody {
				t.Errorf("result text = %q, want %q (proxy must forward body verbatim)", got, okBody)
			}
			if cap.path != tc.wantPath {
				t.Errorf("path = %q, want %q", cap.path, tc.wantPath)
			}
			if !sameQuery(cap.query, tc.wantQuery) {
				t.Errorf("query = %v, want %v", cap.query, tc.wantQuery)
			}
		})
	}
}

// TestSetDateRange_IncludesToday locks in the Bug-1 fix: every shape of
// caller input must end up forwarding `to = today+1` so the app's
// `started_at <= to` filter does not silently drop today's records.
func TestSetDateRange_IncludesToday(t *testing.T) {
	pinNow(t, "2026-05-24")
	const tomorrow = "2026-05-25"

	cases := []struct {
		name     string
		from, to *string
		lastDays *int
		want     url.Values
	}{
		{"last_days_translates_locally", nil, nil, ip(7),
			url.Values{"from": {"2026-05-17"}, "to": {tomorrow}}},
		{"from_only_defaults_to_to_tomorrow", sp("2026-01-01"), nil, nil,
			url.Values{"from": {"2026-01-01"}, "to": {tomorrow}}},
		{"explicit_from_to_passes_through", sp("2026-01-01"), sp("2026-02-01"), nil,
			url.Values{"from": {"2026-01-01"}, "to": {"2026-02-01"}}},
		{"last_days_with_explicit_to_keeps_to", nil, sp("2026-04-01"), ip(7),
			url.Values{"from": {"2026-05-17"}, "to": {"2026-04-01"}}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			q := url.Values{}
			setDateRange(q, tc.from, tc.to, tc.lastDays)
			if !sameQuery(q, tc.want) {
				t.Errorf("query = %v, want %v", q, tc.want)
			}
			if _, exists := q["last_days"]; exists {
				t.Errorf("last_days must not be forwarded to the app, got %v", q["last_days"])
			}
		})
	}
}

// ── get_workout wahoo_id resolution + validation ─────────────────────────────

func TestGetWorkout_WahooIDResolution(t *testing.T) {
	var paths []string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		switch r.URL.Path {
		case "/api/mcp/v1/workouts":
			if got := r.URL.Query().Get("wahoo_id"); got != "abc" {
				t.Errorf("wahoo_id = %q, want abc", got)
			}
			if got := r.URL.Query().Get("limit"); got != "1" {
				t.Errorf("limit = %q, want 1", got)
			}
			fmt.Fprint(w, `{"items":[{"id":77}]}`)
		case "/api/mcp/v1/workouts/77":
			fmt.Fprint(w, `{"id":77,"wahoo_id":"abc"}`)
		default:
			t.Errorf("unexpected path %q", r.URL.Path)
		}
	}))
	defer srv.Close()

	cl := newAppClientWithHTTPClient(srv.URL, srv.Client())
	res, _, err := toolGetWorkout(t.Context(), cl, getWorkoutInput{WahooID: sp("abc")})
	if err != nil {
		t.Fatalf("Go error: %v", err)
	}
	if res.IsError {
		t.Fatalf("unexpected tool error: %s", resultText(t, res))
	}
	if want := `{"id":77,"wahoo_id":"abc"}`; resultText(t, res) != want {
		t.Errorf("result = %q, want %q", resultText(t, res), want)
	}
	if !slices.Equal(paths, []string{"/api/mcp/v1/workouts", "/api/mcp/v1/workouts/77"}) {
		t.Errorf("call sequence = %v", paths)
	}
}

func TestGetWorkout_WahooIDNotFound(t *testing.T) {
	cl, _ := mockApp(t, http.StatusOK, `{"items":[]}`)
	res, _, err := toolGetWorkout(t.Context(), cl, getWorkoutInput{WahooID: sp("missing")})
	if err != nil {
		t.Fatalf("Go error: %v", err)
	}
	if !res.IsError {
		t.Fatal("expected tool error for unresolved wahoo_id")
	}
	if !strings.Contains(resultText(t, res), "not found") {
		t.Errorf("message = %q, want it to contain 'not found'", resultText(t, res))
	}
}

func TestGetWorkout_InvalidInput(t *testing.T) {
	for _, tc := range []struct {
		name string
		in   getWorkoutInput
	}{
		{"neither", getWorkoutInput{}},
		{"both", getWorkoutInput{ID: i64p(1), WahooID: sp("abc")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cl, cap := mockApp(t, http.StatusOK, `{}`)
			res, _, err := toolGetWorkout(t.Context(), cl, tc.in)
			if err != nil {
				t.Fatalf("Go error: %v", err)
			}
			if !res.IsError {
				t.Fatal("expected tool error")
			}
			if cap.calls != 0 {
				t.Errorf("expected no HTTP call, got %d", cap.calls)
			}
			if !strings.Contains(resultText(t, res), "exactly one") {
				t.Errorf("message = %q", resultText(t, res))
			}
		})
	}
}

// ── get_report form validation ───────────────────────────────────────────────

func TestGetReport_InvalidForms(t *testing.T) {
	for _, tc := range []struct {
		name string
		in   getReportInput
	}{
		{"zero_forms", getReportInput{}},
		{"id_plus_latest", getReportInput{ID: i64p(1), LatestType: sp("weekly_plan")}},
		{"type_without_week", getReportInput{Type: sp("weekly_report")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cl, cap := mockApp(t, http.StatusOK, `{}`)
			res, _, err := toolGetReport(t.Context(), cl, tc.in)
			if err != nil {
				t.Fatalf("Go error: %v", err)
			}
			if !res.IsError {
				t.Fatal("expected tool error")
			}
			if cap.calls != 0 {
				t.Errorf("expected no HTTP call, got %d", cap.calls)
			}
		})
	}
}

// ── MapAppError end-to-end through a real TLS mock ───────────────────────────

func TestTools_AppError_EndToEnd(t *testing.T) {
	t.Run("404_not_found", func(t *testing.T) {
		cl, _ := mockApp(t, http.StatusNotFound, `{"error":"not found"}`)
		res, _, err := toolGetReport(t.Context(), cl, getReportInput{ID: i64p(99999)})
		if err != nil {
			t.Fatalf("Go error: %v", err)
		}
		if !res.IsError {
			t.Fatal("expected IsError=true")
		}
		if !strings.Contains(resultText(t, res), "not found") {
			t.Errorf("message = %q, want 'not found'", resultText(t, res))
		}
	})

	t.Run("503_app_unavailable", func(t *testing.T) {
		cl, _ := mockApp(t, http.StatusServiceUnavailable, `{"error":"app unavailable"}`)
		res, _, err := toolGetAthleteProfile(t.Context(), cl, noInput{})
		if err != nil {
			t.Fatalf("Go error: %v", err)
		}
		if !res.IsError {
			t.Fatal("expected IsError=true")
		}
		if !strings.Contains(resultText(t, res), "unavailable") {
			t.Errorf("message = %q, want 'unavailable'", resultText(t, res))
		}
	})
}
