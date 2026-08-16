package analysis

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"time"

	fitpkg "cycling-coach/internal/fit"
	"cycling-coach/internal/storage"
)

// ZoneConfig holds training zone boundaries loaded from athlete_config.
type ZoneConfig struct {
	FTPWatts int
	HRMax    int
	// HR zone upper bounds: Z1 ≤ Z1Max, Z2: Z1Max < HR ≤ Z2Max, ..., Z5: HR > Z4Max
	HRZ1Max, HRZ2Max, HRZ3Max, HRZ4Max int
	// Power zone upper bounds (same logic)
	PwrZ1Max, PwrZ2Max, PwrZ3Max, PwrZ4Max int
}

// DefaultZoneConfig returns the developer-time defaults for local testing.
// In production these are always overridden by values in athlete_config.
var DefaultZoneConfig = ZoneConfig{
	FTPWatts: 251,
	HRMax:    184,
	HRZ1Max:  109, HRZ2Max: 127, HRZ3Max: 145, HRZ4Max: 164,
	PwrZ1Max: 138, PwrZ2Max: 188, PwrZ3Max: 226, PwrZ4Max: 263,
}

// LoadZoneConfig reads zone boundaries from athlete_config in the DB.
// If a key is missing it falls back to DefaultZoneConfig for that field.
func LoadZoneConfig(db *sql.DB) (ZoneConfig, error) {
	cfg, err := storage.GetAllConfig(db)
	if err != nil {
		return ZoneConfig{}, fmt.Errorf("analysis.LoadZoneConfig: %w", err)
	}
	z := DefaultZoneConfig
	readInt := func(key string, dst *int) {
		if v, ok := cfg[key]; ok {
			if n, err := strconv.Atoi(v); err == nil {
				*dst = n
			}
		}
	}
	readInt("ftp_watts", &z.FTPWatts)
	readInt("hr_max", &z.HRMax)
	readInt("hr_z1_max", &z.HRZ1Max)
	readInt("hr_z2_max", &z.HRZ2Max)
	readInt("hr_z3_max", &z.HRZ3Max)
	readInt("hr_z4_max", &z.HRZ4Max)
	readInt("pwr_z1_max", &z.PwrZ1Max)
	readInt("pwr_z2_max", &z.PwrZ2Max)
	readInt("pwr_z3_max", &z.PwrZ3Max)
	readInt("pwr_z4_max", &z.PwrZ4Max)
	return z, nil
}

// ZoneSegment represents a contiguous block of time spent in a single power zone.
type ZoneSegment struct {
	Zone        int     `json:"zone"`      // 1–5
	StartMin    float64 `json:"start_min"` // minutes from ride start
	DurationMin float64 `json:"duration_min"`
	AvgPower    float64 `json:"avg_power"` // average power in this segment
}

// HRZoneSegment represents a contiguous block of time spent in a single HR zone.
type HRZoneSegment struct {
	Zone        int     `json:"zone"`      // 1–5
	StartMin    float64 `json:"start_min"` // minutes from ride start
	DurationMin float64 `json:"duration_min"`
	AvgHR       float64 `json:"avg_hr"` // average HR in this segment
}

// ComputeZoneTimeline derives contiguous power zone segments from per-second records.
// smoothingWindowSec, if > 0, applies a centred rolling average over that many seconds
// before zone classification, eliminating 1–2 second power spikes from real power meters.
// Segments shorter than minSegmentSec are merged into the surrounding segment.
// Elapsed time is derived from actual record timestamps, so coasting gaps are preserved.
func ComputeZoneTimeline(records []fitpkg.Record, z ZoneConfig, minSegmentSec int, smoothingWindowSec int) []ZoneSegment {
	if len(records) == 0 {
		return nil
	}

	// Extract valid power records, keeping the original timestamp for each.
	type validRec struct {
		ts  time.Time
		pwr float64
	}
	valid := make([]validRec, 0, len(records))
	for _, r := range records {
		if !r.ValidPower() {
			continue
		}
		valid = append(valid, validRec{r.Timestamp, float64(r.Power)})
	}
	if len(valid) < minSegmentSec {
		return nil
	}

	// Determine the zone for each record, optionally via a centred rolling average.
	zoneFor := make([]int, len(valid))
	if smoothingWindowSec > 0 {
		powers := make([]float64, len(valid))
		for i, v := range valid {
			powers[i] = v.pwr
		}
		for i, p := range smoothSeries(powers, smoothingWindowSec) {
			zoneFor[i] = pwrZoneIndex(int(p), z) + 1
		}
	} else {
		for i, r := range valid {
			zoneFor[i] = pwrZoneIndex(int(r.pwr), z) + 1
		}
	}

	// Build initial segments from consecutive same-zone records.
	type rawSeg struct {
		zone     int
		startIdx int
		endIdx   int // exclusive
		pwrSum   float64
	}
	segs := []rawSeg{{zone: zoneFor[0], startIdx: 0, endIdx: 1, pwrSum: valid[0].pwr}}
	for i := 1; i < len(valid); i++ {
		cur := &segs[len(segs)-1]
		if zoneFor[i] == cur.zone {
			cur.endIdx = i + 1
			cur.pwrSum += valid[i].pwr
		} else {
			segs = append(segs, rawSeg{zone: zoneFor[i], startIdx: i, endIdx: i + 1, pwrSum: valid[i].pwr})
		}
	}

	// Merge short segments into neighbours. Repeat until stable.
	for changed := true; changed; {
		changed = false
		merged := make([]rawSeg, 0, len(segs))
		for _, s := range segs {
			dur := s.endIdx - s.startIdx
			if dur < minSegmentSec && len(merged) > 0 {
				merged[len(merged)-1].endIdx = s.endIdx
				merged[len(merged)-1].pwrSum += s.pwrSum
				changed = true
			} else {
				if len(merged) > 0 && merged[len(merged)-1].zone == s.zone {
					merged[len(merged)-1].endIdx = s.endIdx
					merged[len(merged)-1].pwrSum += s.pwrSum
					changed = true
				} else {
					merged = append(merged, s)
				}
			}
		}
		segs = merged
	}

	// Convert to output format using actual timestamps for elapsed time.
	startRef := valid[0].ts
	out := make([]ZoneSegment, 0, len(segs))
	for _, s := range segs {
		n := float64(s.endIdx - s.startIdx)
		startMin := valid[s.startIdx].ts.Sub(startRef).Minutes()
		// Add 1 second for the last record so the segment covers its full second.
		endMin := valid[s.endIdx-1].ts.Sub(startRef).Minutes() + 1.0/60.0
		out = append(out, ZoneSegment{
			Zone:        s.zone,
			StartMin:    startMin,
			DurationMin: endMin - startMin,
			AvgPower:    s.pwrSum / n,
		})
	}
	return out
}

