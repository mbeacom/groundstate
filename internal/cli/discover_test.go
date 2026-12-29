package cli

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mbeacom/groundstate/internal/manifest"
)

func writeFile(t *testing.T, p, body string) {
	t.Helper()
	os.MkdirAll(filepath.Dir(p), 0o755)
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func cloudTF(ws string) string {
	return "terraform {\n  cloud {\n    organization = \"contoso\"\n    workspaces {\n      name = \"" + ws + "\"\n    }\n  }\n}\n"
}

// setupDiscover: manifest (valid.yaml, two workspaces) plus a git checkout
// binding one existing and two new workspaces, and a backups dir.
func setupDiscover(t *testing.T, origin string) (mpath, co string) {
	t.Helper()
	mpath, _ = setup(t, manifest.PhaseRewritten)
	co = t.TempDir()
	writeFile(t, filepath.Join(co, "infra", "prod", "main.tf"), cloudTF("payments-core-prod"))
	writeFile(t, filepath.Join(co, "svc", "api", "main.tf"), cloudTF("api-prod"))
	writeFile(t, filepath.Join(co, "svc", "jobs", "main.tf"), cloudTF("jobs-prod"))
	git(t, co, "init", "-q")
	if origin != "" {
		git(t, co, "remote", "add", "origin", origin)
	}
	bk := filepath.Join(filepath.Dir(mpath), "backups")
	writeFile(t, filepath.Join(bk, "api-prod.tfstate"), string(stateDoc("L-api", 4, "a")))
	return mpath, co
}

func TestDiscoverAddsNewLeavesExisting(t *testing.T) {
	mpath, co := setupDiscover(t, "https://github.com/contoso/payments.git")
	before, _ := manifest.Load(mpath)
	bk := filepath.Join(filepath.Dir(mpath), "backups")
	code, out, errs := run(t, "discover", "--manifest", mpath, "--repo", co, "--backups", bk)
	if code != 0 {
		t.Fatalf("exit %d\n%s%s", code, out, errs)
	}
	m, err := manifest.Load(mpath)
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Workspaces) != len(before.Workspaces)+2 {
		t.Fatalf("workspaces = %d\n%s", len(m.Workspaces), out)
	}
	if m.Workspaces[0].Status != before.Workspaces[0].Status {
		t.Fatal("existing workspace changed")
	}
	api := findWorkspace(m, "api-prod")
	jobs := findWorkspace(m, "jobs-prod")
	if api.Strategy != manifest.StrategyMove || api.StateSource != "backup://backups/api-prod.tfstate" ||
		api.Repo != "github.com/contoso/payments" || api.Path != "svc/api" || api.Status.Phase != manifest.PhaseDiscovered {
		t.Fatalf("api-prod = %+v", api)
	}
	if jobs.Strategy != manifest.StrategyReconstruct {
		t.Fatalf("jobs-prod = %+v", jobs)
	}
	if !strings.HasSuffix(api.Status.Evidence, "-discover.json") {
		t.Fatalf("evidence = %q", api.Status.Evidence)
	}
	if !strings.Contains(out, "payments-core-prod: already in manifest, unchanged") {
		t.Fatalf("output:\n%s", out)
	}
	// Re-run: nothing new.
	code, out, _ = run(t, "-o", "json", "discover", "--manifest", mpath, "--repo", co, "--backups", bk)
	var rep struct{ Added []string }
	if code != 0 || json.Unmarshal([]byte(out), &rep) != nil || len(rep.Added) != 0 {
		t.Fatalf("re-run: exit %d\n%s", code, out)
	}
}

func TestDiscoverDryRunChangesNothing(t *testing.T) {
	mpath, co := setupDiscover(t, "git@github.com:contoso/payments.git")
	before, _ := os.ReadFile(mpath)
	code, out, _ := run(t, "discover", "--dry-run", "--manifest", mpath, "--repo", co)
	after, _ := os.ReadFile(mpath)
	if code != 0 || string(before) != string(after) || !strings.Contains(out, "would add") {
		t.Fatalf("exit %d\n%s", code, out)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(mpath), "evidence")); !os.IsNotExist(err) {
		t.Fatal("dry run wrote evidence")
	}
}

// A token embedded in the origin URL must never reach the manifest,
// evidence or output.
func TestDiscoverStripsRemoteCredentials(t *testing.T) {
	mpath, co := setupDiscover(t, "https://x-access-token:"+leak+"@github.com/contoso/payments.git")
	code, out, errs := run(t, "discover", "--manifest", mpath, "--repo", co)
	if code != 0 {
		t.Fatalf("exit %d %s", code, errs)
	}
	mb, _ := os.ReadFile(mpath)
	m, _ := manifest.Load(mpath)
	eb, _ := os.ReadFile(filepath.Join(filepath.Dir(mpath), findWorkspace(m, "api-prod").Status.Evidence))
	for where, s := range map[string]string{"manifest": string(mb), "evidence": string(eb), "stdout": out, "stderr": errs} {
		if strings.Contains(s, leak) {
			t.Fatalf("%s leaks the token", where)
		}
	}
}

