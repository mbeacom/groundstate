package rewrite

import (
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mbeacom/groundstate/internal/target/azure"
)

var update = flag.Bool("update", false, "rewrite golden files")

var cfg = azure.BackendConfig{StorageAccount: "stplatformtfstate", Container: "payments", Key: "prod.terraform.tfstate"}

// copyIn copies testdata/<name>/in into a temp dir.
func copyIn(t *testing.T, name string) string {
	t.Helper()
	dst := t.TempDir()
	src := filepath.Join("testdata", name, "in")
	entries, err := os.ReadDir(src)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		b, _ := os.ReadFile(filepath.Join(src, e.Name()))
		if err := os.WriteFile(filepath.Join(dst, e.Name()), b, 0o640); err != nil {
			t.Fatal(err)
		}
	}
	return dst
}

func TestGolden(t *testing.T) {
	tests := []struct {
		name     string
		outcome  Outcome
		reason   string
		files    []string // changed or created
		warnings int
	}{
		{"cloud_block", OutcomeRewrite, "replaced cloud", []string{"main.tf"}, 1}, // the kept "HCP Terraform workspace binding." comment
		{"remote_backend", OutcomeRewrite, `replaced backend "remote"`, []string{"backend.tf"}, 0},
		{"vcs_driven", OutcomeRewrite, "added backend", []string{"versions.tf"}, 0},
		{"no_terraform_block", OutcomeRewrite, "created backend.tf", []string{"backend.tf"}, 0},
		{"remote_state_warning", OutcomeRewrite, "replaced cloud", []string{"main.tf"}, 3}, // +1: binds "app"
		{"remote_prefix", OutcomeBlocked, "prefix/tags", nil, 0},
		{"cloud_tags", OutcomeBlocked, "prefix/tags", nil, 0},
		{"cloud_no_workspaces", OutcomeBlocked, "TF_WORKSPACE", nil, 0},
		{"tofu_file", OutcomeBlocked, "OpenTofu-specific", nil, 0},
		{"already_rewritten", OutcomeNoop, "already uses", nil, 0},
		{"azurerm_mismatch", OutcomeBlocked, "does not match", nil, 0},
		{"s3_backend", OutcomeBlocked, `backend "s3"`, nil, 0},
		{"two_bindings", OutcomeBlocked, "2 cloud/backend blocks", nil, 0},
		{"tf_json", OutcomeBlocked, "JSON configuration", nil, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := copyIn(t, tt.name)
			before := snapshot(t, dir)
			r, err := Plan(dir, cfg, "payments-core-prod")
			if err != nil {
				t.Fatal(err)
			}
			if r.Outcome != tt.outcome || !strings.Contains(r.Reason, tt.reason) || len(r.Warnings) != tt.warnings {
				t.Fatalf("result = %+v", r)
			}
			var got []string
			for _, f := range r.Files {
				got = append(got, f.Path)
			}
			if strings.Join(got, ",") != strings.Join(tt.files, ",") {
				t.Fatalf("files = %v, want %v", got, tt.files)
			}
			if snapshot(t, dir) != before {
				t.Fatal("Plan wrote to disk")
			}
			if err := Apply(dir, r); err != nil {
				t.Fatal(err)
			}
			if tt.outcome != OutcomeRewrite && snapshot(t, dir) != before {
				t.Fatal("non-rewrite outcome changed files")
			}
			for _, rel := range tt.files {
				gotB, _ := os.ReadFile(filepath.Join(dir, rel))
				golden := filepath.Join("testdata", tt.name, "want", rel)
				if *update {
					if err := os.MkdirAll(filepath.Dir(golden), 0o755); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(golden, gotB, 0o644); err != nil {
						t.Fatal(err)
					}
				}
				want, err := os.ReadFile(golden)
				if err != nil {
					t.Fatal(err)
				}
				if string(gotB) != string(want) {
					t.Fatalf("%s:\n%s\nwant:\n%s", rel, gotB, want)
				}
			}
			// Idempotent: planning again after Apply is a no-op.
			if tt.outcome == OutcomeRewrite {
				again, err := Plan(dir, cfg, "payments-core-prod")
				if err != nil || again.Outcome != OutcomeNoop {
					t.Fatalf("second plan: %+v %v", again, err)
				}
			}
		})
	}
}

func TestApplyKeepsModeAndLeavesNoTempFiles(t *testing.T) {
	dir := copyIn(t, "cloud_block")
	r, _ := Plan(dir, cfg, "payments-core-prod")
	if err := Apply(dir, r); err != nil {
		t.Fatal(err)
	}
	fi, _ := os.Stat(filepath.Join(dir, "main.tf"))
	if fi.Mode().Perm() != 0o640 {
		t.Fatalf("mode = %v", fi.Mode().Perm())
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".groundstate-rewrite-") {
			t.Fatalf("temp file left: %s", e.Name())
		}
	}
}

