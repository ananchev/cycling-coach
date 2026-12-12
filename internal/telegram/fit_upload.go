package telegram

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"cycling-coach/internal/analysis"
	fitpkg "cycling-coach/internal/fit"
	"cycling-coach/internal/storage"
)

const (
	// maxFITBytes is Telegram's bot download limit.
	maxFITBytes = 20 * 1024 * 1024
	// minFITBytes rejects obviously truncated uploads (a FIT header alone is 14 bytes).
	minFITBytes = 512
	// fitMatchWindow is the ± tolerance when matching a FIT's start to a workout row.
	fitMatchWindow = 15 * time.Minute
)

// FITProcessor runs the analysis pipeline for a single workout.
// *analysis.Processor satisfies it.
type FITProcessor interface {
	Process(ctx context.Context, opts analysis.ProcessOptions) *analysis.ProcessResult
}

// FITRequest describes one FIT upload.
type FITRequest struct {
	// WahooID targets an explicit workout; empty means auto-match by start time.
	WahooID string
	// Force allows overwriting a FIT file that is already attached.
	Force bool
}

// FITResult summarises a successful attach.
type FITResult struct {
	WahooID   string
	StartedAt time.Time
	Created   bool // a new workout row was created
	Replaced  bool // an existing FIT file was overwritten
	Metrics   *storage.RideMetrics
}

// Sentinel / typed errors the Telegram glue turns into user-facing replies.
var (
	ErrFITTooSmall = errors.New("fit file too small")
	ErrFITTooLarge = errors.New("fit file too large")
	ErrFITInvalid  = errors.New("fit file could not be parsed")
	ErrWorkoutGone = errors.New("workout not found")
)

// FITExistsError is returned when the target already has a FIT file and Force is unset.
type FITExistsError struct{ WahooID string }

func (e *FITExistsError) Error() string {
	return fmt.Sprintf("workout %s already has a FIT file", e.WahooID)
}

// AmbiguousMatchError is returned when several workouts match the FIT's start time.
type AmbiguousMatchError struct{ Candidates []storage.Workout }

func (e *AmbiguousMatchError) Error() string {
	return fmt.Sprintf("%d workouts match the FIT start time", len(e.Candidates))
}

// FITAttacher holds the Telegram-independent business logic for attaching an
// uploaded FIT file to a workout (match/create, store, fill NULLs, process).
type FITAttacher struct {
	db     *sql.DB
	fitDir string
	proc   FITProcessor
	loc    *time.Location
}

// NewFITAttacher constructs a FITAttacher. loc is used for placeholder
// reconciliation; nil falls back to Europe/Amsterdam (then UTC).
func NewFITAttacher(db *sql.DB, fitDir string, proc FITProcessor, loc *time.Location) *FITAttacher {
	if loc == nil {
		l, err := time.LoadLocation("Europe/Amsterdam")
		if err != nil {
			l = time.UTC
		}
		loc = l
	}
	return &FITAttacher{db: db, fitDir: fitDir, proc: proc, loc: loc}
}