// ComputeHRZoneTimeline derives contiguous HR zone segments from per-second records.
// Segments shorter than minSegmentSec are merged into the surrounding segment.
// Elapsed time is derived from actual record timestamps.
func ComputeHRZoneTimeline(records []fitpkg.Record, z ZoneConfig, minSegmentSec int) []HRZoneSegment {
	if len(records) == 0 {
		return nil
	}

	type validRec struct {
		ts time.Time
		hr float64
	}
	valid := make([]validRec, 0, len(records))
	for _, r := range records {
		if !r.ValidHR() {
			continue
		}
		valid = append(valid, validRec{r.Timestamp, float64(r.HeartRate)})
	}
	if len(valid) < minSegmentSec {
		return nil
	}

	type rawSeg struct {
		zone     int
		startIdx int
		endIdx   int // exclusive
		hrSum    float64
	}
	firstZone := hrZoneIndex(int(valid[0].hr), z) + 1
	segs := []rawSeg{{zone: firstZone, startIdx: 0, endIdx: 1, hrSum: valid[0].hr}}
	for i := 1; i < len(valid); i++ {
		zi := hrZoneIndex(int(valid[i].hr), z) + 1
		cur := &segs[len(segs)-1]
		if zi == cur.zone {
			cur.endIdx = i + 1
			cur.hrSum += valid[i].hr
		} else {
			segs = append(segs, rawSeg{zone: zi, startIdx: i, endIdx: i + 1, hrSum: valid[i].hr})
		}
	}

	for changed := true; changed; {
		changed = false
		merged := make([]rawSeg, 0, len(segs))
		for _, s := range segs {
			dur := s.endIdx - s.startIdx
			if dur < minSegmentSec && len(merged) > 0 {
				merged[len(merged)-1].endIdx = s.endIdx
				merged[len(merged)-1].hrSum += s.hrSum
				changed = true
			} else {
				if len(merged) > 0 && merged[len(merged)-1].zone == s.zone {
					merged[len(merged)-1].endIdx = s.endIdx
					merged[len(merged)-1].hrSum += s.hrSum
					changed = true
				} else {
					merged = append(merged, s)
				}
			}
		}
		segs = merged
	}

	startRef := valid[0].ts
	out := make([]HRZoneSegment, 0, len(segs))
	for _, s := range segs {
		n := float64(s.endIdx - s.startIdx)
		startMin := valid[s.startIdx].ts.Sub(startRef).Minutes()
		endMin := valid[s.endIdx-1].ts.Sub(startRef).Minutes() + 1.0/60.0
		out = append(out, HRZoneSegment{
			Zone:        s.zone,
			StartMin:    startMin,
			DurationMin: endMin - startMin,
			AvgHR:       s.hrSum / n,
		})
	}
	return out
}

// ZoneTimelineJSON computes the zone timeline and returns it as a JSON string.
// A 30-second centred rolling average is applied before zone classification to
// eliminate per-pedal-stroke noise from real power meters.
// Returns empty string if no timeline could be computed.
func ZoneTimelineJSON(records []fitpkg.Record, z ZoneConfig) string {
	segs := ComputeZoneTimeline(records, z, 60, 30)
	if len(segs) == 0 {
		return ""
	}
	b, err := json.Marshal(segs)
	if err != nil {
		return ""
	}
	return string(b)
}

