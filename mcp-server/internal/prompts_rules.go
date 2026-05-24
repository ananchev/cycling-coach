package internal

import (
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"strings"
)

// promptValidationRule mirrors one promptDef from the app's
// internal/reporting/prompts_defaults.go. Kept in sync manually because the
// MCP server is a separate Go module — no shared import. The pair of
// implementations is small (six entries) and changes are guarded by the
// app's tests against its own validator. The MCP-side copy is purely for
// UX (preview validation messages); the app re-enforces every rule itself
// in WriteOverride before persisting, so a skew here can only result in a
// more-permissive preview, never in an invalid write actually landing.
type promptValidationRule struct {
	variables []string
	markers   []string
}

var promptValidationRules = map[string]promptValidationRule{
	"report_user.md": {
		variables: []string{
			"period_from", "period_to",
			"period_calendar", "rides_block",
			"body_metrics_block", "notes_block",
			"prior_plan_block", "output_format_block",
		},
		markers: []string{
			"## Exact calendar for this period",
			"{{rides_block}}",
			"{{output_format_block}}",
		},
	},
	"plan_user.md": {
		variables: []string{
			"period_from", "period_to",
			"period_calendar", "rides_block",
			"body_metrics_block", "notes_block",
			"preceding_reports_block", "user_prompt_block",
			"output_format_block",
		},
		markers: []string{
			"## Exact calendar for this period",
			"{{rides_block}}",
			"{{output_format_block}}",
		},
	},
	"progress_system.md":     {variables: nil, markers: nil},
	"progress_user.md":       {variables: []string{"athlete_profile", "kpi_data"}, markers: nil},
	"profile_evolve_user.md": {variables: []string{"n", "current_profile", "reports_section"}, markers: nil},
	"profile_patch_user.md": {variables: []string{
		"current_profile", "report_narrative",
		"week_ending", "total_tss", "key_session", "avg_drift",
	}, markers: nil},
}

// previewVarRE matches {{name}} or {{ name }} — same shape as the app's
// reporting.varRE.
var previewVarRE = regexp.MustCompile(`\{\{\s*([a-zA-Z_][a-zA-Z0-9_]*)\s*\}\}`)

// bodyHasVariable returns true when body contains at least one {{v}}
// placeholder (whitespace inside braces tolerated).
func bodyHasVariable(body, v string) bool {
	for _, m := range previewVarRE.FindAllStringSubmatch(body, -1) {
		if m[1] == v {
			return true
		}
	}
	return false
}

func trimmedLen(s string) int { return len(strings.TrimSpace(s)) }

func contains(haystack, needle string) bool { return strings.Contains(haystack, needle) }

func joinComma(parts []string) string { return strings.Join(parts, ", ") }

// sha256Hex returns the lowercase hex SHA-256 of data. Kept inline here so
// the prompts_write file stays focused on tool wiring.
func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}
