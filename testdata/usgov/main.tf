# Azure Government: the zone names differ from the commercial cloud, and the zone table covers
# the commercial cloud only, so the endpoint is reported as unchecked instead of wrong-zone.

provider "azurerm" {
  environment = "usgovernment"
  features {}
}

resource "azurerm_virtual_network" "app" {
  name                = "vnet-gov"
  location            = "usgovvirginia"
  resource_group_name = "rg-gov"
  address_space       = ["10.80.0.0/16"]
}

resource "azurerm_subnet" "pe" {
  name                 = "snet-pe"
  resource_group_name  = "rg-gov"
  virtual_network_name = azurerm_virtual_network.app.name
  address_prefixes     = ["10.80.1.0/24"]
}

resource "azurerm_storage_account" "st" {
  name                     = "stgov01"
  location                 = "usgovvirginia"
  resource_group_name      = "rg-gov"
  account_tier             = "Standard"
  account_replication_type = "LRS"
}

resource "azurerm_private_dns_zone" "blob" {
  name                = "privatelink.blob.core.usgovcloudapi.net"
  resource_group_name = "rg-gov"
}

resource "azurerm_private_dns_zone_virtual_network_link" "blob" {
  name                  = "app"
  resource_group_name   = "rg-gov"
  private_dns_zone_name = azurerm_private_dns_zone.blob.name
  virtual_network_id    = azurerm_virtual_network.app.id
}

resource "azurerm_private_endpoint" "blob" {
  name                = "pe-blob"
  location            = "usgovvirginia"
  resource_group_name = "rg-gov"
  subnet_id           = azurerm_subnet.pe.id

  private_service_connection {
    name                           = "blob"
    private_connection_resource_id = azurerm_storage_account.st.id
    subresource_names              = ["blob"]
    is_manual_connection           = false
  }

  private_dns_zone_group {
    name                 = "default"
    private_dns_zone_ids = [azurerm_private_dns_zone.blob.id]
  }
}
