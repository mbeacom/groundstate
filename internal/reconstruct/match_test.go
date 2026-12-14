package reconstruct

import (
	"strings"
	"testing"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"

	"github.com/mbeacom/groundstate/internal/config"
)

const sub = "/subscriptions/00000000-0000-0000-0000-000000000000"

func rgID(rg string) string { return sub + "/resourceGroups/" + rg }
func resID(rg, typ, name string) string {
	return rgID(rg) + "/providers/" + typ + "/" + name
}

func blk(typ, label string, insts ...config.Instance) config.ResourceBlock {
	for i := range insts {
		if insts[i].Address == "" {
			insts[i].Address = typ + "." + label
		}
	}
	return config.ResourceBlock{Type: typ, Label: label, Instances: insts}
}

type outcome struct {
	matched   map[string]Rule // address -> rule
	ambiguous []string
	missing   []string
	gaps      []string
	orphans   int
}

func check(t *testing.T, name string, r Result, w outcome) {
	t.Helper()
	got := map[string]Rule{}
	for _, m := range r.Matches {
		got[m.Address] = m.Rule
	}
	if len(got) != len(w.matched) {
		t.Errorf("%s: matches = %v, want %v", name, got, w.matched)
	}
	for a, rule := range w.matched {
		if got[a] != rule {
			t.Errorf("%s: %s matched by %q, want %q", name, a, got[a], rule)
		}
	}
	addrs := func(us []Unmatched) string {
		var s []string
		for _, u := range us {
			s = append(s, u.Address)
		}
		return strings.Join(s, ",")
	}
	if g := addrs(r.Ambiguous); g != strings.Join(w.ambiguous, ",") {
		t.Errorf("%s: ambiguous = %s, want %v (%+v)", name, g, w.ambiguous, r.Ambiguous)
	}
	if g := addrs(r.Missing); g != strings.Join(w.missing, ",") {
		t.Errorf("%s: missing = %s, want %v (%+v)", name, g, w.missing, r.Missing)
	}
	if g := addrs(r.Gaps); g != strings.Join(w.gaps, ",") {
		t.Errorf("%s: gaps = %s, want %v", name, g, w.gaps)
	}
	if len(r.Orphans) != w.orphans {
		t.Errorf("%s: orphans = %+v, want %d", name, r.Orphans, w.orphans)
	}
}

