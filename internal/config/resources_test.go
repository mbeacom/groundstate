package config

import (
	"encoding/json"
	"testing"
)

func TestManagedResources(t *testing.T) {
	r, err := ManagedResources("testdata/resources")
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]Instance{}
	unexp := map[string]string{}
	for _, b := range r.Blocks {
		if b.Unexpanded != "" {
			unexp[b.Type+"."+b.Label] = b.Unexpanded
		}
		for _, i := range b.Instances {
			got[i.Address] = i
		}
	}
	want := map[string]Instance{
		`azurerm_resource_group.app`:           {Name: "rg-pay-prod"},
		`azurerm_storage_account.logs`:         {Name: "stpaylogs", ResourceGroup: "rg-pay-prod"},
		`azurerm_key_vault.kv`:                 {ResourceGroup: "rg-pay-prod"}, // var name: never resolved
		`azurerm_user_assigned_identity.id[0]`: {Name: "mi-0", ResourceGroup: "rg-shared"},
		`azurerm_user_assigned_identity.id[1]`: {Name: "mi-1", ResourceGroup: "rg-shared"},
		`azurerm_virtual_network.net["a"]`:     {Name: "vn-a", ResourceGroup: "rg-pay-prod"},
		// The key is the literal "b${x}"; the address re-escapes it.
		`azurerm_virtual_network.net["b$${x}"]`: {Name: "vn-b${x}", ResourceGroup: "rg-pay-prod"},
		`random_password.db`:                    {},
	}
	for a, w := range want {
		g, ok := got[a]
		w.Address = a
		if !ok || g != w {
			b, _ := json.Marshal(got)
			t.Errorf("%s: got %+v want %+v\nall: %s", a, g, w, b)
		}
	}
	if len(got) != len(want) {
		t.Errorf("instances = %d, want %d", len(got), len(want))
	}
	for _, a := range []string{"azurerm_subnet.dyn", "azurerm_public_ip.pip", "azurerm_dns_zone.nulls"} {
		if unexp[a] == "" {
			t.Errorf("%s must be unexpanded (variable for_each, overridden, null key): %v", a, unexp)
		}
	}
	if len(r.Incomplete) != 2 {
		t.Errorf("incomplete = %v", r.Incomplete)
	}
}

func TestHCLQuote(t *testing.T) {
	for in, want := range map[string]string{`a`: `"a"`, `a"b`: `"a\"b"`, `${x}`: `"$${x}"`, `%{x}`: `"%%{x}"`, `a\b`: `"a\\b"`, `$x`: `"$x"`} {
		if got, ok := hclQuote(in); !ok || got != want {
			t.Errorf("hclQuote(%q) = %q", in, got)
		}
	}
	if _, ok := hclQuote("a\nb"); ok {
		t.Error("control character accepted")
	}
}

// A block declared twice (an error Terraform would report) is never
// matched: either name could be stale.
func TestManagedResourcesDuplicateAddress(t *testing.T) {
	r, err := ManagedResources("testdata/dupes")
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Blocks) != 2 {
		t.Fatalf("blocks = %+v", r.Blocks)
	}
	for _, b := range r.Blocks {
		if b.Unexpanded == "" || len(b.Instances) != 0 {
			t.Fatalf("duplicate block not refused: %+v", b)
		}
	}
}

// Any block with a literal name resolves as <type>.<label>.name, so a
// subnet's virtual_network_name pins its parent. Counted blocks don't.
func TestManagedResourcesParent(t *testing.T) {
	r, err := ManagedResources("testdata/parent")
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]Instance{}
	for _, b := range r.Blocks {
		for _, i := range b.Instances {
			got[i.Address] = i
		}
	}
	if g := got["azurerm_subnet.app"]; g.Parent != "vn-core" || g.ResourceGroup != "rg-net" || g.Name != "app" {
		t.Errorf("subnet = %+v", g)
	}
	if g := got["azurerm_network_security_group.chained"]; g.Name != "vn-core-nsg" {
		t.Errorf("chained name = %+v", g)
	}
	if g := got["azurerm_subnet.in_many"]; g.Parent != "" {
		t.Errorf("parent from a counted block must not resolve: %+v", g)
	}
}
