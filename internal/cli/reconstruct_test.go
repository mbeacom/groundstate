package cli

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mbeacom/groundstate/internal/manifest"
	"github.com/mbeacom/groundstate/internal/reconstruct"
)

const testSub = "00000000-0000-0000-0000-000000000000"

type fakeLister struct {
	live  []reconstruct.Live
	calls []reconstruct.Scope
}

func (f *fakeLister) List(_ context.Context, s reconstruct.Scope) ([]reconstruct.Live, error) {
	f.calls = append(f.calls, s)
	return f.live, nil
}

func setupReconstruct(t *testing.T, tf string, rgs []string) (mpath, co string, ws *manifest.Workspace, fl *fakeLister) {
	t.Helper()
	mpath, co = setup(t, manifest.PhaseTargeted)
	m, _ := manifest.Load(mpath)
	w := &m.Workspaces[0]
	w.Strategy, w.StateSource = manifest.StrategyReconstruct, ""
	if rgs != nil {
		w.Scope = &manifest.Scope{ResourceGroups: rgs}
	}
	if err := m.Save(mpath); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(co, filepath.FromSlash(w.Path), "main.tf"), tf)
	git(t, co, "init", "-q")
	git(t, co, "add", "-A")
	git(t, co, "-c", "user.email=t@example.invalid", "-c", "user.name=t", "commit", "-qm", "init")
	fl = &fakeLister{}
	old := reconstructLister
	t.Cleanup(func() { reconstructLister = old })
	reconstructLister = func() (reconstruct.Lister, error) { return fl, nil }
	return mpath, co, w, fl
}

const rgTF = `resource "azurerm_resource_group" "app" {
  name     = "rg-app"
  location = "centralus"
}
`

func TestReconstructWritesImportsAndIsIdempotent(t *testing.T) {
	mpath, co, w, fl := setupReconstruct(t, rgTF, []string{"rg-app"})
	fl.live = []reconstruct.Live{{ID: "/subscriptions/" + testSub + "/resourceGroups/rg-app", Name: "rg-app"}}
	code, out, errs := run(t, "reconstruct", "--manifest", mpath, "--checkout", co, "--workspace", w.Name, "--subscription", testSub)
	if code != 0 {
		t.Fatalf("exit %d\n%s%s", code, out, errs)
	}
	if len(fl.calls) != 1 || fl.calls[0].Subscription != testSub || fl.calls[0].ResourceGroups[0] != "rg-app" {
		t.Fatalf("scope = %+v", fl.calls)
	}
	p := filepath.Join(co, filepath.FromSlash(w.Path), reconstruct.ImportsFile)
	b, err := os.ReadFile(p)
	if err != nil || !strings.Contains(string(b), "to = azurerm_resource_group.app") {
		t.Fatalf("%v\n%s", err, b)
	}
	m, _ := manifest.Load(mpath)
	if m.Workspaces[0].Status.Phase != manifest.PhaseTargeted || m.Workspaces[0].Status.Evidence == "" {
		t.Fatalf("status = %+v (generating imports must not advance the phase)", m.Workspaces[0].Status)
	}
	// Re-run with the file uncommitted: unchanged content needs no clean tree.
	if code, out, errs := run(t, "reconstruct", "--manifest", mpath, "--checkout", co, "--workspace", w.Name, "--subscription", testSub); code != 0 {
		t.Fatalf("re-run exit %d\n%s%s", code, out, errs)
	}
}

