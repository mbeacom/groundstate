package cli

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mbeacom/groundstate/internal/manifest"
	"github.com/mbeacom/groundstate/internal/rewrite"
	"github.com/mbeacom/groundstate/internal/target/azure"
	"github.com/mbeacom/groundstate/internal/verify"
)

func git(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.invalid",
		"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.invalid", "GIT_CONFIG_GLOBAL=/dev/null")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

// setupRewrite builds a manifest at `phase` and a committed git checkout
// whose workspace dir holds the given fixture from internal/rewrite.
func setupRewrite(t *testing.T, phase manifest.Phase, fixture string, commit bool) (mpath, co, dir string) {
	t.Helper()
	mpath, co = setup(t, phase)
	m, _ := manifest.Load(mpath)
	dir = filepath.Join(co, filepath.FromSlash(m.Workspaces[0].Path))
	src := filepath.Join("..", "rewrite", "testdata", fixture, "in")
	entries, err := os.ReadDir(src)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		b, _ := os.ReadFile(filepath.Join(src, e.Name()))
		os.WriteFile(filepath.Join(dir, e.Name()), b, 0o644)
	}
	if commit {
		git(t, co, "init", "-q")
		git(t, co, "add", "-A")
		git(t, co, "commit", "-q", "-m", "init")
	}
	return mpath, co, dir
}

func TestRewriteCloudBlockThenNoop(t *testing.T) {
	mpath, co, dir := setupRewrite(t, manifest.PhaseMoved, "cloud_block", true)
	ws := wsName(t, mpath)
	code, out, errs := run(t, "rewrite", "--manifest", mpath, "--checkout", co, "--workspace", ws)
	if code != 0 {
		t.Fatalf("exit %d\n%s%s", code, out, errs)
	}
	b, _ := os.ReadFile(filepath.Join(dir, "main.tf"))
	if !strings.Contains(string(b), `backend "azurerm"`) || strings.Contains(string(b), "cloud {") {
		t.Fatalf("main.tf not rewritten:\n%s", b)
	}
	if !strings.Contains(string(b), "# do not rename") {
		t.Fatal("comments lost")
	}
	st := status(t, mpath)
	if st.Phase != manifest.PhaseRewritten || !strings.HasSuffix(st.Evidence, "-rewrite.json") {
		t.Fatalf("status = %+v", st)
	}
	// Re-run with the edit still uncommitted: a no-op writes nothing, so
	// it needs no clean tree (ADR-0003 idempotent re-runs).
	code, out, errs = run(t, "rewrite", "--manifest", mpath, "--checkout", co, "--workspace", ws)
	if code != 0 || !strings.Contains(out, "already uses") {
		t.Fatalf("uncommitted re-run: exit %d\n%s%s", code, out, errs)
	}
	if st := status(t, mpath); st.Phase != manifest.PhaseRewritten {
		t.Fatalf("status = %+v", st)
	}
}

// A crash after the files were written but before the manifest was saved
// leaves edited files and phase moved; the retry must complete.
func TestRewriteRecoversFromCrashAfterApply(t *testing.T) {
	mpath, co, dir := setupRewrite(t, manifest.PhaseMoved, "cloud_block", true)
	// Simulate: files edited (uncommitted), manifest still at moved.
	m, _ := manifest.Load(mpath)
	w := m.Workspaces[0]
	r, err := rewrite.Plan(dir, azure.BackendConfig{StorageAccount: m.Target.Backend.StorageAccount, Container: w.Container, Key: w.Key}, w.Name)
	if err != nil || rewrite.Apply(dir, r) != nil {
		t.Fatal(err)
	}
	code, out, errs := run(t, "rewrite", "--manifest", mpath, "--checkout", co, "--workspace", wsName(t, mpath))
	if code != 0 || status(t, mpath).Phase != manifest.PhaseRewritten {
		t.Fatalf("exit %d\n%s%s", code, out, errs)
	}
}

func TestRewriteBlockedRecordsBlocked(t *testing.T) {
	mpath, co, dir := setupRewrite(t, manifest.PhaseMoved, "s3_backend", true)
	before, _ := os.ReadFile(filepath.Join(dir, "backend.tf"))
	code, _, _ := run(t, "rewrite", "--manifest", mpath, "--checkout", co, "--workspace", wsName(t, mpath))
	if code != verify.ExitBlocked {
		t.Fatalf("exit %d", code)
	}
	after, _ := os.ReadFile(filepath.Join(dir, "backend.tf"))
	if string(before) != string(after) {
		t.Fatal("blocked rewrite changed the file")
	}
	if st := status(t, mpath); st.Phase != manifest.PhaseBlocked || st.LastGoodPhase != manifest.PhaseMoved {
		t.Fatalf("status = %+v", st)
	}
}