// The corpus. Zero false matches is the requirement (spec §8, M3): every
// case where a human could disagree must come out ambiguous or missing.
func TestMatchCorpus(t *testing.T) {
	const sa = "Microsoft.Storage/storageAccounts"
	const kv = "Microsoft.KeyVault/vaults"
	const web = "Microsoft.Web/sites"
	cases := []struct {
		name string
		inc  []string
		cfg  []config.ResourceBlock
		live []Live
		want outcome
	}{
		{
			name: "name and resource group, case-insensitive",
			cfg:  []config.ResourceBlock{blk("azurerm_storage_account", "logs", config.Instance{Name: "stlogs", ResourceGroup: "rg-app"})},
			live: []Live{{ID: resID("RG-APP", sa, "STLOGS"), Name: "STLOGS", ResourceGroup: "RG-APP"}},
			want: outcome{matched: map[string]Rule{"azurerm_storage_account.logs": RuleNameRG}},
		},
		{
			name: "resource group itself by name",
			cfg:  []config.ResourceBlock{blk("azurerm_resource_group", "app", config.Instance{Name: "rg-app"})},
			live: []Live{{ID: rgID("rg-app"), Name: "rg-app"}, {ID: rgID("rg-other"), Name: "rg-other"}},
			want: outcome{matched: map[string]Rule{"azurerm_resource_group.app": RuleName}, orphans: 1},
		},
		{
			name: "same name in two resource groups, config RG not literal: ambiguous",
			cfg:  []config.ResourceBlock{blk("azurerm_key_vault", "kv", config.Instance{Name: "kv1"})},
			live: []Live{{ID: resID("rg-a", kv, "kv1"), Name: "kv1", ResourceGroup: "rg-a"}, {ID: resID("rg-b", kv, "kv1"), Name: "kv1", ResourceGroup: "rg-b"}},
			want: outcome{ambiguous: []string{"azurerm_key_vault.kv"}, orphans: 2},
		},
		{
			name: "name exists only in another resource group: never matched",
			cfg:  []config.ResourceBlock{blk("azurerm_key_vault", "kv", config.Instance{Name: "kv1", ResourceGroup: "rg-a"})},
			live: []Live{{ID: resID("rg-b", kv, "kv1"), Name: "kv1", ResourceGroup: "rg-b"}},
			want: outcome{ambiguous: []string{"azurerm_key_vault.kv"}, orphans: 1},
		},
		{
			name: "literal name not found: missing, never falls back to unique-type",
			cfg:  []config.ResourceBlock{blk("azurerm_key_vault", "kv", config.Instance{Name: "kv-new"})},
			live: []Live{{ID: resID("rg-a", kv, "kv-old"), Name: "kv-old", ResourceGroup: "rg-a"}},
			want: outcome{missing: []string{"azurerm_key_vault.kv"}, orphans: 1},
		},
		{
			name: "unique type, non-literal name: inferred",
			cfg:  []config.ResourceBlock{blk("azurerm_key_vault", "kv", config.Instance{})},
			live: []Live{{ID: resID("rg-a", kv, "kv1"), Name: "kv1", ResourceGroup: "rg-a"}},
			want: outcome{matched: map[string]Rule{"azurerm_key_vault.kv": RuleUniqueType}},
		},
		{
			name: "unique type but literal RG differs: missing",
			cfg:  []config.ResourceBlock{blk("azurerm_key_vault", "kv", config.Instance{ResourceGroup: "rg-x"})},
			live: []Live{{ID: resID("rg-a", kv, "kv1"), Name: "kv1", ResourceGroup: "rg-a"}},
			want: outcome{missing: []string{"azurerm_key_vault.kv"}, orphans: 1},
		},
		{
			name: "two config instances of the type: no unique-type inference",
			cfg: []config.ResourceBlock{
				blk("azurerm_key_vault", "a", config.Instance{}),
				blk("azurerm_key_vault", "b", config.Instance{Name: "kv-b"}),
			},
			live: []Live{{ID: resID("rg-a", kv, "kv1"), Name: "kv1", ResourceGroup: "rg-a"}},
			want: outcome{ambiguous: []string{"azurerm_key_vault.a"}, missing: []string{"azurerm_key_vault.b"}, orphans: 1},
		},
		{
			name: "unexpanded block of the type blocks inference for its siblings",
			cfg: []config.ResourceBlock{
				blk("azurerm_key_vault", "a", config.Instance{}),
				{Type: "azurerm_key_vault", Label: "many", Unexpanded: "for_each is not a literal"},
			},
			live: []Live{{ID: resID("rg-a", kv, "kv1"), Name: "kv1", ResourceGroup: "rg-a"}},
			want: outcome{ambiguous: []string{"azurerm_key_vault.a"}, missing: []string{"azurerm_key_vault.many"}, orphans: 1},
		},
		{
			name: "tag wins over name",
			cfg:  []config.ResourceBlock{blk("azurerm_key_vault", "kv", config.Instance{Name: "kv1"})},
			live: []Live{
				{ID: resID("rg-a", kv, "kv1"), Name: "kv1", ResourceGroup: "rg-a"},
				{ID: resID("rg-a", kv, "kv2"), Name: "kv2", ResourceGroup: "rg-a", Tags: map[string]string{"Groundstate:Address": "azurerm_key_vault.kv"}},
			},
			want: outcome{matched: map[string]Rule{"azurerm_key_vault.kv": RuleTag}, orphans: 1},
		},
		{
			name: "two resources tagged for one address: ambiguous",
			cfg:  []config.ResourceBlock{blk("azurerm_key_vault", "kv", config.Instance{Name: "kv1"})},
			live: []Live{
				{ID: resID("rg-a", kv, "kv1"), Name: "kv1", ResourceGroup: "rg-a", Tags: map[string]string{AddressTag: "azurerm_key_vault.kv"}},
				{ID: resID("rg-a", kv, "kv2"), Name: "kv2", ResourceGroup: "rg-a", Tags: map[string]string{AddressTag: "azurerm_key_vault.kv"}},
			},
			want: outcome{ambiguous: []string{"azurerm_key_vault.kv"}, orphans: 2},
		},
		{
			name: "one live resource claimed by two addresses: both ambiguous",
			cfg: []config.ResourceBlock{
				blk("azurerm_key_vault", "a", config.Instance{Name: "kv1", ResourceGroup: "rg-a"}),
				blk("azurerm_key_vault", "b", config.Instance{Name: "KV1"}),
			},
			live: []Live{{ID: resID("rg-a", kv, "kv1"), Name: "kv1", ResourceGroup: "rg-a"}},
			want: outcome{ambiguous: []string{"azurerm_key_vault.a", "azurerm_key_vault.b"}, orphans: 1},
		},
		{
			name: "inexact Azure type resolved by config type, with a note",
			cfg:  []config.ResourceBlock{blk("azurerm_linux_web_app", "app", config.Instance{Name: "app1", ResourceGroup: "rg-a"})},
			live: []Live{{ID: resID("rg-a", web, "app1"), Name: "app1", ResourceGroup: "rg-a"}},
			want: outcome{matched: map[string]Rule{"azurerm_linux_web_app.app": RuleNameRG}},
		},
		{
			name: "kind rules out the config's type: never matched",
			cfg:  []config.ResourceBlock{blk("azurerm_linux_web_app", "app", config.Instance{Name: "app1", ResourceGroup: "rg-a"})},
			live: []Live{{ID: resID("rg-a", web, "app1"), Name: "app1", ResourceGroup: "rg-a", Kind: "app"}},
			want: outcome{missing: []string{"azurerm_linux_web_app.app"}, orphans: 1},
		},
		{
			name: "kind confirms the config's type",
			cfg:  []config.ResourceBlock{blk("azurerm_linux_function_app", "fn", config.Instance{Name: "fn1", ResourceGroup: "rg-a"})},
			live: []Live{{ID: resID("rg-a", web, "fn1"), Name: "fn1", ResourceGroup: "rg-a", Kind: "functionapp,linux"}},
			want: outcome{matched: map[string]Rule{"azurerm_linux_function_app.fn": RuleNameRG}},
		},
		{
			name: "VM OS type rules out the config's type",
			cfg:  []config.ResourceBlock{blk("azurerm_windows_virtual_machine", "vm", config.Instance{Name: "vm1", ResourceGroup: "rg-a"})},
			live: []Live{{ID: resID("rg-a", "Microsoft.Compute/virtualMachines", "vm1"), Name: "vm1", ResourceGroup: "rg-a", OSType: "Linux"}},
			want: outcome{missing: []string{"azurerm_windows_virtual_machine.vm"}, orphans: 1},
		},
		{
			name: "non-azurerm resources are gaps; unknown IDs are orphans",
			cfg:  []config.ResourceBlock{blk("random_password", "db", config.Instance{}), blk("terraform_data", "x", config.Instance{})},
			live: []Live{{ID: sub + "/resourceGroups/rg/providers/Microsoft.Nope/things/t1", Name: "t1"}},
			want: outcome{gaps: []string{"random_password.db", "terraform_data.x"}, orphans: 1},
		},
		{
			name: "resource tagged for another address is never claimed by name",
			cfg:  []config.ResourceBlock{blk("azurerm_key_vault", "kv", config.Instance{Name: "kv1", ResourceGroup: "rg-a"})},
			live: []Live{{ID: resID("rg-a", kv, "kv1"), Name: "kv1", ResourceGroup: "rg-a", Tags: map[string]string{AddressTag: "azurerm_key_vault.other"}}},
			want: outcome{missing: []string{"azurerm_key_vault.kv"}, orphans: 1},
		},
		{
			name: "subnet with a common name in two VNets: ambiguous",
			cfg:  []config.ResourceBlock{blk("azurerm_subnet", "s", config.Instance{Name: "default", ResourceGroup: "rg-a"})},
			live: []Live{
				{ID: resID("rg-a", "Microsoft.Network/virtualNetworks", "vn-a") + "/subnets/default", Name: "default", ResourceGroup: "rg-a"},
				{ID: resID("rg-a", "Microsoft.Network/virtualNetworks", "vn-b") + "/subnets/default", Name: "default", ResourceGroup: "rg-a"},
			},
			want: outcome{ambiguous: []string{"azurerm_subnet.s"}, orphans: 2},
		},
		{
			name: "subnet pinned by its VNet: strong match among same-named subnets",
			cfg:  []config.ResourceBlock{blk("azurerm_subnet", "s", config.Instance{Name: "default", ResourceGroup: "rg-a", Parent: "vn-b"})},
			live: []Live{
				{ID: resID("rg-a", "Microsoft.Network/virtualNetworks", "vn-a") + "/subnets/default", Name: "default", ResourceGroup: "rg-a"},
				{ID: resID("rg-a", "Microsoft.Network/virtualNetworks", "vn-b") + "/subnets/default", Name: "default", ResourceGroup: "rg-a"},
			},
			want: outcome{matched: map[string]Rule{"azurerm_subnet.s": RuleNameParent}, orphans: 1},
		},
		{
			name: "subnet pinned to a VNet that lacks it: never falls back",
			cfg:  []config.ResourceBlock{blk("azurerm_subnet", "s", config.Instance{Name: "default", ResourceGroup: "rg-a", Parent: "vn-c"})},
			live: []Live{
				{ID: resID("rg-a", "Microsoft.Network/virtualNetworks", "vn-a") + "/subnets/default", Name: "default", ResourceGroup: "rg-a"},
			},
			want: outcome{ambiguous: []string{"azurerm_subnet.s"}, orphans: 1},
		},
		{
			name: "pinned parent in the wrong resource group: never matched",
			cfg:  []config.ResourceBlock{blk("azurerm_subnet", "s", config.Instance{Name: "default", ResourceGroup: "rg-x", Parent: "vn-a"})},
			live: []Live{
				{ID: resID("rg-a", "Microsoft.Network/virtualNetworks", "vn-a") + "/subnets/default", Name: "default", ResourceGroup: "rg-a"},
			},
			want: outcome{ambiguous: []string{"azurerm_subnet.s"}, orphans: 1},
		},
		{
			name: "incomplete module read: no unique-type inference",
			inc:  []string{"module \"x\""},
			cfg:  []config.ResourceBlock{blk("azurerm_key_vault", "kv", config.Instance{})},
			live: []Live{{ID: resID("rg-a", kv, "kv1"), Name: "kv1", ResourceGroup: "rg-a"}},
			want: outcome{ambiguous: []string{"azurerm_key_vault.kv"}, orphans: 1},
		},
		{
			name: "nothing of the type in scope: missing",
			cfg:  []config.ResourceBlock{blk("azurerm_key_vault", "kv", config.Instance{})},
			want: outcome{missing: []string{"azurerm_key_vault.kv"}},
		},
	}
	for _, c := range cases {
		r := MatchResources(config.Resources{Blocks: c.cfg, Incomplete: c.inc}, c.live, Aztft{})
		check(t, c.name, r, c.want)
	}
}