// HRZoneTimelineJSON computes the HR zone timeline and returns it as a JSON string.
// Returns empty string if no timeline could be computed.
func HRZoneTimelineJSON(records []fitpkg.Record, z ZoneConfig) string {
	segs := ComputeHRZoneTimeline(records, z, 60)
	if len(segs) == 0 {
		return ""
	}
	b, err := json.Marshal(segs)
	if err != nil {
		return ""
	}
	return string(b)
}

// ComputedMetrics holds per-ride derived metrics.
type ComputedMetrics struct {
	DurationMin                                          float64
	AvgHR                                                float64
	MaxHR                                                float64
	AvgPower                                             float64
	MaxPower                                             float64
	AvgCadence                                           float64
	NormalizedPower                                      float64
	IntensityFactor                                      float64
	TSS                                                  float64
	TRIMP                                                float64
	EfficiencyFactor                                     float64
	HRDriftPct                                           float64
	DecouplingPct                                        float64
	HRZ1Pct, HRZ2Pct, HRZ3Pct, HRZ4Pct, HRZ5Pct          float64
	PwrZ1Pct, PwrZ2Pct, PwrZ3Pct, PwrZ4Pct, PwrZ5Pct     float64
	CadLT70Pct, Cad70To85Pct, Cad85To100Pct, CadGE100Pct float64
	VariabilityIndex                                     float64 // NP / AvgPower; 0 when not computable
	ZoneTimeline                                         string  // JSON array of ZoneSegment
	HRZoneTimeline                                       string  // JSON array of HRZoneSegment
	WorkSegments                                         string  // JSON WorkStructure; "" when the ride has no interval/rest structure
}

// WorkSegment is one labelled block of a ride — warm-up, a work effort, a
// recovery ridden between efforts, or cool-down. Timer stops are carried
// separately in WorkStructure.Pauses; a "recovery" is pedalled, not stopped.
type WorkSegment struct {
	Kind       string  `json:"kind"`      // "warmup" | "work" | "recovery" | "cooldown"
	StartMin   float64 `json:"start_min"` // minutes from ride start
	DurMin     float64 `json:"dur_min"`   // wall-clock duration (spans any pause inside it)
	AvgPower   float64 `json:"avg_power,omitempty"`
	AvgHR      float64 `json:"avg_hr,omitempty"`
	AvgCadence float64 `json:"avg_cadence,omitempty"` // per-block cadence; a whole-ride mean hides rep-to-rep fade
	DriftPct   float64 `json:"drift_pct,omitempty"`   // within-block Pa:HR decoupling (work blocks only)
}

// PauseWindow is a timer-stop break expressed in minutes from ride start, so the
// renderer can splice a labelled gap into the zone timelines.
type PauseWindow struct {
	StartMin float64 `json:"start_min"`
	DurMin   float64 `json:"dur_min"`
}

// WorkStructure is the JSON persisted to ride_metrics.work_segments. It is only
// emitted when a ride actually has structure — a timer pause or more than one
// work block. Plain steady rides leave it empty.
type WorkStructure struct {
	Segments      []WorkSegment `json:"segments"`
	Pauses        []PauseWindow `json:"pauses,omitempty"`
	RepToRepDrift *float64      `json:"rep_to_rep_drift,omitempty"` // avg-HR drift, first work block → last, at equal effort
}

const hrRest = 50 // assumed resting HR for TRIMP; no config key yet