func TestReconstructBlocksOnAnythingNeedingAHuman(t *testing.T) {
	tf := rgTF + `
resource "azurerm_key_vault" "kv" {
  name = var.kv
}
resource "random_password" "p" {
  length = 8
}
variable "kv" {}
`
	mpath, co, w, fl := setupReconstruct(t, tf, []string{"rg-app"})
	fl.live = []reconstruct.Live{{ID: "/subscriptions/" + testSub + "/resourceGroups/rg-app", Name: "rg-app"}}
	code, out, _ := run(t, "reconstruct", "--manifest", mpath, "--checkout", co, "--workspace", w.Name, "--subscription", testSub)
	if code != 3 || !strings.Contains(out, "MISSING") || !strings.Contains(out, "GAP") {
		t.Fatalf("exit %d\n%s", code, out)
	}
	m, _ := manifest.Load(mpath)
	st := m.Workspaces[0].Status
	if st.Phase != manifest.PhaseBlocked || st.LastGoodPhase != manifest.PhaseTargeted || !strings.Contains(st.Reason, "1 missing") {
		t.Fatalf("status = %+v", st)
	}
}

// Fixing what blocked a workspace and re-running must unblock it.
func TestReconstructCleanRerunUnblocks(t *testing.T) {
	tf := rgTF + `
resource "azurerm_key_vault" "kv" {
  name                = "kv1"
  resource_group_name = azurerm_resource_group.app.name
}
`
	mpath, co, w, fl := setupReconstruct(t, tf, []string{"rg-app"})
	rg := reconstruct.Live{ID: "/subscriptions/" + testSub + "/resourceGroups/rg-app", Name: "rg-app"}
	fl.live = []reconstruct.Live{rg}
	args := []string{"reconstruct", "--manifest", mpath, "--checkout", co, "--workspace", w.Name, "--subscription", testSub}
	if code, out, _ := run(t, args...); code != 3 {
		t.Fatalf("first run exit %d\n%s", code, out)
	}
	git(t, co, "add", "-A")
	git(t, co, "-c", "user.email=t@example.invalid", "-c", "user.name=t", "commit", "-qm", "imports")
	fl.live = append(fl.live, reconstruct.Live{ID: "/subscriptions/" + testSub + "/resourceGroups/rg-app/providers/Microsoft.KeyVault/vaults/kv1", Name: "kv1", ResourceGroup: "rg-app"})
	code, out, errs := run(t, args...)
	if code != 0 {
		t.Fatalf("clean re-run exit %d\n%s%s", code, out, errs)
	}
	m, _ := manifest.Load(mpath)
	st := m.Workspaces[0].Status
	if st.Phase != manifest.PhaseTargeted || st.Reason != "" || st.LastGoodPhase != "" {
		t.Fatalf("still blocked after a clean re-run: %+v", st)
	}
}

func TestReconstructRefuses(t *testing.T) {
	cases := []struct {
		name  string
		rgs   []string
		args  []string
		pre   func(co string, w *manifest.Workspace)
		want  string
		field string
	}{
		{name: "no scope", rgs: nil, want: "no scope.resourceGroups"},
		{name: "empty scope", rgs: []string{}, want: "no scope.resourceGroups"},
		{name: "no subscription", rgs: []string{"rg-app"}, args: []string{"--subscription", ""}, want: "no subscription"},
		{name: "flag contradicts field", rgs: []string{"rg-app"}, args: []string{"--subscription", "11111111-1111-1111-1111-111111111111"}, pre: func(co string, w *manifest.Workspace) {}, want: "contradicts scope.subscription", field: testSub},
		{name: "bad resource group", rgs: []string{"x') | project *"}, want: "not a valid resource group name"},
		{name: "dirty tree", rgs: []string{"rg-app"}, pre: func(co string, w *manifest.Workspace) {
			os.WriteFile(filepath.Join(co, filepath.FromSlash(w.Path), "extra.tf"), []byte("# x\n"), 0o644)
		}, want: "uncommitted changes"},
		{name: "foreign imports file", rgs: []string{"rg-app"}, pre: func(co string, w *manifest.Workspace) {
			os.WriteFile(filepath.Join(co, filepath.FromSlash(w.Path), reconstruct.ImportsFile), []byte("# mine\n"), 0o644)
		}, want: "not written by groundstate"},
	}
	for _, c := range cases {
		mpath, co, w, fl := setupReconstruct(t, rgTF, c.rgs)
		fl.live = []reconstruct.Live{{ID: "/subscriptions/" + testSub + "/resourceGroups/rg-app", Name: "rg-app"}}
		if c.field != "" {
			setScopeSub(t, mpath, c.field)
		}
		if c.pre != nil {
			c.pre(co, w)
		}
		args := append([]string{"reconstruct", "--manifest", mpath, "--checkout", co, "--workspace", w.Name, "--subscription", testSub}, c.args...)
		code, out, errs := run(t, args...)
		if code != 1 || !strings.Contains(errs, c.want) {
			t.Errorf("%s: exit %d, want 1 with %q\n%s%s", c.name, code, c.want, out, errs)
		}
		if b, _ := os.ReadFile(filepath.Join(co, filepath.FromSlash(w.Path), reconstruct.ImportsFile)); strings.Contains(string(b), reconstruct.Marker) {
			t.Errorf("%s: wrote the imports file", c.name)
		}
	}
}

