// Package azure generates the target-side Azure configuration (ADR-0005).
package azure

import (
	"github.com/hashicorp/hcl/v2/hclwrite"
	"github.com/zclconf/go-cty/cty"
)

// BackendConfig is the azurerm backend for one workspace. It holds names
// only: authentication comes from Entra ID (use_azuread_auth) via the
// environment (ARM_* / OIDC) or the Azure CLI, never from this file.
type BackendConfig struct {
	StorageAccount string
	Container      string
	Key            string
}

// BackendHCL renders a terraform block containing only the azurerm backend.
// Every argument is accepted by both Terraform and OpenTofu (ADR-0006).
func BackendHCL(c BackendConfig) []byte {
	f := hclwrite.NewEmptyFile()
	tf := f.Body().AppendNewBlock("terraform", nil)
	be := tf.Body().AppendNewBlock("backend", []string{"azurerm"})
	b := be.Body()
	b.SetAttributeValue("storage_account_name", cty.StringVal(c.StorageAccount))
	b.SetAttributeValue("container_name", cty.StringVal(c.Container))
	b.SetAttributeValue("key", cty.StringVal(c.Key))
	b.SetAttributeValue("use_azuread_auth", cty.True)
	return hclwrite.Format(f.Bytes())
}
