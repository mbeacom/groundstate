terraform {
  backend "azurerm" {
    storage_account_name = "stplatformtfstate"
    container_name       = "payments"
    key                  = "prod.terraform.tfstate"
    use_azuread_auth     = true
  }
}
