package telegram

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"cycling-coach/internal/analysis"
	fitpkg "cycling-coach/internal/fit"
	"cycling-coach/internal/storage"
)

const sampleFIT = "../../testdata/sample.fit"

type fitEnv struct {
	db    *sql.DB
	dir   string
	att   *FITAttacher
	data  []byte
	start time.Time
}

func newFITEnv(t *testing.T) *fitEnv {
	t.Helper()
	store, err := storage.Open(":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { store.Close() })
	data, err := os.ReadFile(sampleFIT)
	if err != nil {
		t.Fatalf("read sample: %v", err)
	}
	parsed, err := fitpkg.ParseFile(sampleFIT)
	if err != nil {
		t.Fatalf("parse sample: %v", err)
	}
	dir := t.TempDir()
	proc := analysis.NewProcessor(store.DB(), dir)
	return &fitEnv{
		db: store.DB(), dir: dir, data: data, start: parsed.Session.StartTime.UTC(),
		att: NewFITAttacher(store.DB(), dir, proc, time.UTC),
	}
}

func (e *fitEnv) insert(t *testing.T, wahooID string, startedAt time.Time, fitPath *string) {
	t.Helper()
	if _, _, err := storage.UpsertWorkout(e.db, &storage.Workout{
		WahooID: wahooID, StartedAt: startedAt, Source: "api", FITFilePath: fitPath,
	}); err != nil {
		t.Fatalf("insert %s: %v", wahooID, err)
	}
}

func (e *fitEnv) strayFiles(t *testing.T) []string {
	t.Helper()
	ents, _ := os.ReadDir(e.dir)
	var out []string
	for _, en := range ents {
		out = append(out, en.Name())
	}
	return out
}

func TestAttach_AutoMatchSingle(t *testing.T) {
	e := newFITEnv(t)
	e.insert(t, "524053201", e.start.Add(5*time.Minute), nil)
	e.insert(t, "far-away", e.start.Add(3*time.Hour), nil)

	res, err := e.att.Attach(context.Background(), e.data, FITRequest{})
	if err != nil {
		t.Fatalf("Attach: %v", err)
	}
	if res.WahooID != "524053201" || res.Created {
		t.Fatalf("unexpected result: %+v", res)
	}
	if _, err := os.Stat(filepath.Join(e.dir, "524053201.fit")); err != nil {
		t.Errorf("fit not saved: %v", err)
	}
	w, _ := storage.GetWorkoutByWahooID(e.db, "524053201")
	if w.FITFilePath == nil || !w.Processed || w.DurationSec == nil {
		t.Errorf("workout not updated: %+v", w)
	}
	if res.Metrics == nil || res.Metrics.TSS == nil {
		t.Errorf("metrics missing: %+v", res.Metrics)
	}
	if len(e.strayFiles(t)) != 1 {
		t.Errorf("stray files: %v", e.strayFiles(t))
	}
	if formatFITResult(res) == "" {
		t.Error("empty confirmation")
	}
}

func TestAttach_AutoMatchPrefersRowsWithoutFIT(t *testing.T) {
	e := newFITEnv(t)
	p := "/x/has.fit"
	e.insert(t, "has-fit", e.start, &p)
	e.insert(t, "no-fit", e.start.Add(time.Minute), nil)
	res, err := e.att.Attach(context.Background(), e.data, FITRequest{})
	if err != nil || res.WahooID != "no-fit" {
		t.Fatalf("res=%+v err=%v", res, err)
	}
}

func TestAttach_MultipleCandidates(t *testing.T) {
	e := newFITEnv(t)
	e.insert(t, "a", e.start, nil)
	e.insert(t, "b", e.start.Add(10*time.Minute), nil)
	_, err := e.att.Attach(context.Background(), e.data, FITRequest{})
	var amb *AmbiguousMatchError
	if !errors.As(err, &amb) || len(amb.Candidates) != 2 {
		t.Fatalf("want ambiguous with 2, got %v", err)
	}
	if len(e.strayFiles(t)) != 0 {
		t.Errorf("stray files: %v", e.strayFiles(t))
	}
}

func TestAttach_NoMatchCreatesRowAndReconcilesPlaceholder(t *testing.T) {
	e := newFITEnv(t)
	phID, inserted, err := storage.UpsertDailyPlaceholderWorkout(e.db, e.start, time.UTC)
	if err != nil || !inserted {
		t.Fatalf("placeholder: %v %v", inserted, err)
	}
	note := "travel day"
	if _, err := storage.InsertNote(e.db, &storage.AthleteNote{Timestamp: e.start, Type: storage.NoteTypeNote, Note: &note}); err != nil {
		t.Fatal(err)
	}
	_ = phID

	res, err := e.att.Attach(context.Background(), e.data, FITRequest{})
	if err != nil {
		t.Fatalf("Attach: %v", err)
	}
	if !res.Created {
		t.Fatal("expected Created")
	}
	want := "fit-upload-" + e.start.Format("20060102T150405Z")
	if res.WahooID != want {
		t.Errorf("wahoo_id = %s, want %s", res.WahooID, want)
	}
	w, err := storage.GetWorkoutByWahooID(e.db, want)
	if err != nil || w.Source != "manual" || !w.Processed {
		t.Fatalf("row: %+v err=%v", w, err)
	}
	if _, err := storage.GetWorkoutByWahooID(e.db, storage.PlaceholderWorkoutWahooID(e.start, time.UTC)); err == nil {
		t.Error("placeholder should be reconciled away")
	}
}

func TestAttach_ExplicitWahooID(t *testing.T) {
	e := newFITEnv(t)
	// Far from FIT start: explicit id must still be honoured.
	e.insert(t, "524053201", e.start.Add(-48*time.Hour), nil)
	res, err := e.att.Attach(context.Background(), e.data, FITRequest{WahooID: "524053201"})
	if err != nil || res.WahooID != "524053201" || res.Created {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	_, err = e.att.Attach(context.Background(), e.data, FITRequest{WahooID: "nope"})
	if !errors.Is(err, ErrWorkoutGone) {
		t.Fatalf("want ErrWorkoutGone, got %v", err)
	}
}

func TestAttach_ExistingFITRefusedUnlessForce(t *testing.T) {
	e := newFITEnv(t)
	e.insert(t, "w1", e.start, nil)
	if _, err := e.att.Attach(context.Background(), e.data, FITRequest{WahooID: "w1"}); err != nil {
		t.Fatal(err)
	}
	_, err := e.att.Attach(context.Background(), e.data, FITRequest{WahooID: "w1"})
	var ex *FITExistsError
	if !errors.As(err, &ex) {
		t.Fatalf("want FITExistsError, got %v", err)
	}
	res, err := e.att.Attach(context.Background(), e.data, FITRequest{WahooID: "w1", Force: true})
	if err != nil || !res.Replaced {
		t.Fatalf("force: res=%+v err=%v", res, err)
	}
	if len(e.strayFiles(t)) != 1 {
		t.Errorf("stray files: %v", e.strayFiles(t))
	}
}

func TestAttach_InvalidFITLeavesNoFile(t *testing.T) {
	e := newFITEnv(t)
	e.insert(t, "w1", e.start, nil)
	junk := make([]byte, 4096)
	for i := range junk {
		junk[i] = byte(i)
	}
	if _, err := e.att.Attach(context.Background(), junk, FITRequest{WahooID: "w1"}); !errors.Is(err, ErrFITInvalid) {
		t.Fatalf("want ErrFITInvalid, got %v", err)
	}
	if _, err := e.att.Attach(context.Background(), []byte("tiny"), FITRequest{}); !errors.Is(err, ErrFITTooSmall) {
		t.Fatalf("want ErrFITTooSmall, got %v", err)
	}
	if got := e.strayFiles(t); len(got) != 0 {
		t.Errorf("files left behind: %v", got)
	}
	w, _ := storage.GetWorkoutByWahooID(e.db, "w1")
	if w.FITFilePath != nil {
		t.Error("fit_file_path should stay NULL")
	}
}

func TestAttach_FillsOnlyNullColumns(t *testing.T) {
	e := newFITEnv(t)
	apiDur := int64(12345)
	apiPower := 111.0
	if _, _, err := storage.UpsertWorkout(e.db, &storage.Workout{
		WahooID: "w1", StartedAt: e.start, Source: "api", DurationSec: &apiDur, AvgPower: &apiPower,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.att.Attach(context.Background(), e.data, FITRequest{WahooID: "w1"}); err != nil {
		t.Fatal(err)
	}
	w, _ := storage.GetWorkoutByWahooID(e.db, "w1")
	if *w.DurationSec != 12345 || *w.AvgPower != 111 {
		t.Errorf("API values overwritten: dur=%d pwr=%v", *w.DurationSec, *w.AvgPower)
	}
	if w.MaxPower == nil && w.AvgHR == nil && w.DistanceM == nil {
		t.Error("expected at least one NULL column to be filled from FIT")
	}
}

func TestParseFITCaption(t *testing.T) {
	cases := map[string]FITRequest{
		"":                     {},
		"my ride":              {},
		"/fit":                 {},
		"/fit 524053201":       {WahooID: "524053201"},
		"/fit 524053201 force": {WahooID: "524053201", Force: true},
		"/fit@bot 5 FORCE":     {WahooID: "5", Force: true},
		"/fit force":           {Force: true},
	}
	for in, want := range cases {
		if got := parseFITCaption(in); got != want {
			t.Errorf("parseFITCaption(%q) = %+v, want %+v", in, got, want)
		}
	}
}
