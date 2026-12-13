package config

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func put(t *testing.T, dir, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestLoad(t *testing.T) {
	d := t.TempDir()
	put(t, d, "main.tf", "variable \"a\" {\n  sensitive = true\n}\nvariable \"b\" {\n  default     = \"SECRETDEFAULT\"\n  description = \"SECRETDESC\"\n  type        = object({ x = optional(string, \"SECRETTYPE\") })\n}\nresource \"random_password\" \"p\" {\n  length = 8\n}\ndata \"azurerm_client_config\" \"c\" {}\n")
	put(t, d, "extra.tf.json", `{"variable":{"c":{}}}`)
	put(t, d, "x.tofu", "variable \"d\" {}\n")
	m, err := Load(d)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(m)
	for _, v := range []string{"SECRETDEFAULT", "SECRETDESC", "SECRETTYPE"} {
		if strings.Contains(string(b), v) {
			t.Fatalf("module leaks %s: %s", v, b)
		}
	}
	var names []string
	for _, v := range m.Variables {
		names = append(names, v.Name)
	}
	if strings.Join(names, ",") != "a,b,c" || !m.Variables[0].Sensitive || m.Variables[1].Required {
		t.Fatalf("variables = %+v", m.Variables)
	}
	if len(m.Resources) != 2 || m.Resources[0].Address() != "data.azurerm_client_config.c" || m.Resources[1].Provider != "random" {
		t.Fatalf("resources = %+v", m.Resources)
	}
	if strings.Join(m.Unread, ",") != "x.tofu" {
		t.Fatalf("unread = %v", m.Unread)
	}
}

func TestLoadRefuses(t *testing.T) {
	if _, err := Load(t.TempDir()); !errors.Is(err, ErrNoConfig) {
		t.Fatalf("empty dir: %v", err)
	}
	d := t.TempDir()
	put(t, d, "main.tf", "variable \"a\" {\n")
	if _, err := Load(d); !errors.Is(err, ErrUnreadable) {
		t.Fatalf("broken: %v", err)
	}
}

func TestVarFiles(t *testing.T) {
	d := t.TempDir()
	put(t, d, "terraform.tfvars", "a = \"SECRET\"\n")
	put(t, d, "x.auto.tfvars.json", `{"b":"SECRET"}`)
	put(t, d, "prod.tfvars", "c = 1\n")
	put(t, d, "bad.tfvars", "c = ")
	vfs, err := VarFiles(d)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]VarFile{}
	for _, v := range vfs {
		got[v.File] = v
	}
	if v := got["terraform.tfvars"]; !v.Auto || strings.Join(v.Names, ",") != "a" {
		t.Errorf("terraform.tfvars = %+v", v)
	}
	if v := got["x.auto.tfvars.json"]; !v.Auto || strings.Join(v.Names, ",") != "b" {
		t.Errorf("auto json = %+v", v)
	}
	if v := got["prod.tfvars"]; v.Auto || strings.Join(v.Names, ",") != "c" {
		t.Errorf("prod.tfvars = %+v", v)
	}
	if !got["bad.tfvars"].Unreadable {
		t.Error("bad.tfvars not marked unreadable")
	}
	b, _ := json.Marshal(vfs)
	if strings.Contains(string(b), "SECRET") {
		t.Fatal("tfvars values leaked")
	}
}