func TestDiscoverNeedsRepoIdentity(t *testing.T) {
	mpath, co := setupDiscover(t, "")
	if code, _, errs := run(t, "discover", "--manifest", mpath, "--repo", co); code != 1 || !strings.Contains(errs, "no origin remote") {
		t.Fatalf("exit %d %s", code, errs)
	}
	code, _, errs := run(t, "discover", "--manifest", mpath, "--repo", co+"=https://github.com/contoso/payments")
	if code != 0 {
		t.Fatalf("path=url: exit %d %s", code, errs)
	}
}

// ADR-0004 invariant 4: backup values never reach manifest, evidence or output.
func TestInvariant4_DiscoverDoesNotLeakBackupValues(t *testing.T) {
	mpath, co := setupDiscover(t, "https://github.com/contoso/payments.git")
	bk := filepath.Join(filepath.Dir(mpath), "backups")
	writeFile(t, filepath.Join(bk, "jobs-prod.tfstate"), `{"version":4,"terraform_version":"1.13.3","serial":1,"lineage":"L-jobs","outputs":{"pw":{"value":"`+leak+`","type":"string","sensitive":true}},"resources":[]}`)
	code, out, errs := run(t, "-o", "json", "discover", "--manifest", mpath, "--repo", co, "--backups", bk)
	if code != 0 {
		t.Fatalf("exit %d %s", code, errs)
	}
	mb, _ := os.ReadFile(mpath)
	m, _ := manifest.Load(mpath)
	eb, _ := os.ReadFile(filepath.Join(filepath.Dir(mpath), findWorkspace(m, "jobs-prod").Status.Evidence))
	for where, s := range map[string]string{"manifest": string(mb), "evidence": string(eb), "stdout": out} {
		if strings.Contains(s, leak) {
			t.Fatalf("%s leaks a backup value", where)
		}
	}
}

func TestDiscoverRefusesSubdirOfRepo(t *testing.T) {
	mpath, co := setupDiscover(t, "https://github.com/contoso/payments.git")
	sub := filepath.Join(co, "svc")
	if code, _, errs := run(t, "discover", "--manifest", mpath, "--repo", sub); code != 1 || !strings.Contains(errs, "not the root") {
		t.Fatalf("exit %d %s", code, errs)
	}
	if code, _, errs := run(t, "discover", "--manifest", mpath, "--repo", sub+"=https://github.com/contoso/payments"); code != 0 {
		t.Fatalf("explicit url: exit %d %s", code, errs)
	}
}

func TestDiscoverDryRunJSONShowsWorkspace(t *testing.T) {
	mpath, co := setupDiscover(t, "https://github.com/contoso/payments.git")
	code, out, _ := run(t, "-o", "json", "discover", "--dry-run", "--manifest", mpath, "--repo", co)
	var rep struct {
		Candidates []struct {
			Name      string
			Workspace struct{ Repo, Path, Container, Key string }
		}
	}
	if code != 0 || json.Unmarshal([]byte(out), &rep) != nil {
		t.Fatalf("exit %d\n%s", code, out)
	}
	for _, c := range rep.Candidates {
		if c.Name == "api-prod" && c.Workspace.Path == "svc/api" && c.Workspace.Repo == "github.com/contoso/payments" && c.Workspace.Container == "api-prod" {
			return
		}
	}
	t.Fatalf("api-prod workspace missing from JSON:\n%s", out)
}

func TestDiscoverExplicitBackup(t *testing.T) {
	mpath, co := setupDiscover(t, "https://github.com/contoso/payments.git")
	odd := filepath.Join(t.TempDir(), "sv-g4rqST72reoHMM5a.tfstate")
	writeFile(t, odd, string(stateDoc("L-jobs", 2, "a")))
	code, out, errs := run(t, "discover", "--manifest", mpath, "--repo", co, "--backup", "jobs-prod="+odd)
	if code != 0 {
		t.Fatalf("exit %d %s", code, errs)
	}
	m, _ := manifest.Load(mpath)
	if j := findWorkspace(m, "jobs-prod"); j.Strategy != manifest.StrategyMove || j.StateSource != "file://"+odd {
		t.Fatalf("jobs-prod = %+v\n%s", j, out)
	}
	if code, _, errs := run(t, "discover", "--manifest", mpath, "--repo", co, "--backup", "nofile"); code != 1 || !strings.Contains(errs, "<workspace>=<file>") {
		t.Fatalf("bad --backup: exit %d %s", code, errs)
	}
}

// Runs a real, unstamped binary: go test does not record a module version, so
// an in-process run cannot tell the two values apart.
func TestEvidenceRecordsReportedVersion(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "groundstate.exe")
	if out, err := exec.Command("go", "build", "-o", bin, "../../cmd/groundstate").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	want, err := exec.Command(bin, "--version").Output()
	if err != nil {
		t.Fatal(err)
	}
	mpath, co := setupDiscover(t, "https://github.com/contoso/payments.git")
	if out, err := exec.Command(bin, "discover", "--manifest", mpath, "--repo", co).CombinedOutput(); err != nil {
		t.Fatalf("discover: %v\n%s", err, out)
	}
	m, err := manifest.Load(mpath)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(filepath.Dir(mpath), findWorkspace(m, "api-prod").Status.Evidence))
	if err != nil {
		t.Fatal(err)
	}
	var ev DiscoverEvidence
	if err := json.Unmarshal(data, &ev); err != nil {
		t.Fatal(err)
	}
	if ev.Groundstate != strings.TrimSpace(string(want)) {
		t.Fatalf("evidence records %q, --version reports %q", ev.Groundstate, want)
	}
}
