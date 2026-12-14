package cli

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tfjson "github.com/hashicorp/terraform-json"

	"github.com/mbeacom/groundstate/internal/engine"
	"github.com/mbeacom/groundstate/internal/manifest"
	"github.com/mbeacom/groundstate/internal/reconstruct"
)

// fakeApply is an engine.Applier that serves plans in order and records
// what ran. It checks, at init, that the override binds the target.
type fakeApply struct {
	t        *testing.T
	dir      string
	backend  *engine.Backend // nil: whatever the override says (the target)
	want     engine.Backend
	plans    []*tfjson.Plan
	state    []byte
	inited   int
	planned  int
	applied  []string
	shown    []string
	override string // override content seen at init
}

func (f *fakeApply) Init(context.Context) error {
	f.inited++
	b, _ := os.ReadFile(filepath.Join(f.dir, BackendOverrideFile))
	f.override = string(b)
	return nil
}
func (f *fakeApply) Backend() (engine.Backend, error) {
	if f.backend != nil {
		return *f.backend, nil
	}
	if !strings.Contains(f.override, `backend "azurerm"`) || !strings.Contains(f.override, f.want.StorageAccount) {
		return engine.Backend{Type: "local"}, nil
	}
	return f.want, nil
}
func (f *fakeApply) Plan(context.Context, string) error { f.planned++; return nil }
func (f *fakeApply) ShowPlan(_ context.Context, p string) (*tfjson.Plan, error) {
	f.shown = append(f.shown, p)
	if len(f.plans) == 0 {
		f.t.Fatal("unexpected plan")
	}
	pl := f.plans[0]
	f.plans = f.plans[1:]
	return pl, nil
}
func (f *fakeApply) StatePull(context.Context) ([]byte, error) { return f.state, nil }
func (f *fakeApply) Apply(_ context.Context, p string) error {
	f.applied = append(f.applied, p)
	return nil
}

func stateJSON(t *testing.T, res map[string]string) []byte {
	t.Helper()
	type inst struct {
		IndexKey   any            `json:"index_key,omitempty"`
		Attributes map[string]any `json:"attributes"`
	}
	type rsrc struct {
		Mode      string `json:"mode"`
		Type      string `json:"type"`
		Name      string `json:"name"`
		Provider  string `json:"provider"`
		Instances []inst `json:"instances"`
	}
	doc := map[string]any{"version": 4, "terraform_version": "1.13.3", "serial": 3, "lineage": "l-1", "outputs": map[string]any{}}
	var rs []rsrc
	for addr, id := range res {
		typ, name, _ := strings.Cut(addr, ".")
		rs = append(rs, rsrc{Mode: "managed", Type: typ, Name: name, Provider: "provider[\"x\"]",
			Instances: []inst{{Attributes: map[string]any{"id": id, "result": "hunter2-state-secret"}}}})
	}
	doc["resources"] = rs
	b, _ := json.Marshal(doc)
	return b
}

// setupApply prepares a reconstruct workspace whose imports file was
// generated and committed, and installs a fake engine.
func setupApply(t *testing.T, tf string, live func() []reconstruct.Live, plans ...string) (mpath, co string, w *manifest.Workspace, f *fakeApply) {
	t.Helper()
	mpath, co, w, fl := setupReconstruct(t, tf, []string{"rg-app"})
	fl.live = live()
	code, out, errs := run(t, "reconstruct", "--manifest", mpath, "--checkout", co, "--workspace", w.Name, "--subscription", testSub)
	if code != 0 && code != 3 {
		t.Fatalf("plain run: exit %d\n%s%s", code, out, errs)
	}
	commit(t, co, "imports")
	m, _ := manifest.Load(mpath)
	ws := m.Workspaces[0]
	f = &fakeApply{t: t, dir: filepath.Join(co, filepath.FromSlash(w.Path)),
		want: engine.Backend{Type: "azurerm", StorageAccount: m.Target.Backend.StorageAccount, Container: ws.Container, Key: ws.Key}}
	for _, p := range plans {
		f.plans = append(f.plans, fixture(t, p))
	}
	oldA, oldR, oldNow := applierFactory, resolveEngine, now
	applierFactory = func(string, string, io.Writer) (engine.Applier, error) { return f, nil }
	resolveEngine = func(context.Context, manifest.Engine, string) (string, error) { return "/fake/terraform", nil }
	now = func() time.Time { return time.Date(2026, 12, 14, 1, 0, 0, 0, time.UTC) }
	t.Cleanup(func() { applierFactory, resolveEngine, now = oldA, oldR, oldNow })
	return mpath, co, w, f
}

