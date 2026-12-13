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
	if unexp["azurerm_subnet.dyn"] == "" {
		t.Errorf("for_each over a variable must be unexpanded: %v", unexp)
	}
	if len(r.Incomplete) != 1 {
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
