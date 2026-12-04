# Reproduces Azure/Azure-Landing-Zones#4304: DNS for private endpoints is left to the landing
# zone's "Configure Azure PaaS services to use private DNS zones" policies, which had no policy
# for Azure Managed Redis. The central zone exists and is linked, but nothing creates the zone
# group, so the zone has no record and the name doesn't resolve.

resource "azurerm_virtual_network" "spoke" {
  name                = "vnet-spoke"
  location            = "swedencentral"
  resource_group_name = "rg-spoke"
  address_space       = ["10.30.0.0/16"]
}

resource "azurerm_subnet" "pe" {
  name                 = "snet-pe"
  resource_group_name  = "rg-spoke"
  virtual_network_name = azurerm_virtual_network.spoke.name
  address_prefixes     = ["10.30.1.0/24"]
}

resource "azurerm_private_dns_zone" "redis" {
  name                = "privatelink.redis.azure.net"
  resource_group_name = "rg-dns"
}

resource "azurerm_private_dns_zone_virtual_network_link" "spoke" {
  name                  = "spoke"
  resource_group_name   = "rg-dns"
  private_dns_zone_name = azurerm_private_dns_zone.redis.name
  virtual_network_id    = azurerm_virtual_network.spoke.id
}

resource "azurerm_managed_redis" "cache" {
  name                = "redis-orders"
  resource_group_name = "rg-spoke"
  location            = "swedencentral"
  sku_name            = "Balanced_B3"
}

resource "azurerm_private_endpoint" "redis" {
  name                = "pep-redis-orders"
  location            = "swedencentral"
  resource_group_name = "rg-spoke"
  subnet_id           = azurerm_subnet.pe.id

  private_service_connection {
    name                           = "redis"
    private_connection_resource_id = azurerm_managed_redis.cache.id
    subresource_names              = ["redisEnterprise"]
    is_manual_connection           = false
  }

  # No private_dns_zone_group: a DeployIfNotExists policy is expected to add it.
}
