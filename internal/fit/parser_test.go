package fit_test

import (
	"testing"
	"time"

	fitpkg "cycling-coach/internal/fit"
)

const sampleFIT = "../../testdata/sample.fit"

// pauseFIT is a real Wahoo-recorded ride that included a long lunch pause.
// Timer events: an initial Start (session begin), 6 Stop→Start pairs, and a
// trailing Stop/StopAll for session end. Used to lock in pause extraction +
// ActiveSec behaviour. Elapsed ≈ 9251 s, timer ≈ 4755 s.
const pauseFIT = "../../testdata/fit_files/459145923.fit"

func TestParseFile_ReturnsActivity(t *testing.T) {
	parsed, err := fitpkg.ParseFile(sampleFIT)
	if err != nil {
		t.Fatalf("ParseFile: %v", err)
	}
	if len(parsed.Records) == 0 {
		t.Fatal("expected at least one record")
	}
	if parsed.Session.DurationSec <= 0 {
		t.Errorf("DurationSec = %f, want > 0", parsed.Session.DurationSec)
	}
}

func TestParseFile_RecordsHaveTimestamps(t *testing.T) {
	parsed, err := fitpkg.ParseFile(sampleFIT)
	if err != nil {
		t.Fatalf("ParseFile: %v", err)
	}
	zero := time.Time{}
	for i, r := range parsed.Records {
		if r.Timestamp == zero {
			t.Errorf("record[%d] has zero timestamp", i)
			break
		}
	}
}

func TestParseFile_SessionHasStartTime(t *testing.T) {
	parsed, err := fitpkg.ParseFile(sampleFIT)
	if err != nil {
		t.Fatalf("ParseFile: %v", err)
	}
	if parsed.Session.StartTime.IsZero() {
		t.Error("Session.StartTime is zero")
	}
}

func TestParseFile_NonExistentFile(t *testing.T) {
	_, err := fitpkg.ParseFile("/nonexistent/path.fit")
	if err == nil {
		t.Fatal("expected error for non-existent file")
	}
}

func TestNormalizedPower_ReturnsZeroForFewRecords(t *testing.T) {
	records := make([]fitpkg.Record, 10)
	for i := range records {
		records[i].Power = 200
	}
	np := fitpkg.NormalizedPower(records)
	if np != 0 {
		t.Errorf("NormalizedPower with <30 records = %f, want 0", np)
	}
}

func TestNormalizedPower_ConstantPower(t *testing.T) {
	// With constant power, NP should equal mean power.
	records := make([]fitpkg.Record, 100)
	for i := range records {
		records[i].Power = 200
	}
	np := fitpkg.NormalizedPower(records)
	// Allow ±1 watt tolerance for rolling window edge effects.
	if np < 199 || np > 201 {
		t.Errorf("NormalizedPower for constant 200W = %f, want ~200", np)
	}
}

func TestFilterRecords_ValidPower(t *testing.T) {
	records := []fitpkg.Record{
		{Power: 0},
		{Power: 150},
		{Power: 0},
		{Power: 200},
	}
	filtered := fitpkg.FilterRecords(records, func(r fitpkg.Record) bool { return r.ValidPower() })
	if len(filtered) != 2 {
		t.Errorf("FilterRecords = %d records, want 2", len(filtered))
	}
}

func TestMeanPower_IgnoresZeros(t *testing.T) {
	records := []fitpkg.Record{
		{Power: 0},
		{Power: 100},
		{Power: 200},
		{Power: 300},
	}
	mean := fitpkg.MeanPower(records)
	// 3 valid records: (100+200+300)/3 = 200
	if mean != 200.0 {
		t.Errorf("MeanPower = %f, want 200.0", mean)
	}
}

func TestMeanPower_NoValidRecords(t *testing.T) {
	records := []fitpkg.Record{{Power: 0}, {Power: 0}}
	mean := fitpkg.MeanPower(records)
	if mean != 0 {
		t.Errorf("MeanPower with no valid records = %f, want 0", mean)
	}
}

// TestParseFile_PauseDetection exercises pause extraction on a real Wahoo
// recording with a long mid-ride lunch break. Expectations come from
// inspecting the file's timer events directly.
func TestParseFile_PauseDetection(t *testing.T) {
	parsed, err := fitpkg.ParseFile(pauseFIT)
	if err != nil {
		t.Fatalf("ParseFile: %v", err)
	}
	s := parsed.Session

	if got := len(s.Pauses); got != 6 {
		t.Errorf("Pauses = %d, want 6 (Stop→Start pairs; trailing Stop is session end)", got)
	}
	if s.DurationSec < 9000 || s.DurationSec > 9500 {
		t.Errorf("DurationSec = %.0f, want ~9251", s.DurationSec)
	}
	if s.ActiveSec < 4500 || s.ActiveSec > 5000 {
		t.Errorf("ActiveSec = %.0f, want ~4755 (DurationSec − sum(pauses))", s.ActiveSec)
	}
	// Sanity: pauses must be strictly inside the session window and strictly forward-going.
	for i, p := range s.Pauses {
		if !p.End.After(p.Start) {
			t.Errorf("Pauses[%d]: End (%s) not after Start (%s)", i, p.End, p.Start)
		}
		if p.Start.Before(s.StartTime) {
			t.Errorf("Pauses[%d].Start (%s) before session start (%s)", i, p.Start, s.StartTime)
		}
	}
	// The largest pause is the lunch break — at least 1 hour.
	var maxPause time.Duration
	for _, p := range s.Pauses {
		if d := p.Duration(); d > maxPause {
			maxPause = d
		}
	}
	if maxPause < time.Hour {
		t.Errorf("largest pause = %s, want ≥ 1h (lunch break)", maxPause)
	}
}

// TestExtractPauses_NoEventsFallsBackToTimerSec covers the device-emitted-no-events
// path: ActiveSec must still be sensible even when we couldn't infer pauses.
func TestParseFile_NoPausesUsesTimerSec(t *testing.T) {
	parsed, err := fitpkg.ParseFile(sampleFIT)
	if err != nil {
		t.Fatalf("ParseFile: %v", err)
	}
	s := parsed.Session
	if s.ActiveSec <= 0 {
		t.Errorf("ActiveSec = %.0f, want > 0 (fallback to TimerSec/DurationSec)", s.ActiveSec)
	}
	// Active time cannot exceed elapsed time.
	if s.DurationSec > 0 && s.ActiveSec > s.DurationSec+1 {
		t.Errorf("ActiveSec (%.0f) > DurationSec (%.0f)", s.ActiveSec, s.DurationSec)
	}
}
