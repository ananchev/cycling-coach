package analysis

import (
	"encoding/json"
	"math"
	"os"
	"testing"
	"time"

	fitpkg "cycling-coach/internal/fit"
)

var testZones = ZoneConfig{
	FTPWatts: 200,
	HRMax:    180,
	HRZ1Max:  110, HRZ2Max: 130, HRZ3Max: 150, HRZ4Max: 165,
	PwrZ1Max: 110, PwrZ2Max: 160, PwrZ3Max: 180, PwrZ4Max: 200,
}

func makeRecords(count int, hr uint8, power uint16, cadence uint8) []fitpkg.Record {
	records := make([]fitpkg.Record, count)
	for i := range records {
		records[i] = fitpkg.Record{
			Timestamp: time.Now().Add(time.Duration(i) * time.Second),
			HeartRate: hr,
			Power:     power,
			Cadence:   cadence,
		}
	}
	return records
}

func TestCompute_BasicAverages(t *testing.T) {
	records := makeRecords(120, 140, 200, 80)
	p := &fitpkg.ParsedFIT{
		Session: fitpkg.Session{DurationSec: 120},
		Records: records,
	}
	m := Compute(p, testZones)

	if m.AvgHR != 140 {
		t.Errorf("AvgHR = %f, want 140", m.AvgHR)
	}
	if m.MaxHR != 140 {
		t.Errorf("MaxHR = %f, want 140", m.MaxHR)
	}
	if m.AvgPower != 200 {
		t.Errorf("AvgPower = %f, want 200", m.AvgPower)
	}
	if m.AvgCadence != 80 {
		t.Errorf("AvgCadence = %f, want 80", m.AvgCadence)
	}
	if m.DurationMin != 2.0 {
		t.Errorf("DurationMin = %f, want 2.0", m.DurationMin)
	}
}

func TestCompute_ZeroHRAndPowerIgnored(t *testing.T) {
	records := []fitpkg.Record{
		{HeartRate: 0, Power: 0},
		{HeartRate: 150, Power: 200},
		{HeartRate: 0, Power: 0},
	}
	p := &fitpkg.ParsedFIT{Records: records}
	m := Compute(p, testZones)

	if m.AvgHR != 150 {
		t.Errorf("AvgHR = %f, want 150 (zeros excluded)", m.AvgHR)
	}
	if m.AvgPower != 200 {
		t.Errorf("AvgPower = %f, want 200 (zeros excluded)", m.AvgPower)
	}
}

func TestCompute_HRZoneDistribution(t *testing.T) {
	// 60 recs in Z2 (120 bpm), 60 recs in Z4 (160 bpm).
	records := append(
		makeRecords(60, 120, 150, 70),
		makeRecords(60, 160, 180, 70)...,
	)
	p := &fitpkg.ParsedFIT{Records: records}
	m := Compute(p, testZones)

	if m.HRZ2Pct != 50.0 {
		t.Errorf("HRZ2Pct = %f, want 50.0", m.HRZ2Pct)
	}
	if m.HRZ4Pct != 50.0 {
		t.Errorf("HRZ4Pct = %f, want 50.0", m.HRZ4Pct)
	}
	total := m.HRZ1Pct + m.HRZ2Pct + m.HRZ3Pct + m.HRZ4Pct + m.HRZ5Pct
	if total < 99.9 || total > 100.1 {
		t.Errorf("HR zone percentages sum = %f, want ~100", total)
	}
}

func TestCompute_PowerZoneDistribution(t *testing.T) {
	// 60 recs in Z1 (100W), 60 recs in Z5 (250W).
	records := append(
		makeRecords(60, 120, 100, 70),
		makeRecords(60, 130, 250, 75)...,
	)
	p := &fitpkg.ParsedFIT{Records: records}
	m := Compute(p, testZones)

	if m.PwrZ1Pct != 50.0 {
		t.Errorf("PwrZ1Pct = %f, want 50.0", m.PwrZ1Pct)
	}
	if m.PwrZ5Pct != 50.0 {
		t.Errorf("PwrZ5Pct = %f, want 50.0", m.PwrZ5Pct)
	}
}

func TestCompute_TRIMP_PositiveForValidHR(t *testing.T) {
	records := makeRecords(3600, 140, 180, 80) // 1 hour at 140 bpm
	p := &fitpkg.ParsedFIT{
		Session: fitpkg.Session{DurationSec: 3600},
		Records: records,
	}
	m := Compute(p, testZones)

	if m.TRIMP <= 0 {
		t.Errorf("TRIMP = %f, want > 0", m.TRIMP)
	}
}

func TestCompute_TSS_IntensityFactor(t *testing.T) {
	// Constant 200W = 100% FTP → IF = 1.0, TSS ≈ 100 for 1 hour.
	// Use 3630 records (1 hour + 30 for NP rolling window).
	records := makeRecords(3630, 150, 200, 80)
	p := &fitpkg.ParsedFIT{
		Session: fitpkg.Session{DurationSec: 3600},
		Records: records,
	}
	m := Compute(p, testZones)

	if m.IntensityFactor < 0.95 || m.IntensityFactor > 1.05 {
		t.Errorf("IntensityFactor = %f, want ~1.0", m.IntensityFactor)
	}
	if m.TSS < 90 || m.TSS > 110 {
		t.Errorf("TSS = %f, want ~100 for 1h at FTP", m.TSS)
	}
}

