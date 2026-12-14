package reconstruct

import (
	"strings"
	"testing"

	"github.com/mbeacom/groundstate/internal/config"
)

func TestMatchWithExclusions(t *testing.T) {
	cfg := config.Resources{Blocks: []config.ResourceBlock{
		blk("random_password", "db", config.Instance{}),
		blk("azurerm_key_vault", "kv", config.Instance{Name: "kv1", ResourceGroup: "rg-a"}),
		{Type: "azurerm_subnet", Label: "dyn", Unexpanded: "for_each is not a literal"},
		blk("azurerm_user_assigned_identity", "id",
			config.Instance{Address: "azurerm_user_assigned_identity.id[0]", Name: "mi-0", ResourceGroup: "rg-a"},
			config.Instance{Address: "azurerm_user_assigned_identity.id[1]", Name: "mi-1", ResourceGroup: "rg-a"}),
	}}
	live := []Live{{ID: resID("rg-a", "Microsoft.ManagedIdentity/userAssignedIdentities", "mi-0"), Name: "mi-0", ResourceGroup: "rg-a"}}
	r := MatchWith(cfg, live, Aztft{}, Options{Exclude: []string{"random_password.db", "azurerm_key_vault.kv", "azurerm_subnet.dyn", "azurerm_user_assigned_identity.id[1]"}})
	var ex []string
	for _, x := range r.Excluded {
		ex = append(ex, x.Address)
	}
	if strings.Join(ex, ",") != "azurerm_key_vault.kv,azurerm_subnet.dyn,azurerm_user_assigned_identity.id[1],random_password.db" {
		t.Fatalf("excluded = %v", ex)
	}
	if len(r.Gaps)+len(r.Missing)+len(r.Ambiguous) != 0 || len(r.Matches) != 1 || r.Matches[0].Address != "azurerm_user_assigned_identity.id[0]" {
		t.Fatalf("%+v", r)
	}
	// A whole block excludes every instance.
	r = MatchWith(cfg, live, Aztft{}, Options{Exclude: []string{"azurerm_user_assigned_identity.id"}})
	n := 0
	for _, x := range r.Excluded {
		if strings.HasPrefix(x.Address, "azurerm_user_assigned_identity.id[") {
			n++
		}
	}
	if n != 2 {
		t.Fatalf("block exclusion = %+v", r.Excluded)
	}
	// Without exclusions the non-azurerm block is a gap and the missing ones count.
	r = MatchWith(cfg, live, Aztft{}, Options{})
	if len(r.Excluded) != 0 || len(r.Gaps) == 0 {
		t.Fatalf("baseline: %+v", r)
	}
	if excluded("azurerm_user_assigned_identity.idx", []string{"azurerm_user_assigned_identity.id"}) {
		t.Fatal("label prefix excluded another block")
	}
}

func TestMatchWithUserImports(t *testing.T) {
	const kv = "Microsoft.KeyVault/vaults"
	kv1, kv2 := resID("rg-a", kv, "kv1"), resID("rg-a", kv, "kv2")
	cfg := config.Resources{Blocks: []config.ResourceBlock{
		blk("azurerm_key_vault", "mine", config.Instance{Name: "kv1", ResourceGroup: "rg-a"}),
		blk("azurerm_subnet", "s", config.Instance{Name: "s"}),
	}}
	live := []Live{{ID: kv1, Name: "kv1", ResourceGroup: "rg-a"}, {ID: kv2, Name: "kv2", ResourceGroup: "rg-a"}}
	user := []config.Import{
		{To: "azurerm_key_vault.mine", ID: kv2, File: "mine.tf", Line: 1},     // disagrees with the name match
		{To: "azurerm_subnet.s", ID: "/sub/s", File: "mine.tf", Line: 5},      // not listable: resolved anyway
		{To: "azurerm_key_vault.nowhere", ID: "/x", File: "mine.tf", Line: 9}, // not in config
	}
	r := MatchWith(cfg, live, Aztft{}, Options{UserImports: user})
	if len(r.Matches) != 0 || len(r.Resolved) != 2 || len(r.Missing) != 0 {
		t.Fatalf("matches %+v resolved %+v missing %+v", r.Matches, r.Resolved, r.Missing)
	}
	if r.Resolved[0].Address != "azurerm_key_vault.mine" || !strings.Contains(r.Resolved[0].Note, "reconstruct matched") {
		t.Fatalf("conflict not reported: %+v", r.Resolved[0])
	}
	// The user's ID is claimed: kv2 is not an orphan.
	for _, o := range r.Orphans {
		if strings.EqualFold(o.ID, kv2) {
			t.Fatal("user-claimed ID reported as orphan")
		}
	}
	if !strings.Contains(strings.Join(r.Warnings, "\n"), "azurerm_key_vault.nowhere") || len(r.Incomplete) != 0 {
		t.Fatalf("import for an unknown address not warned: %v / %v", r.Warnings, r.Incomplete)
	}

	// A user-claimed ID can't be taken by another address.
	cfg2 := config.Resources{Blocks: []config.ResourceBlock{blk("azurerm_key_vault", "other", config.Instance{Name: "kv2"})}}
	r = MatchWith(cfg2, live, Aztft{}, Options{UserImports: []config.Import{{To: "azurerm_key_vault.mine", ID: kv2, File: "m.tf"}}})
	for _, m := range r.Matches {
		if strings.EqualFold(m.ID, kv2) {
			t.Fatalf("claimed ID matched again: %+v", r.Matches)
		}
	}
}

