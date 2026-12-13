package manifest

import (
	"errors"
	"path/filepath"
	"testing"
	"time"
)

var t0 = time.Date(2026, 12, 13, 18, 0, 0, 0, time.UTC)

func TestRecord(t *testing.T) {
	w := Workspace{Strategy: StrategyMove, Status: Status{Phase: PhaseRewritten}}
	if err := w.Record(PhaseVerified, "", t0); err != nil {
		t.Fatal(err)
	}
	if w.Status.Phase != PhaseVerified || w.Status.UpdatedAt != "2026-12-13T18:00:00Z" {
		t.Fatalf("status = %+v", w.Status)
	}

	if err := w.Record(PhaseFailed, "drift", t0); err != nil {
		t.Fatal(err)
	}
	if w.Status.LastGoodPhase != PhaseVerified || w.Status.Reason != "drift" {
		t.Fatalf("status = %+v", w.Status)
	}
	// Failing again keeps the original last good phase.
	if err := w.Record(PhaseFailed, "still drift", t0); err != nil {
		t.Fatal(err)
	}
	if w.Status.LastGoodPhase != PhaseVerified {
		t.Fatalf("lastGoodPhase overwritten: %+v", w.Status)
	}
	// A successful retry clears failure fields.
	if err := w.Record(PhaseVerified, "", t0); err != nil {
		t.Fatal(err)
	}
	if w.Status.Reason != "" || w.Status.LastGoodPhase != "" {
		t.Fatalf("failure fields not cleared: %+v", w.Status)
	}
}

func TestRecordRefusesIllegalTransitionWithoutChanging(t *testing.T) {
	w := Workspace{Strategy: StrategyMove, Status: Status{Phase: PhaseMoved}}
	before := w.Status
	if err := w.Record(PhaseVerified, "", t0); err == nil {
		t.Fatal("moved -> verified skipped rewritten")
	}
	if w.Status != before {
		t.Fatalf("status changed on refusal: %+v", w.Status)
	}
	if err := w.Record(PhaseFailed, "", t0); err == nil {
		t.Fatal("failed without a reason")
	}
}

func TestLockIsExclusive(t *testing.T) {
	p := filepath.Join(t.TempDir(), "groundstate.yaml")
	unlock, err := Lock(p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Lock(p); !errors.Is(err, ErrLocked) {
		t.Fatalf("second lock: err = %v, want ErrLocked", err)
	}
	if err := unlock(); err != nil {
		t.Fatal(err)
	}
	unlock2, err := Lock(p)
	if err != nil {
		t.Fatalf("relock after unlock: %v", err)
	}
	_ = unlock2()
}
