# Reader cases found by reviewing the benchmark's findings:
#
# - blob: azurerm 5.x links name the zone by private_dns_zone_id. Linked, so no finding.
# - kv: no zone group, but a hand-written A record whose value is the endpoint's private IP,
#   only known after apply, in a linked zone. No finding.
# - file: the zone group is left out by an input (default null). Whoever sets the input decides,
#   so it can't be judged from the defaults: unchecked.

variable "file_zone_id" {
  default = null
}

resource "azurerm_virtual_network" "app" {
  name                = "vnet-app"
  location            = "northeurope"
  resource_group_name = "rg-app"
  address_space       = ["10.70.0.0/16"]
}

resource "azurerm_subnet" "pe" {
  name                 = "snet-pe"
  resource_group_name  = "rg-app"
  virtual_network_name = azurerm_virtual_network.app.name
  address_prefixes     = ["10.70.1.0/24"]
}

resource "azurerm_storage_account" "st" {
  name                     = "stzoneids01"
  location                 = "northeurope"
  resource_group_name      = "rg-app"
  account_tier             = "Standard"
  account_replication_type = "LRS"
}

resource "azurerm_key_vault" "kv" {
  name                = "kv-zoneids-01"
  location            = "northeurope"
  resource_group_name = "rg-app"
  tenant_id           = "00000000-0000-0000-0000-000000000000"
  sku_name            = "standard"
}

resource "azurerm_private_dns_zone" "blob" {
  name                = "privatelink.blob.core.windows.net"
  resource_group_name = "rg-app"
}

resource "azurerm_private_dns_zone" "kv" {
  name                = "privatelink.vaultcore.azure.net"
  resource_group_name = "rg-app"
}

resource "azurerm_private_dns_zone_virtual_network_link" "blob" {
  name                = "app"
  private_dns_zone_id = azurerm_private_dns_zone.blob.id
  virtual_network_id  = azurerm_virtual_network.app.id
}

resource "azurerm_private_dns_zone_virtual_network_link" "kv" {
  name                = "app"
  private_dns_zone_id = azurerm_private_dns_zone.kv.id
  virtual_network_id  = azurerm_virtual_network.app.id
}

resource "azurerm_private_endpoint" "blob" {
  name                = "pe-blob"
  location            = "northeurope"
  resource_group_name = "rg-app"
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

resource "azurerm_private_endpoint" "kv" {
  name                = "pe-kv"
  location            = "northeurope"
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
  name                = "kv-zoneids-01"
  zone_name           = azurerm_private_dns_zone.kv.name
  resource_group_name = "rg-app"
  ttl                 = 300
  records             = [azurerm_private_endpoint.kv.private_service_connection[0].private_ip_address]
}

resource "azurerm_private_endpoint" "file" {
  name                = "pe-file"
  location            = "northeurope"
  resource_group_name = "rg-app"
  subnet_id           = azurerm_subnet.pe.id

  private_service_connection {
    name                           = "file"
    private_connection_resource_id = azurerm_storage_account.st.id
    subresource_names              = ["file"]
    is_manual_connection           = false
  }

  dynamic "private_dns_zone_group" {
    for_each = var.file_zone_id == null ? [] : [var.file_zone_id]
    content {
      name                 = "default"
      private_dns_zone_ids = [private_dns_zone_group.value]
    }
  }
}