func TestMatchWithConfirmed(t *testing.T) {
	const kv = "Microsoft.KeyVault/vaults"
	cfg := config.Resources{Blocks: []config.ResourceBlock{blk("azurerm_key_vault", "kv", config.Instance{})}}
	live := []Live{{ID: resID("rg-a", kv, "kv1"), Name: "kv1", ResourceGroup: "rg-a"}}
	r := MatchWith(cfg, live, Aztft{}, Options{})
	if len(r.Matches) != 1 || !r.Matches[0].Inferred || r.Matches[0].Confirmed {
		t.Fatalf("%+v", r.Matches)
	}
	imp := r.Matches[0].ImportID

	r = MatchWith(cfg, live, Aztft{}, Options{Confirmed: []config.Import{{To: "azurerm_key_vault.kv", ID: imp}}})
	if !r.Matches[0].Confirmed || r.Counts()["inferred"] != 0 || r.Counts()["confirmed"] != 1 {
		t.Fatalf("confirmation lost: %+v", r.Matches)
	}
	if out := string(Render(r)); !strings.Contains(out, "# CONFIRMED") || strings.Contains(out, "# import {") {
		t.Fatalf("confirmed import commented out:\n%s", out)
	}

	r = MatchWith(cfg, live, Aztft{}, Options{Confirmed: []config.Import{{To: "azurerm_key_vault.kv", ID: imp + "x"}}})
	if r.Matches[0].Confirmed || !strings.Contains(r.Matches[0].Note, "previously confirmed") {
		t.Fatalf("changed ID kept its confirmation: %+v", r.Matches)
	}
	if out := string(Render(r)); !strings.Contains(out, "# import {") {
		t.Fatalf("changed match not re-commented:\n%s", out)
	}
}