// Compute derives all ride metrics from parsed FIT data and zone configuration.
// session is used for overall duration and session-level summaries;
// records provide the per-second stream used for zone distributions, NP, TRIMP, and HR drift.
func Compute(p *fitpkg.ParsedFIT, z ZoneConfig) ComputedMetrics {
	m := ComputedMetrics{}

	durationSec := p.Session.DurationSec
	if durationSec > 0 {
		m.DurationMin = durationSec / 60.0
	}

	// Per-record aggregates.
	var (
		hrSum, hrN      float64
		pwrSum, pwrN    float64
		cadSum, cadN    float64
		maxHR, maxPower float64
		hrZone          [5]int
		pwrZone         [5]int
		cadBands        [4]int
		totalHRRecs     int
		totalPwrRecs    int
		totalCadRecs    int
		trimp           float64
	)

	for _, r := range p.Records {
		if r.ValidHR() {
			hr := float64(r.HeartRate)
			hrSum += hr
			hrN++
			if hr > maxHR {
				maxHR = hr
			}
			hrZone[hrZoneIndex(int(r.HeartRate), z)]++
			totalHRRecs++

			// Banister TRIMP: dt=1s=1/60min, HRr clamped [0,1].
			if z.HRMax > hrRest {
				hrr := (hr - hrRest) / float64(z.HRMax-hrRest)
				if hrr < 0 {
					hrr = 0
				}
				if hrr > 1 {
					hrr = 1
				}
				trimp += (1.0 / 60.0) * hrr * math.Exp(1.92*hrr)
			}
		}
		if r.ValidPower() {
			pwr := float64(r.Power)
			pwrSum += pwr
			pwrN++
			if pwr > maxPower {
				maxPower = pwr
			}
			pwrZone[pwrZoneIndex(int(r.Power), z)]++
			totalPwrRecs++
		}
		if r.ValidCadence() {
			cad := float64(r.Cadence)
			cadSum += cad
			cadN++
			cadBands[cadenceBandIndex(int(r.Cadence))]++
			totalCadRecs++
		}
	}

	if hrN > 0 {
		m.AvgHR = hrSum / hrN
		m.MaxHR = maxHR
	}
	if pwrN > 0 {
		m.AvgPower = pwrSum / pwrN
		m.MaxPower = maxPower
	}
	if cadN > 0 {
		m.AvgCadence = cadSum / cadN
	}

	// Zone distribution as percentages.
	if totalHRRecs > 0 {
		n := float64(totalHRRecs)
		m.HRZ1Pct = float64(hrZone[0]) / n * 100
		m.HRZ2Pct = float64(hrZone[1]) / n * 100
		m.HRZ3Pct = float64(hrZone[2]) / n * 100
		m.HRZ4Pct = float64(hrZone[3]) / n * 100
		m.HRZ5Pct = float64(hrZone[4]) / n * 100
	}
	if totalPwrRecs > 0 {
		n := float64(totalPwrRecs)
		m.PwrZ1Pct = float64(pwrZone[0]) / n * 100
		m.PwrZ2Pct = float64(pwrZone[1]) / n * 100
		m.PwrZ3Pct = float64(pwrZone[2]) / n * 100
		m.PwrZ4Pct = float64(pwrZone[3]) / n * 100
		m.PwrZ5Pct = float64(pwrZone[4]) / n * 100
	}
	if totalCadRecs > 0 {
		n := float64(totalCadRecs)
		m.CadLT70Pct = float64(cadBands[0]) / n * 100
		m.Cad70To85Pct = float64(cadBands[1]) / n * 100
		m.Cad85To100Pct = float64(cadBands[2]) / n * 100
		m.CadGE100Pct = float64(cadBands[3]) / n * 100
	}

	m.TRIMP = trimp

	// Normalized Power (30-second rolling average algorithm).
	m.NormalizedPower = fitpkg.NormalizedPower(p.Records)

	// Intensity Factor and TSS.
	// TSS is a *training-load* measure, so it must use the active (timer) time —
	// the elapsed total includes pauses (lunch breaks, autopause at lights) and
	// would otherwise inflate TSS dramatically. activeSec comes from the FIT
	// pause events when available, falls back to the device's TotalTimerTime,
	// and finally to elapsed if neither is present (see fit.resolveActiveSec).
	if z.FTPWatts > 0 && m.NormalizedPower > 0 {
		m.IntensityFactor = m.NormalizedPower / float64(z.FTPWatts)
		activeSec := p.Session.ActiveSec
		if activeSec <= 0 {
			activeSec = durationSec
		}
		if activeSec > 0 {
			m.TSS = (activeSec * m.NormalizedPower * m.IntensityFactor) / (float64(z.FTPWatts) * 3600) * 100
		}
	}

	// Variability Index = NP / AvgPower (measures ride intermittency; >1.15 signals stop-go/technical terrain).
	if m.NormalizedPower > 0 && m.AvgPower > 0 {
		m.VariabilityIndex = m.NormalizedPower / m.AvgPower
	}

	// Efficiency Factor = AvgPower / AvgHR.
	if m.AvgHR > 0 && m.AvgPower > 0 {
		m.EfficiencyFactor = m.AvgPower / m.AvgHR
	}

	// HR Drift / Pa:HR Decoupling — computed over the working effort only
	// (warm-up/cool-down trimmed, split at timer pauses) rather than the raw
	// whole-file half-split, and accompanied by the per-block structure.
	m.HRDriftPct, m.DecouplingPct, m.WorkSegments = buildWorkStructure(p.Records, p.Session.Pauses)

	// Power/HR zone timelines.
	m.ZoneTimeline = ZoneTimelineJSON(p.Records, z)
	m.HRZoneTimeline = HRZoneTimelineJSON(p.Records, z)

	return m
}

// ToStorageMetrics converts ComputedMetrics to *storage.RideMetrics for persistence.
func (m ComputedMetrics) ToStorageMetrics(workoutID int64) *storage.RideMetrics {
	p := func(v float64) *float64 {
		if v == 0 {
			return nil
		}
		return &v
	}
	pStr := func(s string) *string {
		if s == "" {
			return nil
		}
		return &s
	}
	return &storage.RideMetrics{
		WorkoutID:        workoutID,
		DurationMin:      p(m.DurationMin),
		AvgHR:            p(m.AvgHR),
		MaxHR:            p(m.MaxHR),
		AvgPower:         p(m.AvgPower),
		MaxPower:         p(m.MaxPower),
		AvgCadence:       p(m.AvgCadence),
		NormalizedPower:  p(m.NormalizedPower),
		IntensityFactor:  p(m.IntensityFactor),
		TSS:              p(m.TSS),
		TRIMP:            p(m.TRIMP),
		EfficiencyFactor: p(m.EfficiencyFactor),
		HRDriftPct:       p(m.HRDriftPct),
		DecouplingPct:    p(m.DecouplingPct),
		HRZ1Pct:          p(m.HRZ1Pct),
		HRZ2Pct:          p(m.HRZ2Pct),
		HRZ3Pct:          p(m.HRZ3Pct),
		HRZ4Pct:          p(m.HRZ4Pct),
		HRZ5Pct:          p(m.HRZ5Pct),
		PwrZ1Pct:         p(m.PwrZ1Pct),
		PwrZ2Pct:         p(m.PwrZ2Pct),
		PwrZ3Pct:         p(m.PwrZ3Pct),
		PwrZ4Pct:         p(m.PwrZ4Pct),
		PwrZ5Pct:         p(m.PwrZ5Pct),
		CadLT70Pct:       p(m.CadLT70Pct),
		Cad70To85Pct:     p(m.Cad70To85Pct),
		Cad85To100Pct:    p(m.Cad85To100Pct),
		CadGE100Pct:      p(m.CadGE100Pct),
		VariabilityIndex: p(m.VariabilityIndex),
		ZoneTimeline:     pStr(m.ZoneTimeline),
		HRZoneTimeline:   pStr(m.HRZoneTimeline),
		WorkSegments:     pStr(m.WorkSegments),
	}
}