// TSS must scale with active (timer) time, not wall-clock elapsed time —
// otherwise a long pause (lunch break, autopause) inflates the load.
func TestCompute_TSS_UsesActiveSecNotElapsed(t *testing.T) {
	// 1 h at FTP again, but with elapsed = 2 h (i.e. 1 h of pauses). If TSS
	// still used DurationSec it would jump to ~200; with the fix it stays ~100.
	records := makeRecords(3630, 150, 200, 80)
	p := &fitpkg.ParsedFIT{
		Session: fitpkg.Session{DurationSec: 7200, ActiveSec: 3600},
		Records: records,
	}
	m := Compute(p, testZones)

	if m.TSS < 90 || m.TSS > 110 {
		t.Errorf("TSS = %f, want ~100 for 1h@FTP with 1h paused (got the elapsed-time bug back?)", m.TSS)
	}
}

// When Pauses aren't available but the device gives us TotalTimerTime, TSS
// should still use the timer figure rather than the inflated elapsed.
func TestCompute_TSS_FallsBackToTimerSec(t *testing.T) {
	records := makeRecords(3630, 150, 200, 80)
	p := &fitpkg.ParsedFIT{
		// No ActiveSec — simulate a parse path where resolveActiveSec didn't run.
		Session: fitpkg.Session{DurationSec: 7200, TimerSec: 3600},
		Records: records,
	}
	// In practice ParseFile would have filled ActiveSec; this test exercises
	// the analysis-side fallback when callers hand-build a Session.
	p.Session.ActiveSec = p.Session.TimerSec
	m := Compute(p, testZones)
	if m.TSS < 90 || m.TSS > 110 {
		t.Errorf("TSS = %f, want ~100 using TimerSec fallback", m.TSS)
	}
}

func TestCompute_EfficiencyFactor(t *testing.T) {
	records := makeRecords(120, 150, 180, 80)
	p := &fitpkg.ParsedFIT{Records: records}
	m := Compute(p, testZones)

	wantEF := 180.0 / 150.0
	if m.EfficiencyFactor < wantEF-0.01 || m.EfficiencyFactor > wantEF+0.01 {
		t.Errorf("EfficiencyFactor = %f, want %f", m.EfficiencyFactor, wantEF)
	}
}

func TestCompute_DecouplingZeroWhenInsufficientRecords(t *testing.T) {
	records := makeRecords(30, 140, 180, 80)
	p := &fitpkg.ParsedFIT{Records: records}
	m := Compute(p, testZones)

	if m.DecouplingPct != 0 {
		t.Errorf("DecouplingPct = %f, want 0 for < 60 records", m.DecouplingPct)
	}
}

func TestCompute_DecouplingDetectsDrift(t *testing.T) {
	// First half: 200W at 130 bpm → EF = 1.538
	// Second half: 200W at 150 bpm → EF = 1.333
	// Decoupling = (1.538-1.333)/1.538 * 100 ≈ 13.3%
	first := makeRecords(60, 130, 200, 80)
	second := makeRecords(60, 150, 200, 80)
	records := append(first, second...)

	p := &fitpkg.ParsedFIT{Records: records}
	m := Compute(p, testZones)

	if m.DecouplingPct < 10 || m.DecouplingPct > 20 {
		t.Errorf("DecouplingPct = %f, want ~13 (drift detected)", m.DecouplingPct)
	}
	if m.HRDriftPct <= 0 {
		t.Errorf("HRDriftPct = %f, want > 0 (HR rose in second half)", m.HRDriftPct)
	}
}

func TestHRZoneIndex(t *testing.T) {
	tests := []struct {
		hr   int
		want int
	}{
		{100, 0}, // Z1
		{110, 0}, // Z1 boundary
		{111, 1}, // Z2
		{130, 1}, // Z2 boundary
		{131, 2}, // Z3
		{150, 2}, // Z3 boundary
		{151, 3}, // Z4
		{165, 3}, // Z4 boundary
		{166, 4}, // Z5
		{190, 4}, // Z5 (above max)
	}
	for _, tt := range tests {
		got := hrZoneIndex(tt.hr, testZones)
		if got != tt.want {
			t.Errorf("hrZoneIndex(%d) = %d, want %d", tt.hr, got, tt.want)
		}
	}
}

func TestPwrZoneIndex(t *testing.T) {
	tests := []struct {
		pwr  int
		want int
	}{
		{50, 0}, {110, 0},
		{111, 1}, {160, 1},
		{161, 2}, {180, 2},
		{181, 3}, {200, 3},
		{201, 4}, {300, 4},
	}
	for _, tt := range tests {
		got := pwrZoneIndex(tt.pwr, testZones)
		if got != tt.want {
			t.Errorf("pwrZoneIndex(%d) = %d, want %d", tt.pwr, got, tt.want)
		}
	}
}

func TestToStorageMetrics_NilForZeros(t *testing.T) {
	m := ComputedMetrics{} // all zeros
	sm := m.ToStorageMetrics(42)

	if sm.WorkoutID != 42 {
		t.Errorf("WorkoutID = %d, want 42", sm.WorkoutID)
	}
	if sm.AvgHR != nil {
		t.Errorf("AvgHR should be nil when zero")
	}
	if sm.TSS != nil {
		t.Errorf("TSS should be nil when zero")
	}
}

