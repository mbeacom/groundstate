package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mbeacom/groundstate/internal/manifest"
	"github.com/mbeacom/groundstate/internal/reconstruct"
)

const kvTF = rgTF + `
resource "azurerm_key_vault" "kv" {
  name                = var.kv_name
  resource_group_name = azurerm_resource_group.app.name
}

resource "random_password" "db" {
  length = 32
}
`

func kvLive() []reconstruct.Live {
	rg := "/subscriptions/" + testSub + "/resourceGroups/rg-app"
	return []reconstruct.Live{
		{ID: rg, Name: "rg-app"},
		{ID: rg + "/providers/Microsoft.KeyVault/vaults/kv1", Name: "kv1", ResourceGroup: "rg-app"},
	}
}

func commit(t *testing.T, co, msg string) {
	t.Helper()
	git(t, co, "add", "-A")
	git(t, co, "-c", "user.email=t@example.invalid", "-c", "user.name=t", "commit", "-qm", msg)
}

// The full loop: an inferred match blocks; the human uncomments it and
// excludes random_password; the re-run keeps the confirmation and finishes.
func TestReconstructConfirmAndExclude(t *testing.T) {
	mpath, co, w, fl := setupReconstruct(t, kvTF, []string{"rg-app"})
	fl.live = kvLive()
	args := []string{"reconstruct", "--manifest", mpath, "--checkout", co, "--workspace", w.Name, "--subscription", testSub}
	if code, out, errs := run(t, args...); code != 3 {
		t.Fatalf("first run: exit %d\n%s%s", code, out, errs)
	}
	p := filepath.Join(co, filepath.FromSlash(w.Path), reconstruct.ImportsFile)
	b, _ := os.ReadFile(p)
	var lines []string
	for _, l := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(l, "# import {") || strings.HasPrefix(l, "#   ") || l == "# }" {
			l = strings.TrimPrefix(l, "# ")
		}
		lines = append(lines, l)
	}
	if err := os.WriteFile(p, []byte(strings.Join(lines, "\n")), 0o644); err != nil {
		t.Fatal(err)
	}
	commit(t, co, "confirm kv")

	// Still blocked on random_password until it's excluded.
	if code, out, errs := run(t, args...); code != 3 || !strings.Contains(out+errs, "random_password.db") {
		t.Fatalf("second run: exit %d\n%s%s", code, out, errs)
	}
	commit(t, co, "rerun")
	m, _ := manifest.Load(mpath)
	m.Workspaces[0].Scope.Exclude = []string{"random_password.db"}
	if err := m.Save(mpath); err != nil {
		t.Fatal(err)
	}
	code, out, errs := run(t, args...)
	if code != 0 || !strings.Contains(out, "CONFIRMED") || !strings.Contains(out, "excluded random_password.db") {
		t.Fatalf("third run: exit %d\n%s%s", code, out, errs)
	}
	b, _ = os.ReadFile(p)
	if !strings.Contains(string(b), "# CONFIRMED") || strings.Contains(string(b), "# import {") || strings.Contains(string(b), "random_password") {
		t.Fatalf("imports file:\n%s", b)
	}
	m, _ = manifest.Load(mpath)
	// Unblocked, back where it was: reconstructed comes with --apply-imports.
	if m.Workspaces[0].Status.Phase != manifest.PhaseTargeted || m.Workspaces[0].Status.Reason != "" {
		t.Fatalf("phase = %s", m.Workspaces[0].Status.Phase)
	}
}

// The user's own import block resolves its address: groundstate neither
// emits a duplicate nor blocks on it.
func TestReconstructRespectsUserImports(t *testing.T) {
	mpath, co, w, fl := setupReconstruct(t, kvTF, []string{"rg-app"})
	fl.live = kvLive()
	kvID := fl.live[1].ID
	writeFile(t, filepath.Join(co, filepath.FromSlash(w.Path), "imports.tf"), `
import {
  to = azurerm_key_vault.kv
  id = "`+kvID+`"
}
`)
	m, _ := manifest.Load(mpath)
	m.Workspaces[0].Scope.Exclude = []string{"random_password.db"}
	if err := m.Save(mpath); err != nil {
		t.Fatal(err)
	}
	commit(t, co, "own imports")
	code, out, errs := run(t, "reconstruct", "--manifest", mpath, "--checkout", co, "--workspace", w.Name, "--subscription", testSub)
	if code != 0 || !strings.Contains(out, "resolved azurerm_key_vault.kv by your import at imports.tf:2") {
		t.Fatalf("exit %d\n%s%s", code, out, errs)
	}
	b, _ := os.ReadFile(filepath.Join(co, filepath.FromSlash(w.Path), reconstruct.ImportsFile))
	if strings.Contains(string(b), "azurerm_key_vault.kv") {
		t.Fatalf("duplicate import emitted:\n%s", b)
	}
	if strings.Contains(out, "orphan") && strings.Contains(out, "kv1") {
		t.Fatalf("user-claimed vault reported as orphan:\n%s", out)
	}
}

func TestValidateScopeExclude(t *testing.T) {
	mpath, _, _, _ := setupReconstruct(t, rgTF, []string{"rg-app"})
	m, _ := manifest.Load(mpath)
	m.Workspaces[0].Scope.Exclude = []string{"random_password.db"}
	if err := m.Validate(); err != nil {
		t.Fatal(err)
	}
	m.Workspaces[0].Scope.Exclude = []string{"not-an-address"}
	if err := m.Validate(); err == nil || !strings.Contains(err.Error(), "scope.exclude") {
		t.Fatalf("bad exclude entry: %v", err)
	}
}