// hrZoneIndex returns [0,4] for Z1–Z5 based on HR and zone config.
func hrZoneIndex(hr int, z ZoneConfig) int {
	switch {
	case hr <= z.HRZ1Max:
		return 0
	case hr <= z.HRZ2Max:
		return 1
	case hr <= z.HRZ3Max:
		return 2
	case hr <= z.HRZ4Max:
		return 3
	default:
		return 4
	}
}

// pwrZoneIndex returns [0,4] for Z1–Z5 based on power and zone config.
func pwrZoneIndex(pwr int, z ZoneConfig) int {
	switch {
	case pwr <= z.PwrZ1Max:
		return 0
	case pwr <= z.PwrZ2Max:
		return 1
	case pwr <= z.PwrZ3Max:
		return 2
	case pwr <= z.PwrZ4Max:
		return 3
	default:
		return 4
	}
}

func cadenceBandIndex(cad int) int {
	switch {
	case cad < 70:
		return 0
	case cad < 85:
		return 1
	case cad < 100:
		return 2
	default:
		return 3
	}
}

// computeDecoupling computes the Pa:HR decoupling (aerobic efficiency drift).
// Splits records into two halves; returns (hrDriftPct, decouplingPct).
// decouplingPct = (EF_first - EF_second) / EF_first * 100
// where EF = avgPower / avgHR.
// Returns (0, 0) if there is insufficient data.
func computeDecoupling(records []fitpkg.Record) (hrDriftPct, decouplingPct float64) {
	if len(records) < 60 { // need at least 60 data points for a meaningful split
		return 0, 0
	}
	mid := len(records) / 2
	first := records[:mid]
	second := records[mid:]

	ef1, ef2 := halfEF(first), halfEF(second)
	hr1, hr2 := halfAvgHR(first), halfAvgHR(second)

	// Both halves need power *and* HR for these to mean anything. A strap that
	// drops out part-way through otherwise reads as a spectacular -100% drift
	// (and +100% decoupling) rather than "not measurable".
	if ef1 == 0 || ef2 == 0 || hr1 == 0 || hr2 == 0 {
		return 0, 0
	}

	// Pa:HR decoupling: how much EF changed across the ride.
	dec := (ef1 - ef2) / ef1 * 100
	// HR drift: change in avg HR between halves relative to the first half.
	hrDriftPct = (hr2 - hr1) / hr1 * 100

	return hrDriftPct, dec
}

func halfEF(records []fitpkg.Record) float64 {
	var pwrSum, hrSum float64
	var n float64
	for _, r := range records {
		if r.ValidPower() && r.ValidHR() {
			pwrSum += float64(r.Power)
			hrSum += float64(r.HeartRate)
			n++
		}
	}
	if n == 0 || hrSum == 0 {
		return 0
	}
	return (pwrSum / n) / (hrSum / n)
}

func halfAvgHR(records []fitpkg.Record) float64 {
	var sum float64
	var n float64
	for _, r := range records {
		if r.ValidHR() {
			sum += float64(r.HeartRate)
			n++
		}
	}
	if n == 0 {
		return 0
	}
	return sum / n
}