func rgLive() []reconstruct.Live {
	return []reconstruct.Live{{ID: "/subscriptions/" + testSub + "/resourceGroups/rg-app", Name: "rg-app"}}
}

func applyArgs(mpath, co, name string, extra ...string) []string {
	return append([]string{"reconstruct", "--apply-imports", "--manifest", mpath, "--checkout", co, "--workspace", name, "--subscription", testSub}, extra...)
}

func TestApplyImportsHappyPath(t *testing.T) {
	mpath, co, w, f := setupApply(t, rgTF, rgLive, "import_only.json", "clean.json")
	code, out, errs := run(t, applyArgs(mpath, co, w.Name)...)
	if code != 0 {
		t.Fatalf("exit %d\n%s%s", code, out, errs)
	}
	if len(f.applied) != 1 || f.applied[0] != f.shown[0] || f.planned != 2 {
		t.Fatalf("applied %v shown %v planned %d", f.applied, f.shown, f.planned)
	}
	if !strings.HasPrefix(f.override, overrideMarker) {
		t.Fatalf("override at init:\n%s", f.override)
	}
	if _, err := os.Stat(filepath.Join(f.dir, BackendOverrideFile)); !os.IsNotExist(err) {
		t.Fatal("override left behind")
	}
	m, _ := manifest.Load(mpath)
	st := m.Workspaces[0].Status
	if st.Phase != manifest.PhaseReconstructed || st.Plan == nil || st.Plan.Classification != "clean" {
		t.Fatalf("status %+v", st)
	}
	b, _ := os.ReadFile(filepath.Join(filepath.Dir(mpath), filepath.FromSlash(st.Evidence)))
	if !strings.Contains(string(b), `"applied": true`) || strings.Contains(string(b), "hunter2") {
		t.Fatalf("evidence:\n%s", b)
	}
}

// Re-running once the imports are in state applies nothing and stays done.
func TestApplyImportsAlreadyApplied(t *testing.T) {
	mpath, co, w, f := setupApply(t, rgTF, rgLive, "clean.json")
	f.state = stateJSON(t, map[string]string{"azurerm_resource_group.app": rgLive()[0].ID})
	if code, out, errs := run(t, applyArgs(mpath, co, w.Name)...); code != 0 || len(f.applied) != 0 {
		t.Fatalf("exit %d applied %v\n%s%s", code, f.applied, out, errs)
	}
}

