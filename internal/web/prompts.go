package web

import (
	"encoding/json"
	"log/slog"
	"net/http"

	"cycling-coach/internal/reporting"
)

// promptsResponse is the JSON payload returned by GET /api/prompts. The admin
// Prompts tab consumes it directly — keep the field names stable.
type promptsResponse struct {
	Dir   string              `json:"dir"`
	Items []promptsListEntry  `json:"items"`
}

type promptsListEntry struct {
	Capability string   `json:"capability"`
	Kind       string   `json:"kind"`
	Filename   string   `json:"filename"`
	Source     string   `json:"source"`
	Path       string   `json:"path,omitempty"`
	Model      string   `json:"model,omitempty"`
	Variables  []string `json:"variables,omitempty"`
	Body       string   `json:"body"`
}

// promptsListHandler returns the currently-resolved templates plus the model
// that will be invoked for each capability. View-only: the body comes from
// either a /data/prompts override or the baked-in default, indicated by
// Source. The UI uses Source to render the override badge.
func promptsListHandler(orch *reporting.Orchestrator) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		loader := orch.PromptLoader()
		templates := loader.List()

		items := make([]promptsListEntry, 0, len(templates))
		for _, t := range templates {
			items = append(items, promptsListEntry{
				Capability: string(t.Capability),
				Kind:       string(t.Kind),
				Filename:   t.Filename,
				Source:     string(t.Source),
				Path:       t.Path,
				Model:      orch.ModelFor(t.Capability),
				Variables:  t.Variables,
				Body:       t.Body,
			})
		}

		writeJSON(w, http.StatusOK, promptsResponse{Dir: loader.Dir(), Items: items})
	}
}

// promptsReloadHandler re-reads override files from PROMPTS_PATH. Safe to call
// at runtime — the loader swaps its cache under a write lock. Returns the
// freshly-resolved templates so the UI can refresh in one round-trip.
func promptsReloadHandler(orch *reporting.Orchestrator) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		loader := orch.PromptLoader()
		loader.Reload()
		slog.Info("prompts: reloaded from override directory", "dir", loader.Dir())
		promptsListHandler(orch).ServeHTTP(w, r)
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		slog.Error("web: encode JSON response", "err", err)
	}
}