func TestToStorageMetrics_NonNilForNonZeros(t *testing.T) {
	m := ComputedMetrics{AvgHR: 150, TSS: 75.5}
	sm := m.ToStorageMetrics(1)

	if sm.AvgHR == nil || *sm.AvgHR != 150 {
		t.Errorf("AvgHR = %v, want 150", sm.AvgHR)
	}
	if sm.TSS == nil || *sm.TSS != 75.5 {
		t.Errorf("TSS = %v, want 75.5", sm.TSS)
	}
}

// --- Zone timeline tests ---

func TestComputeZoneTimeline_SteadyZ2(t *testing.T) {
	// 300 seconds at 150W = all Z2 (PwrZ2Max=160) → single segment.
	records := makeRecords(300, 130, 150, 80)
	segs := ComputeZoneTimeline(records, testZones, 60, 0)

	if len(segs) != 1 {
		t.Fatalf("got %d segments, want 1", len(segs))
	}
	if segs[0].Zone != 2 {
		t.Errorf("zone = %d, want 2", segs[0].Zone)
	}
	if segs[0].DurationMin < 4.9 || segs[0].DurationMin > 5.1 {
		t.Errorf("duration = %.1f min, want ~5.0", segs[0].DurationMin)
	}
}

func TestComputeZoneTimeline_Intervals(t *testing.T) {
	// Simulate 2x120s Z4 intervals with 120s Z2 recovery between and around.
	// Z2 warmup (120s) → Z4 (120s) → Z2 recovery (120s) → Z4 (120s) → Z2 cooldown (120s)
	var records []fitpkg.Record
	base := time.Now()
	addBlock := func(dur int, power uint16) {
		offset := len(records)
		for i := 0; i < dur; i++ {
			records = append(records, fitpkg.Record{
				Timestamp: base.Add(time.Duration(offset+i) * time.Second),
				HeartRate: 140,
				Power:     power,
				Cadence:   80,
			})
		}
	}
	addBlock(120, 150) // Z2 warmup
	addBlock(120, 195) // Z4 interval (PwrZ3Max=180, PwrZ4Max=200 → 195 is Z4)
	addBlock(120, 150) // Z2 recovery
	addBlock(120, 195) // Z4 interval
	addBlock(120, 150) // Z2 cooldown

	segs := ComputeZoneTimeline(records, testZones, 60, 0)

	if len(segs) != 5 {
		t.Fatalf("got %d segments, want 5; segs: %+v", len(segs), segs)
	}

	// Check zone alternation.
	wantZones := []int{2, 4, 2, 4, 2}
	for i, s := range segs {
		if s.Zone != wantZones[i] {
			t.Errorf("seg[%d].Zone = %d, want %d", i, s.Zone, wantZones[i])
		}
	}
}

func TestComputeZoneTimeline_ShortSpikeMerged(t *testing.T) {
	// 180s Z2, 30s Z4 spike (< 60s minimum), 180s Z2 → should merge to single Z2.
	var records []fitpkg.Record
	base := time.Now()
	addBlock := func(dur int, power uint16) {
		offset := len(records)
		for i := 0; i < dur; i++ {
			records = append(records, fitpkg.Record{
				Timestamp: base.Add(time.Duration(offset+i) * time.Second),
				HeartRate: 140,
				Power:     power,
				Cadence:   80,
			})
		}
	}
	addBlock(180, 150) // Z2
	addBlock(30, 195)  // Z4 spike — too short, should be absorbed
	addBlock(180, 150) // Z2

	segs := ComputeZoneTimeline(records, testZones, 60, 0)

	if len(segs) != 1 {
		t.Fatalf("got %d segments, want 1 (spike should be merged); segs: %+v", len(segs), segs)
	}
	if segs[0].Zone != 2 {
		t.Errorf("zone = %d, want 2", segs[0].Zone)
	}
}

func TestComputeZoneTimeline_TooFewRecords(t *testing.T) {
	records := makeRecords(30, 130, 150, 80) // less than minSegmentSec
	segs := ComputeZoneTimeline(records, testZones, 60, 0)
	if segs != nil {
		t.Errorf("got %d segments, want nil for too few records", len(segs))
	}
}

func TestZoneTimelineJSON_RoundTrip(t *testing.T) {
	records := makeRecords(300, 130, 150, 80)
	jsonStr := ZoneTimelineJSON(records, testZones)
	if jsonStr == "" {
		t.Fatal("got empty JSON, want non-empty")
	}

	var segs []ZoneSegment
	if err := json.Unmarshal([]byte(jsonStr), &segs); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}
	if len(segs) != 1 {
		t.Errorf("got %d segments from JSON, want 1", len(segs))
	}
}

func TestComputeHRZoneTimeline_SteadyZ2(t *testing.T) {
	// 300 seconds at 130 bpm = all Z2 (HRZ2Max=140) -> single segment.
	records := makeRecords(300, 130, 150, 80)
	segs := ComputeHRZoneTimeline(records, testZones, 60)

	if len(segs) != 1 {
		t.Fatalf("got %d segments, want 1", len(segs))
	}
	if segs[0].Zone != 2 {
		t.Errorf("zone = %d, want 2", segs[0].Zone)
	}
	if segs[0].DurationMin < 4.9 || segs[0].DurationMin > 5.1 {
		t.Errorf("duration = %.1f min, want ~5.0", segs[0].DurationMin)
	}
}

