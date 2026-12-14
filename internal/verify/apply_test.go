package verify

import (
	"context"
	"errors"
	"strings"
	"testing"

	tfjson "github.com/hashicorp/terraform-json"

	"github.com/mbeacom/groundstate/internal/engine"
)

// fakeApplier serves one plan per Plan call, in order, and records every
// Apply. It proves which plan file was applied.
type fakeApplier struct {
	fakeRunner
	plans    []*tfjson.Plan
	shown    []string // plan files ShowPlan was called with
	applied  []string // plan files Apply was called with
	applyErr error
}

func (f *fakeApplier) Plan(ctx context.Context, p string) error {
	if err := f.fakeRunner.Plan(ctx, p); err != nil {
		return err
	}
	if len(f.plans) > 0 {
		f.plan, f.plans = f.plans[0], f.plans[1:]
	}
	return nil
}
func (f *fakeApplier) ShowPlan(ctx context.Context, p string) (*tfjson.Plan, error) {
	f.shown = append(f.shown, p)
	return f.fakeRunner.ShowPlan(ctx, p)
}
func (f *fakeApplier) StatePull(context.Context) ([]byte, error) { return nil, nil }
func (f *fakeApplier) Apply(_ context.Context, p string) error {
	f.applied = append(f.applied, p)
	return f.applyErr
}

// ADR-0004 invariant 2: apply runs exactly once, only for an import-only
// plan, and only on the very file that was classified.
func TestApplyImportsGate(t *testing.T) {
	clean, imp, dirty := "clean.json", "import_only.json", "dirty.json"
	cases := []struct {
		name      string
		plans     []string
		failAt    engine.Stage
		applyErr  error
		wantApply bool
		wantDone  bool
		reason    string
	}{
		{name: "import-only then clean", plans: []string{imp, clean}, wantApply: true, wantDone: true, reason: "re-plan is clean"},
		{name: "already clean: nothing applied", plans: []string{clean}, wantDone: true, reason: "no imports pending"},
		{name: "dirty: never applied", plans: []string{dirty}, reason: "nothing was applied"},
		{name: "plan fails: never applied", plans: []string{imp}, failAt: engine.StagePlan, reason: "engine plan failed"},
		{name: "show fails: never applied", plans: []string{imp}, failAt: engine.StageShow, reason: "engine show failed"},
		{name: "re-plan still has imports: not done", plans: []string{imp, imp}, wantApply: true, reason: "re-plan is import-only"},
		{name: "re-plan dirty: not done", plans: []string{imp, dirty}, wantApply: true, reason: "re-plan is dirty"},
		{name: "apply fails", plans: []string{imp}, applyErr: &engine.Error{Stage: engine.StageApply, Detail: errors.New(secret)}, wantApply: true, reason: "engine apply failed"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := &fakeApplier{fakeRunner: fakeRunner{failAt: c.failAt}, applyErr: c.applyErr}
			for _, p := range c.plans {
				f.plans = append(f.plans, fixturePlan(t, p))
			}
			res, err := ApplyImports(context.Background(), f)
			if err != nil {
				t.Fatal(err)
			}
			if c.wantApply {
				if len(f.applied) != 1 || len(f.shown) == 0 || f.applied[0] != f.shown[0] {
					t.Fatalf("applied %v, classified %v: must apply exactly the classified file once", f.applied, f.shown)
				}
			} else if len(f.applied) != 0 {
				t.Fatalf("applied %v for a plan that is not import-only", f.applied)
			}
			if res.Done != c.wantDone || res.Applied != (c.wantApply && c.applyErr == nil) || !strings.Contains(res.Reason, c.reason) {
				t.Fatalf("%+v", res)
			}
			if strings.Contains(res.Reason, secret) {
				t.Fatal("engine output leaked into the reason")
			}
		})
	}
}

// A plan that cannot be classified never applies. (tfjson rejects unknown
// format versions when decoding, so only nil reaches Classify here.)
func TestApplyImportsUnclassifiable(t *testing.T) {
	f := &fakeApplier{plans: []*tfjson.Plan{nil}}
	res, err := ApplyImports(context.Background(), f)
	if err != nil {
		t.Fatal(err)
	}
	if len(f.applied) != 0 || res.Done || !strings.Contains(res.Reason, "could not be classified") {
		t.Fatalf("%+v applied=%v", res, f.applied)
	}
}

// Bind fails closed on any backend but the target, so nothing after it runs.
func TestBindWrongBackend(t *testing.T) {
	local := engine.Backend{Type: "local"}
	f := &fakeRunner{backend: &local}
	_, fail, err := Bind(context.Background(), f, target)
	if err != nil || fail == nil || fail.Outcome != OutcomeFailed || !strings.Contains(fail.Reason, "bound to backend local") {
		t.Fatalf("fail=%+v err=%v", fail, err)
	}
	if _, fail, _ := Bind(context.Background(), &fakeRunner{}, target); fail != nil {
		t.Fatalf("right backend failed: %+v", fail)
	}
	if _, fail, _ := Bind(context.Background(), &fakeRunner{failAt: engine.StageInit}, target); fail == nil || strings.Contains(fail.Reason, secret) {
		t.Fatalf("init failure: %+v", fail)
	}
}