const (
	// driftSmoothingSec is the centred window used to smooth power before
	// structural segmentation; matches the zone-timeline smoothing so the
	// two renderings of a ride agree on where the steps are.
	driftSmoothingSec = 30
	// structureMinSegSec is the shortest run of steady power that can stand as
	// its own structural segment. Shorter excursions merge into a neighbour, so
	// a few seconds of soft-pedalling mid-rep does not split the rep.
	structureMinSegSec = 60
	// structureMinPauseSec is the shortest timer stop treated as a real break.
	// Sub-minute stops (a dropped connection, a moment freewheeling) must not
	// cut a rep in two, nor fragment the zone timeline around them.
	structureMinPauseSec = 60
	// workFloorFrac is the fraction of a ride's peak sustained power at or above
	// which a segment counts as work rather than warm-up/recovery/cool-down.
	// Deliberately relative, not zone-based: ERG targets frequently sit within a
	// few watts of a zone edge, so absolute zones would split identical reps and
	// misread a lead-in as work whenever it lands just over a boundary.
	workFloorFrac = 0.85
	// effortTolFrac / effortTolMinW bound how far power may wander from a
	// segment's running mean before it counts as a new step.
	effortTolFrac = 0.08
	effortTolMinW = 15.0
	// structureMaxCV is the ceiling on within-segment power variation (the
	// duration-weighted coefficient of variation of raw power inside each
	// segment) for a ride to count as deliberately structured.
	//
	// A held target — ERG, or disciplined steady-state — sits almost still
	// inside a block; terrain-driven riding never does, even where its rolling
	// mean happens to plateau. Measured across the ride archive the two
	// populations do not overlap: indoor sessions span CV 0.004–0.073, outdoor
	// rides 0.307–0.651. 0.15 sits in the empty gap with ~2x headroom either
	// side. (Variability Index cannot do this job — indoor reaches 1.161 while
	// outdoor drops to 1.051, so the populations overlap.)
	structureMaxCV = 0.15
)

// labelledBlock is one stretch of a ride resolved to real records, tagged with
// the role it played in the session.
type labelledBlock struct {
	kind string
	recs []fitpkg.Record
}

// effortSeg is one contiguous run of roughly constant power, expressed as a
// half-open index range into a smoothed power series.
type effortSeg struct {
	startIdx, endIdx int
	mean             float64
	work             bool
}

func (s effortSeg) len() int { return s.endIdx - s.startIdx }

// effortTol returns the half-width of the band around mean within which power
// is still considered the same effort level.
func effortTol(mean float64) float64 {
	if t := mean * effortTolFrac; t > effortTolMinW {
		return t
	}
	return effortTolMinW
}

// segmentByEffort splits a smoothed power series into contiguous runs of
// roughly constant power, then merges away runs too short to be structural.
// It is deliberately zone-agnostic — boundaries come from the ride's own power
// steps, so a rep that straddles a zone edge stays one block.
func segmentByEffort(pwr []float64, minSegLen int) []effortSeg {
	if len(pwr) == 0 {
		return nil
	}

	// Grow runs greedily: a sample joins the current run while it stays within
	// tolerance of that run's mean so far.
	var segs []effortSeg
	cur := effortSeg{startIdx: 0, endIdx: 1, mean: pwr[0]}
	sum := pwr[0]
	for i := 1; i < len(pwr); i++ {
		if math.Abs(pwr[i]-cur.mean) <= effortTol(cur.mean) {
			sum += pwr[i]
			cur.endIdx = i + 1
			cur.mean = sum / float64(cur.len())
			continue
		}
		segs = append(segs, cur)
		cur = effortSeg{startIdx: i, endIdx: i + 1, mean: pwr[i]}
		sum = pwr[i]
	}
	segs = append(segs, cur)

	// Collapse sub-minimum runs and neighbours that ended up at the same level.
	// Each pass strictly shortens the slice, so this terminates.
	for changed := true; changed; {
		changed = false
		merged := make([]effortSeg, 0, len(segs))
		for _, s := range segs {
			if len(merged) > 0 {
				prev := &merged[len(merged)-1]
				sameLevel := math.Abs(prev.mean-s.mean) <= effortTol(math.Max(prev.mean, s.mean))
				if s.len() < minSegLen || prev.len() < minSegLen || sameLevel {
					n1, n2 := float64(prev.len()), float64(s.len())
					prev.mean = (prev.mean*n1 + s.mean*n2) / (n1 + n2)
					prev.endIdx = s.endIdx
					changed = true
					continue
				}
			}
			merged = append(merged, s)
		}
		segs = merged
	}

	// Mark the work segments: those at or above workFloorFrac of the ride's
	// peak sustained level.
	var peak float64
	for _, s := range segs {
		if s.mean > peak {
			peak = s.mean
		}
	}
	floor := peak * workFloorFrac
	for i := range segs {
		segs[i].work = segs[i].mean >= floor
	}
	return segs
}

