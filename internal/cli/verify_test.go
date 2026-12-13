package cli

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tfjson "github.com/hashicorp/terraform-json"

	"github.com/mbeacom/groundstate/internal/engine"
	"github.com/mbeacom/groundstate/internal/manifest"
	"github.com/mbeacom/groundstate/internal/verify"
)

const leak = "hunter2-SUPER-SECRET"

type fake struct {
	plan   *tfjson.Plan
	failAt engine.Stage
	calls  *int
}

func (f fake) err(s engine.Stage) error {
	if f.failAt == s {
		return &engine.Error{Stage: s, Detail: errors.New("stderr: " + leak)}
	}
	return nil
}
func (f fake) Init(context.Context) error {
	*f.calls++
	return f.err(engine.StageInit)
}
func (f fake) Plan(context.Context, string) error { return f.err(engine.StagePlan) }
func (f fake) ShowPlan(context.Context, string) (*tfjson.Plan, error) {
	if err := f.err(engine.StageShow); err != nil {
		return nil, err
	}
	return f.plan, nil
}

// setup writes a manifest whose first workspace ("payments") is at phase
// `rewritten`, with its directory present under a fake checkout.
func setup(t *testing.T, phase manifest.Phase) (mpath, checkout string) {
	t.Helper()
	m, err := manifest.Load(filepath.Join("..", "manifest", "testdata", "valid.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	m.Workspaces[0].Status = manifest.Status{Phase: phase}
	root := t.TempDir()
	mpath = filepath.Join(root, "groundstate.yaml")
	if err := m.Save(mpath); err != nil {
		t.Fatal(err)
	}
	checkout = t.TempDir()
	if err := os.MkdirAll(filepath.Join(checkout, filepath.FromSlash(m.Workspaces[0].Path)), 0o755); err != nil {
		t.Fatal(err)
	}
	return mpath, checkout
}

func useFake(t *testing.T, f fake) *int {
	t.Helper()
	calls := 0
	f.calls = &calls
	oldF, oldR, oldNow := runnerFactory, resolveEngine, now
	runnerFactory = func(string, string, io.Writer) (engine.Runner, error) { return f, nil }
	resolveEngine = func(context.Context, manifest.Engine, string) (string, error) { return "/fake/terraform", nil }
	now = func() time.Time { return time.Date(2026, 12, 13, 18, 0, 0, 0, time.UTC) }
	t.Cleanup(func() { runnerFactory, resolveEngine, now = oldF, oldR, oldNow })
	return &calls
}

func fixture(t *testing.T, name string) *tfjson.Plan {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "verify", "testdata", "plans", name))
	if err != nil {
		t.Fatal(err)
	}
	p, err := verify.ParsePlan(b)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func wsName(t *testing.T, mpath string) string {
	m, err := manifest.Load(mpath)
	if err != nil {
		t.Fatal(err)
	}
	return m.Workspaces[0].Name
}

func status(t *testing.T, mpath string) manifest.Status {
	t.Helper()
	m, err := manifest.Load(mpath)
	if err != nil {
		t.Fatalf("manifest after run: %v", err)
	}
	return m.Workspaces[0].Status
}

func TestVerifyRunClean(t *testing.T) {
	mpath, co := setup(t, manifest.PhaseRewritten)
	useFake(t, fake{plan: fixture(t, "clean.json")})
	code, out, errs := run(t, "verify", "run", "--manifest", mpath, "--checkout", co, "--workspace", wsName(t, mpath))
	if code != 0 {
		t.Fatalf("exit %d\n%s%s", code, out, errs)
	}
	st := status(t, mpath)
	if st.Phase != manifest.PhaseVerified || st.Plan == nil || st.Plan.Classification != "clean" || st.UpdatedAt != "2026-12-13T18:00:00Z" {
		t.Fatalf("status = %+v", st)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(mpath), st.Evidence)); err != nil {
		t.Fatalf("evidence missing: %v", err)
	}
	if _, err := os.Stat(mpath + ".lock"); !os.IsNotExist(err) {
		t.Fatal("lock not released")
	}
}

func TestVerifyRunDirtyFails(t *testing.T) {
	mpath, co := setup(t, manifest.PhaseRewritten)
	useFake(t, fake{plan: fixture(t, "dirty.json")})
	code, out, _ := run(t, "-o", "json", "verify", "run", "--manifest", mpath, "--checkout", co, "--workspace", wsName(t, mpath))
	if code != verify.ExitFailed {
		t.Fatalf("exit %d\n%s", code, out)
	}
	st := status(t, mpath)
	if st.Phase != manifest.PhaseFailed || st.LastGoodPhase != manifest.PhaseRewritten || st.Plan.Blocking != 5 {
		t.Fatalf("status = %+v", st)
	}
	if !strings.Contains(out, `"terraform_data.rep"`) {
		t.Fatalf("json output lacks blocking address:\n%s", out)
	}
}

func TestVerifyRunImportOnlyFails(t *testing.T) {
	mpath, co := setup(t, manifest.PhaseRewritten)
	useFake(t, fake{plan: fixture(t, "import_only.json")})
	if code, _, _ := run(t, "verify", "run", "--manifest", mpath, "--checkout", co, "--workspace", wsName(t, mpath)); code != verify.ExitFailed {
		t.Fatalf("exit %d", code)
	}
	if st := status(t, mpath); st.Phase != manifest.PhaseFailed || !strings.Contains(st.Reason, "imports pending") {
		t.Fatalf("status = %+v", st)
	}
}