// Attach validates data as a FIT activity, picks the target workout, stores the
// file as <fitDir>/<wahoo_id>.fit, fills NULL summary columns and processes it.
func (a *FITAttacher) Attach(ctx context.Context, data []byte, req FITRequest) (*FITResult, error) {
	if len(data) < minFITBytes {
		return nil, ErrFITTooSmall
	}
	if len(data) > maxFITBytes {
		return nil, ErrFITTooLarge
	}
	if err := os.MkdirAll(a.fitDir, 0o755); err != nil {
		return nil, fmt.Errorf("telegram.FITAttacher.Attach: mkdir: %w", err)
	}

	// Write to a temp file in the FIT dir (same filesystem → atomic rename).
	tmp, err := os.CreateTemp(a.fitDir, ".upload-*.fit.tmp")
	if err != nil {
		return nil, fmt.Errorf("telegram.FITAttacher.Attach: temp file: %w", err)
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath) // no-op after a successful rename
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return nil, fmt.Errorf("telegram.FITAttacher.Attach: write temp: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return nil, fmt.Errorf("telegram.FITAttacher.Attach: close temp: %w", err)
	}

	parsed, err := fitpkg.ParseFile(tmpPath)
	if err != nil {
		slog.Warn("telegram: uploaded FIT rejected", "err", err)
		return nil, fmt.Errorf("%w: %v", ErrFITInvalid, err)
	}
	start := parsed.Session.StartTime
	if start.IsZero() && len(parsed.Records) > 0 {
		start = parsed.Records[0].Timestamp
	}
	if start.IsZero() {
		return nil, fmt.Errorf("%w: no start time", ErrFITInvalid)
	}
	start = start.UTC()

	// Resolve the target workout.
	var target *storage.Workout
	created := false
	if req.WahooID != "" {
		target, err = storage.GetWorkoutByWahooID(a.db, req.WahooID)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("%w: %s", ErrWorkoutGone, req.WahooID)
		}
		if err != nil {
			return nil, fmt.Errorf("telegram.FITAttacher.Attach: %w", err)
		}
	} else {
		cands, err := a.candidates(start)
		if err != nil {
			return nil, err
		}
		switch len(cands) {
		case 0:
		case 1:
			target = &cands[0]
		default:
			return nil, &AmbiguousMatchError{Candidates: cands}
		}
	}

	replaced := false
	if target != nil {
		destPath := filepath.Join(a.fitDir, target.WahooID+".fit")
		has := target.FITFilePath != nil && *target.FITFilePath != ""
		if !has {
			if _, statErr := os.Stat(destPath); statErr == nil {
				has = true
			}
		}
		if has {
			if !req.Force {
				return nil, &FITExistsError{WahooID: target.WahooID}
			}
			replaced = true
		}
	}

	if target == nil {
		// No matching workout: create one from the FIT.
		wahooID := "fit-upload-" + start.Format("20060102T150405Z")
		if existing, err := storage.GetWorkoutByWahooID(a.db, wahooID); err == nil {
			// Same start time was uploaded before.
			target = existing
			if target.FITFilePath != nil && *target.FITFilePath != "" {
				if !req.Force {
					return nil, &FITExistsError{WahooID: wahooID}
				}
				replaced = true
			}
		} else {
			w := &storage.Workout{WahooID: wahooID, StartedAt: start, Source: "manual"}
			fillFromSession(w, &parsed.Session)
			id, inserted, err := storage.UpsertWorkout(a.db, w)
			if err != nil {
				return nil, fmt.Errorf("telegram.FITAttacher.Attach: insert: %w", err)
			}
			if inserted {
				if err := storage.ReconcilePlaceholderWorkout(a.db, id, start, a.loc); err != nil {
					slog.Warn("telegram: reconcile placeholder failed", "wahoo_id", wahooID, "err", err)
				}
			}
			target, err = storage.GetWorkoutByWahooID(a.db, wahooID)
			if err != nil {
				return nil, fmt.Errorf("telegram.FITAttacher.Attach: reload: %w", err)
			}
			created = true
		}
	}

	destPath := filepath.Join(a.fitDir, target.WahooID+".fit")
	if err := os.Rename(tmpPath, destPath); err != nil {
		return nil, fmt.Errorf("telegram.FITAttacher.Attach: rename: %w", err)
	}

	if err := a.fillNulls(ctx, target.ID, destPath, &parsed.Session); err != nil {
		return nil, err
	}

	res := a.proc.Process(ctx, analysis.ProcessOptions{WahooID: target.WahooID})
	if len(res.ParseErrors) > 0 {
		return nil, fmt.Errorf("telegram.FITAttacher.Attach: process: %w", res.ParseErrors[0].Err)
	}
	if len(res.Errors) > 0 {
		return nil, fmt.Errorf("telegram.FITAttacher.Attach: process: %w", res.Errors[0])
	}

	out := &FITResult{WahooID: target.WahooID, StartedAt: target.StartedAt, Created: created, Replaced: replaced}
	if m, err := storage.GetRideMetrics(a.db, target.ID); err == nil {
		out.Metrics = m
	}
	slog.Info("telegram: FIT attached", "wahoo_id", target.WahooID, "created", created, "replaced", replaced)
	return out, nil
}

// candidates returns real workouts within ±fitMatchWindow of start, preferring
// rows that have no FIT file yet. Daily placeholders are never candidates.
func (a *FITAttacher) candidates(start time.Time) ([]storage.Workout, error) {
	all, err := storage.ListWorkoutsByDateRange(a.db, start.Add(-fitMatchWindow), start.Add(fitMatchWindow))
	if err != nil {
		return nil, fmt.Errorf("telegram.FITAttacher.candidates: %w", err)
	}
	var real, noFIT []storage.Workout
	for _, w := range all {
		if strings.HasPrefix(w.WahooID, "manual-empty-") {
			continue
		}
		real = append(real, w)
		if w.FITFilePath == nil || *w.FITFilePath == "" {
			if _, err := os.Stat(filepath.Join(a.fitDir, w.WahooID+".fit")); err != nil {
				noFIT = append(noFIT, w)
			}
		}
	}
	if len(noFIT) > 0 {
		return noFIT, nil
	}
	return real, nil
}

