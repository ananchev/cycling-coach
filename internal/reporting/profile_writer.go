package reporting

import (
	"fmt"
	"os"
)

// profile_writer.go is the provider-free counterpart to EvolveProfile: it
// persists an athlete profile the MCP-connected agent authored itself, reusing
// the same 8-section + length validation and timestamped-backup safety net
// EvolveProfile applies after a Claude call. The patch/evolve Claude paths and
// the admin UI that drives them are untouched.

// ProfileWriteResult is returned after a successful agent-authored profile
// write.
type ProfileWriteResult struct {
	// BackupPath is the timestamped copy of the profile that was overwritten.
	BackupPath string
}

// ProfileValidationError is returned when an agent-authored profile fails the
// always-on structural checks. Unlike EvolveValidationError it carries no
// rejected-file path — the agent receives the reason interactively and resubmits
// — and the HTTP layer maps it to 400.
type ProfileValidationError struct {
	Reason string
}

func (e *ProfileValidationError) Error() string {
	return "profile rejected: " + e.Reason
}

// ValidateProfileBody runs the same structural validation EvolveProfile applies
// (length floor + every protected section heading present) without touching the
// filesystem. Used by the preview step so the agent can fix a profile before
// committing to a write. Returns a *ProfileValidationError on failure.
func ValidateProfileBody(profile string) error {
	if err := validateEvolvedProfile(profile); err != nil {
		return &ProfileValidationError{Reason: err.Error()}
	}
	return nil
}

// WriteProfile validates an agent-authored profile, backs the current one up
// with a timestamp suffix, then writes the new body. This is EvolveProfile's
// tail (steps 5–7) without the Claude call — the agent is the author.
func WriteProfile(profilePath, newProfile string) (*ProfileWriteResult, error) {
	if err := ValidateProfileBody(newProfile); err != nil {
		return nil, err
	}

	current, err := os.ReadFile(profilePath)
	if err != nil {
		return nil, fmt.Errorf("reporting.WriteProfile: read current profile: %w", err)
	}

	backupPath := profileBackupPath(profilePath)
	if err := os.WriteFile(backupPath, current, 0644); err != nil {
		return nil, fmt.Errorf("reporting.WriteProfile: backup profile: %w", err)
	}
	if err := os.WriteFile(profilePath, []byte(newProfile), 0644); err != nil {
		return nil, fmt.Errorf("reporting.WriteProfile: write new profile: %w", err)
	}
	return &ProfileWriteResult{BackupPath: backupPath}, nil
}
