# Hub and spoke: the spoke's DNS server is a DNS Private Resolver inbound endpoint in the hub, so
# the hub's zone links decide every answer the spoke gets. Planted problems:
#   - the vault zone is linked to the spoke only: lookups from the spoke never see it
#   - two queue zones; the endpoint registers in the one that isn't linked
#   - the file endpoint has no zone group, and its zone falls back to internet resolution
#   - spoke2 takes its DNS servers from a variable, so its links can't be checked
# The blob endpoint is right: its zone is linked to the hub only.

variable "spoke2_dns" {
  type = list(string)
}

locals {
  location = "westeurope"
}

resource "azurerm_virtual_network" "hub" {
  name                = "vnet-hub"
  location            = local.location
  resource_group_name = "rg-hub"
  address_space       = ["10.0.0.0/16"]
}

resource "azurerm_subnet" "inbound" {
  name                 = "snet-dns-inbound"
  resource_group_name  = "rg-hub"
  virtual_network_name = azurerm_virtual_network.hub.name
  address_prefixes     = ["10.0.0.0/28"]
}

resource "azurerm_private_dns_resolver" "hub" {
  name                = "dnspr-hub"
  resource_group_name = "rg-hub"
  location            = local.location
  virtual_network_id  = azurerm_virtual_network.hub.id
}

resource "azurerm_private_dns_resolver_inbound_endpoint" "hub" {
  name                    = "inbound"
  private_dns_resolver_id = azurerm_private_dns_resolver.hub.id
  location                = local.location

  ip_configurations {
    subnet_id                    = azurerm_subnet.inbound.id
    private_ip_allocation_method = "Static"
    private_ip_address           = "10.0.0.4"
  }
}

resource "azurerm_virtual_network" "spoke" {
  name                = "vnet-spoke"
  location            = local.location
  resource_group_name = "rg-app"
  address_space       = ["10.1.0.0/16"]
  dns_servers         = ["10.0.0.4"]
}

resource "azurerm_subnet" "pe" {
  name                 = "snet-pe"
  resource_group_name  = "rg-app"
  virtual_network_name = azurerm_virtual_network.spoke.name
  address_prefixes     = ["10.1.1.0/24"]
}

resource "azurerm_virtual_network" "spoke2" {
  name                = "vnet-spoke2"
  location            = local.location
  resource_group_name = "rg-app"
  address_space       = ["10.2.0.0/16"]
  dns_servers         = var.spoke2_dns
}

resource "azurerm_subnet" "pe2" {
  name                 = "snet-pe2"
  resource_group_name  = "rg-app"
  virtual_network_name = azurerm_virtual_network.spoke2.name
  address_prefixes     = ["10.2.1.0/24"]
}

resource "azurerm_private_dns_zone" "vault" {
  name                = "privatelink.vaultcore.azure.net"
  resource_group_name = "rg-hub"
}

resource "azurerm_private_dns_zone_virtual_network_link" "vault_spoke" {
  name                  = "spoke"
  resource_group_name   = "rg-hub"
  private_dns_zone_name = azurerm_private_dns_zone.vault.name
  virtual_network_id    = azurerm_virtual_network.spoke.id
}

resource "azurerm_private_dns_zone" "blob" {
  name                = "privatelink.blob.core.windows.net"
  resource_group_name = "rg-hub"
}

resource "azurerm_private_dns_zone_virtual_network_link" "blob_hub" {
  name                  = "hub"
  resource_group_name   = "rg-hub"
  private_dns_zone_name = azurerm_private_dns_zone.blob.name
  virtual_network_id    = azurerm_virtual_network.hub.id
}

resource "azurerm_private_dns_zone" "queue_hub" {
  name                = "privatelink.queue.core.windows.net"
  resource_group_name = "rg-hub"
}

resource "azurerm_private_dns_zone_virtual_network_link" "queue_hub" {
  name                  = "hub"
  resource_group_name   = "rg-hub"
  private_dns_zone_name = azurerm_private_dns_zone.queue_hub.name
  virtual_network_id    = azurerm_virtual_network.hub.id
}

resource "azurerm_private_dns_zone" "queue_app" {
  name                = "privatelink.queue.core.windows.net"
  resource_group_name = "rg-app"
}

resource "azurerm_private_dns_zone" "file" {
  name                = "privatelink.file.core.windows.net"
  resource_group_name = "rg-hub"
}

resource "azurerm_private_dns_zone_virtual_network_link" "file_hub" {
  name                  = "hub"
  resource_group_name   = "rg-hub"
  private_dns_zone_name = azurerm_private_dns_zone.file.name
  virtual_network_id    = azurerm_virtual_network.hub.id
  resolution_policy     = "NxDomainRedirect"
}

resource "azurerm_key_vault" "kv" {
  name                = "kv-hubspoke-01"
  location            = local.location
  resource_group_name = "rg-app"
  tenant_id           = "00000000-0000-0000-0000-000000000000"
  sku_name            = "standard"
}

resource "azurerm_storage_account" "sa" {
  name                     = "sthubspoke01"
  location                 = local.location
  resource_group_name      = "rg-app"
  account_tier             = "Standard"
  account_replication_type = "LRS"
}

resource "azurerm_private_endpoint" "kv" {
  name                = "pe-kv"
  location            = local.location
  resource_group_name = "rg-app"
  subnet_id           = azurerm_subnet.pe.id

  private_service_connection {
    name                           = "kv"
    private_connection_resource_id = azurerm_key_vault.kv.id
    subresource_names              = ["vault"]
    is_manual_connection           = false
  }

  private_dns_zone_group {
    name                 = "default"
    private_dns_zone_ids = [azurerm_private_dns_zone.vault.id]
  }
}

resource "azurerm_private_endpoint" "blob" {
  name                = "pe-blob"
  location            = local.location
  resource_group_name = "rg-app"
  subnet_id           = azurerm_subnet.pe.id

  private_service_connection {
    name                           = "blob"
    private_connection_resource_id = azurerm_storage_account.sa.id
    subresource_names              = ["blob"]
    is_manual_connection           = false
  }

  private_dns_zone_group {
    name                 = "default"
    private_dns_zone_ids = [azurerm_private_dns_zone.blob.id]
  }
}

resource "azurerm_private_endpoint" "queue" {
  name                = "pe-queue"
  location            = local.location
  resource_group_name = "rg-app"
  subnet_id           = azurerm_subnet.pe.id

  private_service_connection {
    name                           = "queue"
    private_connection_resource_id = azurerm_storage_account.sa.id
    subresource_names              = ["queue"]
    is_manual_connection           = false
  }

  private_dns_zone_group {
    name                 = "default"
    private_dns_zone_ids = [azurerm_private_dns_zone.queue_app.id]
  }
}

resource "azurerm_private_endpoint" "file" {
  name                = "pe-file"
  location            = local.location
  resource_group_name = "rg-app"
  subnet_id           = azurerm_subnet.pe.id

  private_service_connection {
    name                           = "file"
    private_connection_resource_id = azurerm_storage_account.sa.id
    subresource_names              = ["file"]
    is_manual_connection           = false
  }
}

resource "azurerm_private_endpoint" "kv2" {
  name                = "pe-kv2"
  location            = local.location
  resource_group_name = "rg-app"
  subnet_id           = azurerm_subnet.pe2.id

  private_service_connection {
    name                           = "kv"
    private_connection_resource_id = azurerm_key_vault.kv.id
    subresource_names              = ["vault"]
    is_manual_connection           = false
  }

  private_dns_zone_group {
    name                 = "default"
    private_dns_zone_ids = [azurerm_private_dns_zone.vault.id]
  }
}