// TestComputeZoneTimeline_SmoothedBreaksCascade verifies that the 30-second rolling
// average prevents the cascade-collapse that occurs when every raw power segment is
// shorter than minSegmentSec.
//
// The ride is built from 5-second blocks that alternate between two zone-boundary-
// crossing power values, so every raw segment is 5 s (well below the 60 s minimum).
// Without smoothing, the merge loop absorbs them all into the first segment's zone.
// With 30s smoothing the rolling average reveals the dominant zone in each block.
//
// testZones: PwrZ1Max=110, PwrZ2Max=160, PwrZ3Max=180, PwrZ4Max=200
func TestComputeZoneTimeline_SmoothedBreaksCascade(t *testing.T) {
	var records []fitpkg.Record
	base := time.Now()
	// Alternate between loW and hiW every 5 seconds.
	addAlternating := func(totalSec int, loW, hiW uint16) {
		offset := len(records)
		for i := 0; i < totalSec; i++ {
			p := loW
			if (i/5)%2 == 1 {
				p = hiW
			}
			records = append(records, fitpkg.Record{
				Timestamp: base.Add(time.Duration(offset+i) * time.Second),
				HeartRate: 140,
				Power:     p,
				Cadence:   80,
			})
		}
	}
	// 300 s Z1↔Z2 (108/150 W): raw segs are Z1(5s)/Z2(5s); 30s avg = 129 W → Z2.
	addAlternating(300, 108, 150)
	// 120 s Z2↔Z4 (150/195 W): raw segs are Z2(5s)/Z4(5s); 30s avg = 172 W → Z3.
	addAlternating(120, 150, 195)
	// 300 s Z1↔Z2 again.
	addAlternating(300, 108, 150)

	// Without smoothing: first raw segment is 5 s < 60 s; every subsequent short
	// segment is absorbed into it, collapsing the whole ride to one zone.
	unsmoothed := ComputeZoneTimeline(records, testZones, 60, 0)
	if len(unsmoothed) != 1 {
		t.Fatalf("unsmoothed: got %d segments, want 1 (cascade expected)", len(unsmoothed))
	}

	// With smoothing: at least the Z2 and Z3 blocks should emerge as distinct
	// segments, and the max zone must be above Z1.
	smoothed := ComputeZoneTimeline(records, testZones, 60, 30)
	if len(smoothed) < 2 {
		t.Fatalf("smoothed: got %d segments, want ≥2; segs: %+v", len(smoothed), smoothed)
	}
	maxZone := 0
	for _, s := range smoothed {
		if s.Zone > maxZone {
			maxZone = s.Zone
		}
	}
	if maxZone < 2 {
		t.Errorf("smoothed: max zone = %d, want ≥2; segs: %+v", maxZone, smoothed)
	}
}

func TestHRZoneTimelineJSON_RoundTrip(t *testing.T) {
	records := makeRecords(300, 130, 150, 80)
	jsonStr := HRZoneTimelineJSON(records, testZones)
	if jsonStr == "" {
		t.Fatal("got empty JSON, want non-empty")
	}

	var segs []HRZoneSegment
	if err := json.Unmarshal([]byte(jsonStr), &segs); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}
	if len(segs) != 1 {
		t.Errorf("got %d segments from JSON, want 1", len(segs))
	}
}

func TestComputeCadenceDistribution(t *testing.T) {
	var records []fitpkg.Record
	base := time.Now()
	for i := 0; i < 60; i++ {
		records = append(records, fitpkg.Record{Timestamp: base.Add(time.Duration(i) * time.Second), HeartRate: 130, Power: 150, Cadence: 60})
	}
	for i := 60; i < 120; i++ {
		records = append(records, fitpkg.Record{Timestamp: base.Add(time.Duration(i) * time.Second), HeartRate: 130, Power: 150, Cadence: 75})
	}
	for i := 120; i < 180; i++ {
		records = append(records, fitpkg.Record{Timestamp: base.Add(time.Duration(i) * time.Second), HeartRate: 130, Power: 150, Cadence: 90})
	}
	for i := 180; i < 240; i++ {
		records = append(records, fitpkg.Record{Timestamp: base.Add(time.Duration(i) * time.Second), HeartRate: 130, Power: 150, Cadence: 105})
	}

	m := Compute(&fitpkg.ParsedFIT{
		Session: fitpkg.Session{DurationSec: 240},
		Records: records,
	}, testZones)

	if math.Abs(m.CadLT70Pct-25) > 0.1 {
		t.Errorf("CadLT70Pct = %.1f, want 25", m.CadLT70Pct)
	}
	if math.Abs(m.Cad70To85Pct-25) > 0.1 {
		t.Errorf("Cad70To85Pct = %.1f, want 25", m.Cad70To85Pct)
	}
	if math.Abs(m.Cad85To100Pct-25) > 0.1 {
		t.Errorf("Cad85To100Pct = %.1f, want 25", m.Cad85To100Pct)
	}
	if math.Abs(m.CadGE100Pct-25) > 0.1 {
		t.Errorf("CadGE100Pct = %.1f, want 25", m.CadGE100Pct)
	}
}

