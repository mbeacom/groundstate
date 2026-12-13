package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mbeacom/groundstate/internal/manifest"
)

func TestSecretsInventoryValueFree(t *testing.T) {
	mpath, _ := setup(t, manifest.PhaseMoved)
	m, _ := manifest.Load(mpath)
	ws := m.Workspaces[0]
	co := t.TempDir()
	dir := filepath.Join(co, filepath.FromSlash(ws.Path))
	writeFile(t, filepath.Join(dir, "main.tf"), "variable \"db_password\" {\n  sensitive = true\n}\nvariable \"region\" {\n  default = \""+leak+"\"\n}\n")
	writeFile(t, filepath.Join(dir, "terraform.tfvars"), "db_password = \""+leak+"\"\n")
	// The manifest's backup:// source gets a state that carries the leak.
	ss, _ := manifest.ParseStateSource(ws.StateSource)
	writeFile(t, filepath.Join(filepath.Dir(mpath), filepath.FromSlash(ss.Ref)),
		`{"version":4,"terraform_version":"1.13.3","serial":1,"lineage":"L","outputs":{},"resources":[{"mode":"managed","type":"random_password","name":"p","instances":[{"attributes":{"result":"`+leak+`"},"sensitive_attributes":[[{"type":"get_attr","value":"result"}]]}]}]}`)
	before, _ := os.ReadFile(mpath)

	code, out, errs := run(t, "-o", "json", "secrets", "inventory", "--manifest", mpath, "--workspace", ws.Name, "--checkout", co)
	if code != 0 {
		t.Fatalf("exit %d %s", code, errs)
	}
	var reps []struct {
		Items []struct{ Name, Rotation string }
	}
	if err := json.Unmarshal([]byte(out), &reps); err != nil || len(reps) != 1 {
		t.Fatalf("%v\n%s", err, out)
	}
	names := map[string]string{}
	for _, it := range reps[0].Items {
		names[it.Name] = it.Rotation
	}
	if names["db_password"] != "rotate-at-source" || names["random_password.p"] != "rotate-in-terraform" {
		t.Fatalf("items = %v", names)
	}
	after, _ := os.ReadFile(mpath)
	if string(before) != string(after) {
		t.Fatal("secrets inventory changed the manifest")
	}
	evDir := filepath.Join(filepath.Dir(mpath), "evidence", ws.Name)
	entries, _ := os.ReadDir(evDir)
	var ev []byte
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), "-secrets.json") {
			ev, _ = os.ReadFile(filepath.Join(evDir, e.Name()))
		}
	}
	if ev == nil {
		t.Fatal("no secrets evidence")
	}
	code, table, _ := run(t, "secrets", "inventory", "--manifest", mpath, "--workspace", ws.Name, "--checkout", co)
	for where, s := range map[string]string{"json": out, "table": table, "stderr": errs, "evidence": string(ev)} {
		if strings.Contains(s, leak) {
			t.Fatalf("%s leaks a value", where)
		}
	}
	if code != 0 || !strings.Contains(table, "rotate-at-source") {
		t.Fatalf("table:\n%s", table)
	}
}