// fillNulls sets fit_file_path, resets processed, and fills only NULL summary columns.
func (a *FITAttacher) fillNulls(ctx context.Context, id int64, fitPath string, s *fitpkg.Session) error {
	var w storage.Workout
	fillFromSession(&w, s)
	_, err := a.db.ExecContext(ctx, `
		UPDATE workouts SET
			fit_file_path = ?, processed = 0,
			duration_sec = COALESCE(duration_sec, ?),
			distance_m   = COALESCE(distance_m, ?),
			calories     = COALESCE(calories, ?),
			avg_hr       = COALESCE(avg_hr, ?),
			max_hr       = COALESCE(max_hr, ?),
			avg_power    = COALESCE(avg_power, ?),
			max_power    = COALESCE(max_power, ?),
			avg_cadence  = COALESCE(avg_cadence, ?)
		WHERE id = ?`,
		fitPath, w.DurationSec, w.DistanceM, w.Calories, w.AvgHR, w.MaxHR,
		w.AvgPower, w.MaxPower, w.AvgCadence, id)
	if err != nil {
		return fmt.Errorf("telegram.FITAttacher.fillNulls: %w", err)
	}
	return nil
}

// fillFromSession copies FIT session summary values into w; zero means
// "not recorded" and stays nil.
func fillFromSession(w *storage.Workout, s *fitpkg.Session) {
	dur := s.TimerSec
	if dur <= 0 {
		dur = s.DurationSec
	}
	if dur > 0 {
		v := int64(dur + 0.5)
		w.DurationSec = &v
	}
	if s.DistanceM > 0 {
		v := s.DistanceM
		w.DistanceM = &v
	}
	if s.Calories > 0 {
		v := int64(s.Calories)
		w.Calories = &v
	}
	if s.AvgHR > 0 {
		v := int64(s.AvgHR)
		w.AvgHR = &v
	}
	if s.MaxHR > 0 {
		v := int64(s.MaxHR)
		w.MaxHR = &v
	}
	if s.AvgPower > 0 {
		v := float64(s.AvgPower)
		w.AvgPower = &v
	}
	if s.MaxPower > 0 {
		v := float64(s.MaxPower)
		w.MaxPower = &v
	}
	if s.AvgCadence > 0 {
		v := float64(s.AvgCadence)
		w.AvgCadence = &v
	}
}

// parseFITCaption parses the caption of a document upload: empty, "/fit",
// "/fit <wahoo_id>", with an optional trailing "force". Non-command captions
// are treated as empty (auto-match).
func parseFITCaption(caption string) FITRequest {
	fields := strings.Fields(caption)
	var req FITRequest
	if len(fields) > 0 && strings.HasPrefix(fields[0], "/") {
		fields = fields[1:]
	} else {
		return req
	}
	if n := len(fields); n > 0 && strings.EqualFold(fields[n-1], "force") {
		req.Force = true
		fields = fields[:n-1]
	}
	if len(fields) > 0 {
		req.WahooID = fields[0]
	}
	return req
}

// formatFITResult renders the confirmation reply.
func formatFITResult(r *FITResult) string {
	var sb strings.Builder
	switch {
	case r.Created:
		sb.WriteString("FIT saved as a new workout ")
	case r.Replaced:
		sb.WriteString("FIT replaced on workout ")
	default:
		sb.WriteString("FIT attached to workout ")
	}
	fmt.Fprintf(&sb, "%s\nStart: %s", r.WahooID, r.StartedAt.UTC().Format("2006-01-02 15:04 UTC"))
	if m := r.Metrics; m != nil {
		if m.DurationMin != nil {
			fmt.Fprintf(&sb, "\nDuration: %.0f min", *m.DurationMin)
		}
		if m.AvgPower != nil {
			fmt.Fprintf(&sb, "\nAvg power: %.0f W", *m.AvgPower)
		}
		if m.NormalizedPower != nil {
			fmt.Fprintf(&sb, "\nNP: %.0f W", *m.NormalizedPower)
		}
		if m.TSS != nil {
			fmt.Fprintf(&sb, "\nTSS: %.0f", *m.TSS)
		}
	}
	return sb.String()
}

// formatFITError maps an Attach error to a user-facing reply.
func formatFITError(err error) string {
	var exists *FITExistsError
	var amb *AmbiguousMatchError
	switch {
	case errors.As(err, &exists):
		return fmt.Sprintf("Workout %s already has a FIT file. To overwrite, resend with caption:\n/fit %s force", exists.WahooID, exists.WahooID)
	case errors.As(err, &amb):
		var sb strings.Builder
		sb.WriteString("Several workouts match this FIT's start time:\n")
		for _, w := range amb.Candidates {
			fmt.Fprintf(&sb, "- %s (%s)\n", w.WahooID, w.StartedAt.UTC().Format("2006-01-02 15:04 UTC"))
		}
		sb.WriteString("Resend the file with caption: /fit <wahoo_id>")
		return sb.String()
	case errors.Is(err, ErrWorkoutGone):
		return "No workout found with that wahoo_id."
	case errors.Is(err, ErrFITTooSmall):
		return "File is too small to be a valid FIT activity."
	case errors.Is(err, ErrFITTooLarge):
		return "File is too large (limit 20 MB)."
	case errors.Is(err, ErrFITInvalid):
		return "Could not parse that file as a FIT activity: " + strings.TrimPrefix(err.Error(), ErrFITInvalid.Error()+": ")
	default:
		return "Failed to attach FIT file."
	}
}