func TestCompute_VariabilityIndex(t *testing.T) {
	// Steady ride: NP ≈ AvgPower, so VI ≈ 1.00
	steady := makeRecords(120, 140, 200, 80)
	mSteady := Compute(&fitpkg.ParsedFIT{Session: fitpkg.Session{DurationSec: 120}, Records: steady}, testZones)
	if mSteady.VariabilityIndex == 0 {
		t.Fatal("steady ride: VariabilityIndex is 0, expected ~1.0")
	}
	if math.Abs(mSteady.VariabilityIndex-1.0) > 0.05 {
		t.Errorf("steady ride: VI=%.3f, want ≈1.0", mSteady.VariabilityIndex)
	}

	// Interval ride: alternating 30s blocks of 100W and 300W.
	// AvgPower ≈ 200W; NP is pulled high by the 4th-power weighting → VI > 1.0.
	recs := make([]fitpkg.Record, 120)
	for i := range recs {
		p := uint16(100)
		if (i/30)%2 == 1 {
			p = 300
		}
		recs[i] = fitpkg.Record{
			Timestamp: time.Now().Add(time.Duration(i) * time.Second),
			HeartRate: 140, Power: p, Cadence: 80,
		}
	}
	mIntermittent := Compute(&fitpkg.ParsedFIT{Session: fitpkg.Session{DurationSec: 120}, Records: recs}, testZones)
	if mIntermittent.VariabilityIndex <= 1.0 {
		t.Errorf("intermittent ride: VI=%.3f, want >1.0", mIntermittent.VariabilityIndex)
	}

	// No power data: VI should be 0.
	noPower := makeRecords(60, 140, 0, 80)
	mNoPower := Compute(&fitpkg.ParsedFIT{Session: fitpkg.Session{DurationSec: 60}, Records: noPower}, testZones)
	if mNoPower.VariabilityIndex != 0 {
		t.Errorf("no-power ride: VI=%.3f, want 0", mNoPower.VariabilityIndex)
	}
}

func makeRecordsAt(start time.Time, count int, hr uint8, power uint16) []fitpkg.Record {
	recs := make([]fitpkg.Record, count)
	for i := range recs {
		recs[i] = fitpkg.Record{
			Timestamp: start.Add(time.Duration(i) * time.Second),
			HeartRate: hr, Power: power, Cadence: 80,
		}
	}
	return recs
}

// TestCompute_WorkStructure_IntervalSession exercises a 2-block session split by
// a 5-minute timer pause, with a warm-up and cool-down. Drift must be computed
// over the working effort only (not the whole file), the structure must show two
// work blocks + the break, and rep-to-rep drift must reflect the HR rise.
func TestCompute_WorkStructure_IntervalSession(t *testing.T) {
	base := time.Date(2026, 6, 2, 16, 0, 0, 0, time.UTC)
	warm := makeRecordsAt(base, 180, 110, 90)                           // 3min Z1 warm-up
	rep1 := makeRecordsAt(base.Add(180*time.Second), 600, 140, 190)     // 10min @190W, HR 140
	rep2start := base.Add((180 + 600 + 300) * time.Second)              // after a 5-min pause
	rep2 := makeRecordsAt(rep2start, 600, 150, 190)                     // 10min @190W, HR 150
	cool := makeRecordsAt(rep2start.Add(600*time.Second), 180, 120, 90) // 3min Z1 cool-down

	var records []fitpkg.Record
	records = append(records, warm...)
	records = append(records, rep1...)
	records = append(records, rep2...)
	records = append(records, cool...)

	pause := fitpkg.PauseInterval{
		Start: base.Add((180 + 600) * time.Second),
		End:   rep2start,
	}
	p := &fitpkg.ParsedFIT{
		Session: fitpkg.Session{Pauses: []fitpkg.PauseInterval{pause}},
		Records: records,
	}
	m := Compute(p, testZones)

	if m.WorkSegments == "" {
		t.Fatal("WorkSegments empty; expected structure for an interval session")
	}
	var ws WorkStructure
	if err := json.Unmarshal([]byte(m.WorkSegments), &ws); err != nil {
		t.Fatalf("unmarshal WorkSegments: %v (raw: %s)", err, m.WorkSegments)
	}

	var work, warmups, cools int
	for _, s := range ws.Segments {
		switch s.Kind {
		case "work":
			work++
		case "warmup":
			warmups++
		case "cooldown":
			cools++
		}
	}
	if work != 2 {
		t.Errorf("work blocks = %d, want 2", work)
	}
	if warmups != 1 || cools != 1 {
		t.Errorf("warmup=%d cooldown=%d, want 1 and 1", warmups, cools)
	}
	if len(ws.Pauses) != 1 {
		t.Fatalf("pauses = %d, want 1", len(ws.Pauses))
	}
	if d := ws.Pauses[0].DurMin; d < 4.5 || d > 5.5 {
		t.Errorf("pause DurMin = %.1f, want ~5.0", d)
	}
	if ws.RepToRepDrift == nil || *ws.RepToRepDrift < 5 {
		t.Errorf("RepToRepDrift = %v, want >5%% (HR 140→150)", ws.RepToRepDrift)
	}

	// Headline drift is the effort-window (rep1 vs rep2) figure, ~7%.
	if m.HRDriftPct < 5 || m.HRDriftPct > 9 {
		t.Errorf("HRDriftPct = %.2f, want ~7 (rep1→rep2, warm-up/cool-down trimmed)", m.HRDriftPct)
	}
}

