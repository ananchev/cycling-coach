package internal

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

// Config holds all runtime configuration loaded from environment variables.
type Config struct {
	HTTPAddr             string
	PublicURL            string
	AppBaseURL           string
	AppClientCert        string
	AppClientKey         string
	AppAPIKey            string
	OAuthUser             string
	OAuthPassword         string
	OAuthSigningKey       string
	OAuthTokenTTL         time.Duration
	OAuthAllowedRedirects []string
	DefaultWindowDays     int
	MaxRows              int
	BlockContextMaxChars int
	// PromptWritesEnabled gates registration of the three prompt-mutation
	// tools (preview_prompt_change, update_prompt, reset_prompt). When false
	// the tools are not registered at all, so claude.ai's connector cannot
	// even toggle them on — the safest possible state. Defence-in-depth with
	// the app-side MCP_PROMPT_WRITES_ENABLED toggle.
	PromptWritesEnabled bool
	// PromptPreviewTokenTTL is how long a token returned by
	// preview_prompt_change remains valid for a subsequent update_prompt call.
	// Five minutes by default — short enough that a stale plan can't surprise
	// the operator, long enough for an interactive review/edit loop. Also
	// governs preview_plan_update tokens; the two flows share one token store
	// with a `kind` field, so the TTL is shared too.
	PromptPreviewTokenTTL time.Duration
	// PlanWritesEnabled gates registration of the three plan-mutation tools
	// (preview_plan_update, update_current_plan, extend_current_plan_end).
	// When false the tools are not registered at all, so claude.ai's
	// connector cannot toggle them on. Defence-in-depth with the app-side
	// MCP_PLAN_WRITES_ENABLED toggle. get_plan_edit_context stays available
	// regardless — pure read.
	PlanWritesEnabled bool
	// CloseBlockEnabled gates registration of the six agent-driven close-block
	// preview/write tools (preview_block_report, submit_block_report,
	// preview_profile_update, update_athlete_profile, preview_next_plan,
	// create_next_plan). When false the tools are not registered at all.
	// Defence-in-depth with the app-side MCP_CLOSE_BLOCK_ENABLED toggle.
	// get_close_block_context stays available regardless — pure read.
	CloseBlockEnabled bool
}

// LoadConfig reads configuration from environment variables and returns a validated Config.
// MCP_APP_BASE_URL is the only required variable; all others have defaults.
func LoadConfig() (*Config, error) {
	c := &Config{
		HTTPAddr:             getEnv("MCP_HTTP_ADDR", ":8091"),
		PublicURL:            getEnv("MCP_PUBLIC_URL", "http://localhost:8091"),
		AppBaseURL:           getEnv("MCP_APP_BASE_URL", ""),
		AppClientCert:        getEnv("MCP_APP_CLIENT_CERT", ""),
		AppClientKey:         getEnv("MCP_APP_CLIENT_KEY", ""),
		AppAPIKey:            getEnv("MCP_APP_API_KEY", ""),
		OAuthUser:             getEnv("MCP_OAUTH_USER", ""),
		OAuthPassword:         getEnv("MCP_OAUTH_PASSWORD", ""),
		OAuthSigningKey:       getEnv("MCP_OAUTH_SIGNING_KEY", ""),
		OAuthTokenTTL:         getEnvDuration("MCP_OAUTH_TOKEN_TTL", time.Hour),
		OAuthAllowedRedirects: getEnvCSV("MCP_OAUTH_ALLOWED_REDIRECTS"),
		DefaultWindowDays:     getEnvInt("MCP_DEFAULT_WINDOW_DAYS", 28),
		MaxRows:              getEnvInt("MCP_MAX_ROWS", 200),
		BlockContextMaxChars: getEnvInt("MCP_BLOCK_CONTEXT_MAX_CHARS", 60_000),
		PromptWritesEnabled:   getEnvBool("MCP_PROMPT_WRITES_ENABLED"),
		PromptPreviewTokenTTL: getEnvDuration("MCP_PROMPT_PREVIEW_TTL", 5*time.Minute),
		PlanWritesEnabled:     getEnvBool("MCP_PLAN_WRITES_ENABLED"),
		CloseBlockEnabled:     getEnvBool("MCP_CLOSE_BLOCK_ENABLED"),
	}
	if c.AppBaseURL == "" {
		return nil, fmt.Errorf("MCP_APP_BASE_URL is required")
	}
	return c, nil
}

func getEnv(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func getEnvInt(key string, fallback int) int {
	if v := os.Getenv(key); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return fallback
}

func getEnvDuration(key string, fallback time.Duration) time.Duration {
	if v := os.Getenv(key); v != "" {
		if d, err := time.ParseDuration(v); err == nil {
			return d
		}
	}
	return fallback
}

// getEnvBool returns true for "1", "true", "yes" (case-insensitive). Anything
// else — including unset — is false. Kept minimal because operators mis-set
// boolean envs all the time and "silent false" is the safe default for a
// write-enabling toggle.
func getEnvBool(key string) bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(key))) {
	case "1", "true", "yes":
		return true
	}
	return false
}

func getEnvCSV(key string) []string {
	v := os.Getenv(key)
	if v == "" {
		return nil
	}
	var out []string
	for _, p := range strings.Split(v, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}
