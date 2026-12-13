package state

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/mbeacom/groundstate/internal/engine"
)

var want = engine.Backend{Type: "azurerm", StorageAccount: "sa", Container: "c", Key: "k"}

// fakeBackend is an in-memory target that behaves like the local backend:
// it accepts any push (the engine's own checks are not relied on).
type fakeBackend struct {
	bound    engine.Backend
	stored   []byte
	pushes   int
	failAt   engine.Stage
	mangle   func([]byte) []byte // simulates a backend that alters state on push
	pushedOK bool
}

func (f *fakeBackend) fail(s engine.Stage) error {
	if f.failAt == s {
		return &engine.Error{Stage: s, Detail: errors.New("stderr: " + leakMarker)}
	}
	return nil
}

const leakMarker = "hunter2-SUPER-SECRET"

func (f *fakeBackend) Init(context.Context) error       { return f.fail(engine.StageInit) }
func (f *fakeBackend) Backend() (engine.Backend, error) { return f.bound, nil }
func (f *fakeBackend) StatePull(context.Context) ([]byte, error) {
	if err := f.fail(engine.StagePull); err != nil {
		return nil, err
	}
	return f.stored, nil
}
func (f *fakeBackend) StatePush(_ context.Context, path string) error {
	f.pushes++
	if err := f.fail(engine.StagePush); err != nil {
		return err
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if fi, _ := os.Stat(path); fi.Mode().Perm() != 0o600 {
		return errors.New("source temp file is not 0600")
	}
	if f.mangle != nil {
		b = f.mangle(b)
	}
	f.stored = b
	return nil
}

func move(t *testing.T, f *fakeBackend, src []byte) MoveResult {
	t.Helper()
	if f.bound == (engine.Backend{}) {
		f.bound = want
	}
	r, err := Move(context.Background(), f, MoveInput{Source: src, Want: want, EngineVersion: "1.13.3"})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// bumpSerial mimics azurerm incrementing the serial on first push.
func bumpSerial(b []byte) []byte {
	var m map[string]any
	_ = json.Unmarshal(b, &m)
	m["serial"] = m["serial"].(float64) + 1
	out, _ := json.Marshal(m)
	return out
}

func TestMoveEmptyTargetThenIdempotentRerun(t *testing.T) {
	src := stateJSON(t, "L", 1, "1.13.3", "a", "b")
	f := &fakeBackend{mangle: bumpSerial}
	r := move(t, f, src)
	if r.Outcome != OutcomeMoved || !r.Pushed || f.pushes != 1 || r.TargetAfter.Serial != 2 {
		t.Fatalf("first run: %+v pushes=%d", r, f.pushes)
	}
	// Re-run: the backend bumped the serial, payload is identical → no-op.
	r = move(t, f, src)
	if r.Outcome != OutcomeMoved || r.Pushed || f.pushes != 1 {
		t.Fatalf("re-run: %+v pushes=%d", r, f.pushes)
	}
}

// ADR-0004 invariant 5: when Decide refuses, Move never calls state push,
// even though this backend (like Terraform's local backend) would accept it.
func TestInvariant5_MoveNeverPushesWhenRefused(t *testing.T) {
	src := stateJSON(t, "L", 5, "1.13.3", "a")
	targets := map[string][]byte{
		"higher serial":                stateJSON(t, "L", 9, "1.13.3", "a", "b"),
		"equal serial, different data": stateJSON(t, "L", 5, "1.13.3", "z"),
		"other lineage":                stateJSON(t, "OTHER", 1, "1.13.3", "a"),
		"not state":                    []byte(`{"hello":"world"}`),
	}
	for name, tgt := range targets {
		t.Run(name, func(t *testing.T) {
			f := &fakeBackend{stored: tgt}
			r := move(t, f, src)
			if r.Outcome != OutcomeBlocked || f.pushes != 0 || r.Pushed {
				t.Fatalf("%+v pushes=%d", r, f.pushes)
			}
			if string(f.stored) != string(tgt) {
				t.Fatal("target changed")
			}
		})
	}
}

func TestInvariant5_MoveNeverPushesUnusableSourceOrWrongBackend(t *testing.T) {
	f := &fakeBackend{}
	if r := move(t, f, []byte("garbage")); r.Outcome != OutcomeBlocked || f.pushes != 0 {
		t.Fatalf("garbage source: %+v", r)
	}
	newer := stateJSON(t, "L", 1, "1.99.0", "a")
	if r := move(t, f, newer); r.Outcome != OutcomeBlocked || f.pushes != 0 {
		t.Fatalf("state from newer engine: %+v", r)
	}
	for _, b := range []engine.Backend{{Type: "local"}, {Type: "cloud"}, {Type: "azurerm", StorageAccount: "sa", Container: "c", Key: "other"}} {
		f := &fakeBackend{bound: b}
		if r := move(t, f, stateJSON(t, "L", 1, "1.13.3", "a")); r.Outcome != OutcomeFailed || f.pushes != 0 {
			t.Fatalf("backend %s: %+v", b, r)
		}
	}
}

func TestMovePostPushCheck(t *testing.T) {
	src := stateJSON(t, "L", 3, "1.13.3", "a")
	cases := map[string]func([]byte) []byte{
		"content changed": func([]byte) []byte { return stateJSON(t, "L", 3, "1.13.3", "evil") },
		"lineage changed": func([]byte) []byte { return stateJSON(t, "X", 3, "1.13.3", "a") },
		"serial lowered":  func([]byte) []byte { return stateJSON(t, "L", 2, "1.13.3", "a") },
		"empty":           func([]byte) []byte { return nil },
	}
	for name, m := range cases {
		t.Run(name, func(t *testing.T) {
			r := move(t, &fakeBackend{mangle: m}, src)
			if r.Outcome != OutcomeFailed || !r.Pushed {
				t.Fatalf("%+v", r)
			}
		})
	}
}

// ADR-0004 invariant 4: no state content and no engine output in the result.
func TestInvariant4_MoveResultIsValueFree(t *testing.T) {
	src := stateJSON(t, "L", 1, "1.13.3", leakMarker)
	for _, stage := range []engine.Stage{"", engine.StageInit, engine.StagePull, engine.StagePush} {
		r := move(t, &fakeBackend{failAt: stage}, src)
		b, _ := json.Marshal(r)
		if strings.Contains(string(b), leakMarker) || strings.Contains(r.Reason, leakMarker) {
			t.Fatalf("stage %q leaks: %s", stage, b)
		}
		if stage != "" && (r.Outcome != OutcomeFailed || r.EngineErr == nil) {
			t.Fatalf("stage %q: %+v", stage, r)
		}
	}
}
