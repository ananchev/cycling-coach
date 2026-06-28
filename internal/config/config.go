package config

import (
	"os"
	"strings"
)

// Config holds all runtime configuration loaded from environment variables.
type Config struct {
	// Wahoo Cloud API
	WahooClientID      string
	WahooClientSecret  string
	WahooRedirectURI   string
	WahooWebhookSecret string

	// Wyze sidecar
	WyzeSidecarURL string

	// Telegram
	TelegramBotToken string
	TelegramChatID   string

	// Anthropic
	AnthropicAPIKey string
	AnthropicModel  string
	// Per-capability model overrides. Empty values mean "use AnthropicModel".
	// Each maps to a capability registered in internal/reporting/prompts.go.
	AnthropicModelReport        string
	AnthropicModelPlan          string
	AnthropicModelProgress      string
	AnthropicModelProfileEvolve string
	AnthropicModelProfilePatch  string

	// Server
	ServerAddr         string
	BaseURL            string
	DatabasePath       string
	FITFilesPath       string
	AthleteProfilePath string
	// PromptsPath is the directory scanned for prompt overrides (per-capability
	// .md files matching the filenames in internal/reporting/prompts_defaults.go).
	// Empty means "no overrides — always use baked-in defaults" (handy for tests).
	PromptsPath string

	// MCP read-only API
	// When non-empty, all /api/mcp/v1/* requests must carry
	// "Authorization: Bearer <MCPAPIKey>" (defence-in-depth behind Cloudflare mTLS).
	MCPAPIKey string

	// MCPPromptWritesEnabled gates the two prompt-write endpoints under
	// /api/mcp/v1/prompts. False (default) means the write endpoints return
	// 403 regardless of MCPWritablePrompts. Defence-in-depth with the
	// MCP server's own MCP_PROMPT_WRITES_ENABLED toggle.
	MCPPromptWritesEnabled bool

	// MCPWritablePrompts is the allowlist of override filenames the write
	// endpoints will accept. Empty/unset means no writes are permitted even
	// when MCPPromptWritesEnabled is true (fail closed). The single literal
	// value "all" is a convenience sentinel that opens every registered
	// template; otherwise this is a comma-separated list of filenames.
	MCPWritablePrompts []string

	// MCPPlanWritesEnabled gates the three plan-mutation endpoints under
	// /api/mcp/v1/plans/current. False (default) makes those endpoints return
	// 403. There is no allowlist for plan writes — the target is always the
	// single current open plan — so fail-closed is achieved by the disabled
	// flag alone. Defence-in-depth with the MCP server's own
	// MCP_PLAN_WRITES_ENABLED toggle.
	MCPPlanWritesEnabled bool

	// MCPCloseBlockEnabled gates the three agent-driven close-block write
	// endpoints under /api/mcp/v1/block (report, profile, plan). False
	// (default) makes those PUTs return 403; the read-only close-context
	// endpoint is unaffected. This is the agent-authored counterpart to the
	// admin-UI close-block flow (Orchestrator.GenerateCloseBlock) — the MCP
	// agent supplies the content instead of a server-side Claude call.
	// Defence-in-depth with the MCP server's own MCP_CLOSE_BLOCK_ENABLED toggle.
	MCPCloseBlockEnabled bool

	// AppEnv is a free-form label shown in the admin UI banner so a developer
	// running the app locally against testdata/ (via scripts/dev/start-dev-stack.sh, which
	// flips production hostnames at NPM) can tell the active tab apart from a
	// real prod browser tab pointing at the same URL. Defaults to "prod".
	// Common values: "prod", "dev".
	AppEnv string

	// Scheduler cron expressions (empty = disabled)
	CronSync          string // Wahoo sync, e.g. "0 */4 * * *"
	CronFITProcessing string // FIT file processing, e.g. "*/15 * * * *"
	CronWeeklyReport  string // Weekly report + plan + delivery, e.g. "0 20 * * 0"
	CronWyzeScaleSync string // Wyze scale sync via sidecar
}

