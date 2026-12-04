# Reproduces Azure/enterprise-azure-policy-as-code#1456: the Azure Backup zone is named with the
# region name (australiasoutheast) instead of Microsoft's geo-code for it (ase), so backup
# traffic from the VNet resolves to public addresses.

locals {
  region = "australiasoutheast"
}

resource "azurerm_virtual_network" "hub" {
  name                = "vnet-hub"
  location            = local.region
  resource_group_name = "rg-hub"
  address_space       = ["10.40.0.0/16"]
}

resource "azurerm_subnet" "pe" {
  name                 = "snet-pe"
  resource_group_name  = "rg-hub"
  virtual_network_name = azurerm_virtual_network.hub.name
  address_prefixes     = ["10.40.1.0/24"]
}

resource "azurerm_recovery_services_vault" "rsv" {
  name                = "rsv-hub"
  location            = local.region
  resource_group_name = "rg-hub"
  sku                 = "Standard"
}

resource "azurerm_private_dns_zone" "backup" {
  name                = "privatelink.${local.region}.backup.windowsazure.com"
  resource_group_name = "rg-hub"
}

resource "azurerm_private_dns_zone" "blob" {
  name                = "privatelink.blob.core.windows.net"
  resource_group_name = "rg-hub"
}

resource "azurerm_private_dns_zone" "queue" {
  name                = "privatelink.queue.core.windows.net"
  resource_group_name = "rg-hub"
}

resource "azurerm_private_dns_zone_virtual_network_link" "backup" {
  name                  = "hub"
  resource_group_name   = "rg-hub"
  private_dns_zone_name = azurerm_private_dns_zone.backup.name
  virtual_network_id    = azurerm_virtual_network.hub.id
}

resource "azurerm_private_dns_zone_virtual_network_link" "blob" {
  name                  = "hub"
  resource_group_name   = "rg-hub"
  private_dns_zone_name = azurerm_private_dns_zone.blob.name
  virtual_network_id    = azurerm_virtual_network.hub.id
}

resource "azurerm_private_dns_zone_virtual_network_link" "queue" {
  name                  = "hub"
  resource_group_name   = "rg-hub"
  private_dns_zone_name = azurerm_private_dns_zone.queue.name
  virtual_network_id    = azurerm_virtual_network.hub.id
}

resource "azurerm_private_endpoint" "backup" {
  name                = "pep-rsv-hub"
  location            = local.region
  resource_group_name = "rg-hub"
  subnet_id           = azurerm_subnet.pe.id

  private_service_connection {
    name                           = "backup"
    private_connection_resource_id = azurerm_recovery_services_vault.rsv.id
    subresource_names              = ["AzureBackup"]
    is_manual_connection           = false
  }

  private_dns_zone_group {
    name = "backup"
    private_dns_zone_ids = [
      azurerm_private_dns_zone.backup.id,
      azurerm_private_dns_zone.blob.id,
      azurerm_private_dns_zone.queue.id,
    ]
  }
}
