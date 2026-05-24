package fit

import (
	"fmt"
	"io"
	"math"
	"os"
	"time"

	"github.com/muktihari/fit/decoder"
	"github.com/muktihari/fit/profile/basetype"
	"github.com/muktihari/fit/profile/filedef"
	"github.com/muktihari/fit/profile/mesgdef"
	"github.com/muktihari/fit/profile/typedef"
)

// Record represents one data point from the FIT file (typically 1 Hz).
type Record struct {
	Timestamp time.Time
	HeartRate uint8   // bpm; 0 means not recorded
	Power     uint16  // watts; 0 means not recorded
	Cadence   uint8   // rpm; 0 means not recorded
	DistanceM float64 // cumulative meters
	SpeedMS   float64 // m/s
}

// PauseInterval is one [Start, End) window during which the timer was stopped
// (e.g. autopause at a traffic light, or manual pause for lunch). The interval
// is half-open: a record whose timestamp is in [Start, End) is inside the pause.
type PauseInterval struct {
	Start time.Time
	End   time.Time
}

// Duration returns the length of the pause in seconds.
func (p PauseInterval) Duration() time.Duration { return p.End.Sub(p.Start) }

// Session holds the FIT session-level summary.
type Session struct {
	StartTime       time.Time
	DurationSec     float64 // total elapsed time (includes pauses)
	TimerSec        float64 // active timer time (excludes pauses)
	ActiveSec       float64 // active time used for load calculations (TSS); derived from Pauses, or falls back to TimerSec / DurationSec
	Pauses          []PauseInterval
	DistanceM       float64
	Calories        uint16
	AvgHR           uint8
	MaxHR           uint8
	AvgPower        uint16
	MaxPower        uint16
	NormalizedPower uint16
	AvgCadence      uint8
	AvgSpeedMS      float64
}

// ParsedFIT is the result of parsing a FIT activity file.
type ParsedFIT struct {
	Session Session
	Records []Record
}

// ParseFile opens the file at path and parses it as a FIT activity.
func ParseFile(path string) (*ParsedFIT, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("fit.ParseFile: open %q: %w", path, err)
	}
	defer f.Close()
	return Parse(f)
}

// Parse reads a FIT activity from r.
func Parse(r io.Reader) (*ParsedFIT, error) {
	lis := filedef.NewListener()
	defer lis.Close()

	dec := decoder.New(r, decoder.WithMesgListener(lis))
	if _, err := dec.Decode(); err != nil {
		return nil, fmt.Errorf("fit.Parse: decode: %w", err)
	}

	act, ok := lis.File().(*filedef.Activity)
	if !ok {
		return nil, fmt.Errorf("fit.Parse: not an activity FIT file")
	}

	return buildParsedFIT(act), nil
}

func buildParsedFIT(act *filedef.Activity) *ParsedFIT {
	out := &ParsedFIT{}

	if len(act.Sessions) > 0 {
		out.Session = convertSession(act.Sessions[0])
	}

	// Extract pause windows from FIT timer events. When the device emitted
	// explicit Stop/Start pairs we get exact pause boundaries; when it didn't,
	// Pauses stays nil and downstream code falls back to TimerSec.
	out.Session.Pauses = extractPauses(act.Events)
	out.Session.ActiveSec = resolveActiveSec(out.Session)

	// Drop any record whose timestamp lands inside a pause window — a safety
	// net for devices that keep streaming records during pause (zero / sensor
	// noise). Devices that stop emitting during pause leave a timestamp gap,
	// which this filter is a no-op against.
	out.Records = make([]Record, 0, len(act.Records))
	for _, r := range act.Records {
		if insidePause(r.Timestamp, out.Session.Pauses) {
			continue
		}
		out.Records = append(out.Records, convertRecord(r))
	}

	return out
}

// extractPauses turns the FIT event log into ordered [Stop, NextStart) windows.
// Only Event=Timer messages count; non-timer events (lap, calibration, …) are
// ignored. A trailing Stop with no matching resume — the natural session end —
// is dropped because it isn't a pause.
func extractPauses(events []*mesgdef.Event) []PauseInterval {
	if len(events) == 0 {
		return nil
	}
	var pauses []PauseInterval
	var pendingStop time.Time
	havePendingStop := false
	for _, ev := range events {
		if ev == nil || ev.Event != typedef.EventTimer {
			continue
		}
		switch ev.EventType {
		case typedef.EventTypeStop, typedef.EventTypeStopAll,
			typedef.EventTypeStopDisable, typedef.EventTypeStopDisableAll:
			// Take the first stop until we see the matching start; collapsing
			// adjacent stops (Wahoo sometimes emits both Stop and StopAll at
			// session end) avoids zero-length pauses.
			if !havePendingStop {
				pendingStop = ev.Timestamp
				havePendingStop = true
			}
		case typedef.EventTypeStart:
			if havePendingStop && ev.Timestamp.After(pendingStop) {
				pauses = append(pauses, PauseInterval{Start: pendingStop, End: ev.Timestamp})
			}
			havePendingStop = false
		}
	}
	return pauses
}

// resolveActiveSec picks the most trustworthy active-time figure for load math.
// Order of preference: (1) elapsed − sum(pauseDurations) when we extracted
// pauses, since that matches the records that survive insidePause filtering;
// (2) the device's own TotalTimerTime; (3) elapsed as a last resort.
func resolveActiveSec(s Session) float64 {
	if len(s.Pauses) > 0 && s.DurationSec > 0 {
		var paused float64
		for _, p := range s.Pauses {
			paused += p.Duration().Seconds()
		}
		active := s.DurationSec - paused
		if active > 0 {
			return active
		}
	}
	if s.TimerSec > 0 {
		return s.TimerSec
	}
	return s.DurationSec
}

