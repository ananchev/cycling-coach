package reporting

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSubstituteVars_BasicAndWhitespace(t *testing.T) {
	body := "Hello {{name}}, FTP={{ftp_watts}} {{ also_ok }} {{notFound}}"
	got := substituteVars(body, map[string]string{
		"name":      "Anton",
		"ftp_watts": "251",
		"also_ok":   "trimmed",
	})
	want := "Hello Anton, FTP=251 trimmed {{notFound}}"
	if got != want {
		t.Errorf("got = %q, want %q", got, want)
	}
}

func TestSubstituteVars_NoPlaceholdersReturnsBodyUnchanged(t *testing.T) {
	body := "Plain text with no placeholders."
	if got := substituteVars(body, map[string]string{"x": "1"}); got != body {
		t.Errorf("body should be returned unchanged, got = %q", got)
	}
}

func TestPromptLoader_DefaultsWhenDirEmpty(t *testing.T) {
	l := NewPromptLoader("")
	for _, cap := range AllCapabilities {
		for _, kind := range []Kind{KindSystem, KindUser} {
			tmpl := l.Get(cap, kind)
			// Some capabilities don't have a system slot — skip those.
			if tmpl.Filename == "" {
				continue
			}
			if tmpl.Source != SourceDefault {
				t.Errorf("%s/%s source = %q, want default (no override dir)", cap, kind, tmpl.Source)
			}
		}
	}
}

func TestPromptLoader_OverrideTakesPrecedence(t *testing.T) {
	dir := t.TempDir()
	const override = "OVERRIDE BODY {{athlete_profile}}"
	if err := os.WriteFile(filepath.Join(dir, "progress_user.md"), []byte(override), 0644); err != nil {
		t.Fatalf("write override: %v", err)
	}
	l := NewPromptLoader(dir)

	got := l.Get(CapProgress, KindUser)
	if got.Source != SourceOverride {
		t.Errorf("Source = %q, want override", got.Source)
	}
	if got.Body != override {
		t.Errorf("Body = %q, want %q", got.Body, override)
	}
	if got.Path == "" {
		t.Error("Path should be set when Source == override")
	}

	// Other slots still default.
	sys := l.Get(CapProgress, KindSystem)
	if sys.Source != SourceDefault {
		t.Errorf("system slot Source = %q, want default", sys.Source)
	}
}

// TestPromptLoader_HotPickup locks in the read-per-call contract: once an
// override file appears under the loader's dir, the very next Get reflects it
// — no Reload step. Equally, removing the file makes Get fall back to the
// baked-in default on the next call.
func TestPromptLoader_HotPickup(t *testing.T) {
	dir := t.TempDir()
	l := NewPromptLoader(dir)
	if l.Get(CapProfilePatch, KindUser).Source != SourceDefault {
		t.Fatal("expected default before override is written")
	}

	overridePath := filepath.Join(dir, "profile_patch_user.md")
	if err := os.WriteFile(overridePath, []byte("NEW {{week_ending}}"), 0644); err != nil {
		t.Fatalf("write override: %v", err)
	}
	got := l.Get(CapProfilePatch, KindUser)
	if got.Source != SourceOverride {
		t.Errorf("after write, Source = %q, want override (no reload should be needed)", got.Source)
	}
	if !strings.HasPrefix(got.Body, "NEW") {
		t.Errorf("after write, body = %q, want NEW…", got.Body)
	}

	if err := os.Remove(overridePath); err != nil {
		t.Fatalf("remove override: %v", err)
	}
	if got := l.Get(CapProfilePatch, KindUser); got.Source != SourceDefault {
		t.Errorf("after remove, Source = %q, want default", got.Source)
	}
}

func TestPromptLoader_RenderOverride_ApplyVars(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "profile_patch_user.md"),
		[]byte("Week {{week_ending}} TSS={{total_tss}}"), 0644); err != nil {
		t.Fatalf("write override: %v", err)
	}
	l := NewPromptLoader(dir)
	got := l.Render(CapProfilePatch, KindUser, map[string]string{
		"week_ending": "2026-05-24",
		"total_tss":   "412",
	})
	if got != "Week 2026-05-24 TSS=412" {
		t.Errorf("Render = %q", got)
	}
}

