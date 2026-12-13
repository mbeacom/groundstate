# Payments core, production.
# Owned by the platform team.

terraform {
  required_version = ">= 1.5.0"

  # HCP Terraform workspace binding.
  backend "azurerm" {
    storage_account_name = "stplatformtfstate"
    container_name       = "payments"
    key                  = "prod.terraform.tfstate"
    use_azuread_auth     = true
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