// insidePause reports whether ts falls inside any pause window. The window is
// half-open [Start, End), so a record at the resume instant counts as active.
func insidePause(ts time.Time, pauses []PauseInterval) bool {
	for _, p := range pauses {
		if !ts.Before(p.Start) && ts.Before(p.End) {
			return true
		}
	}
	return false
}

func convertSession(s *mesgdef.Session) Session {
	sess := Session{
		StartTime: s.StartTime,
	}

	if s.TotalElapsedTime != basetype.Uint32Invalid {
		sess.DurationSec = float64(s.TotalElapsedTime) / 1000.0
	}
	if s.TotalTimerTime != basetype.Uint32Invalid {
		sess.TimerSec = float64(s.TotalTimerTime) / 1000.0
	}
	if s.TotalDistance != basetype.Uint32Invalid {
		sess.DistanceM = float64(s.TotalDistance) / 100.0
	}
	if s.TotalCalories != basetype.Uint16Invalid {
		sess.Calories = s.TotalCalories
	}
	if s.AvgHeartRate != basetype.Uint8Invalid {
		sess.AvgHR = s.AvgHeartRate
	}
	if s.MaxHeartRate != basetype.Uint8Invalid {
		sess.MaxHR = s.MaxHeartRate
	}
	if s.AvgPower != basetype.Uint16Invalid {
		sess.AvgPower = s.AvgPower
	}
	if s.MaxPower != basetype.Uint16Invalid {
		sess.MaxPower = s.MaxPower
	}
	if s.NormalizedPower != basetype.Uint16Invalid {
		sess.NormalizedPower = s.NormalizedPower
	}
	if s.AvgCadence != basetype.Uint8Invalid {
		sess.AvgCadence = s.AvgCadence
	}
	// Prefer EnhancedAvgSpeed (higher precision) over AvgSpeed.
	if s.EnhancedAvgSpeed != basetype.Uint32Invalid && s.EnhancedAvgSpeed != 0 {
		sess.AvgSpeedMS = float64(s.EnhancedAvgSpeed) / 1000.0
	} else if s.AvgSpeed != basetype.Uint16Invalid {
		sess.AvgSpeedMS = float64(s.AvgSpeed) / 1000.0
	}

	return sess
}

func convertRecord(r *mesgdef.Record) Record {
	rec := Record{Timestamp: r.Timestamp}

	if r.HeartRate != basetype.Uint8Invalid {
		rec.HeartRate = r.HeartRate
	}
	if r.Power != basetype.Uint16Invalid {
		rec.Power = r.Power
	}
	if r.Cadence != basetype.Uint8Invalid {
		rec.Cadence = r.Cadence
	}
	if r.Distance != basetype.Uint32Invalid {
		rec.DistanceM = float64(r.Distance) / 100.0
	}
	// Prefer EnhancedSpeed over Speed.
	if r.EnhancedSpeed != basetype.Uint32Invalid && r.EnhancedSpeed != 0 {
		rec.SpeedMS = float64(r.EnhancedSpeed) / 1000.0
	} else if r.Speed != basetype.Uint16Invalid {
		rec.SpeedMS = float64(r.Speed) / 1000.0
	}

	return rec
}

// ValidPower returns true if the record has a meaningful power reading.
func (r Record) ValidPower() bool {
	return r.Power != 0 && r.Power != basetype.Uint16Invalid
}

// ValidHR returns true if the record has a meaningful HR reading.
func (r Record) ValidHR() bool {
	return r.HeartRate != 0 && r.HeartRate != basetype.Uint8Invalid
}

// ValidCadence returns true if the record has a meaningful cadence reading.
func (r Record) ValidCadence() bool {
	return r.Cadence != 0 && r.Cadence != basetype.Uint8Invalid
}

// FilterRecords returns only records for which keep returns true.
func FilterRecords(records []Record, keep func(Record) bool) []Record {
	out := make([]Record, 0, len(records))
	for _, r := range records {
		if keep(r) {
			out = append(out, r)
		}
	}
	return out
}

// MeanPower computes the mean of non-zero power values across records.
// Returns 0 if no valid power records exist.
func MeanPower(records []Record) float64 {
	var sum float64
	var n int
	for _, r := range records {
		if r.ValidPower() {
			sum += float64(r.Power)
			n++
		}
	}
	if n == 0 {
		return 0
	}
	return sum / float64(n)
}

// NormalizedPower computes the 30-second rolling average NP from records.
// Uses the standard algorithm: 30s rolling avg → raise to 4th power → mean → 4th root.
// Returns 0 if fewer than 30 valid power records exist.
func NormalizedPower(records []Record) float64 {
	powers := make([]float64, 0, len(records))
	for _, r := range records {
		if r.ValidPower() {
			powers = append(powers, float64(r.Power))
		}
	}
	if len(powers) < 30 {
		return 0
	}

	// 30-second rolling averages.
	rollAvgs := make([]float64, len(powers)-29)
	for i := range rollAvgs {
		var sum float64
		for j := i; j < i+30; j++ {
			sum += powers[j]
		}
		rollAvgs[i] = sum / 30.0
	}

	// Mean of fourth powers.
	var sumPow4 float64
	for _, v := range rollAvgs {
		sumPow4 += v * v * v * v
	}
	mean4 := sumPow4 / float64(len(rollAvgs))
	return math.Pow(mean4, 0.25)
}