// Nothing reaches the engine's apply unless every earlier gate passed.
func TestApplyImportsNeverApplies(t *testing.T) {
	t.Run("dirty plan", func(t *testing.T) {
		mpath, co, w, f := setupApply(t, rgTF, rgLive, "dirty.json")
		code, out, _ := run(t, applyArgs(mpath, co, w.Name)...)
		if code != 2 || len(f.applied) != 0 || !strings.Contains(out, "blocking") {
			t.Fatalf("exit %d applied %v\n%s", code, f.applied, out)
		}
	})
	t.Run("wrong backend", func(t *testing.T) {
		mpath, co, w, f := setupApply(t, rgTF, rgLive)
		f.backend = &engine.Backend{Type: "remote"}
		code, out, _ := run(t, applyArgs(mpath, co, w.Name)...)
		if code != 2 || f.planned != 0 || len(f.applied) != 0 || !strings.Contains(out, "bound to backend remote") {
			t.Fatalf("exit %d planned %d\n%s", code, f.planned, out)
		}
	})
	t.Run("pending: inferred and gap not in state", func(t *testing.T) {
		mpath, co, w, f := setupApply(t, kvTF, kvLive)
		code, out, _ := run(t, applyArgs(mpath, co, w.Name)...)
		if code != 3 || f.planned != 0 || !strings.Contains(out, "pending  random_password.db") || !strings.Contains(out, "pending  azurerm_key_vault.kv") {
			t.Fatalf("exit %d planned %d\n%s", code, f.planned, out)
		}
		m, _ := manifest.Load(mpath)
		if m.Workspaces[0].Status.Phase != manifest.PhaseBlocked {
			t.Fatal("not blocked")
		}
	})
	t.Run("state tracks a different id", func(t *testing.T) {
		mpath, co, w, f := setupApply(t, rgTF, rgLive)
		f.state = stateJSON(t, map[string]string{"azurerm_resource_group.app": "/subscriptions/" + testSub + "/resourceGroups/rg-other"})
		code, out, _ := run(t, applyArgs(mpath, co, w.Name)...)
		if code != 3 || f.planned != 0 || !strings.Contains(out, "already tracks") {
			t.Fatalf("exit %d planned %d\n%s", code, f.planned, out)
		}
	})
	t.Run("unreadable state", func(t *testing.T) {
		mpath, co, w, f := setupApply(t, rgTF, rgLive)
		f.state = []byte(`{"not":"state","secret":"hunter2"}`)
		code, out, _ := run(t, applyArgs(mpath, co, w.Name)...)
		if code != 2 || f.planned != 0 || strings.Contains(out, "hunter2") {
			t.Fatalf("exit %d planned %d\n%s", code, f.planned, out)
		}
	})
}

// The latest state settles what would otherwise need a human.
func TestApplyImportsStateResolves(t *testing.T) {
	mpath, co, w, f := setupApply(t, kvTF, kvLive, "clean.json")
	f.state = stateJSON(t, map[string]string{
		"azurerm_key_vault.kv": kvLive()[1].ID,
		"random_password.db":   "none",
	})
	code, out, errs := run(t, applyArgs(mpath, co, w.Name)...)
	if code != 0 || len(f.applied) != 0 {
		t.Fatalf("exit %d applied %v\n%s%s", code, f.applied, out, errs)
	}
}

// Only the committed, freshly regenerated file is applied.
func TestApplyImportsRefusals(t *testing.T) {
	t.Run("not committed", func(t *testing.T) {
		mpath, co, w, f := setupApply(t, rgTF, rgLive)
		writeFile(t, filepath.Join(f.dir, "extra.tf"), "# edit\n")
		if code, _, errs := run(t, applyArgs(mpath, co, w.Name)...); code != 1 || f.inited != 0 || !strings.Contains(errs, "uncommitted") {
			t.Fatalf("exit %d inited %d\n%s", code, f.inited, errs)
		}
	})
	t.Run("generated content changed", func(t *testing.T) {
		mpath, co, w, f := setupApply(t, rgTF, rgLive)
		p := filepath.Join(f.dir, reconstruct.ImportsFile)
		b, _ := os.ReadFile(p)
		writeFile(t, p, string(b)+"\n# hand edit\n")
		commit(t, co, "edit")
		if code, _, errs := run(t, applyArgs(mpath, co, w.Name)...); code != 1 || f.inited != 0 || !strings.Contains(errs, "differs") {
			t.Fatalf("exit %d inited %d\n%s", code, f.inited, errs)
		}
	})
	t.Run("no imports file", func(t *testing.T) {
		mpath, co, w, f := setupApply(t, rgTF, rgLive)
		git(t, co, "rm", "-q", filepath.ToSlash(filepath.Join(w.Path, reconstruct.ImportsFile)))
		commit(t, co, "rm")
		if code, _, errs := run(t, applyArgs(mpath, co, w.Name)...); code != 1 || f.inited != 0 || !strings.Contains(errs, "review the file and commit") {
			t.Fatalf("exit %d\n%s", code, errs)
		}
	})
	t.Run("foreign override", func(t *testing.T) {
		mpath, co, w, f := setupApply(t, rgTF, rgLive)
		writeFile(t, filepath.Join(f.dir, BackendOverrideFile), "terraform {}\n")
		commit(t, co, "foreign")
		if code, _, errs := run(t, applyArgs(mpath, co, w.Name)...); code != 1 || !strings.Contains(errs, "didn't write it") {
			t.Fatalf("exit %d\n%s", code, errs)
		}
		if b, _ := os.ReadFile(filepath.Join(f.dir, BackendOverrideFile)); string(b) != "terraform {}\n" {
			t.Fatal("foreign override touched")
		}
	})
	t.Run("stale override of ours is removed", func(t *testing.T) {
		mpath, co, w, f := setupApply(t, rgTF, rgLive, "import_only.json", "clean.json")
		writeFile(t, filepath.Join(f.dir, BackendOverrideFile), overrideMarker+"terraform {}\n")
		if code, out, errs := run(t, applyArgs(mpath, co, w.Name)...); code != 0 {
			t.Fatalf("exit %d\n%s%s", code, out, errs)
		}
	})
	t.Run("dry run", func(t *testing.T) {
		mpath, co, w, _ := setupApply(t, rgTF, rgLive)
		if code, _, errs := run(t, applyArgs(mpath, co, w.Name, "--dry-run")...); code != 1 || !strings.Contains(errs, "exclusive") {
			t.Fatalf("exit %d\n%s", code, errs)
		}
	})
}

