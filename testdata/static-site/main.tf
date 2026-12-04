# Static Web Apps, found by reviewing the benchmark's findings: the table lists
# privatelink.azurestaticapps.net and privatelink.{partitionId}.azurestaticapps.net, but an app
# needs only the one its default host name uses. A zone group with the partition zone is complete.
# The partition is only known after deployment, so nothing is proved.

resource "azurerm_virtual_network" "app" {
  name                = "vnet-app"
  location            = "westeurope"
  resource_group_name = "rg-app"
  address_space       = ["10.60.0.0/16"]
}

resource "azurerm_subnet" "pe" {
  name                 = "snet-pe"
  resource_group_name  = "rg-app"
  virtual_network_name = azurerm_virtual_network.app.name
  address_prefixes     = ["10.60.1.0/24"]
}

resource "azurerm_static_web_app" "site" {
  name                = "swa-site-01"
  location            = "westeurope"
  resource_group_name = "rg-app"
  sku_tier            = "Standard"
  sku_size            = "Standard"
}

resource "azurerm_private_dns_zone" "swa" {
  name                = "privatelink.5.azurestaticapps.net"
  resource_group_name = "rg-app"
}

resource "azurerm_private_dns_zone_virtual_network_link" "swa" {
  name                  = "app"
  resource_group_name   = "rg-app"
  private_dns_zone_name = azurerm_private_dns_zone.swa.name
  virtual_network_id    = azurerm_virtual_network.app.id
}

resource "azurerm_private_endpoint" "site" {
  name                = "pe-swa"
  location            = "westeurope"
  resource_group_name = "rg-app"
  subnet_id           = azurerm_subnet.pe.id

  private_service_connection {
    name                           = "swa"
    private_connection_resource_id = azurerm_static_web_app.site.id
    subresource_names              = ["staticSites"]
    is_manual_connection           = false
  }

  private_dns_zone_group {
    name                 = "default"
    private_dns_zone_ids = [azurerm_private_dns_zone.swa.id]
  }
}
