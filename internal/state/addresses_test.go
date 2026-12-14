package state

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestManaged(t *testing.T) {
	raw := `{"version":4,"terraform_version":"1.13.3","serial":7,"lineage":"l","outputs":{},"resources":[
 {"mode":"managed","type":"azurerm_resource_group","name":"rg","provider":"p","instances":[{"attributes":{"id":"/rg","tags":{"pw":"hunter2"}}}]},
 {"mode":"managed","type":"azurerm_subnet","name":"s","provider":"p","instances":[{"index_key":0,"attributes":{"id":"/s0"}},{"index_key":1,"attributes":{"id":"/s1"}}]},
 {"mode":"managed","type":"azurerm_user_assigned_identity","name":"id","provider":"p","instances":[{"index_key":"a${b}","attributes":{"id":"/id"}}]},
 {"mode":"data","type":"azurerm_client_config","name":"c","provider":"p","instances":[{"attributes":{"id":"data"}}]},
 {"module":"module.net","mode":"managed","type":"azurerm_virtual_network","name":"v","provider":"p","instances":[{"attributes":{"id":"/v"}}]}
]}`
	got, notes, err := Managed([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(got)
	want := `{"azurerm_resource_group.rg":"/rg","azurerm_subnet.s[0]":"/s0","azurerm_subnet.s[1]":"/s1","azurerm_user_assigned_identity.id[\"a$${b}\"]":"/id"}`
	if string(b) != want {
		t.Fatalf("got  %s\nwant %s", b, want)
	}
	if len(notes) != 1 || !strings.Contains(notes[0], "1 instance(s) in child modules") {
		t.Fatalf("notes = %v", notes)
	}
	if strings.Contains(string(b)+strings.Join(notes, ""), "hunter2") {
		t.Fatal("attribute value leaked")
	}
	if m, _, err := Managed(nil); err != nil || len(m) != 0 {
		t.Fatalf("empty state: %v %v", m, err)
	}
	if _, _, err := Managed([]byte(`{"x":1}`)); err == nil {
		t.Fatal("non-state accepted")
	}
}
