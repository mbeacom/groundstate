package verify

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tfjson "github.com/hashicorp/terraform-json"

	"github.com/mbeacom/groundstate/internal/engine"
)

const secret = "hunter2-SUPER-SECRET"

var target = engine.Backend{Type: "azurerm", StorageAccount: "stplatformtfstate", Container: "payments", Key: "prod.tfstate"}

type fakeRunner struct {
	failAt   engine.Stage
	plan     *tfjson.Plan
	planFile string
	backend  *engine.Backend // nil means bound to target
	planned  bool
}

func (f *fakeRunner) Backend() (engine.Backend, error) {
	if f.backend != nil {
		return *f.backend, nil
	}
	return target, nil
}

func (f *fakeRunner) fail(s engine.Stage) error {
	if f.failAt == s {
		return &engine.Error{Stage: s, Detail: errors.New("stderr: password=" + secret)}
	}
	return nil
}
func (f *fakeRunner) Init(context.Context) error { return f.fail(engine.StageInit) }
func (f *fakeRunner) Plan(_ context.Context, p string) error {
	f.planFile = p
	f.planned = true
	return f.fail(engine.StagePlan)
}
func (f *fakeRunner) ShowPlan(context.Context, string) (*tfjson.Plan, error) {
	if err := f.fail(engine.StageShow); err != nil {
		return nil, err
	}
	return f.plan, nil
}

func fixturePlan(t *testing.T, name string) *tfjson.Plan {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "plans", name))
	if err != nil {
		t.Fatal(err)
	}
	p, err := ParsePlan(b)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestRunOutcomes(t *testing.T) {
	for fixture, want := range map[string]Outcome{
		"clean.json":       OutcomeVerified,
		"import_only.json": OutcomeFailed,
		"dirty.json":       OutcomeFailed,
	} {
		t.Run(fixture, func(t *testing.T) {
			f := &fakeRunner{plan: fixturePlan(t, fixture)}
			rr, err := Run(context.Background(), f, target)
			if err != nil {
				t.Fatal(err)
			}
			if rr.Outcome != want {
				t.Fatalf("outcome = %s, want %s (%s)", rr.Outcome, want, rr.Reason)
			}
			if _, err := os.Stat(filepath.Dir(f.planFile)); !os.IsNotExist(err) {
				t.Fatalf("plan dir %s not removed", filepath.Dir(f.planFile))
			}
		})
	}
}

// ADR-0004 invariant 3: a run whose engine step fails never verifies.
func TestInvariant3_EngineFailureNeverVerifies(t *testing.T) {
	for _, st := range []engine.Stage{engine.StageInit, engine.StagePlan, engine.StageShow} {
		rr, err := Run(context.Background(), &fakeRunner{failAt: st, plan: fixturePlan(t, "clean.json")}, target)
		if err != nil {
			t.Fatal(err)
		}
		if rr.Outcome != OutcomeFailed || rr.EngineErr == nil || rr.EngineErr.Stage != st {
			t.Fatalf("stage %s: %+v", st, rr)
		}
	}
	rr, _ := Run(context.Background(), &fakeRunner{plan: nil}, target)
	if rr.Outcome == OutcomeVerified {
		t.Fatal("nil plan verified")
	}
}

// ADR-0004 invariant 4: engine stderr never reaches persisted evidence.
func TestInvariant4_EvidenceOmitsEngineOutputAndValues(t *testing.T) {
	root := t.TempDir()
	cases := []RunResult{}
	rr, _ := Run(context.Background(), &fakeRunner{failAt: engine.StagePlan}, target)
	cases = append(cases, rr)
	rr, _ = Run(context.Background(), &fakeRunner{plan: fixturePlan(t, "dirty.json")}, target)
	cases = append(cases, rr)
	for i, rr := range cases {
		ev := NewEvidence("payments", root, "test", "terraform", "1.13.3", rr, time.Unix(int64(i), 0))
		rel, err := ev.Write(root)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(rel, "evidence/payments/") {
			t.Fatalf("evidence path %q", rel)
		}
		b, _ := os.ReadFile(filepath.Join(root, rel))
		if strings.Contains(string(b), secret) {
			t.Fatalf("evidence leaks engine output:\n%s", b)
		}
		var back Evidence
		if err := json.Unmarshal(b, &back); err != nil || back.Schema != EvidenceSchema {
			t.Fatalf("evidence not parseable: %v", err)
		}
		fi, _ := os.Stat(filepath.Join(root, rel))
		if fi.Mode().Perm() != 0o600 {
			t.Fatalf("evidence mode %v", fi.Mode().Perm())
		}
	}
}

func TestEvidenceWriteRefusesBadNamesAndOverwrite(t *testing.T) {
	root := t.TempDir()
	for _, ws := range []string{"", ".", "..", "a/b", `a\b`} {
		if _, err := (Evidence{Workspace: ws}).Write(root); err == nil {
			t.Errorf("workspace %q accepted", ws)
		}
	}
	ev := Evidence{Workspace: "w", GeneratedAt: time.Unix(0, 0).UTC()}
	first, _ := ev.Write(root)
	second, err := ev.Write(root)
	if err != nil || second == first {
		t.Fatalf("second write: %q %v (first %q)", second, err, first)
	}
}

// ADR-0004 invariant 3: a clean plan against any backend other than the
// manifest target never verifies, and the plan is not even run.
func TestInvariant3_WrongBackendNeverVerifies(t *testing.T) {
	wrong := []engine.Backend{
		{Type: "local"},
		{Type: "cloud"},
		{Type: "azurerm", StorageAccount: "other", Container: target.Container, Key: target.Key},
		{Type: "azurerm", StorageAccount: target.StorageAccount, Container: "other", Key: target.Key},
		{Type: "azurerm", StorageAccount: target.StorageAccount, Container: target.Container, Key: "other.tfstate"},
	}
	for _, b := range wrong {
		t.Run(b.String(), func(t *testing.T) {
			b := b
			f := &fakeRunner{plan: fixturePlan(t, "clean.json"), backend: &b}
			rr, err := Run(context.Background(), f, target)
			if err != nil {
				t.Fatal(err)
			}
			if rr.Outcome == OutcomeVerified || f.planned {
				t.Fatalf("outcome %s, planned %v", rr.Outcome, f.planned)
			}
			if !strings.Contains(rr.Reason, "manifest target is") || rr.Backend == nil || *rr.Backend != b {
				t.Fatalf("result = %+v", rr)
			}
		})
	}
}