// Load reads configuration from environment variables, applying defaults where defined.
func Load() (*Config, error) {
	return &Config{
		WahooClientID:      os.Getenv("WAHOO_CLIENT_ID"),
		WahooClientSecret:  os.Getenv("WAHOO_CLIENT_SECRET"),
		WahooRedirectURI:   os.Getenv("WAHOO_REDIRECT_URI"),
		WahooWebhookSecret: os.Getenv("WAHOO_WEBHOOK_SECRET"),
		WyzeSidecarURL:     os.Getenv("WYZE_SIDECAR_URL"),

		TelegramBotToken: os.Getenv("TELEGRAM_BOT_TOKEN"),
		TelegramChatID:   os.Getenv("TELEGRAM_CHAT_ID"),

		AnthropicAPIKey:             os.Getenv("ANTHROPIC_API_KEY"),
		AnthropicModel:              envOrDefault("ANTHROPIC_MODEL", "claude-sonnet-4-20250514"),
		AnthropicModelReport:        os.Getenv("ANTHROPIC_MODEL_REPORT"),
		AnthropicModelPlan:          os.Getenv("ANTHROPIC_MODEL_PLAN"),
		AnthropicModelProgress:      os.Getenv("ANTHROPIC_MODEL_PROGRESS"),
		AnthropicModelProfileEvolve: os.Getenv("ANTHROPIC_MODEL_PROFILE_EVOLVE"),
		AnthropicModelProfilePatch:  os.Getenv("ANTHROPIC_MODEL_PROFILE_PATCH"),

		ServerAddr:         envOrDefault("SERVER_ADDR", ":8080"),
		BaseURL:            os.Getenv("BASE_URL"),
		DatabasePath:       envOrDefault("DATABASE_PATH", "/data/cycling.db"),
		FITFilesPath:       envOrDefault("FIT_FILES_PATH", "/data/fit_files/"),
		AthleteProfilePath: envOrDefault("ATHLETE_PROFILE_PATH", "/data/athlete-profile.md"),
		PromptsPath:        envOrDefault("PROMPTS_PATH", "/data/prompts"),

		MCPAPIKey:              os.Getenv("MCP_API_KEY"),
		MCPPromptWritesEnabled: envBool("MCP_PROMPT_WRITES_ENABLED"),
		MCPWritablePrompts:     splitCSV(os.Getenv("MCP_WRITABLE_PROMPTS")),
		MCPPlanWritesEnabled:   envBool("MCP_PLAN_WRITES_ENABLED"),
		MCPCloseBlockEnabled:   envBool("MCP_CLOSE_BLOCK_ENABLED"),

		AppEnv: strings.ToLower(envOrDefault("APP_ENV", "prod")),

		CronSync:          os.Getenv("CRON_SYNC"),
		CronFITProcessing: os.Getenv("CRON_FIT_PROCESSING"),
		CronWeeklyReport:  os.Getenv("CRON_WEEKLY_REPORT"),
		CronWyzeScaleSync: os.Getenv("CRON_WYZE_SCALE_SYNC"),
	}, nil
}

func envOrDefault(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

// envBool treats "1", "true", "yes" (case-insensitive) as true. Anything else
// (including unset) is false. Kept minimal — no error path because operators
// fat-finger this all the time and silent-false is the safe default for a
// write-enabling toggle.
func envBool(key string) bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(key))) {
	case "1", "true", "yes":
		return true
	}
	return false
}

// splitCSV trims and splits a comma-separated env value into individual entries.
// Returns nil for an empty input so callers can distinguish "explicitly empty"
// (fail-closed allowlist) from "set with values".
func splitCSV(s string) []string {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	parts := strings.Split(s, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if v := strings.TrimSpace(p); v != "" {
			out = append(out, v)
		}
	}
	return out
}