// buildWorkStructure labels a ride's structure — warm-up, each work effort, the
// recoveries between them, and cool-down — from the ride's own power steps
// rather than from timer pauses, so a session ridden without ever stopping
// (any indoor ERG workout) still resolves into its reps. It returns the
// headline Pa:HR drift/decoupling computed over the work efforts only, plus a
// JSON WorkStructure string for persistence. The JSON is empty for rides with
// no real structure (a single work block, no significant break), in which case
// the headline matches the plain whole-effort split.
func buildWorkStructure(records []fitpkg.Record, pauses []fitpkg.PauseInterval) (hrDriftPct, decouplingPct float64, structJSON string) {
	startRef, ok := firstValidPowerTime(records)
	if !ok {
		// No power data — can't segment; fall back to the whole-stream split.
		h, d := computeDecoupling(records)
		return h, d, ""
	}

	valid := make([]fitpkg.Record, 0, len(records))
	powers := make([]float64, 0, len(records))
	for _, r := range records {
		if r.ValidPower() {
			valid = append(valid, r)
			powers = append(powers, float64(r.Power))
		}
	}
	segs := segmentByEffort(smoothSeries(powers, driftSmoothingSec), structureMinSegSec)
	if len(segs) == 0 {
		h, d := computeDecoupling(records)
		return h, d, ""
	}

	sigPauses := significantPauses(pauses)

	var pw []PauseWindow
	for _, p := range sigPauses {
		if p.Start.Before(startRef) {
			continue
		}
		pw = append(pw, PauseWindow{
			StartMin: round1(p.Start.Sub(startRef).Minutes()),
			DurMin:   round1(p.Duration().Minutes()),
		})
	}

	// A ride only has *structure* if its power actually sits still between
	// steps. When power wanders continuously — terrain, wind, traffic — the
	// segmenter is slicing a continuum, so both the boundaries and any
	// warm-up/work/recovery labels would be inventions. Report the breaks (they
	// are real) and nothing else, and measure drift the classic whole-ride way,
	// which is exactly what a long steady ride wants.
	if segmentFlatness(valid, segs) > structureMaxCV {
		hrDriftPct, decouplingPct = computeDecoupling(records)
		if len(pw) == 0 {
			return hrDriftPct, decouplingPct, ""
		}
		b, err := json.Marshal(WorkStructure{Pauses: pw})
		if err != nil {
			return hrDriftPct, decouplingPct, ""
		}
		return hrDriftPct, decouplingPct, string(b)
	}

	firstWork, lastWork := -1, -1
	for i, s := range segs {
		if s.work {
			if firstWork == -1 {
				firstWork = i
			}
			lastWork = i
		}
	}

	// Resolve each index range back to real records, splitting work efforts at
	// any significant break that falls inside one.
	var blocks []labelledBlock
	for i, s := range segs {
		from := valid[s.startIdx].Timestamp
		to := valid[s.endIdx-1].Timestamp.Add(time.Second)
		recs := recordsInRange(records, from, to, false)
		if len(recs) == 0 {
			continue
		}
		if !s.work {
			switch {
			case firstWork == -1 || i < firstWork:
				blocks = append(blocks, labelledBlock{"warmup", recs})
			case i > lastWork:
				blocks = append(blocks, labelledBlock{"cooldown", recs})
			default:
				blocks = append(blocks, labelledBlock{"recovery", recs})
			}
			continue
		}
		for _, part := range splitByPauses(recs, sigPauses) {
			if len(part) > 0 {
				blocks = append(blocks, labelledBlock{"work", part})
			}
		}
	}

	blocks = mergeAdjacentSameKind(blocks)

	// Headline drift covers the work efforts only. Including the warm-up,
	// recoveries or cool-down would register their intensity steps as "drift".
	var workRecs []fitpkg.Record
	for _, b := range blocks {
		if b.kind == "work" {
			workRecs = append(workRecs, b.recs...)
		}
	}
	if len(workRecs) == 0 {
		workRecs = records
	}
	hrDriftPct, decouplingPct = computeDecoupling(workRecs)

	var allSegs []WorkSegment
	var workRaw [][]fitpkg.Record
	for _, b := range blocks {
		seg := makeWorkSegment(b.kind, b.recs, startRef)
		if b.kind == "work" {
			if h, _ := computeDecoupling(b.recs); h != 0 {
				seg.DriftPct = round1(h)
			}
			workRaw = append(workRaw, b.recs)
		}
		allSegs = append(allSegs, seg)
	}

	// Only persist structure when there is something a steady ride wouldn't have.
	if len(workRaw) <= 1 && len(pw) == 0 {
		return hrDriftPct, decouplingPct, ""
	}

	ws := WorkStructure{Segments: allSegs, Pauses: pw}
	// Rep-to-rep drift is only meaningful when the reps were ridden at
	// comparable power; across different intensities the HR difference is an
	// intensity step, not drift, so leave it out rather than mislabel it.
	// Computed from the raw records, not the rounded segment values, so a
	// sub-bpm rounding step can't show up as half a percent of "drift".
	if len(workRaw) >= 2 {
		firstRecs, lastRecs := workRaw[0], workRaw[len(workRaw)-1]
		hr0, hrN := halfAvgHR(firstRecs), halfAvgHR(lastRecs)
		p0, pN := fitpkg.MeanPower(firstRecs), fitpkg.MeanPower(lastRecs)
		matched := math.Abs(p0-pN) <= effortTol(math.Max(p0, pN))
		if hr0 > 0 && p0 > 0 && matched {
			rr := round1((hrN - hr0) / hr0 * 100)
			ws.RepToRepDrift = &rr
		}
	}

	b, err := json.Marshal(ws)
	if err != nil {
		return hrDriftPct, decouplingPct, ""
	}
	return hrDriftPct, decouplingPct, string(b)
}

// smoothSeries returns a centred rolling mean of v over a window of the given
// width in samples (1 Hz records, so seconds). A window of 0 or 1 is a no-op.
func smoothSeries(v []float64, window int) []float64 {
	if window <= 1 || len(v) == 0 {
		return v
	}
	half := window / 2
	out := make([]float64, len(v))
	for i := range v {
		lo, hi := i-half, i+half+1
		if lo < 0 {
			lo = 0
		}
		if hi > len(v) {
			hi = len(v)
		}
		var sum float64
		for j := lo; j < hi; j++ {
			sum += v[j]
		}
		out[i] = sum / float64(hi-lo)
	}
	return out
}