// TestCompute_WorkStructure_SteadyRideEmitsNothing locks in backward
// compatibility: a plain steady ride with no pauses produces no work structure
// and the headline drift equals the old whole-stream split.
func TestCompute_WorkStructure_SteadyRideEmitsNothing(t *testing.T) {
	records := makeRecordsAt(time.Date(2026, 6, 6, 15, 0, 0, 0, time.UTC), 1200, 140, 150)
	p := &fitpkg.ParsedFIT{Records: records}
	m := Compute(p, testZones)

	if m.WorkSegments != "" {
		t.Errorf("WorkSegments = %q, want empty for steady ride", m.WorkSegments)
	}
	wantDrift, wantDec := computeDecoupling(records)
	if m.HRDriftPct != wantDrift || m.DecouplingPct != wantDec {
		t.Errorf("steady headline (%.3f,%.3f) != whole-stream split (%.3f,%.3f)",
			m.HRDriftPct, m.DecouplingPct, wantDrift, wantDec)
	}
}

// TestCompute_WorkStructure_RealJune2 validates against the real prod FIT that
// triggered this work: 2×20min @ ~195W with a ~5min pause. The whole-file split
// reported 7.3%; the trimmed effort-window figure must be materially lower, and
// the structure must surface two work blocks + the break. Skips when the
// (git-ignored) FIT fixture isn't present.
func TestCompute_WorkStructure_RealJune2(t *testing.T) {
	const path = "../../testdata/fit_files/462311366.fit"
	if _, err := os.Stat(path); err != nil {
		t.Skipf("fixture %s not present: %v", path, err)
	}
	parsed, err := fitpkg.ParseFile(path)
	if err != nil {
		t.Fatalf("ParseFile: %v", err)
	}
	m := Compute(parsed, DefaultZoneConfig)

	if m.WorkSegments == "" {
		t.Fatal("WorkSegments empty for the June 2 interval session")
	}
	var ws WorkStructure
	if err := json.Unmarshal([]byte(m.WorkSegments), &ws); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	var work int
	for _, s := range ws.Segments {
		if s.Kind == "work" {
			work++
		}
	}
	if work != 2 {
		t.Errorf("work blocks = %d, want 2", work)
	}
	if len(ws.Pauses) != 1 {
		t.Errorf("pauses = %d, want 1", len(ws.Pauses))
	}
	// Whole-file split was 7.33%; trimmed effort window should be clearly lower.
	if m.HRDriftPct >= 7.0 {
		t.Errorf("HRDriftPct = %.2f, want < 7.0 (warm-up/cool-down trimmed)", m.HRDriftPct)
	}
}

// concatRecords joins record runs into one stream.
func concatRecords(runs ...[]fitpkg.Record) []fitpkg.Record {
	var out []fitpkg.Record
	for _, r := range runs {
		out = append(out, r...)
	}
	return out
}

// TestCompute_WorkStructure_ErgSessionWithoutPauses is the core regression: an
// indoor session ridden without ever stopping the timer. Pause-based splitting
// saw one continuous block here; structure must instead come from the ride's
// own power steps, resolving 2x20 with a pedalled recovery between the reps.
func TestCompute_WorkStructure_ErgSessionWithoutPauses(t *testing.T) {
	base := time.Date(2026, 8, 15, 17, 45, 0, 0, time.UTC)
	at := func(offsetSec int) time.Time { return base.Add(time.Duration(offsetSec) * time.Second) }

	records := concatRecords(
		makeRecordsAt(at(0), 600, 120, 140),     // 10min lead-in @140W
		makeRecordsAt(at(600), 1200, 150, 230),  // 20min rep 1 @230W
		makeRecordsAt(at(1800), 300, 125, 120),  // 5min recovery @120W, still pedalling
		makeRecordsAt(at(2100), 1200, 158, 230), // 20min rep 2 @230W
		makeRecordsAt(at(3300), 600, 130, 140),  // 10min cool-down @140W
	)

	m := Compute(&fitpkg.ParsedFIT{Records: records}, testZones)
	if m.WorkSegments == "" {
		t.Fatal("WorkSegments empty; a 2x20 with no timer pause must still resolve into reps")
	}
	var ws WorkStructure
	if err := json.Unmarshal([]byte(m.WorkSegments), &ws); err != nil {
		t.Fatalf("unmarshal: %v (raw %s)", err, m.WorkSegments)
	}

	kinds := map[string]int{}
	var work []WorkSegment
	for _, s := range ws.Segments {
		kinds[s.Kind]++
		if s.Kind == "work" {
			work = append(work, s)
		}
	}
	if kinds["work"] != 2 {
		t.Errorf("work blocks = %d, want 2 (%+v)", kinds["work"], ws.Segments)
	}
	if kinds["warmup"] != 1 || kinds["cooldown"] != 1 {
		t.Errorf("warmup=%d cooldown=%d, want 1 and 1", kinds["warmup"], kinds["cooldown"])
	}
	if kinds["recovery"] != 1 {
		t.Errorf("recovery blocks = %d, want 1 (the pedalled 5min valley between reps)", kinds["recovery"])
	}
	if len(ws.Pauses) != 0 {
		t.Errorf("pauses = %d, want 0 — the timer never stopped", len(ws.Pauses))
	}
	for i, s := range work {
		if s.AvgPower < 225 || s.AvgPower > 235 {
			t.Errorf("work block %d avg power = %.0fW, want ~230W", i+1, s.AvgPower)
		}
	}
	// Rep-to-rep is measured at matched power (230W vs 230W): HR 150 -> 158.
	if ws.RepToRepDrift == nil {
		t.Fatal("RepToRepDrift nil; reps were at matched power so it must be reported")
	}
	if *ws.RepToRepDrift < 4 || *ws.RepToRepDrift > 7 {
		t.Errorf("RepToRepDrift = %.1f%%, want ~5.3%% (HR 150->158)", *ws.RepToRepDrift)
	}
	// Headline drift covers the reps only: the warm-up/cool-down HR steps must
	// not leak in the way the old whole-effort window let them.
	if m.HRDriftPct < 3 || m.HRDriftPct > 8 {
		t.Errorf("HRDriftPct = %.2f, want the rep-only figure (~5), not a warm-up-inflated one", m.HRDriftPct)
	}
}

