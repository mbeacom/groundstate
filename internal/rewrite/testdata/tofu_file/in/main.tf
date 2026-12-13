# Payments core, production.
# Owned by the platform team.

terraform {
  required_version = ">= 1.5.0"

  # HCP Terraform workspace binding.
  cloud {
    organization = "contoso"

    workspaces {
      name = "payments-core-prod"
    }
  }

  required_providers {
    azurerm = {
      source  = "hashicorp/azurerm"
      version = "~> 4.0" # pinned by platform
    }
  }
}

resource "azurerm_resource_group" "rg" {
  name     = "rg-payments-prod" # do not rename
  location = "centralus"
}