func TestMatchNotesInexactType(t *testing.T) {
	r := MatchResources(config.Resources{Blocks: []config.ResourceBlock{blk("azurerm_linux_web_app", "app", config.Instance{Name: "app1", ResourceGroup: "rg-a"})}},
		[]Live{{ID: resID("rg-a", "Microsoft.Web/sites", "app1"), Name: "app1", ResourceGroup: "rg-a"}}, Aztft{})
	if len(r.Matches) != 1 || r.Matches[0].Note == "" {
		t.Fatalf("%+v", r.Matches)
	}
}

// End to end over the config fixture: literal names, locals, RG
// references, count and for_each instances all reach the matcher.
func TestMatchConfigFixture(t *testing.T) {
	res, err := config.ManagedResources("../config/testdata/resources")
	if err != nil {
		t.Fatal(err)
	}
	const mi = "Microsoft.ManagedIdentity/userAssignedIdentities"
	const vn = "Microsoft.Network/virtualNetworks"
	live := []Live{
		{ID: rgID("rg-pay-prod"), Name: "rg-pay-prod"},
		{ID: resID("rg-pay-prod", "Microsoft.Storage/storageAccounts", "stpaylogs"), Name: "stpaylogs", ResourceGroup: "rg-pay-prod"},
		{ID: resID("rg-pay-prod", "Microsoft.KeyVault/vaults", "kv-pay"), Name: "kv-pay", ResourceGroup: "rg-pay-prod"},
		{ID: resID("rg-shared", mi, "mi-0"), Name: "mi-0", ResourceGroup: "rg-shared"},
		{ID: resID("rg-shared", mi, "mi-1"), Name: "mi-1", ResourceGroup: "rg-shared"},
		{ID: resID("rg-pay-prod", vn, "vn-a"), Name: "vn-a", ResourceGroup: "rg-pay-prod"},
		// Matches the overridden block's stale literal name: must not match.
		{ID: resID("rg-net", "Microsoft.Network/publicIPAddresses", "pip-a"), Name: "pip-a", ResourceGroup: "rg-net"},
	}
	r := MatchResources(res, live, Aztft{})
	check(t, "fixture", r, outcome{
		matched: map[string]Rule{
			"azurerm_resource_group.app":           RuleName,
			"azurerm_storage_account.logs":         RuleNameRG,
			"azurerm_user_assigned_identity.id[0]": RuleNameRG,
			"azurerm_user_assigned_identity.id[1]": RuleNameRG,
			`azurerm_virtual_network.net["a"]`:     RuleNameRG,
		},
		// The fixture has a child module, so unique-type is off: the key
		// vault (non-literal name) is ambiguous, not inferred.
		ambiguous: []string{"azurerm_key_vault.kv"},
		missing:   []string{"azurerm_dns_zone.nulls", "azurerm_public_ip.pip", `azurerm_subnet.dyn`, `azurerm_virtual_network.net["b$${x}"]`},
		gaps:      []string{"random_password.db"},
		orphans:   2, // the ambiguous vault's candidate and the overridden IP
	})
	if len(r.Incomplete) != 2 {
		t.Errorf("incomplete = %v", r.Incomplete)
	}

	// The imports file holds only import blocks and parses.
	out := Render(r)
	f, diags := hclsyntax.ParseConfig(out, ImportsFile, hcl.InitialPos)
	if diags.HasErrors() {
		t.Fatalf("render does not parse: %v\n%s", diags, out)
	}
	body := f.Body.(*hclsyntax.Body)
	if len(body.Attributes) != 0 {
		t.Fatalf("top-level attributes in imports file")
	}
	for _, b := range body.Blocks {
		if b.Type != "import" {
			t.Fatalf("non-import block %q in imports file", b.Type)
		}
	}
	if len(body.Blocks) != 5 || !strings.Contains(string(out), `to = azurerm_virtual_network.net["a"]`) {
		t.Fatalf("import blocks = %d, want 5\n%s", len(body.Blocks), out)
	}
}

