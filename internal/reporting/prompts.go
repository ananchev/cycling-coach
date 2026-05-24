package reporting

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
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
//
// RequiredMarkers names substrings that any valid override body must contain.
// They protect the load-bearing structure of long prompts (the report and
// plan user templates) — for example "## Output format" anchors the JSON
// contract Claude must follow. Empty for capabilities whose variable schema
// is enough to keep them honest.
type promptDef struct {
	Capability      Capability
	Kind            Kind
	Filename        string
	Default         string
	Variables       []string
	RequiredMarkers []string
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

// minOverrideBodyLen guards against truncated / refused / empty Claude
// responses landing as a real override. Matches the spirit of
// validateEvolvedProfile, scaled down because prompt templates are smaller
// than the athlete profile.
const minOverrideBodyLen = 200

// ValidationError lists every reason a candidate override body was rejected.
// One pass surfaces all problems instead of failing on the first one — the
// caller (an MCP tool or the admin handler) can show every fix needed.
type ValidationError struct {
	Filename string
	Reasons  []string
}

func (e *ValidationError) Error() string {
	if len(e.Reasons) == 1 {
		return "override " + e.Filename + " rejected: " + e.Reasons[0]
	}
	return "override " + e.Filename + " rejected: " + strings.Join(e.Reasons, "; ")
}

// FilenameKnown reports whether the override filename is registered with the
// loader. Callers should reject anything else *before* doing path math, both
// as a sanity check and as a small belt-and-braces against path-traversal
// attempts (the filename is constrained to a baked-in allowlist).
func (l *PromptLoader) FilenameKnown(filename string) bool {
	for _, def := range l.defsByKey {
		if def.Filename == filename {
			return true
		}
	}
	return false
}

// PromptDefForFilename returns the metadata for an override filename so the
// caller can validate against it. ok=false when the filename isn't registered.
func (l *PromptLoader) defForFilename(filename string) (promptDef, bool) {
	for _, def := range l.defsByKey {
		if def.Filename == filename {
			return def, true
		}
	}
	return promptDef{}, false
}

// ValidateOverrideBody is the single source of truth for what makes a candidate
// override body acceptable. It runs every check before returning so the caller
// surfaces all problems in one round-trip (a write tool that fails three
// checks in three separate calls is much worse UX than one rejection that
// lists three reasons). Returning *ValidationError lets callers detect this
// specific failure shape via errors.As.
func (l *PromptLoader) ValidateOverrideBody(filename, body string) error {
	def, ok := l.defForFilename(filename)
	if !ok {
		return &ValidationError{Filename: filename, Reasons: []string{"unknown template filename"}}
	}
	var reasons []string

	// 1. Length floor — catches truncated/refused responses.
	if n := len(strings.TrimSpace(body)); n < minOverrideBodyLen {
		reasons = append(reasons, "body is too short ("+itoa(n)+" chars, minimum "+itoa(minOverrideBodyLen)+")")
	}

	// 2. Required variables — each declared {{var}} must appear at least once,
	//    so the Go-side data still reaches Claude.
	missing := make([]string, 0)
	for _, v := range def.Variables {
		if !containsVariable(body, v) {
			missing = append(missing, "{{"+v+"}}")
		}
	}
	if len(missing) > 0 {
		reasons = append(reasons, "missing required variables: "+strings.Join(missing, ", "))
	}

	// 3. Unknown variables — anything matching {{name}} whose name isn't in
	//    the declared list is a typo or invented variable that will never be
	//    filled. Rejected.
	declared := make(map[string]bool, len(def.Variables))
	for _, v := range def.Variables {
		declared[v] = true
	}
	seen := make(map[string]bool)
	unknown := make([]string, 0)
	for _, m := range varRE.FindAllStringSubmatch(body, -1) {
		name := m[1]
		if !declared[name] && !seen[name] {
			seen[name] = true
			unknown = append(unknown, "{{"+name+"}}")
		}
	}
	if len(unknown) > 0 {
		reasons = append(reasons, "unknown variables (not declared for "+filename+"): "+strings.Join(unknown, ", "))
	}

	// 4. Required markers — load-bearing substrings (set only for the long
	//    templates today: report_user and plan_user). Drops here mean the
	//    rewrite silently broke a contract the rest of the system relies on.
	for _, marker := range def.RequiredMarkers {
		if !strings.Contains(body, marker) {
			reasons = append(reasons, "missing required marker: "+marker)
		}
	}

	if len(reasons) > 0 {
		return &ValidationError{Filename: filename, Reasons: reasons}
	}
	return nil
}

// containsVariable returns true if body contains a {{name}} placeholder for v
// (whitespace inside the braces tolerated). Done with a single regex scan
// rather than a substring check so "{{ var }}" and "{{var}}" both count.
func containsVariable(body, v string) bool {
	for _, m := range varRE.FindAllStringSubmatch(body, -1) {
		if m[1] == v {
			return true
		}
	}
	return false
}

// WriteResult describes a completed override write or reset for the audit log
// and the MCP response.
type WriteResult struct {
	Filename   string `json:"filename"`
	Path       string `json:"path"`
	BackupPath string `json:"backup_path,omitempty"` // empty when there was no prior override
	SHA256Old  string `json:"sha256_old,omitempty"`
	SHA256New  string `json:"sha256_new,omitempty"`
	Action     string `json:"action"` // "update" or "reset"
	At         string `json:"at"`     // RFC3339 timestamp
}

// WriteOverride validates body and, if the candidate passes, persists it to
// <Dir>/<filename>. The previous override (if any) is preserved as
// <basename>.YYYY-MM-DDTHH-MM.<ext> alongside the live file — same backup
// pattern profile_evolver uses. Audit log is appended in the same atomic
// step. Returns a *ValidationError when the body is rejected.
//
// The loader's Dir must be non-empty; an empty dir means overrides are
// globally disabled and writing would be meaningless.
func (l *PromptLoader) WriteOverride(filename, body string) (*WriteResult, error) {
	if l.dir == "" {
		return nil, fmt.Errorf("reporting.PromptLoader.WriteOverride: override directory is disabled (PROMPTS_PATH unset)")
	}
	if !l.FilenameKnown(filename) {
		return nil, &ValidationError{Filename: filename, Reasons: []string{"unknown template filename"}}
	}
	if err := l.ValidateOverrideBody(filename, body); err != nil {
		return nil, err
	}

	if err := os.MkdirAll(l.dir, 0755); err != nil {
		return nil, fmt.Errorf("reporting.PromptLoader.WriteOverride: mkdir: %w", err)
	}

	livePath := filepath.Join(l.dir, filename)

	var backupPath, oldSHA string
	if prev, err := os.ReadFile(livePath); err == nil {
		backupPath = backupFilePath(livePath)
		if werr := os.WriteFile(backupPath, prev, 0644); werr != nil {
			return nil, fmt.Errorf("reporting.PromptLoader.WriteOverride: backup: %w", werr)
		}
		oldSHA = sha256Hex(prev)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("reporting.PromptLoader.WriteOverride: read existing: %w", err)
	}

	if err := os.WriteFile(livePath, []byte(body), 0644); err != nil {
		return nil, fmt.Errorf("reporting.PromptLoader.WriteOverride: write: %w", err)
	}

	res := &WriteResult{
		Filename:   filename,
		Path:       livePath,
		BackupPath: backupPath,
		SHA256Old:  oldSHA,
		SHA256New:  sha256Hex([]byte(body)),
		Action:     "update",
		At:         time.Now().UTC().Format(time.RFC3339),
	}
	l.appendAudit(res)
	return res, nil
}

// ResetOverride deletes <Dir>/<filename>, after first preserving its content
// as a timestamped backup. ErrOverrideNotPresent is returned when the file
// doesn't exist (so the caller can render a clean 404).
//
// No body validation here — the action is to remove an override, restoring
// the baked-in default. The audit log still records the event with the SHA
// of the removed body so the change is reconstructible.
func (l *PromptLoader) ResetOverride(filename string) (*WriteResult, error) {
	if l.dir == "" {
		return nil, fmt.Errorf("reporting.PromptLoader.ResetOverride: override directory is disabled (PROMPTS_PATH unset)")
	}
	if !l.FilenameKnown(filename) {
		return nil, &ValidationError{Filename: filename, Reasons: []string{"unknown template filename"}}
	}

	livePath := filepath.Join(l.dir, filename)
	prev, err := os.ReadFile(livePath)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, ErrOverrideNotPresent
		}
		return nil, fmt.Errorf("reporting.PromptLoader.ResetOverride: read: %w", err)
	}

	backupPath := backupFilePath(livePath)
	if err := os.WriteFile(backupPath, prev, 0644); err != nil {
		return nil, fmt.Errorf("reporting.PromptLoader.ResetOverride: backup: %w", err)
	}
	if err := os.Remove(livePath); err != nil {
		return nil, fmt.Errorf("reporting.PromptLoader.ResetOverride: remove: %w", err)
	}

	res := &WriteResult{
		Filename:   filename,
		Path:       livePath,
		BackupPath: backupPath,
		SHA256Old:  sha256Hex(prev),
		Action:     "reset",
		At:         time.Now().UTC().Format(time.RFC3339),
	}
	l.appendAudit(res)
	return res, nil
}

