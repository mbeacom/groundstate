package cli

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mbeacom/groundstate/internal/manifest"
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
	// Uncommitted rewrite: a re-run refuses until the operator commits.
	if code, _, _ := run(t, "rewrite", "--manifest", mpath, "--checkout", co, "--workspace", ws); code != verify.ExitToolError {
		t.Fatalf("re-run on dirty tree: exit %d", code)
	}
	git(t, co, "commit", "-q", "-am", "rewrite")
	code, out, _ = run(t, "rewrite", "--manifest", mpath, "--checkout", co, "--workspace", ws)
	if code != 0 || !strings.Contains(out, "already uses") {
		t.Fatalf("committed re-run: exit %d\n%s", code, out)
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