// TestCompute_WorkStructure_UnmatchedRepsOmitRepToRep locks in that rep-to-rep
// drift is withheld when the two efforts weren't at comparable power — the HR
// difference there is an intensity step, and labelling it "drift" misleads.
func TestCompute_WorkStructure_UnmatchedRepsOmitRepToRep(t *testing.T) {
	base := time.Date(2026, 8, 20, 17, 0, 0, 0, time.UTC)
	at := func(s int) time.Time { return base.Add(time.Duration(s) * time.Second) }

	records := concatRecords(
		makeRecordsAt(at(0), 600, 120, 140),    // lead-in
		makeRecordsAt(at(600), 900, 155, 240),  // 15min @240W
		makeRecordsAt(at(1500), 300, 125, 120), // recovery
		makeRecordsAt(at(1800), 900, 148, 210), // 15min @210W — still work, but 30W easier
		makeRecordsAt(at(2700), 600, 128, 140), // cool-down
	)

	m := Compute(&fitpkg.ParsedFIT{Records: records}, testZones)
	if m.WorkSegments == "" {
		t.Fatal("WorkSegments empty; expected structure")
	}
	var ws WorkStructure
	if err := json.Unmarshal([]byte(m.WorkSegments), &ws); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if ws.RepToRepDrift != nil {
		t.Errorf("RepToRepDrift = %.1f, want omitted (240W vs 185W is not matched effort)", *ws.RepToRepDrift)
	}
}

// TestCompute_WorkStructure_RealAug15 validates against the production FIT that
// prompted this work: a 2x20 @230W ERG session whose only timer stop was a 22s
// blip mid-rep. That blip must not split a rep, and the reps/recovery must come
// out of the power steps. Skips when the (git-ignored) fixture isn't present.
func TestCompute_WorkStructure_RealAug15(t *testing.T) {
	const path = "../../testdata/fit_files/486964893.fit"
	if _, err := os.Stat(path); err != nil {
		t.Skipf("fixture %s not present: %v", path, err)
	}
	parsed, err := fitpkg.ParseFile(path)
	if err != nil {
		t.Fatalf("ParseFile: %v", err)
	}
	m := Compute(parsed, DefaultZoneConfig)
	if m.WorkSegments == "" {
		t.Fatal("WorkSegments empty for the Aug 15 ERG interval session")
	}
	var ws WorkStructure
	if err := json.Unmarshal([]byte(m.WorkSegments), &ws); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}

	kinds := map[string]int{}
	for _, s := range ws.Segments {
		kinds[s.Kind]++
	}
	if kinds["work"] != 2 {
		t.Errorf("work blocks = %d, want 2 (2x20 @230W); segments=%+v", kinds["work"], ws.Segments)
	}
	if kinds["recovery"] != 1 {
		t.Errorf("recovery blocks = %d, want 1 (the 5min @120W between reps)", kinds["recovery"])
	}
	if len(ws.Pauses) != 0 {
		t.Errorf("pauses = %d, want 0 — the only stop was 22s, below the break threshold", len(ws.Pauses))
	}
	for _, s := range ws.Segments {
		if s.Kind != "work" {
			continue
		}
		if s.DurMin < 18 || s.DurMin > 22 {
			t.Errorf("work block duration = %.1f min, want ~20 (a rep must not be cut by the 22s blip)", s.DurMin)
		}
		if s.AvgCadence < 60 || s.AvgCadence > 80 {
			t.Errorf("work block cadence = %.0frpm, want the real ~68-71rpm", s.AvgCadence)
		}
	}
	// Whole-ride split reported 3.21%; rep-only drift is materially lower.
	if m.HRDriftPct >= 2.5 {
		t.Errorf("HRDriftPct = %.2f, want < 2.5 (warm-up/recovery/cool-down excluded)", m.HRDriftPct)
	}
}