// segmentFlatness measures how still power sits *inside* the segments the
// effort segmenter produced: the duration-weighted mean coefficient of
// variation (SD/mean) of raw — not smoothed — power within each segment.
// Near zero means the rider was holding targets; a large value means the
// segmenter cut a continuously varying stream at arbitrary points.
func segmentFlatness(valid []fitpkg.Record, segs []effortSeg) float64 {
	var weighted, total float64
	for _, s := range segs {
		seg := valid[s.startIdx:s.endIdx]
		var sum, n float64
		for _, r := range seg {
			sum += float64(r.Power)
			n++
		}
		if n < 30 || sum == 0 {
			continue
		}
		mean := sum / n
		var ss float64
		for _, r := range seg {
			d := float64(r.Power) - mean
			ss += d * d
		}
		weighted += (math.Sqrt(ss/n) / mean) * n
		total += n
	}
	if total == 0 {
		return 0
	}
	return weighted / total
}

// mergeAdjacentSameKind collapses consecutive non-work blocks sharing a label,
// so a warm-up ridden as a ramp reads as one warm-up rather than three. Work
// blocks are never merged — consecutive ones are distinct reps, whether they
// were separated by a break or by a change of target.
func mergeAdjacentSameKind(blocks []labelledBlock) []labelledBlock {
	out := make([]labelledBlock, 0, len(blocks))
	for _, b := range blocks {
		if n := len(out); n > 0 && b.kind != "work" && out[n-1].kind == b.kind {
			out[n-1].recs = append(out[n-1].recs, b.recs...)
			continue
		}
		out = append(out, b)
	}
	return out
}

// significantPauses drops timer stops too short to be a real break, so a
// momentary dropout cannot cut a rep in two or fragment the zone timeline.
func significantPauses(pauses []fitpkg.PauseInterval) []fitpkg.PauseInterval {
	var out []fitpkg.PauseInterval
	for _, p := range pauses {
		if p.Duration().Seconds() >= structureMinPauseSec {
			out = append(out, p)
		}
	}
	return out
}

// splitByPauses groups time-ordered records into runs separated by timer pauses.
// Records inside a pause window are already removed upstream, so each surviving
// record falls cleanly into one inter-pause segment.
func splitByPauses(records []fitpkg.Record, pauses []fitpkg.PauseInterval) [][]fitpkg.Record {
	if len(records) == 0 {
		return nil
	}
	idx := func(ts time.Time) int {
		n := 0
		for _, p := range pauses {
			if !ts.Before(p.End) {
				n++
			}
		}
		return n
	}
	var groups [][]fitpkg.Record
	cur := []fitpkg.Record{records[0]}
	curIdx := idx(records[0].Timestamp)
	for _, r := range records[1:] {
		if i := idx(r.Timestamp); i != curIdx {
			groups = append(groups, cur)
			cur = nil
			curIdx = i
		}
		cur = append(cur, r)
	}
	return append(groups, cur)
}

// recordsInRange returns records with timestamp in [from, to) when inclusiveFrom
// is false treats the lower bound as exclusive: (from, to). Used to carve the
// warm-up (start..effortStart) and cool-down (effortEnd..end) slices.
func recordsInRange(records []fitpkg.Record, from, to time.Time, exclusiveFrom bool) []fitpkg.Record {
	out := make([]fitpkg.Record, 0)
	for _, r := range records {
		if exclusiveFrom {
			if !r.Timestamp.After(from) || !r.Timestamp.Before(to) {
				continue
			}
		} else {
			if r.Timestamp.Before(from) || !r.Timestamp.Before(to) {
				continue
			}
		}
		out = append(out, r)
	}
	return out
}

func makeWorkSegment(kind string, recs []fitpkg.Record, startRef time.Time) WorkSegment {
	s := WorkSegment{Kind: kind}
	if len(recs) == 0 {
		return s
	}
	s.StartMin = round1(recs[0].Timestamp.Sub(startRef).Minutes())
	endMin := recs[len(recs)-1].Timestamp.Sub(startRef).Minutes() + 1.0/60.0
	s.DurMin = round1(endMin - s.StartMin)
	s.AvgPower = round0(fitpkg.MeanPower(recs))
	s.AvgHR = round0(halfAvgHR(recs))
	s.AvgCadence = round0(meanCadence(recs))
	return s
}

// meanCadence averages the valid cadence readings in recs; 0 when none.
func meanCadence(records []fitpkg.Record) float64 {
	var sum, n float64
	for _, r := range records {
		if r.ValidCadence() {
			sum += float64(r.Cadence)
			n++
		}
	}
	if n == 0 {
		return 0
	}
	return sum / n
}

func firstValidPowerTime(records []fitpkg.Record) (time.Time, bool) {
	for _, r := range records {
		if r.ValidPower() {
			return r.Timestamp, true
		}
	}
	return time.Time{}, false
}

func round0(v float64) float64 { return math.Round(v) }
func round1(v float64) float64 { return math.Round(v*10) / 10 }
