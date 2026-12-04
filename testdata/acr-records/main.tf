# Hand-written A records instead of zone groups, found by reviewing the benchmark's findings:
#
# - acr: a record for the registry name only. The regional data name (<registry>.<region>.data)
#   gets NXDOMAIN, so pulls fail: no-zone-group for the data name.
# - kv: a record whose name is an input with no default. It may cover the vault, so it can't be
#   judged: unchecked.
# - st: a record in a zone another stack defines. Its links are unknown: unchecked.

variable "kv_record_name" {}

resource "azurerm_virtual_network" "app" {
  name                = "vnet-app"
  location            = "eastus"
  resource_group_name = "rg-app"
  address_space       = ["10.90.0.0/16"]
}

resource "azurerm_subnet" "pe" {
  name                 = "snet-pe"
  resource_group_name  = "rg-app"
  virtual_network_name = azurerm_virtual_network.app.name
  address_prefixes     = ["10.90.1.0/24"]
}

resource "azurerm_container_registry" "acr" {
  name                = "acrrecords01"
  location            = "eastus"
  resource_group_name = "rg-app"
  sku                 = "Premium"
}

resource "azurerm_key_vault" "kv" {
  name                = "kv-records-01"
  location            = "eastus"
  resource_group_name = "rg-app"
  tenant_id           = "00000000-0000-0000-0000-000000000000"
  sku_name            = "standard"
}

resource "azurerm_private_dns_zone" "acr" {
  name                = "privatelink.azurecr.io"
  resource_group_name = "rg-app"
}

resource "azurerm_private_dns_zone" "kv" {
  name                = "privatelink.vaultcore.azure.net"
  resource_group_name = "rg-app"
}

resource "azurerm_private_dns_zone_virtual_network_link" "acr" {
  name                  = "app"
  resource_group_name   = "rg-app"
  private_dns_zone_name = azurerm_private_dns_zone.acr.name
  virtual_network_id    = azurerm_virtual_network.app.id
}

resource "azurerm_private_dns_zone_virtual_network_link" "kv" {
  name                  = "app"
  resource_group_name   = "rg-app"
  private_dns_zone_name = azurerm_private_dns_zone.kv.name
  virtual_network_id    = azurerm_virtual_network.app.id
}

resource "azurerm_private_endpoint" "acr" {
  name                = "pe-acr"
  location            = "eastus"
  resource_group_name = "rg-app"
  subnet_id           = azurerm_subnet.pe.id

  private_service_connection {
    name                           = "acr"
    private_connection_resource_id = azurerm_container_registry.acr.id
    subresource_names              = ["registry"]
    is_manual_connection           = false
  }
}

resource "azurerm_private_dns_a_record" "acr" {
  name                = azurerm_container_registry.acr.name
  zone_name           = azurerm_private_dns_zone.acr.name
  resource_group_name = "rg-app"
  ttl                 = 300
  records             = [azurerm_private_endpoint.acr.private_service_connection[0].private_ip_address]
}

resource "azurerm_private_endpoint" "kv" {
  name                = "pe-kv"
  location            = "eastus"
  resource_group_name = "rg-app"
  subnet_id           = azurerm_subnet.pe.id

  private_service_connection {
    name                           = "kv"
    private_connection_resource_id = azurerm_key_vault.kv.id
    subresource_names              = ["vault"]
    is_manual_connection           = false
  }
}

resource "azurerm_private_dns_a_record" "kv" {
  name                = var.kv_record_name
  zone_name           = azurerm_private_dns_zone.kv.name
  resource_group_name = "rg-app"
  ttl                 = 300
  records             = ["10.90.1.5"]
}

resource "azurerm_storage_account" "st" {
  name                     = "strecords01"
  location                 = "eastus"
  resource_group_name      = "rg-app"
  account_tier             = "Standard"
  account_replication_type = "LRS"
}

resource "azurerm_private_endpoint" "st" {
  name                = "pe-st"
  location            = "eastus"
  resource_group_name = "rg-app"
  subnet_id           = azurerm_subnet.pe.id

  private_service_connection {
    name                           = "st"
    private_connection_resource_id = azurerm_storage_account.st.id
    subresource_names              = ["blob"]
    is_manual_connection           = false
  }
}

resource "azurerm_private_dns_a_record" "st" {
  name                = azurerm_storage_account.st.name
  zone_name           = "privatelink.blob.core.windows.net"
  resource_group_name = "rg-dns"
  ttl                 = 300
  records             = [azurerm_private_endpoint.st.private_service_connection[0].private_ip_address]
}