// Resolution and exclusion apply to every block shape, not just expanded
// azurerm instances.
func TestMatchWithBlockShapes(t *testing.T) {
	cfg := config.Resources{Blocks: []config.ResourceBlock{
		{Type: "azurerm_subnet", Label: "dyn", Unexpanded: "for_each is not a literal"},
		{Type: "azurerm_key_vault", Label: "kvs", Unexpanded: "for_each is not a literal"},
		blk("azuread_application", "app", config.Instance{}),
		blk("azurerm_user_assigned_identity", "ids",
			config.Instance{Address: `azurerm_user_assigned_identity.ids["a"]`, Name: "a"}, config.Instance{Address: `azurerm_user_assigned_identity.ids["b"]`, Name: "b"}),
		blk("random_password", "p",
			config.Instance{Address: "random_password.p[0]"}, config.Instance{Address: "random_password.p[1]"}),
	}}
	r := MatchWith(cfg, nil, Aztft{}, Options{
		UserImports: []config.Import{
			{To: "azurerm_subnet.dyn", ForEach: true, File: "i.tf", Line: 1},
			{To: "azurerm_user_assigned_identity.ids", ForEach: true, File: "i.tf", Line: 20},
			{To: "azuread_application.app", ID: "/applications/x", File: "i.tf", Line: 7},
			{To: `azurerm_key_vault.kvs["a"]`, ID: "/kv/a", File: "i.tf", Line: 12},
		},
		Exclude: []string{"random_password.p[0]", "azurerm_nope.x"},
	})
	var res, gaps, miss, ex []string
	for _, x := range r.Resolved {
		res = append(res, x.Address)
	}
	for _, x := range r.Gaps {
		gaps = append(gaps, x.Address)
	}
	for _, x := range r.Missing {
		miss = append(miss, x.Address+": "+x.Reason)
	}
	for _, x := range r.Excluded {
		ex = append(ex, x.Address)
	}
	if strings.Join(res, ",") != `azuread_application.app,azurerm_subnet.dyn,azurerm_user_assigned_identity.ids["a"],azurerm_user_assigned_identity.ids["b"]` {
		t.Errorf("resolved = %v", res)
	}
	if strings.Join(gaps, ",") != "random_password.p[1]" {
		t.Errorf("gaps = %v", gaps)
	}
	if strings.Join(ex, ",") != "random_password.p[0]" {
		t.Errorf("excluded = %v", ex)
	}
	// One key of an unexpanded block is known but can't prove the rest.
	if len(miss) != 1 || !strings.Contains(miss[0], "azurerm_key_vault.kvs") || !strings.Contains(miss[0], "cover 1 key") {
		t.Errorf("missing = %v", miss)
	}
	w := strings.Join(r.Warnings, "\n")
	if strings.Contains(w, "kvs") || !strings.Contains(w, "azurerm_nope.x") {
		t.Errorf("warnings = %v", r.Warnings)
	}
}

func TestConfirmations(t *testing.T) {
	const kv = "Microsoft.KeyVault/vaults"
	id := resID("rg-a", kv, "kv1")
	prev := Marker + "\n# header\n\n# rule: name\nimport {\n  to = azurerm_key_vault.strong\n  id = \"" + id + "\"\n}\n" +
		"\n# rule: unique-type\n" + inferredMarker + " confirm\nimport {\n  to = azurerm_key_vault.human\n  id = \"" + id + "\"\n}\n" +
		"\n# rule: unique-type\n" + confirmedMarker + " kept\nimport {\n  to = azurerm_key_vault.kept\n  id = \"" + id + "\"\n}\n" +
		"\n# rule: unique-type\n" + inferredMarker + " confirm\n# import {\n#   to = azurerm_key_vault.still\n#   id = \"" + id + "\"\n# }\n"
	got, err := Confirmations([]byte(prev))
	if err != nil {
		t.Fatal(err)
	}
	var to []string
	for _, c := range got {
		to = append(to, c.To)
	}
	if strings.Join(to, ",") != "azurerm_key_vault.human,azurerm_key_vault.kept" {
		t.Fatalf("confirmations = %v", to)
	}
	if got, _ := Confirmations([]byte(prev[len(Marker)+1:])); got != nil {
		t.Fatal("a file without the marker yielded confirmations")
	}
}

// A match that was strong last run and weakens to inferred is not a human
// confirmation, even with the same ID: it is commented out again.
func TestStrongThenInferredIsNotConfirmed(t *testing.T) {
	const kv = "Microsoft.KeyVault/vaults"
	id := resID("rg-a", kv, "kv1")
	strong := Result{Matches: []Match{{Address: "azurerm_key_vault.kv", Type: "azurerm_key_vault", ID: id, ImportID: id, Rule: RuleTag}}}
	conf, err := Confirmations(Render(strong))
	if err != nil || len(conf) != 0 {
		t.Fatalf("strong block read as a confirmation: %+v %v", conf, err)
	}
	cfg := config.Resources{Blocks: []config.ResourceBlock{blk("azurerm_key_vault", "kv", config.Instance{})}}
	r := MatchWith(cfg, []Live{{ID: id, Name: "kv1", ResourceGroup: "rg-a"}}, Aztft{}, Options{Confirmed: conf})
	if len(r.Matches) != 1 || !r.Matches[0].Inferred || r.Matches[0].Confirmed {
		t.Fatalf("%+v", r.Matches)
	}
}

