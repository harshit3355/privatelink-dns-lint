# Scan fixture: for_each endpoints, a local module with a dynamic zone group, and an AVM module.
# Two planted bugs: the queue zone is never linked, and the module's Key Vault endpoint is
# given the blob zone.

locals {
  zones = {
    blob  = "privatelink.blob.core.windows.net"
    queue = "privatelink.queue.core.windows.net"
    vault = "privatelink.vaultcore.azure.net"
  }
}

resource "azurerm_resource_group" "rg" {
  name     = "rg-scan"
  location = "northeurope"
}

resource "azurerm_virtual_network" "vnet" {
  name                = "vnet-scan"
  location            = azurerm_resource_group.rg.location
  resource_group_name = azurerm_resource_group.rg.name
  address_space       = ["10.30.0.0/16"]
}

resource "azurerm_subnet" "pe" {
  name                 = "snet-pe"
  resource_group_name  = azurerm_resource_group.rg.name
  virtual_network_name = azurerm_virtual_network.vnet.name
  address_prefixes     = ["10.30.1.0/24"]
}

resource "azurerm_private_dns_zone" "z" {
  for_each            = local.zones
  name                = each.value
  resource_group_name = azurerm_resource_group.rg.name
}

resource "azurerm_private_dns_zone_virtual_network_link" "l" {
  for_each              = { for k, v in local.zones : k => v if k != "queue" }
  name                  = "link-${each.key}"
  resource_group_name   = azurerm_resource_group.rg.name
  private_dns_zone_name = azurerm_private_dns_zone.z[each.key].name
  virtual_network_id    = azurerm_virtual_network.vnet.id
}

resource "azurerm_storage_account" "sa" {
  name                     = "stscan01"
  resource_group_name      = azurerm_resource_group.rg.name
  location                 = azurerm_resource_group.rg.location
  account_tier             = "Standard"
  account_replication_type = "LRS"
}

resource "azurerm_private_endpoint" "sa" {
  for_each            = toset(["blob", "queue"])
  name                = "pe-stscan01-${each.key}"
  location            = azurerm_resource_group.rg.location
  resource_group_name = azurerm_resource_group.rg.name
  subnet_id           = azurerm_subnet.pe.id

  private_service_connection {
    name                           = "psc-${each.key}"
    private_connection_resource_id = azurerm_storage_account.sa.id
    subresource_names              = [each.key]
    is_manual_connection           = false
  }

  private_dns_zone_group {
    name                 = "default"
    private_dns_zone_ids = [azurerm_private_dns_zone.z[each.key].id]
  }
}

module "kv" {
  source    = "./modules/kv-pe"
  name      = "kv-scan-01"
  location  = azurerm_resource_group.rg.location
  rg        = azurerm_resource_group.rg.name
  subnet_id = azurerm_subnet.pe.id
  zone_id   = azurerm_private_dns_zone.z["blob"].id
}

module "st2" {
  source              = "Azure/avm-res-storage-storageaccount/azurerm"
  version             = "0.6.4"
  name                = "stscan02"
  location            = azurerm_resource_group.rg.location
  resource_group_name = azurerm_resource_group.rg.name

  private_endpoints = {
    blob = {
      subnet_resource_id            = azurerm_subnet.pe.id
      subresource_name              = "blob"
      private_dns_zone_resource_ids = [azurerm_private_dns_zone.z["blob"].id]
    }
  }
}