// Inferred matches (unique-type, child resources by name) are rendered
// commented out, so applying the file never imports them.
func TestRenderCommentsOutInferred(t *testing.T) {
	cfg := config.Resources{Blocks: []config.ResourceBlock{
		blk("azurerm_key_vault", "kv", config.Instance{}),
		blk("azurerm_subnet", "default", config.Instance{Name: "default", ResourceGroup: "rg-a"}),
		blk("azurerm_resource_group", "a", config.Instance{Name: "rg-a"}),
	}}
	live := []Live{
		{ID: resID("rg-a", "Microsoft.KeyVault/vaults", "kv1"), Name: "kv1", ResourceGroup: "rg-a"},
		{ID: resID("rg-a", "Microsoft.Network/virtualNetworks", "vn-b") + "/subnets/default", Name: "default", ResourceGroup: "rg-a"},
		{ID: rgID("rg-a"), Name: "rg-a"},
	}
	r := MatchResources(cfg, live, Aztft{})
	inferred := map[string]bool{}
	for _, m := range r.Matches {
		inferred[m.Address] = m.Inferred
	}
	if len(r.Matches) != 3 || !inferred["azurerm_key_vault.kv"] || !inferred["azurerm_subnet.default"] || inferred["azurerm_resource_group.a"] {
		t.Fatalf("%+v", r.Matches)
	}
	out := Render(r)
	f, diags := hclsyntax.ParseConfig(out, ImportsFile, hcl.InitialPos)
	if diags.HasErrors() || len(f.Body.(*hclsyntax.Body).Blocks) != 1 {
		t.Fatalf("only the resource group may be live in the file:\n%s", out)
	}
	if strings.Count(string(out), "# INFERRED") != 2 {
		t.Fatalf("render:\n%s", out)
	}
}

