package reporting

import (
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"sort"
)

// Capability names every distinct Claude call the app makes. Each capability
// owns its own prompt template(s) and Anthropic model selection.
type Capability string

const (
	CapReport        Capability = "report"
	CapPlan          Capability = "plan"
	CapProgress      Capability = "progress"
	CapProfileEvolve Capability = "profile_evolve"
	CapProfilePatch  Capability = "profile_patch"
)

// AllCapabilities is the canonical iteration order — used for env wiring,
// the admin UI, and reload diagnostics.
var AllCapabilities = []Capability{
	CapReport, CapPlan, CapProgress, CapProfileEvolve, CapProfilePatch,
}

// Kind distinguishes the system/user prompt slots within a capability.
type Kind string

const (
	KindSystem Kind = "system"
	KindUser   Kind = "user"
)

// Source records where the active template body came from for the admin UI.
type Source string

const (
	SourceDefault  Source = "default"
	SourceOverride Source = "override"
)

// Template is one resolved prompt template — either the baked-in default or
// an override loaded from disk. Body still contains {{var}} placeholders;
// pass it through Render to substitute.
type Template struct {
	Capability Capability `json:"capability"`
	Kind       Kind       `json:"kind"`
	Source     Source     `json:"source"`
	Path       string     `json:"path,omitempty"`     // override file path when Source == SourceOverride
	Filename   string     `json:"filename"`           // expected override filename (always populated)
	Body       string     `json:"body"`
	Variables  []string   `json:"variables"`          // declared template variables, for the admin UI
}

// promptDef registers one prompt slot and its baked-in default.
type promptDef struct {
	Capability Capability
	Kind       Kind
	Filename   string
	Default    string
	Variables  []string
}

// PromptLoader resolves prompts with the lookup order:
//
//  1. <Dir>/<filename> when present  → Source = SourceOverride
//  2. baked-in default               → Source = SourceDefault
//
// The loader is stateless: every Get reads the override file from disk. Claude
// API calls take seconds, so the cost of stat+read on a small markdown file is
// negligible compared to caching invalidation logic (and the OS page cache
// makes repeat reads cheap). Edits to an override file therefore take effect
// on the very next request — no reload step.
type PromptLoader struct {
	dir       string
	defsByKey map[string]promptDef // key = string(cap)+":"+string(kind)
}

// NewPromptLoader returns a loader rooted at dir. An empty dir disables
// overrides — every Get returns the baked-in default.
func NewPromptLoader(dir string) *PromptLoader {
	defs := builtinPromptDefs()
	byKey := make(map[string]promptDef, len(defs))
	for _, d := range defs {
		byKey[promptKey(d.Capability, d.Kind)] = d
	}
	return &PromptLoader{dir: dir, defsByKey: byKey}
}

// Dir returns the override directory the loader is reading from. Empty when
// overrides are disabled.
func (l *PromptLoader) Dir() string { return l.dir }

// Get returns the active template for the given slot. A capability that has
// no template registered (e.g. asking for KindSystem on a user-only capability)
// returns a zero Template with empty Body — callers should treat that as "no
// system prompt", not an error.
func (l *PromptLoader) Get(cap Capability, kind Kind) Template {
	def, ok := l.defsByKey[promptKey(cap, kind)]
	if !ok {
		return Template{Capability: cap, Kind: kind, Source: SourceDefault}
	}
	t := Template{
		Capability: def.Capability,
		Kind:       def.Kind,
		Filename:   def.Filename,
		Source:     SourceDefault,
		Body:       def.Default,
		Variables:  def.Variables,
	}
	if l.dir == "" {
		return t
	}
	path := filepath.Join(l.dir, def.Filename)
	data, err := os.ReadFile(path)
	switch {
	case err == nil:
		t.Body = string(data)
		t.Source = SourceOverride
		t.Path = path
	case errors.Is(err, fs.ErrNotExist):
		// fine — keep default
	default:
		slog.Warn("reporting.PromptLoader: reading override failed; using default",
			"path", path, "err", err)
	}
	return t
}

// Render returns the template body with {{var}} placeholders substituted.
// Unknown variables are left as their literal "{{name}}" so typos surface in
// the persisted prompt rather than silently disappearing.
func (l *PromptLoader) Render(cap Capability, kind Kind, vars map[string]string) string {
	return substituteVars(l.Get(cap, kind).Body, vars)
}

// List returns every registered template, ordered by capability then kind, for
// the admin UI. Each entry is resolved through Get so the override flag and
// path reflect the filesystem state at this exact moment.
func (l *PromptLoader) List() []Template {
	out := make([]Template, 0, len(l.defsByKey))
	for _, def := range l.defsByKey {
		out = append(out, l.Get(def.Capability, def.Kind))
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Capability != out[j].Capability {
			return capabilityOrder(out[i].Capability) < capabilityOrder(out[j].Capability)
		}
		return out[i].Kind < out[j].Kind
	})
	return out
}

func capabilityOrder(c Capability) int {
	for i, x := range AllCapabilities {
		if x == c {
			return i
		}
	}
	return len(AllCapabilities)
}

func promptKey(c Capability, k Kind) string { return string(c) + ":" + string(k) }

// varRE matches {{name}} or {{ name }} — the names accept letters, digits, and
// underscores. Whitespace inside the braces is tolerated so override authors
// can format templates either way.
var varRE = regexp.MustCompile(`\{\{\s*([a-zA-Z_][a-zA-Z0-9_]*)\s*\}\}`)

func substituteVars(body string, vars map[string]string) string {
	if !varRE.MatchString(body) {
		return body
	}
	return varRE.ReplaceAllStringFunc(body, func(match string) string {
		name := varRE.FindStringSubmatch(match)[1]
		if v, ok := vars[name]; ok {
			return v
		}
		return match
	})
}
