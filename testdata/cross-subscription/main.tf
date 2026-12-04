# Two subscriptions with the same resource group and VNet names, told apart only by the provider
# alias. Found in the benchmark corpus: the reader merged them, so the check passed an endpoint
# that resolves to NXDOMAIN.
#
# - blob: the zone group points at the zone in the "dns" subscription, linked to that
#   subscription's VNet. The endpoint's VNet resolves the same zone name through its own zone,
#   which holds no record.
# - kv: the zone group has the right zone plus one no Key Vault name lives under. Harmless.

provider "azurerm" {
  features {}
}

provider "azurerm" {
  alias           = "dns"
  subscription_id = "11111111-1111-1111-1111-111111111111"
  features {}
}

resource "azurerm_virtual_network" "app" {
  name                = "vnet-main"
  location            = "westeurope"
  resource_group_name = "rg-net"
  address_space       = ["10.60.0.0/16"]
}

resource "azurerm_subnet" "pe" {
  name                 = "snet-pe"
  resource_group_name  = "rg-net"
  virtual_network_name = "vnet-main"
  address_prefixes     = ["10.60.1.0/24"]
}

resource "azurerm_virtual_network" "dns" {
  provider            = azurerm.dns
  name                = "vnet-main"
  location            = "westeurope"
  resource_group_name = "rg-net"
  address_space       = ["10.60.0.0/16"]
}

resource "azurerm_storage_account" "st" {
  name                     = "stcrosssub01"
  location                 = "westeurope"
  resource_group_name      = "rg-net"
  account_tier             = "Standard"
  account_replication_type = "LRS"
}

resource "azurerm_key_vault" "kv" {
  name                = "kv-crosssub-01"
  location            = "westeurope"
  resource_group_name = "rg-net"
  tenant_id           = "00000000-0000-0000-0000-000000000000"
  sku_name            = "standard"
}

resource "azurerm_private_dns_zone" "blob" {
  name                = "privatelink.blob.core.windows.net"
  resource_group_name = "rg-net"
}

resource "azurerm_private_dns_zone" "blob_dns" {
  provider            = azurerm.dns
  name                = "privatelink.blob.core.windows.net"
  resource_group_name = "rg-net"
}

resource "azurerm_private_dns_zone" "kv" {
  name                = "privatelink.vaultcore.azure.net"
  resource_group_name = "rg-net"
}

resource "azurerm_private_dns_zone" "speech" {
  name                = "privatelink.speech.azure.com"
  resource_group_name = "rg-net"
}

resource "azurerm_private_dns_zone_virtual_network_link" "blob" {
  name                  = "main"
  resource_group_name   = "rg-net"
  private_dns_zone_name = "privatelink.blob.core.windows.net"
  virtual_network_id    = azurerm_virtual_network.app.id
}

resource "azurerm_private_dns_zone_virtual_network_link" "blob_dns" {
  provider              = azurerm.dns
  name                  = "main"
  resource_group_name   = "rg-net"
  private_dns_zone_name = "privatelink.blob.core.windows.net"
  virtual_network_id    = azurerm_virtual_network.dns.id
}

resource "azurerm_private_dns_zone_virtual_network_link" "kv" {
  name                  = "main"
  resource_group_name   = "rg-net"
  private_dns_zone_name = azurerm_private_dns_zone.kv.name
  virtual_network_id    = azurerm_virtual_network.app.id
}

resource "azurerm_private_endpoint" "blob" {
  name                = "pe-blob"
  location            = "westeurope"
  resource_group_name = "rg-net"
  subnet_id           = azurerm_subnet.pe.id

  private_service_connection {
    name                           = "blob"
    private_connection_resource_id = azurerm_storage_account.st.id
    subresource_names              = ["blob"]
    is_manual_connection           = false
  }

  private_dns_zone_group {
    name                 = "default"
    private_dns_zone_ids = [azurerm_private_dns_zone.blob_dns.id]
  }
}

resource "azurerm_private_endpoint" "kv" {
  name                = "pe-kv"
  location            = "westeurope"
  resource_group_name = "rg-net"
  subnet_id           = azurerm_subnet.pe.id

  private_service_connection {
    name                           = "kv"
    private_connection_resource_id = azurerm_key_vault.kv.id
    subresource_names              = ["vault"]
    is_manual_connection           = false
  }

  private_dns_zone_group {
    name                 = "default"
    private_dns_zone_ids = [azurerm_private_dns_zone.kv.id, azurerm_private_dns_zone.speech.id]
  }
}
