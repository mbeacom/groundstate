package discover

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mbeacom/groundstate/internal/manifest"
	"github.com/mbeacom/groundstate/internal/rewrite"
)

func write(t *testing.T, p, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func cloud(ws string) string {
	return "terraform {\n  cloud {\n    organization = \"contoso\"\n    workspaces {\n      name = \"" + ws + "\"\n    }\n  }\n}\n"
}

func stateDoc(lineage string, serial int, tfv string, res ...string) string {
	rs := []any{}
	for _, r := range res {
		rs = append(rs, map[string]any{"mode": "managed", "type": "terraform_data", "name": r, "instances": []any{}})
	}
	b, _ := json.Marshal(map[string]any{"version": 4, "terraform_version": tfv, "serial": serial, "lineage": lineage, "outputs": map[string]any{}, "resources": rs})
	return string(b)
}

func TestScanRepo(t *testing.T) {
	co := t.TempDir()
	write(t, filepath.Join(co, "infra", "prod", "main.tf"), cloud("payments-prod"))
	write(t, filepath.Join(co, "infra", "dev", "main.tf"), cloud("payments-dev"))
	write(t, filepath.Join(co, "infra", "multi", "main.tf"), "terraform {\n  backend \"remote\" {\n    organization = \"contoso\"\n    workspaces {\n      prefix = \"p-\"\n    }\n  }\n}\n")
	write(t, filepath.Join(co, "infra", "s3", "main.tf"), "terraform {\n  backend \"s3\" {}\n}\n")
	write(t, filepath.Join(co, "modules", "net", "main.tf"), "resource \"terraform_data\" \"a\" {}\n")
	write(t, filepath.Join(co, ".terraform", "modules", "x", "main.tf"), cloud("ignored"))

	configs, skipped, err := ScanRepo(co, "github.com/contoso/payments")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, c := range configs {
		got = append(got, c.Path+"="+c.Binding.Workspace)
	}
	if strings.Join(got, ",") != "infra/dev=payments-dev,infra/prod=payments-prod" {
		t.Fatalf("configs = %v", got)
	}
	if len(skipped) != 2 {
		t.Fatalf("skipped = %+v", skipped)
	}
}

func TestBuild(t *testing.T) {
	root := t.TempDir() // manifest dir
	bk := filepath.Join(root, "backups")
	enc, _ := os.ReadFile(filepath.Join("..", "state", "testdata", "opentofu_encrypted_state.json"))
	write(t, filepath.Join(bk, "move-me.2026-12-01.tfstate"), stateDoc("L1", 3, "1.13.3", "a"))
	write(t, filepath.Join(bk, "move-me.2026-12-10.tfstate"), stateDoc("L1", 7, "1.13.3", "a", "b"))
	write(t, filepath.Join(bk, "split.a.tfstate"), stateDoc("L2", 1, "1.13.3", "a"))
	write(t, filepath.Join(bk, "split.b.tfstate"), stateDoc("L3", 5, "1.13.3", "a"))
	write(t, filepath.Join(bk, "tie.a.tfstate"), stateDoc("L4", 2, "1.13.3", "a"))
	write(t, filepath.Join(bk, "tie.b.tfstate"), stateDoc("L4", 2, "1.13.3", "z"))
	write(t, filepath.Join(bk, "locked.tfstate"), string(enc))
	write(t, filepath.Join(bk, "junk.tfstate"), "not json")
	write(t, filepath.Join(bk, "newer.tfstate"), stateDoc("L5", 1, "1.14.0", "a"))
	write(t, filepath.Join(bk, "copy-a.tfstate"), stateDoc("L6", 1, "1.13.3", "a"))
	write(t, filepath.Join(bk, "copy-b.tfstate"), stateDoc("L6", 1, "1.13.3", "a"))
	write(t, filepath.Join(bk, "orphan.tfstate"), stateDoc("L7", 1, "1.13.3", "a"))
	write(t, filepath.Join(bk, "-bad.tfstate"), "{}")

	backups, skipped, err := ScanBackups(bk)
	if err != nil {
		t.Fatal(err)
	}
	if len(skipped) != 0 {
		t.Fatalf("skipped backups = %+v", skipped)
	}
	var configs []Config
	for _, ws := range []string{"move-me", "split", "tie", "locked", "junk", "newer", "copy-a", "copy-b", "no-backup"} {
		configs = append(configs, Config{Repo: "github.com/contoso/r", Path: "infra/" + ws, Binding: binding(ws)})
	}
	r := Build(configs, backups, root, "1.13.3", nil)
	byName := map[string]Candidate{}
	for _, c := range r.Candidates {
		byName[c.Name] = c
	}
	expect := map[string]struct {
		strategy manifest.Strategy
		warn     string
	}{
		"move-me":   {manifest.StrategyMove, "highest serial (7)"},
		"split":     {manifest.StrategyDefer, "disagree on lineage"},
		"tie":       {manifest.StrategyDefer, "serial 2 with different content"},
		"locked":    {manifest.StrategyDefer, "decrypt it outside groundstate"},
		"junk":      {manifest.StrategyDefer, "not a usable state file"},
		"newer":     {manifest.StrategyMove, "newer than the pinned engine"},
		"copy-a":    {manifest.StrategyMove, "shared with copy-a, copy-b"},
		"copy-b":    {manifest.StrategyMove, "shared with copy-a, copy-b"},
		"no-backup": {manifest.StrategyReconstruct, "reconstructed"},
	}
	for name, e := range expect {
		c, ok := byName[name]
		if !ok {
			t.Fatalf("%s missing", name)
		}
		if c.Strategy != e.strategy || !strings.Contains(strings.Join(c.Warnings, "|"), e.warn) {
			t.Errorf("%s: strategy %s warnings %v", name, c.Strategy, c.Warnings)
		}
	}
	mm := byName["move-me"].Workspace
	if mm.StateSource != "backup://backups/move-me.2026-12-10.tfstate" || mm.Container != "move-me" || mm.Key != DefaultKey || mm.Status.Phase != manifest.PhaseDiscovered {
		t.Fatalf("move-me workspace = %+v", mm)
	}
	if len(r.Orphans) != 2 || !strings.HasSuffix(r.Orphans[1], "orphan.tfstate") {
		t.Fatalf("orphans = %v", r.Orphans)
	}
	// Every candidate must be a valid manifest workspace.
	m := validBase(t)
	for _, c := range r.Candidates {
		m.Workspaces = append(m.Workspaces, c.Workspace)
	}
	if err := m.Validate(); err != nil {
		t.Fatalf("candidates do not validate: %v", err)
	}
}

func TestBuildFileSourceOutsideManifestDir(t *testing.T) {
	elsewhere := t.TempDir()
	write(t, filepath.Join(elsewhere, "ws.tfstate"), stateDoc("L", 1, "1.13.3", "a"))
	backups, _, _ := ScanBackups(elsewhere)
	r := Build([]Config{{Repo: "github.com/c/r", Path: "x", Binding: binding("ws")}}, backups, t.TempDir(), "1.13.3", nil)
	if got := r.Candidates[0].Workspace.StateSource; !strings.HasPrefix(got, "file:///") {
		t.Fatalf("stateSource = %q", got)
	}
}

// ADR-0004 invariant 4: the report carries no state values.
func TestInvariant4_ReportHasNoStateValues(t *testing.T) {
	const marker = "hunter2-SUPER-SECRET"
	root := t.TempDir()
	doc := `{"version":4,"terraform_version":"1.13.3","serial":1,"lineage":"L","outputs":{"pw":{"value":"` + marker + `","type":"string","sensitive":true}},"resources":[{"mode":"managed","type":"terraform_data","name":"a","instances":[{"attributes":{"input":"` + marker + `"}}]}]}`
	write(t, filepath.Join(root, "ws.tfstate"), doc)
	backups, _, _ := ScanBackups(root)
	r := Build([]Config{{Repo: "github.com/c/r", Path: "x", Binding: binding("ws")}}, backups, root, "1.13.3", nil)
	b, _ := json.Marshal(r)
	if strings.Contains(string(b), marker) {
		t.Fatalf("report leaks state values: %s", b)
	}
}

func TestDuplicateBindingSkipsBoth(t *testing.T) {
	r := Build([]Config{
		{Repo: "github.com/c/r", Path: "a", Binding: binding("ws")},
		{Repo: "github.com/c/r", Path: "b", Binding: binding("ws")},
	}, nil, t.TempDir(), "1.13.3", nil)
	if len(r.Candidates) != 0 || len(r.Skipped) != 2 {
		t.Fatalf("%+v", r)
	}
}

func TestNormalizeRemote(t *testing.T) {
	ok := map[string]string{
		"https://github.com/contoso/payments.git":                "github.com/contoso/payments",
		"https://x-access-token:ghp_SECRET@github.com/contoso/p": "github.com/contoso/p",
		"git@github.com:contoso/payments.git":                    "github.com/contoso/payments",
		"ssh://git@ssh.dev.azure.com/v3/contoso/proj/repo":       "ssh.dev.azure.com/v3/contoso/proj/repo",
		"https://contoso@dev.azure.com/contoso/proj/_git/repo":   "dev.azure.com/contoso/proj/_git/repo",
		"https://GitHub.com/Contoso/Payments/":                   "github.com/Contoso/Payments",
	}
	for in, want := range ok {
		got, err := NormalizeRemote(in)
		if err != nil || got != want {
			t.Errorf("NormalizeRemote(%q) = %q, %v; want %q", in, got, err, want)
		}
		if strings.Contains(got, "SECRET") || strings.Contains(got, "@") {
			t.Errorf("credentials survive: %q", got)
		}
	}
	for _, bad := range []string{"", "/local/path", "relative/path"} {
		if _, err := NormalizeRemote(bad); err == nil {
			t.Errorf("NormalizeRemote(%q) accepted", bad)
		}
	}
}

func TestContainerName(t *testing.T) {
	for in, want := range map[string]string{
		"payments-core-prod":    "payments-core-prod",
		"Payments_Core__Prod":   "payments-core-prod",
		"ab":                    "ab-tf",
		"_x_":                   "x-tf",
		strings.Repeat("a", 90): strings.Repeat("a", 63),
	} {
		if got := containerName(in); got != want {
			t.Errorf("containerName(%q) = %q, want %q", in, got, want)
		}
	}
}

func validBase(t *testing.T) *manifest.Manifest {
	t.Helper()
	m, err := manifest.Load(filepath.Join("..", "manifest", "testdata", "valid.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	m.Source = manifest.Source{Type: manifest.SourceOffline}
	m.Workspaces = nil
	return m
}

func binding(ws string) rewrite.Binding {
	return rewrite.Binding{Kind: "cloud", Organization: "contoso", Workspace: ws}
}

func TestScanRepoRootAndUnreadableConfig(t *testing.T) {
	co := t.TempDir()
	write(t, filepath.Join(co, "main.tf"), cloud("root-ws"))
	write(t, filepath.Join(co, "j", "main.tf.json"), `{"terraform":{"cloud":{}}}`)
	write(t, filepath.Join(co, "o", "main.tf"), cloud("o-ws"))
	write(t, filepath.Join(co, "o", "override.tofu"), "terraform {}\n")
	configs, skipped, err := ScanRepo(co, "github.com/c/r")
	if err != nil {
		t.Fatal(err)
	}
	if len(configs) != 1 || configs[0].Path != "" || configs[0].Binding.Workspace != "root-ws" {
		t.Fatalf("configs = %+v", configs)
	}
	if len(skipped) != 2 {
		t.Fatalf("skipped = %+v", skipped)
	}
}

func TestBuildSkipsBlobCollisions(t *testing.T) {
	existing := []manifest.Workspace{{Name: "other", Strategy: manifest.StrategyMove, Container: "a-b", Key: DefaultKey}}
	r := Build([]Config{
		{Repo: "github.com/c/r", Path: "x", Binding: binding("a_b")},   // collides with existing
		{Repo: "github.com/c/r", Path: "y", Binding: binding("c-d")},   // collides with C-D, which sorts first
		{Repo: "github.com/c/r", Path: "z", Binding: binding("C-D")},   // names are processed in byte order: wins
		{Repo: "github.com/c/r", Path: "w", Binding: binding("other")}, // same name: not a collision
	}, nil, t.TempDir(), "1.13.3", existing)
	var names []string
	for _, c := range r.Candidates {
		names = append(names, c.Name)
	}
	if strings.Join(names, ",") != "C-D,other" || len(r.Skipped) != 2 {
		t.Fatalf("candidates %v skipped %+v", names, r.Skipped)
	}
}

func fixture(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "state", "testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// Layouts real backups arrive in, and formats that look like state but aren't.
func TestScanBackupsLayoutsAndFormats(t *testing.T) {
	bk := t.TempDir()
	write(t, filepath.Join(bk, "flat-ws.tfstate"), stateDoc("L1", 1, "1.13.3", "a"))
	write(t, filepath.Join(bk, "dir-ws", "sv-g4rqST72reoHMM5a.tfstate"), stateDoc("L2", 9, "1.13.3", "a"))
	write(t, filepath.Join(bk, "dated-ws", "2026-12-01", "terraform.tfstate"), stateDoc("L3", 2, "1.13.3", "a"))
	write(t, filepath.Join(bk, "local-ws", "terraform.tfstate.backup"), stateDoc("L4", 4, "1.13.3", "a"))
	write(t, filepath.Join(bk, "pull-ws.json"), stateDoc("L5", 3, "1.13.3", "a"))
	write(t, filepath.Join(bk, "err-ws", "errored.tfstate"), stateDoc("L6", 5, "1.13.3", "a"))
	for _, eng := range []string{"terraform", "tofu"} {
		write(t, filepath.Join(bk, "json-"+eng, "state.json"), fixture(t, eng+"_show_json.json"))
		write(t, filepath.Join(bk, "cfg-"+eng, ".terraform", "terraform.tfstate"), fixture(t, eng+"_backend_config.json"))
	}
	write(t, filepath.Join(bk, "api-ws", "sv-abc.json"), `{"data":{"id":"sv-abc","type":"state-versions","attributes":{"hosted-state-download-url":"https://archivist.example.invalid/v1/object/SIGNED"}}}`)
	write(t, filepath.Join(bk, "pkg", "package.json"), `{"name":"x"}`)
	write(t, filepath.Join(bk, "dir-ws", ".terraform", "providers", "p", "big.json"), stateDoc("L9", 1, "1.13.3"))
	write(t, filepath.Join(bk, "nameless", "terraform.tfstate"), stateDoc("L7", 1, "1.13.3", "a"))

	backups, skipped, err := ScanBackups(bk)
	if err != nil {
		t.Fatal(err)
	}
	if len(skipped) != 3 { // two backend records, one API response
		t.Fatalf("skipped = %+v", skipped)
	}
	for _, s := range skipped {
		if strings.Contains(s.Reason, "SIGNED") || strings.Contains(s.What, "SIGNED") {
			t.Fatal("API response content leaked")
		}
	}
	var cfgs []Config
	for _, ws := range []string{"flat-ws", "dir-ws", "dated-ws", "local-ws", "pull-ws", "err-ws", "json-terraform", "json-tofu"} {
		cfgs = append(cfgs, Config{Repo: "github.com/c/r", Path: ws, Binding: binding(ws)})
	}
	r := Build(cfgs, backups, t.TempDir(), "1.13.3", nil)
	got := map[string]Candidate{}
	for _, c := range r.Candidates {
		got[c.Name] = c
	}
	for ws, serial := range map[string]uint64{"flat-ws": 1, "dir-ws": 9, "dated-ws": 2, "local-ws": 4, "pull-ws": 3, "err-ws": 5} {
		c := got[ws]
		if c.Strategy != manifest.StrategyMove || c.Backup == nil || c.Backup.Snapshot.Serial != serial {
			t.Errorf("%s: %+v", ws, c)
		}
	}
	if !strings.Contains(strings.Join(got["err-ws"].Warnings, "|"), "could not save state") {
		t.Errorf("err-ws warnings: %v", got["err-ws"].Warnings)
	}
	for _, ws := range []string{"json-terraform", "json-tofu"} {
		if c := got[ws]; c.Strategy != manifest.StrategyReconstruct || !strings.Contains(strings.Join(c.Warnings, "|"), "hosted-state-download-url") {
			t.Errorf("%s: %s %v", ws, c.Strategy, c.Warnings)
		}
	}
	if len(r.Orphans) != 1 || !strings.Contains(r.Orphans[0], "nameless") {
		t.Fatalf("orphans = %v", r.Orphans)
	}
}

func TestCandidateNames(t *testing.T) {
	for rel, want := range map[string]string{
		"ws.tfstate":                               "ws",
		"ws.2026-12-01.tfstate":                    "ws",
		"a/ws/terraform.tfstate":                   "ws,a",
		"ws/sv-g4rqST72reoHMM5a.tfstate":           "ws",
		"terraform.tfstate.d/ws/terraform.tfstate": "ws",
		"errored.tfstate":                          "",
		"x/state.json":                             "x",
	} {
		if got := strings.Join(candidateNames(filepath.FromSlash(rel)), ","); got != want {
			t.Errorf("candidateNames(%q) = %q, want %q", rel, got, want)
		}
	}
}
