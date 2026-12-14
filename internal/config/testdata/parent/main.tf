resource "azurerm_resource_group" "net" {
  name     = "rg-net"
  location = "centralus"
}

resource "azurerm_virtual_network" "core" {
  name                = "vn-core"
  resource_group_name = azurerm_resource_group.net.name
}

resource "azurerm_network_security_group" "chained" {
  name                = "${azurerm_virtual_network.core.name}-nsg"
  resource_group_name = azurerm_resource_group.net.name
}

resource "azurerm_subnet" "app" {
  name                 = "app"
  resource_group_name  = azurerm_resource_group.net.name
  virtual_network_name = azurerm_virtual_network.core.name
}

resource "azurerm_virtual_network" "many" {
  count = 2
  name  = "vn-${count.index}"
}

resource "azurerm_subnet" "in_many" {
  name                 = "x"
  virtual_network_name = azurerm_virtual_network.many[0].name
}