func TestNameParentIsNotInferred(t *testing.T) {
	r := MatchResources(config.Resources{Blocks: []config.ResourceBlock{blk("azurerm_subnet", "s", config.Instance{Name: "default", ResourceGroup: "rg-a", Parent: "vn-a"})}},
		[]Live{{ID: resID("rg-a", "Microsoft.Network/virtualNetworks", "vn-a") + "/subnets/default", Name: "default", ResourceGroup: "rg-a"}}, Aztft{})
	if len(r.Matches) != 1 || r.Matches[0].Inferred || r.Matches[0].Rule != RuleNameParent {
		t.Fatalf("%+v", r.Matches)
	}
}

func TestTopLevel(t *testing.T) {
	for id, want := range map[string]bool{
		rgID("rg"): true,
		resID("rg", "Microsoft.Network/virtualNetworks", "vn"):                                          true,
		resID("rg", "Microsoft.Network/virtualNetworks", "vn") + "/subnets/s":                           false,
		resID("rg", "Microsoft.Web/sites", "a") + "/providers/Microsoft.Insights/diagnosticSettings/d":  false,
		sub + "/providers/Microsoft.Authorization/roleAssignments/11111111-1111-1111-1111-111111111111": false,
		"not-an-id": false,
	} {
		if got := topLevel(id); got != want {
			t.Errorf("topLevel(%s) = %v", id, got)
		}
	}
}