// Names with quotes or interpolation syntax stay inert strings.
func TestRewriteEscapesValues(t *testing.T) {
	dir := copyIn(t, "cloud_block")
	r, err := Plan(dir, azure.BackendConfig{StorageAccount: "a", Container: "b", Key: `k"${file("/etc/passwd")}`}, "payments-core-prod")
	if err != nil || r.Outcome != OutcomeRewrite {
		t.Fatalf("%+v %v", r, err)
	}
	if !strings.Contains(string(r.Contents("main.tf")), `"k\"$${file(\"/etc/passwd\")}"`) {
		t.Fatalf("not escaped:\n%s", r.Contents("main.tf"))
	}
}

func snapshot(t *testing.T, dir string) string {
	t.Helper()
	var b strings.Builder
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		c, _ := os.ReadFile(filepath.Join(dir, e.Name()))
		b.WriteString(e.Name() + "\x00" + string(c) + "\x00")
	}
	return b.String()
}

func TestSymlinkedConfigBlocks(t *testing.T) {
	dir := copyIn(t, "cloud_block")
	other := t.TempDir()
	os.WriteFile(filepath.Join(other, "real.tf"), []byte("terraform {}\n"), 0o644)
	if err := os.Symlink(filepath.Join(other, "real.tf"), filepath.Join(dir, "linked.tf")); err != nil {
		t.Fatal(err)
	}
	r, err := Plan(dir, cfg, "payments-core-prod")
	if err != nil || r.Outcome != OutcomeBlocked || !strings.Contains(r.Reason, "symlink") {
		t.Fatalf("%+v %v", r, err)
	}
}

// ADR-0004 invariant 4: values inside the replaced block (a token, say) are
// dropped from the file and never appear in the result, which is evidence.
func TestInvariant4_ReplacedBlockValuesNotInResult(t *testing.T) {
	const marker = "hunter2-SUPER-SECRET"
	dir := t.TempDir()
	src := "terraform {\n  cloud {\n    organization = \"contoso\"\n    token        = \"" + marker + "\"\n    workspaces {\n      name = \"payments-core-prod\"\n    }\n  }\n}\n"
	os.WriteFile(filepath.Join(dir, "main.tf"), []byte(src), 0o644)
	r, err := Plan(dir, cfg, "payments-core-prod")
	if err != nil || r.Outcome != OutcomeRewrite {
		t.Fatalf("%+v %v", r, err)
	}
	b, _ := json.Marshal(r)
	if strings.Contains(string(b), marker) || strings.Contains(string(r.Contents("main.tf")), marker) {
		t.Fatalf("marker survives: %s", b)
	}
}

func TestFindBinding(t *testing.T) {
	tests := map[string]Binding{
		"cloud_block":         {Kind: "cloud", Organization: "contoso", Workspace: "payments-core-prod"},
		"remote_backend":      {Kind: "remote", Organization: "contoso", Workspace: "payments-core-prod"},
		"remote_prefix":       {Kind: "remote", Organization: "contoso", Problem: "the HCP binding uses workspaces prefix/tags, so one config serves several HCP workspaces; split them by hand"},
		"cloud_no_workspaces": {Kind: "cloud", Organization: "contoso", Problem: "the HCP binding has no workspaces block; the workspace is chosen at run time (TF_WORKSPACE)"},
		"vcs_driven":          {},
		"already_rewritten":   {Kind: "azurerm"},
		"two_bindings":        {Kind: "remote", Problem: "several cloud/backend blocks"},
	}
	for name, want := range tests {
		t.Run(name, func(t *testing.T) {
			got, err := FindBinding(filepath.Join("testdata", name, "in"))
			if err != nil || got != want {
				t.Fatalf("got %+v, %v\nwant %+v", got, err, want)
			}
		})
	}
}

func TestStaleComments(t *testing.T) {
	src := []byte(`# State lives in HCP Terraform.
terraform {
  // see app.terraform.io/app/contoso
  /* Terraform Cloud
     binding */
  required_version = ">= 1.5" # pinned
}
# reads tfe_outputs elsewhere; tfcx is unrelated
data "tfe_outputs" "x" {}
locals { note = "HCP" } # a string, not a comment, mentions it
# TFE hostname: tfe.example.com
`)
	got := staleComments("main.tf", src)
	want := []string{"main.tf:1:", "main.tf:3:", "main.tf:4:", "main.tf:11:"}
	if len(got) != len(want) {
		t.Fatalf("got %d warnings %q, want lines %v", len(got), got, want)
	}
	for i, w := range got {
		if !strings.HasPrefix(w, want[i]) {
			t.Errorf("warning %d = %q, want prefix %q", i, w, want[i])
		}
		// Evidence is value-free: the comment text is never quoted.
		for _, leak := range []string{"State lives", "contoso", "binding */", "example.com"} {
			if strings.Contains(w, leak) {
				t.Errorf("warning %q quotes the comment (%q)", w, leak)
			}
		}
	}
}