// suffixMapper maps every ID to one exact type whose import ID differs
// from the live ID, as for azurerm types with composite import IDs.
type suffixMapper struct{ tf string }

func (s suffixMapper) Map(id string) ([]Candidate, error) {
	return []Candidate{{TFType: s.tf, ImportID: id + "|imp", Exact: true}}, nil
}

// A user import claims the live resource whether it names the live ID or
// the import ID: either way no other address may take it.
func TestUserImportClaimsLiveAndImportID(t *testing.T) {
	live := []Live{{ID: "/subscriptions/s/resourceGroups/rg/providers/P.X/things/a", Name: "a", ResourceGroup: "rg"}}
	cfg := config.Resources{Blocks: []config.ResourceBlock{blk("azurerm_thing", "other", config.Instance{Name: "a", ResourceGroup: "rg"})}}
	for _, id := range []string{live[0].ID, live[0].ID + "|imp"} {
		r := MatchWith(cfg, live, suffixMapper{"azurerm_thing"}, Options{UserImports: []config.Import{{To: "azurerm_thing.mine", ID: id, File: "m.tf"}}})
		if len(r.Matches) != 0 {
			t.Errorf("user import id %s: claimed resource matched again: %+v", id, r.Matches)
		}
	}
	r := MatchWith(cfg, live, suffixMapper{"azurerm_thing"}, Options{})
	if len(r.Matches) != 1 {
		t.Fatalf("baseline: %+v", r)
	}
}

// Confirmation is only for inferred matches: a strong match listed in
// Confirmed stays a plain match.
func TestConfirmedIgnoresStrongMatches(t *testing.T) {
	const kv = "Microsoft.KeyVault/vaults"
	id := resID("rg-a", kv, "kv1")
	cfg := config.Resources{Blocks: []config.ResourceBlock{blk("azurerm_key_vault", "kv", config.Instance{Name: "kv1", ResourceGroup: "rg-a"})}}
	r := MatchWith(cfg, []Live{{ID: id, Name: "kv1", ResourceGroup: "rg-a"}}, Aztft{}, Options{Confirmed: []config.Import{{To: "azurerm_key_vault.kv", ID: id}}})
	if len(r.Matches) != 1 || r.Matches[0].Inferred || r.Matches[0].Confirmed || r.Counts()["confirmed"] != 0 {
		t.Fatalf("%+v", r.Matches)
	}
}

func TestPendingWithState(t *testing.T) {
	r := Result{
		Matches: []Match{
			{Address: "azurerm_key_vault.a", ID: "/kv/a", ImportID: "/kv/a", Rule: RuleName},
			{Address: "azurerm_key_vault.b", ID: "/kv/b", ImportID: "/kv/b", Rule: RuleUniqueType, Inferred: true},
			{Address: "azurerm_key_vault.c", ID: "/kv/c", ImportID: "/kv/c", Rule: RuleName},
		},
		Gaps:     []Unmatched{{Address: "random_password.p"}, {Address: "random_password.q"}},
		Missing:  []Unmatched{{Address: "azurerm_subnet.dyn"}},
		Resolved: []Resolution{{Address: "azurerm_key_vault.mine", ID: "/kv/mine", At: "i.tf:1"}},
	}
	addrs := func(us []Unmatched) string {
		var s []string
		for _, u := range us {
			s = append(s, u.Address)
		}
		return strings.Join(s, ",")
	}
	if got := addrs(r.Pending(nil)); got != "azurerm_key_vault.b,azurerm_subnet.dyn,random_password.p,random_password.q" {
		t.Fatalf("no state: %s", got)
	}
	inState := map[string]string{
		"azurerm_key_vault.b":     "/KV/B", // case differs only: same resource
		"azurerm_key_vault.c":     "/kv/other",
		"random_password.p":       "x",
		`azurerm_subnet.dyn["a"]`: "/s/a",
		"azurerm_key_vault.mine":  "/kv/theirs",
	}
	got := r.Pending(inState)
	if addrs(got) != "azurerm_key_vault.c,azurerm_key_vault.mine,random_password.q" {
		t.Fatalf("with state: %s", addrs(got))
	}
	for _, u := range got[:2] {
		if !strings.Contains(u.Reason, "already tracks") {
			t.Fatalf("%+v", u)
		}
	}
}