func TestPromptLoader_List_StableOrder(t *testing.T) {
	l := NewPromptLoader("")
	prev := -1
	for _, tmpl := range l.List() {
		cur := capabilityOrder(tmpl.Capability)
		if cur < prev {
			t.Errorf("List capability order regressed: %s appeared after a later one", tmpl.Capability)
		}
		prev = cur
	}
	seen := map[Capability]bool{}
	for _, tmpl := range l.List() {
		seen[tmpl.Capability] = true
	}
	for _, want := range AllCapabilities {
		if !seen[want] {
			t.Errorf("List missing capability %s", want)
		}
	}
}

func TestClaudeProvider_ModelFor_PerCapability(t *testing.T) {
	p := NewClaudeProvider("k", "default-model").WithModelOverrides(map[Capability]string{
		CapReport:        "opus-for-report",
		CapProfilePatch:  "haiku-for-patch",
		CapProfileEvolve: "", // empty must be ignored, not erase the default
	})
	cases := []struct {
		cap  Capability
		want string
	}{
		{CapReport, "opus-for-report"},
		{CapProfilePatch, "haiku-for-patch"},
		{CapPlan, "default-model"},
		{CapProgress, "default-model"},
		{CapProfileEvolve, "default-model"},
	}
	for _, c := range cases {
		if got := p.ModelFor(c.cap); got != c.want {
			t.Errorf("ModelFor(%s) = %q, want %q", c.cap, got, c.want)
		}
	}
}

func TestValidateOverrideBody_AcceptsCanonicalDefault(t *testing.T) {
	l := NewPromptLoader("")
	for _, def := range builtinPromptDefs() {
		if err := l.ValidateOverrideBody(def.Filename, def.Default); err != nil {
			t.Errorf("default body for %s rejected: %v", def.Filename, err)
		}
	}
}

func TestValidateOverrideBody_RejectsAllFailureModesAtOnce(t *testing.T) {
	l := NewPromptLoader("")
	// Hits every check: too short, missing required vars, unknown var,
	// missing required markers.
	err := l.ValidateOverrideBody("report_user.md", "short {{ghost}}")
	if err == nil {
		t.Fatal("expected validation error")
	}
	var ve *ValidationError
	if !errors.As(err, &ve) {
		t.Fatalf("err type = %T, want *ValidationError", err)
	}
	for _, want := range []string{"too short", "missing required variables", "unknown variables", "missing required marker"} {
		matched := false
		for _, r := range ve.Reasons {
			if strings.Contains(r, want) {
				matched = true
				break
			}
		}
		if !matched {
			t.Errorf("reasons %v missing %q", ve.Reasons, want)
		}
	}
}

func TestValidateOverrideBody_UnknownFilename(t *testing.T) {
	l := NewPromptLoader("")
	err := l.ValidateOverrideBody("not-a-template.md", strings.Repeat("x", 1000))
	if err == nil {
		t.Fatal("expected error for unknown filename")
	}
}

func TestWriteOverride_ValidationStopsWrite(t *testing.T) {
	dir := t.TempDir()
	l := NewPromptLoader(dir)
	if _, err := l.WriteOverride("report_user.md", "no good"); err == nil {
		t.Fatal("expected validation error, got nil")
	}
	if _, err := os.Stat(filepath.Join(dir, "report_user.md")); !os.IsNotExist(err) {
		t.Errorf("file should not exist after rejected write, got err=%v", err)
	}
}

func TestSetDefaultPromptLoader_NilIsNoOp(t *testing.T) {
	prev := DefaultPromptLoader()
	defer SetDefaultPromptLoader(prev)
	SetDefaultPromptLoader(nil)
	if DefaultPromptLoader() != prev {
		t.Error("SetDefaultPromptLoader(nil) should leave the previous loader installed")
	}
}
