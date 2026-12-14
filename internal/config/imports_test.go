package config

import (
	"strings"
	"testing"
)

func TestParseImports(t *testing.T) {
	src := `
import {
  to = azurerm_subnet.default
  id = "/subscriptions/s/x"
}
import {
  to = azurerm_virtual_network.net["b$${x}"]
  id = "/a"
}
import {
  to = azurerm_user_assigned_identity.id[1]
  id = "/b/${var.x}"
}
import {
  for_each = var.m
  to       = azurerm_key_vault.kv[each.key]
  id       = each.value
}
resource "x" "y" {}
`
	imps, notes, err := ParseImports([]byte(src), "mine.tf")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, i := range imps {
		got = append(got, i.To+"="+i.ID)
	}
	want := `azurerm_key_vault.kv= azurerm_subnet.default=/subscriptions/s/x azurerm_user_assigned_identity.id[1]= azurerm_virtual_network.net["b$${x}"]=/a`
	if strings.Join(got, " ") != want {
		t.Fatalf("got  %s\nwant %s", strings.Join(got, " "), want)
	}
	if len(notes) != 0 || !imps[0].ForEach || imps[1].ForEach {
		t.Fatalf("notes = %v imps = %+v", notes, imps)
	}
	_, notes, _ = ParseImports([]byte(`
import {
  for_each = var.m
  to       = module.x.azurerm_key_vault.kv[each.key]
  id       = each.value
}
import {
  to = azurerm_subnet.s[var.k]
  id = "x"
}
`), "m.tf")
	if len(notes) != 2 {
		t.Fatalf("non-static imports not noted: %v", notes)
	}
}

// An import's `to` renders exactly as ManagedResources renders the address,
// including escaped for_each keys, so the two compare as strings.
func TestImportAddressMatchesInstanceAddress(t *testing.T) {
	r, err := ManagedResources("testdata/resources")
	if err != nil {
		t.Fatal(err)
	}
	var addrs []string
	for _, b := range r.Blocks {
		for _, i := range b.Instances {
			addrs = append(addrs, i.Address)
		}
	}
	for _, a := range addrs {
		src := "import {\n  to = " + a + "\n  id = \"/a\"\n}\n"
		imps, notes, err := ParseImports([]byte(src), "m.tf")
		if err != nil || len(notes) != 0 || len(imps) != 1 {
			t.Fatalf("%s: %v %v %v", a, imps, notes, err)
		}
		if imps[0].To != a {
			t.Errorf("round trip: %q -> %q", a, imps[0].To)
		}
	}
	if len(addrs) < 3 {
		t.Fatalf("fixture too small: %v", addrs)
	}
}