// ErrOverrideNotPresent signals a reset against a file that wasn't there —
// already at default, nothing to undo. Distinct from ValidationError so HTTP
// handlers can map it to 404.
var ErrOverrideNotPresent = errors.New("override file not present")

// AuditLogPath is where every WriteOverride / ResetOverride event is appended
// as a single JSON line. Lives in the same directory as the override files so
// it travels with /data/prompts in backups.
func (l *PromptLoader) AuditLogPath() string {
	if l.dir == "" {
		return ""
	}
	return filepath.Join(l.dir, "prompts.history.jsonl")
}

// appendAudit best-effort writes one JSON line per change. A failure to write
// the audit log must not fail the underlying override write — the change has
// already happened on disk — but it's noisy enough to log at warn level so
// the operator notices a chronically broken history file.
func (l *PromptLoader) appendAudit(r *WriteResult) {
	path := l.AuditLogPath()
	if path == "" {
		return
	}
	line, err := json.Marshal(r)
	if err != nil {
		slog.Warn("reporting.PromptLoader: marshal audit line failed", "err", err)
		return
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0644)
	if err != nil {
		slog.Warn("reporting.PromptLoader: open audit log failed", "path", path, "err", err)
		return
	}
	defer f.Close()
	if _, err := f.Write(append(line, '\n')); err != nil {
		slog.Warn("reporting.PromptLoader: write audit line failed", "path", path, "err", err)
	}
}

// backupFilePath produces <basename>.YYYY-MM-DDTHH-MM<ext>, matching the
// pattern profile_evolver.profileBackupPath uses for the athlete profile.
// Minute resolution is fine: two writes inside the same minute is rare and
// the second one would clobber the first — acceptable for prompt overrides
// since the live file is still backed up to the next minute on the next write.
func backupFilePath(livePath string) string {
	dir := filepath.Dir(livePath)
	base := filepath.Base(livePath)
	ext := filepath.Ext(base)
	name := base[:len(base)-len(ext)]
	stamp := time.Now().Format("2006-01-02T15-04")
	return filepath.Join(dir, fmt.Sprintf("%s.%s%s", name, stamp, ext))
}

// sha256Hex hashes data and returns the lowercase hex string.
func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// itoa is a tiny helper for building error strings without pulling fmt.
func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		b[i] = '-'
	}
	return string(b[i:])
}