// ADR-0004 invariant 4: engine output reaches neither manifest nor evidence.
func TestInvariant4_VerifyRunEngineFailureDoesNotLeak(t *testing.T) {
	mpath, co := setup(t, manifest.PhaseRewritten)
	useFake(t, fake{failAt: engine.StagePlan})
	code, out, errs := run(t, "verify", "run", "--manifest", mpath, "--checkout", co, "--workspace", wsName(t, mpath))
	if code != verify.ExitFailed {
		t.Fatalf("exit %d", code)
	}
	st := status(t, mpath)
	if st.Phase != manifest.PhaseFailed || st.Reason != "engine plan failed" {
		t.Fatalf("status = %+v", st)
	}
	mb, _ := os.ReadFile(mpath)
	eb, _ := os.ReadFile(filepath.Join(filepath.Dir(mpath), st.Evidence))
	for where, s := range map[string]string{"manifest": string(mb), "evidence": string(eb), "stdout": out, "stderr": errs} {
		if strings.Contains(s, leak) {
			t.Fatalf("%s leaks engine output", where)
		}
	}
	if !strings.Contains(string(eb), `"failedStage": "plan"`) {
		t.Fatalf("evidence lacks failed stage:\n%s", eb)
	}
}

func TestVerifyRunRefusesBeforeRunningEngine(t *testing.T) {
	tests := []struct {
		name  string
		phase manifest.Phase
		args  func(ws, co string) []string
	}{
		{"no workspace", manifest.PhaseRewritten, func(ws, co string) []string { return []string{"--checkout", co} }},
		{"no checkout", manifest.PhaseRewritten, func(ws, co string) []string { return []string{"--workspace", ws} }},
		{"unknown workspace", manifest.PhaseRewritten, func(ws, co string) []string { return []string{"--checkout", co, "--workspace", "nope"} }},
		{"selected twice", manifest.PhaseRewritten, func(ws, co string) []string {
			return []string{"--checkout", co, "--workspace", ws, "--workspace", ws}
		}},
		{"phase too early", manifest.PhaseMoved, func(ws, co string) []string { return []string{"--checkout", co, "--workspace", ws} }},
		{"missing dir", manifest.PhaseRewritten, func(ws, co string) []string {
			return []string{"--checkout", filepath.Join(co, "nope"), "--workspace", ws}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mpath, co := setup(t, tt.phase)
			before, _ := os.ReadFile(mpath)
			calls := useFake(t, fake{plan: fixture(t, "clean.json")})
			args := append([]string{"verify", "run", "--manifest", mpath}, tt.args(wsName(t, mpath), co)...)
			if code, _, _ := run(t, args...); code != verify.ExitToolError {
				t.Fatalf("exit %d, want 1", code)
			}
			if *calls != 0 {
				t.Fatal("engine ran")
			}
			after, _ := os.ReadFile(mpath)
			if string(before) != string(after) {
				t.Fatal("manifest changed")
			}
		})
	}
}

func TestVerifyRunRespectsLock(t *testing.T) {
	mpath, co := setup(t, manifest.PhaseRewritten)
	calls := useFake(t, fake{plan: fixture(t, "clean.json")})
	unlock, err := manifest.Lock(mpath)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	if code, _, _ := run(t, "verify", "run", "--manifest", mpath, "--checkout", co, "--workspace", wsName(t, mpath)); code != 1 || *calls != 0 {
		t.Fatalf("exit %d calls %d", code, *calls)
	}
}

// End to end with the real engine binary (skipped when absent).
func TestVerifyRunRealEngine(t *testing.T) {
	name := os.Getenv("GROUNDSTATE_TEST_ENGINE")
	if name == "" {
		name = "terraform"
	}
	bin, err := exec.LookPath(name)
	if err != nil {
		if os.Getenv("GROUNDSTATE_REQUIRE_ENGINE") == "1" {
			t.Fatalf("%s required", name)
		}
		t.Skipf("%s not on PATH", name)
	}
	out, _ := exec.Command(bin, "version").Output()
	v := strings.TrimPrefix(strings.Fields(string(out))[1], "v")

	for fixture, want := range map[string]int{"clean": 0, "dirty": 2} {
		t.Run(fixture, func(t *testing.T) {
			mpath, co := setup(t, manifest.PhaseRewritten)
			m, _ := manifest.Load(mpath)
			m.Engine = manifest.Engine{Name: manifest.EngineName(name), Version: v}
			m.Workspaces[0].Engine = nil
			if err := m.Save(mpath); err != nil {
				t.Fatal(err)
			}
			dir := filepath.Join(co, filepath.FromSlash(m.Workspaces[0].Path))
			src, _ := os.ReadFile(filepath.Join("..", "engine", "testdata", fixture, "main.tf"))
			if err := os.WriteFile(filepath.Join(dir, "main.tf"), src, 0o600); err != nil {
				t.Fatal(err)
			}
			code, stdout, stderr := run(t, "verify", "run", "--manifest", mpath, "--checkout", co, "--workspace", m.Workspaces[0].Name)
			if code != want {
				t.Fatalf("exit %d, want %d\n%s%s", code, want, stdout, stderr)
			}
		})
	}
}
