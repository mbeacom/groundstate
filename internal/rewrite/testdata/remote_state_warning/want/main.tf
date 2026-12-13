terraform {
  backend "azurerm" {
    storage_account_name = "stplatformtfstate"
    container_name       = "payments"
    key                  = "prod.terraform.tfstate"
    use_azuread_auth     = true
  }
}

data "terraform_remote_state" "net" {
  backend = "remote"
  config = {
    organization = "contoso"
    workspaces = {
      name = "network"
    }
  }
}

data "tfe_outputs" "shared" {
  organization = "contoso"
  workspace    = "shared"
}