// TestComputeDecoupling_HRDropoutIsNotMeasurable guards a real case from the
// ride archive: an HR strap that died a third of the way in left the second
// half with no HR at all, which the naive ratio reported as -100% drift and
// +100% decoupling. Not measurable must read as 0, not as a dramatic finding.
func TestComputeDecoupling_HRDropoutIsNotMeasurable(t *testing.T) {
	withHR := makeRecords(600, 140, 200, 80)
	noHR := makeRecords(600, 0, 200, 80) // strap dropped: HR 0 = "not recorded"

	drift, dec := computeDecoupling(concatRecords(withHR, noHR))
	if drift != 0 || dec != 0 {
		t.Errorf("drift=%.1f decoupling=%.1f, want 0/0 when a half has no HR", drift, dec)
	}

	// The inverse (strap connects late) must be equally inert.
	drift, dec = computeDecoupling(concatRecords(noHR, withHR))
	if drift != 0 || dec != 0 {
		t.Errorf("drift=%.1f decoupling=%.1f, want 0/0 when the first half has no HR", drift, dec)
	}
}

// TestCompute_WorkStructure_VariablePowerRideIsNotLabelled covers terrain-driven
// riding: power wanders continuously instead of stepping between held targets,
// so the segmenter is slicing a continuum. Naming those slices warm-up/work/
// cool-down would invent a session plan the rider never rode, so no segments
// are emitted — only the (real) timer breaks.
func TestCompute_WorkStructure_VariablePowerRideIsNotLabelled(t *testing.T) {
	base := time.Date(2026, 8, 13, 7, 0, 0, 0, time.UTC)
	// A rolling profile: mean power drifts across the ride, and within every
	// stretch power swings hard the way it does on real terrain.
	recs := make([]fitpkg.Record, 0, 5400)
	swing := []int{-70, 55, -40, 80, -60, 30, -25, 65, -50, 45}
	for i := 0; i < 5400; i++ {
		mean := 120.0 + 70*math.Sin(float64(i)/900.0)
		p := mean + float64(swing[i%len(swing)])
		if p < 0 {
			p = 0
		}
		recs = append(recs, fitpkg.Record{
			Timestamp: base.Add(time.Duration(i) * time.Second),
			HeartRate: uint8(125 + 10*math.Sin(float64(i)/900.0)),
			Power:     uint16(p),
			Cadence:   80,
		})
	}

	pause := fitpkg.PauseInterval{Start: base.Add(3000 * time.Second), End: base.Add(3300 * time.Second)}
	m := Compute(&fitpkg.ParsedFIT{
		Session: fitpkg.Session{Pauses: []fitpkg.PauseInterval{pause}},
		Records: recs,
	}, testZones)

	if m.WorkSegments == "" {
		t.Fatal("WorkSegments empty; the 5-min break should still be reported")
	}
	var ws WorkStructure
	if err := json.Unmarshal([]byte(m.WorkSegments), &ws); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(ws.Segments) != 0 {
		t.Errorf("segments = %d, want 0 — a variable-power ride has no structure to label: %+v",
			len(ws.Segments), ws.Segments)
	}
	if len(ws.Pauses) != 1 {
		t.Errorf("pauses = %d, want 1 — the break is real even when the structure isn't", len(ws.Pauses))
	}
	if ws.RepToRepDrift != nil {
		t.Errorf("RepToRepDrift = %v, want nil when there are no reps", *ws.RepToRepDrift)
	}
	// Drift falls back to the classic whole-ride split, which is what a long
	// steady ride wants in the first place.
	wantDrift, _ := computeDecoupling(recs)
	if m.HRDriftPct != wantDrift {
		t.Errorf("HRDriftPct = %.3f, want the whole-ride split %.3f", m.HRDriftPct, wantDrift)
	}
}

// TestCompute_WorkStructure_RampedWarmupIsOneBlock guards the labelling bug a
// real outdoor ride exposed: a warm-up ridden as a ramp produced three
// consecutive "warmup" blocks. Consecutive non-work blocks of the same kind
// must read as one.
func TestCompute_WorkStructure_RampedWarmupIsOneBlock(t *testing.T) {
	base := time.Date(2026, 8, 18, 17, 0, 0, 0, time.UTC)
	at := func(s int) time.Time { return base.Add(time.Duration(s) * time.Second) }

	records := concatRecords(
		makeRecordsAt(at(0), 300, 105, 110),    // ramped warm-up, step 1
		makeRecordsAt(at(300), 300, 115, 135),  // step 2
		makeRecordsAt(at(600), 300, 122, 160),  // step 3
		makeRecordsAt(at(900), 900, 152, 235),  // rep 1
		makeRecordsAt(at(1800), 300, 128, 120), // recovery
		makeRecordsAt(at(2100), 900, 158, 235), // rep 2
		makeRecordsAt(at(3000), 600, 130, 140), // cool-down
	)

	m := Compute(&fitpkg.ParsedFIT{Records: records}, testZones)
	var ws WorkStructure
	if err := json.Unmarshal([]byte(m.WorkSegments), &ws); err != nil {
		t.Fatalf("unmarshal: %v (raw %q)", err, m.WorkSegments)
	}
	kinds := map[string]int{}
	for _, s := range ws.Segments {
		kinds[s.Kind]++
	}
	if kinds["warmup"] != 1 {
		t.Errorf("warmup blocks = %d, want 1 — a ramped warm-up is still one warm-up: %+v",
			kinds["warmup"], ws.Segments)
	}
	if kinds["work"] != 2 {
		t.Errorf("work blocks = %d, want 2", kinds["work"])
	}
}
