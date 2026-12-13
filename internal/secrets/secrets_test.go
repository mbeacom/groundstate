package secrets

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mbeacom/groundstate/internal/config"
)

const marker = "MARKER-VALUE-9f3c"

func writeTF(t *testing.T, dir, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// fixtureDir is a root module that hides the marker everywhere a value can
// live in config.
func fixtureDir(t *testing.T) string {
	d := t.TempDir()
	writeTF(t, d, "main.tf", `
terraform {
  required_providers {
    azurerm = { source = "hashicorp/azurerm" }
    random  = { source = "hashicorp/random" }
    acme    = { source = "example/acme" }
  }
}
variable "db_password" {
  type      = string
  sensitive = true
}
variable "api_token" {
  type        = string
  description = "`+marker+`"
}
variable "region" {
  type    = string
  default = "`+marker+`"
}
variable "sku" {
  type = string
}
variable "tier" {
  type = string
}
variable "replicas" {
  type = object({ n = optional(number, 3), label = optional(string, "`+marker+`") })
}
module "net" {
  source = "./net"
}
resource "random_password" "db" {
  length = 16
}
`)
	writeTF(t, d, "terraform.tfvars", "tier = \""+marker+"\"\nstray_secret = \""+marker+"\"\n")
	writeTF(t, d, "prod.tfvars.json", `{"sku": "`+marker+`"}`)
	writeTF(t, d, "broken.auto.tfvars", "x = ")
	writeTF(t, d, "override.tofu", "variable \"hidden\" {}\n")
	return d
}

func stateWithMarker() []byte {
	return []byte(`{"version":4,"terraform_version":"1.13.3","serial":3,"lineage":"L",
"outputs":{"conn":{"value":"` + marker + `","type":"string","sensitive":true},"plain":{"value":"` + marker + `","type":"string"}},
"resources":[
 {"mode":"managed","type":"random_password","name":"db","instances":[{"attributes":{"result":"` + marker + `"},"sensitive_attributes":[[{"type":"get_attr","value":"result"}],[{"type":"get_attr","value":"bcrypt_hash"}]]}]},
 {"mode":"managed","type":"terraform_data","name":"fed","instances":[{"attributes":{"input":{"` + marker + `":"` + marker + `"}},"sensitive_attributes":[[{"type":"get_attr","value":"input"},{"type":"index","value":{"value":"` + marker + `","type":"string"}}]]}]},
 {"module":"module.net","mode":"managed","type":"azurerm_storage_account","name":"sa","instances":[{"attributes":{"primary_access_key":"` + marker + `"},"sensitive_attributes":[]}]},
 {"mode":"managed","type":"terraform_data","name":"plain","instances":[{"attributes":{"input":"` + marker + `"},"sensitive_attributes":[]}]},
 {"mode":"data","type":"azurerm_client_config","name":"c","instances":[{"attributes":{"x":"` + marker + `"}}]},
 {"mode":"data","type":"azurerm_key_vault_secret","name":"api","instances":[{"attributes":{"value":"` + marker + `"},"sensitive_attributes":[[{"type":"get_attr","value":"value"}]]}]}
]}`)
}

func build(t *testing.T) Report {
	t.Helper()
	d := fixtureDir(t)
	mod, err := config.Load(d)
	if err != nil {
		t.Fatal(err)
	}
	vars, err := config.VarFiles(d)
	if err != nil {
		t.Fatal(err)
	}
	return Build("payments-prod", mod, vars, stateWithMarker(), "backups/payments-prod.tfstate")
}

// ADR-0004 invariant 4 / ADR-0008: no value from config, tfvars or state
// reaches the report.
func TestInvariant4_InventoryHasNoValues(t *testing.T) {
	b, err := json.Marshal(build(t))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), marker) {
		t.Fatalf("report leaks a value:\n%s", b)
	}
}

func TestBuild(t *testing.T) {
	r := build(t)
	by := map[string]Item{}
	for _, it := range r.Items {
		by[it.Name] = it
	}
	check := func(name string, kind Kind, sens Sensitivity, rotation string) Item {
		t.Helper()
		it, ok := by[name]
		if !ok {
			t.Fatalf("missing %s in %+v", name, r.Items)
		}
		if it.Kind != kind || it.Sensitivity != sens || it.Rotation != rotation {
			t.Errorf("%s = %+v", name, it)
		}
		return it
	}
	db := check("db_password", KindInput, Sensitive, RotateAtSource)
	if db.KeyVaultSecret != "payments-prod--db-password" || db.Wiring != "TF_VAR_db_password" || !db.Required {
		t.Errorf("db_password = %+v", db)
	}
	check("api_token", KindInput, LikelySecret, RotateAtSource)
	check("region", KindInput, NotSensitive, RotateNone)
	if s := check("sku", KindInput, NotSensitive, RotateNone); !strings.Contains(s.Step, "prod.tfvars.json") {
		t.Errorf("sku step = %q", s.Step)
	}
	if s := check("tier", KindInput, NotSensitive, RotateNone); !strings.Contains(s.Step, "overwrite tfvars") {
		t.Errorf("tier step = %q", s.Step)
	}
	check("replicas", KindInput, Unknown, RotateUnknown)
	check("data.azurerm_key_vault_secret.api", KindState, Sensitive, RotateAtSource)
	if _, ok := by["data.azurerm_client_config.c"]; ok {
		t.Error("data source without sensitive attributes listed")
	}
	check("stray_secret", KindUndeclared, Unknown, RotateAtSource)
	check("azurerm (ARM_CLIENT_ID, ARM_TENANT_ID, ARM_SUBSCRIPTION_ID, ARM_USE_OIDC)", KindProvider, Sensitive, RotateInEntra)
	check("acme", KindProvider, Unknown, RotateUnknown)
	if _, ok := by["random"]; ok {
		t.Error("random needs no credentials")
	}
	if p := check("random_password.db", KindState, Sensitive, RotateInTerraform); strings.Join(p.Paths, ",") != "bcrypt_hash,result" {
		t.Errorf("paths = %v", p.Paths)
	}
	if p := check("terraform_data.fed", KindState, Sensitive, RotateUnknown); strings.Join(p.Paths, ",") != "input[*]" {
		t.Errorf("paths = %v", p.Paths)
	}
	check("module.net.azurerm_storage_account.sa", KindState, Sensitive, RotateAtSource)
	if _, ok := by["terraform_data.plain"]; ok {
		t.Error("a resource with no sensitive attributes and no secret type was listed")
	}
	check("output.conn", KindOutput, Sensitive, RotateNone)
	if _, ok := by["output.plain"]; ok {
		t.Error("non-sensitive output listed")
	}
	check("backups/payments-prod.tfstate", KindArtifact, Sensitive, ProtectArtifact)
	notes := strings.Join(r.Incomplete, "|")
	for _, want := range []string{"broken.auto.tfvars does not parse", "child modules (net)", "override.tofu is not read", "no visible source"} {
		if !strings.Contains(notes, want) {
			t.Errorf("incomplete %q missing: %v", want, r.Incomplete)
		}
	}
}

func TestIncompleteWithoutUsableState(t *testing.T) {
	mod := config.Module{}
	for name, raw := range map[string][]byte{
		"none":     nil,
		"json":     []byte(`{"format_version":"1.0","values":{}}`),
		"pre-0.15": []byte(`{"version":4,"terraform_version":"0.14.11","serial":1,"lineage":"L","outputs":{},"resources":[]}`),
	} {
		r := Build("ws", mod, nil, raw, "")
		if len(r.Incomplete) == 0 {
			t.Errorf("%s: not marked incomplete", name)
		}
	}
}
