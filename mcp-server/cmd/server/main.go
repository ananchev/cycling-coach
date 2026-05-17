package main

import (
	"log/slog"
	"net/http"
	"os"

	"mcp-server/internal"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func main() {
	cfg, err := internal.LoadConfig()
	if err != nil {
		slog.Error("config load failed", "err", err)
		os.Exit(1)
	}

	appClient, err := internal.NewAppClient(cfg)
	if err != nil {
		slog.Error("app client init failed", "err", err)
		os.Exit(1)
	}

	mcpSrv := internal.NewServer(cfg, appClient)
	oauthSrv := internal.NewOAuthServer(cfg)

	mcpHandler := mcp.NewStreamableHTTPHandler(func(r *http.Request) *mcp.Server {
		return mcpSrv
	}, nil)

	mux := http.NewServeMux()

	// OAuth endpoints (no auth required on these routes).
	mux.HandleFunc("GET /.well-known/oauth-protected-resource", oauthSrv.ProtectedResourceMetadata)
	mux.HandleFunc("GET /.well-known/oauth-authorization-server", oauthSrv.Metadata)
	mux.HandleFunc("POST /register", oauthSrv.Register)
	mux.HandleFunc("GET /oauth/authorize", oauthSrv.AuthorizeForm)
	mux.HandleFunc("POST /oauth/authorize", oauthSrv.AuthorizeSubmit)
	mux.HandleFunc("POST /oauth/token", oauthSrv.Token)

	// MCP endpoint — wrapped with Bearer validation.
	// When OAuthSigningKey is empty, RequireBearer passes through (local dev).
	mux.Handle("/", oauthSrv.RequireBearer(mcpHandler))

	slog.Info("cycling-coach MCP server starting",
		"addr", cfg.HTTPAddr,
		"app_base_url", cfg.AppBaseURL,
		"oauth_enabled", cfg.OAuthSigningKey != "",
	)

	if err := http.ListenAndServe(cfg.HTTPAddr, internal.CORS(mux)); err != nil {
		slog.Error("server stopped", "err", err)
		os.Exit(1)
	}
}
