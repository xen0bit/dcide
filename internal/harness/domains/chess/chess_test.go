package chess

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/xen0bit/dcide/internal/harness"
	"github.com/xen0bit/dcide/internal/harness/deciders"
)

func TestRandomGame(t *testing.T) {
	d := Domain(DefaultTexts, nil)
	d.Shared.Limits.Steps = 12
	f := &deciders.Fake{Policy: deciders.Random(7)}
	r, err := harness.RunnerOf(d).Run(context.Background(), filepath.Join("examples", "cases", "white-seed-1"), f, harness.CaseOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var o Outcome
	if err := json.Unmarshal(r.Outcome, &o); err != nil {
		t.Fatal(err)
	}
	if o.Moves == 0 || o.FEN == "" {
		t.Fatalf("outcome %s", r.Outcome)
	}
	if r.Result.Steps > 12 {
		t.Fatalf("steps %d", r.Result.Steps)
	}
}

func TestReplayIsStable(t *testing.T) {
	d := Domain(DefaultTexts, nil)
	d.Shared.Limits.Steps = 6
	f := &deciders.Fake{Policy: deciders.Random(3)}
	tr := harness.NewTrace()
	folder := filepath.Join("examples", "cases", "self-play")
	first, err := harness.RunnerOf(d).Run(context.Background(), folder, f, harness.CaseOptions{Trace: tr})
	if err != nil {
		t.Fatal(err)
	}
	rp, err := harness.ReplayOf(tr.Entries(), 0, false)
	if err != nil {
		t.Fatal(err)
	}
	again, err := harness.RunnerOf(d).Run(context.Background(), folder, &deciders.Fake{Policy: func(harness.Request, int) harness.Result { return deciders.Failing("no model in a replay", false) }}, harness.CaseOptions{Replay: rp})
	if err != nil {
		t.Fatal(err)
	}
	if string(again.Outcome) != string(first.Outcome) {
		t.Fatalf("replay %s, run %s", again.Outcome, first.Outcome)
	}
}

func TestUnitOf(t *testing.T) {
	a, b := UnitOf("x"), UnitOf("x")
	if a != b || a < 0 || a >= 1 {
		t.Fatalf("unit %v %v", a, b)
	}
}