func TestReconstructDryRunWritesNothing(t *testing.T) {
	mpath, co, w, fl := setupReconstruct(t, rgTF, []string{"rg-app"})
	fl.live = []reconstruct.Live{{ID: "/subscriptions/" + testSub + "/resourceGroups/rg-app", Name: "rg-app"}}
	before, _ := os.ReadFile(mpath)
	code, out, _ := run(t, "reconstruct", "--manifest", mpath, "--checkout", co, "--workspace", w.Name, "--subscription", testSub, "--dry-run")
	if code != 0 || !strings.Contains(out, "to = azurerm_resource_group.app") {
		t.Fatalf("exit %d\n%s", code, out)
	}
	after, _ := os.ReadFile(mpath)
	if _, err := os.Stat(filepath.Join(co, filepath.FromSlash(w.Path), reconstruct.ImportsFile)); err == nil || string(before) != string(after) {
		t.Fatal("dry run wrote something")
	}
}

func setScopeSub(t *testing.T, mpath, sub string) {
	t.Helper()
	m, _ := manifest.Load(mpath)
	m.Workspaces[0].Scope.Subscription = sub
	if err := m.Save(mpath); err != nil {
		t.Fatal(err)
	}
}

// scope.subscription alone is enough; the evidence records where it came from.
func TestReconstructSubscriptionFromManifest(t *testing.T) {
	mpath, co, w, fl := setupReconstruct(t, rgTF, []string{"rg-app"})
	fl.live = []reconstruct.Live{{ID: "/subscriptions/" + testSub + "/resourceGroups/rg-app", Name: "rg-app"}}
	setScopeSub(t, mpath, testSub)
	code, out, errs := run(t, "reconstruct", "--manifest", mpath, "--checkout", co, "--workspace", w.Name)
	if code != 0 || len(fl.calls) != 1 || fl.calls[0].Subscription != testSub {
		t.Fatalf("exit %d calls %+v\n%s%s", code, fl.calls, out, errs)
	}
	m, _ := manifest.Load(mpath)
	b, _ := os.ReadFile(filepath.Join(filepath.Dir(mpath), filepath.FromSlash(m.Workspaces[0].Status.Evidence)))
	if !strings.Contains(string(b), `"subscriptionFrom": "manifest"`) {
		t.Fatalf("evidence:\n%s", b)
	}
}

func TestResolveSubscription(t *testing.T) {
	a, b := testSub, "11111111-1111-1111-1111-111111111111"
	for _, c := range []struct{ field, flag, want, from string }{
		{a, "", a, "manifest"}, {"", a, a, "flag"}, {a, strings.ToUpper(a), a, "manifest+flag"}, {a, b, "", ""}, {"", "", "", ""},
	} {
		sub, from, err := resolveSubscription(c.field, c.flag)
		if sub != c.want || from != c.from || (c.want == "") != (err != nil) {
			t.Errorf("%+v: %q %q %v", c, sub, from, err)
		}
	}
}