func TestRewriteDryRunChangesNothing(t *testing.T) {
	mpath, co, dir := setupRewrite(t, manifest.PhaseMoved, "cloud_block", true)
	mBefore, _ := os.ReadFile(mpath)
	fBefore, _ := os.ReadFile(filepath.Join(dir, "main.tf"))
	code, out, _ := run(t, "rewrite", "--dry-run", "--manifest", mpath, "--checkout", co, "--workspace", wsName(t, mpath))
	if code != 0 || !strings.Contains(out, `backend "azurerm"`) {
		t.Fatalf("exit %d\n%s", code, out)
	}
	mAfter, _ := os.ReadFile(mpath)
	fAfter, _ := os.ReadFile(filepath.Join(dir, "main.tf"))
	if string(mBefore) != string(mAfter) || string(fBefore) != string(fAfter) {
		t.Fatal("dry run changed something")
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(mpath), "evidence")); !os.IsNotExist(err) {
		t.Fatal("dry run wrote evidence")
	}
}

func TestRewriteRefusals(t *testing.T) {
	tests := []struct {
		name   string
		phase  manifest.Phase
		commit bool
		dirty  bool
	}{
		{"not a git repo", manifest.PhaseMoved, false, false},
		{"uncommitted changes", manifest.PhaseMoved, true, true},
		{"phase too early", manifest.PhaseTargeted, true, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mpath, co, dir := setupRewrite(t, tt.phase, "cloud_block", tt.commit)
			if tt.dirty {
				os.WriteFile(filepath.Join(dir, "extra.tf"), []byte("# wip\n"), 0o644)
			}
			mBefore, _ := os.ReadFile(mpath)
			fBefore, _ := os.ReadFile(filepath.Join(dir, "main.tf"))
			if code, _, _ := run(t, "rewrite", "--manifest", mpath, "--checkout", co, "--workspace", wsName(t, mpath)); code != verify.ExitToolError {
				t.Fatalf("exit %d", code)
			}
			mAfter, _ := os.ReadFile(mpath)
			fAfter, _ := os.ReadFile(filepath.Join(dir, "main.tf"))
			if string(mBefore) != string(mAfter) || string(fBefore) != string(fAfter) {
				t.Fatal("refusal changed something")
			}
		})
	}
}

func TestRewriteJSONIncludesWarnings(t *testing.T) {
	mpath, co, _ := setupRewrite(t, manifest.PhaseMoved, "remote_state_warning", true)
	code, out, _ := run(t, "-o", "json", "rewrite", "--manifest", mpath, "--checkout", co, "--workspace", wsName(t, mpath))
	if code != 0 || !strings.Contains(out, `"warnings"`) || !strings.Contains(out, "tfe_outputs") {
		t.Fatalf("exit %d\n%s", code, out)
	}
}

// ADR-0004 invariant 4 through the CLI: a token inside the replaced cloud
// block reaches neither evidence, manifest nor output.
func TestInvariant4_RewriteCLIDropsBindingValues(t *testing.T) {
	mpath, co, dir := setupRewrite(t, manifest.PhaseMoved, "cloud_block", false)
	src := "terraform {\n  cloud {\n    organization = \"contoso\"\n    token        = \"" + leak + "\"\n    workspaces {\n      name = \"payments-core-prod\"\n    }\n  }\n}\n"
	os.WriteFile(filepath.Join(dir, "main.tf"), []byte(src), 0o644)
	git(t, co, "init", "-q")
	git(t, co, "add", "-A")
	git(t, co, "commit", "-q", "-m", "init")
	code, out, errs := run(t, "-o", "json", "rewrite", "--manifest", mpath, "--checkout", co, "--workspace", wsName(t, mpath))
	if code != 0 {
		t.Fatalf("exit %d %s", code, errs)
	}
	st := status(t, mpath)
	mb, _ := os.ReadFile(mpath)
	eb, _ := os.ReadFile(filepath.Join(filepath.Dir(mpath), st.Evidence))
	fb, _ := os.ReadFile(filepath.Join(dir, "main.tf"))
	for where, s := range map[string]string{"manifest": string(mb), "evidence": string(eb), "stdout": out, "stderr": errs, "main.tf": string(fb)} {
		if strings.Contains(s, leak) {
			t.Fatalf("%s still contains the token", where)
		}
	}
}
