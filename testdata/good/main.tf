# A correct configuration: no findings expected, and every name resolves privately as written.

variable "zones" {
  default = {
    kv   = "privatelink.vaultcore.azure.net"
    blob = "privatelink.blob.core.windows.net"
  }
}

resource "azurerm_virtual_network" "app" {
  name                = "vnet-app"
  location            = "eastus2"
  resource_group_name = "rg-app"
  address_space       = ["10.50.0.0/16"]
}

resource "azurerm_subnet" "pe" {
  name                 = "snet-pe"
  resource_group_name  = "rg-app"
  virtual_network_name = azurerm_virtual_network.app.name
  address_prefixes     = ["10.50.1.0/24"]
}

resource "azurerm_key_vault" "kv" {
  name                = "kv-app-01"
  location            = "eastus2"
  resource_group_name = "rg-app"
  tenant_id           = "00000000-0000-0000-0000-000000000000"
  sku_name            = "standard"
}

resource "azurerm_storage_account" "st" {
  name                     = "stapp01"
  location                 = "eastus2"
  resource_group_name      = "rg-app"
  account_tier             = "Standard"
  account_replication_type = "LRS"
}

resource "azurerm_private_dns_zone" "kv" {
  name                = var.zones.kv
  resource_group_name = "rg-app"
}

resource "azurerm_private_dns_zone" "blob" {
  name                = lookup(var.zones, "blob")
  resource_group_name = "rg-app"
}

resource "azurerm_private_dns_zone_virtual_network_link" "kv" {
  name                  = "app"
  resource_group_name   = "rg-app"
  private_dns_zone_name = azurerm_private_dns_zone.kv.name
  virtual_network_id    = azurerm_virtual_network.app.id
}

resource "azurerm_private_dns_zone_virtual_network_link" "blob" {
  name                  = "app"
  resource_group_name   = "rg-app"
  private_dns_zone_name = azurerm_private_dns_zone.blob.name
  virtual_network_id    = azurerm_virtual_network.app.id
}

resource "azurerm_private_endpoint" "kv" {
  name                = "pep-kv"
  location            = "eastus2"
  resource_group_name = "rg-app"
  subnet_id           = azurerm_subnet.pe.id

  private_service_connection {
    name                           = "kv"
    private_connection_resource_id = azurerm_key_vault.kv.id
    subresource_names              = ["vault"]
    is_manual_connection           = false
  }

  private_dns_zone_group {
    name                 = "kv"
    private_dns_zone_ids = [azurerm_private_dns_zone.kv.id]
  }
}

resource "azurerm_private_endpoint" "blob" {
  name                = "pep-blob"
  location            = "eastus2"
  resource_group_name = "rg-app"
  subnet_id           = azurerm_subnet.pe.id

  private_service_connection {
    name                           = "blob"
    private_connection_resource_id = azurerm_storage_account.st.id
    subresource_names              = ["blob"]
    is_manual_connection           = false
  }

  private_dns_zone_group {
    name                 = "blob"
    private_dns_zone_ids = [azurerm_private_dns_zone.blob.id]
  }
}
