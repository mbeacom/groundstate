locals {
  prefix = "pay"
  env    = "${local.prefix}-prod"
}

resource "azurerm_resource_group" "app" {
  name     = "rg-${local.env}"
  location = "centralus"
}

resource "azurerm_storage_account" "logs" {
  name                = "st${local.prefix}logs"
  resource_group_name = azurerm_resource_group.app.name
}

resource "azurerm_key_vault" "kv" {
  name                = var.kv_name
  resource_group_name = azurerm_resource_group.app.name
}

resource "azurerm_user_assigned_identity" "id" {
  count               = 2
  name                = "mi-${count.index}"
  resource_group_name = "rg-shared"
}

resource "azurerm_virtual_network" "net" {
  for_each            = toset(["a", "b$${x}"])
  name                = "vn-${each.key}"
  resource_group_name = azurerm_resource_group.app.name
}

resource "azurerm_subnet" "dyn" {
  for_each = var.subnets
  name     = each.key
}

resource "random_password" "db" {
  length = 20
}

module "child" {
  source = "./child"
}

variable "kv_name" {}
variable "subnets" {}

resource "azurerm_public_ip" "pip" {
  name                = "pip-a"
  resource_group_name = "rg-net"
}

resource "azurerm_dns_zone" "nulls" {
  for_each = toset(["a", null])
  name     = each.key
}
