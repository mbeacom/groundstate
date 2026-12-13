package reconstruct

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWriteNeverReplacesForeignFile(t *testing.T) {
	dir := t.TempDir()
	content := Render(Result{Matches: []Match{{Address: "azurerm_resource_group.app", ImportID: rgID("rg"), Rule: RuleName}}})
	changed, err := Write(dir, content)
	if err != nil || !changed {
		t.Fatalf("first write: %v %v", changed, err)
	}
	if changed, err := Write(dir, content); err != nil || changed {
		t.Fatalf("idempotent re-run: %v %v", changed, err)
	}
	p := filepath.Join(dir, ImportsFile)
	if err := os.WriteFile(p, []byte("import {\n  to = x.y\n  id = \"1\"\n}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Write(dir, content); !errors.Is(err, ErrNotOurs) {
		t.Fatalf("overwrote a hand-written file: %v", err)
	}
	if b, _ := os.ReadFile(p); strings.Contains(string(b), Marker) {
		t.Fatal("hand-written file was changed")
	}
}

func TestRenderEscapesImportID(t *testing.T) {
	out := string(Render(Result{Matches: []Match{{Address: "azurerm_key_vault.kv", ImportID: `/x/${evil}"`, Rule: RuleName}}}))
	if !strings.Contains(out, `id = "/x/$${evil}\""`) {
		t.Fatalf("import ID not escaped:\n%s", out)
	}
}
