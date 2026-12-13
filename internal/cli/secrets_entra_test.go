package cli

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mbeacom/groundstate/internal/entra"
	"github.com/mbeacom/groundstate/internal/manifest"
)

type cliFakeDir []entra.App

func (f cliFakeDir) Applications(context.Context) ([]entra.App, error) { return f, nil }

func TestSecretsEntraReportsHCPTrust(t *testing.T) {
	mpath, _ := setup(t, manifest.PhaseMoved)
	m, _ := manifest.Load(mpath)
	before, _ := os.ReadFile(mpath)
	var gotSub []string
	old := entraFactory
	t.Cleanup(func() { entraFactory = old })
	entraFactory = func(subs []string) (entra.Directory, []entra.Identities, error) {
		gotSub = subs
		return cliFakeDir{{AppID: "a1", DisplayName: "tf", FICs: []entra.FIC{{Name: "hcp", Issuer: entra.HCPIssuer,
			Subject: "organization:o:project:p:workspace:" + m.Workspaces[0].Name + ":run_phase:apply"}}}}, nil, nil
	}
	code, out, errs := run(t, "-o", "json", "secrets", "entra", "--manifest", mpath)
	if code != 0 {
		t.Fatalf("exit %d %s", code, errs)
	}
	var r entra.Report
	if err := json.Unmarshal([]byte(out), &r); err != nil || len(r.Trusts) != 1 || r.Trusts[0].Workspaces[0] != m.Workspaces[0].Name {
		t.Fatalf("%v\n%s", err, out)
	}
	if len(gotSub) != 1 || gotSub[0] != m.Target.Backend.SubscriptionID {
		t.Fatalf("subscription = %q", gotSub)
	}
	after, _ := os.ReadFile(mpath)
	if string(before) != string(after) {
		t.Fatal("manifest changed")
	}
	ev, _ := filepath.Glob(filepath.Join(filepath.Dir(mpath), "evidence", "_tenant", "*-entra.json"))
	if len(ev) != 1 {
		t.Fatalf("evidence = %v", ev)
	}
	code, out, _ = run(t, "secrets", "entra", "--manifest", mpath, "--no-managed-identities")
	if code != 0 || !strings.Contains(out, "TRUST app \"tf\"") || len(gotSub) != 0 || !strings.Contains(out, "INCOMPLETE: managed identities were not scanned") {
		t.Fatalf("table (sub %q):\n%s", gotSub, out)
	}
}