// Evidence and manifest never carry state values, even when the state
// read feeds the result (the id mismatch puts state ids in Pending).
func TestApplyImportsEvidenceHasNoStateValues(t *testing.T) {
	mpath, co, w, f := setupApply(t, rgTF, rgLive)
	f.state = stateJSON(t, map[string]string{"azurerm_resource_group.app": "/subscriptions/" + testSub + "/resourceGroups/rg-other"})
	if code, _, _ := run(t, applyArgs(mpath, co, w.Name)...); code != 3 {
		t.Fatalf("exit %d", code)
	}
	man, _ := os.ReadFile(mpath)
	m, _ := manifest.Load(mpath)
	ev, err := os.ReadFile(filepath.Join(filepath.Dir(mpath), filepath.FromSlash(m.Workspaces[0].Status.Evidence)))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(ev), "rg-other") || !strings.Contains(string(ev), `"inState"`) {
		t.Fatalf("evidence lacks the state id it should record:\n%s", ev)
	}
	if strings.Contains(string(ev)+string(man), "hunter2") {
		t.Fatal("a state attribute value leaked")
	}
}

// After imports are applied, a plain run (which can't read state) must not
// undo the result.
func TestPlainReconstructAfterApply(t *testing.T) {
	t.Run("reconstructed: refused", func(t *testing.T) {
		mpath, co, w, _ := setupApply(t, rgTF, rgLive, "import_only.json", "clean.json")
		if code, out, errs := run(t, applyArgs(mpath, co, w.Name)...); code != 0 {
			t.Fatalf("exit %d\n%s%s", code, out, errs)
		}
		code, _, errs := run(t, "reconstruct", "--manifest", mpath, "--checkout", co, "--workspace", w.Name, "--subscription", testSub)
		if code != 1 || !strings.Contains(errs, "already reconstructed") {
			t.Fatalf("exit %d\n%s", code, errs)
		}
		if m, _ := manifest.Load(mpath); m.Workspaces[0].Status.Phase != manifest.PhaseReconstructed {
			t.Fatal("phase changed")
		}
	})
	t.Run("failed apply: a clean plain run returns to targeted", func(t *testing.T) {
		mpath, co, w, _ := setupApply(t, rgTF, rgLive, "dirty.json")
		if code, _, _ := run(t, applyArgs(mpath, co, w.Name)...); code != 2 {
			t.Fatalf("exit %d", code)
		}
		if code, out, errs := run(t, "reconstruct", "--manifest", mpath, "--checkout", co, "--workspace", w.Name, "--subscription", testSub); code != 0 {
			t.Fatalf("exit %d\n%s%s", code, out, errs)
		}
		m, _ := manifest.Load(mpath)
		if st := m.Workspaces[0].Status; st.Phase != manifest.PhaseTargeted || st.Reason != "" {
			t.Fatalf("status %+v", st)
		}
	})
}
