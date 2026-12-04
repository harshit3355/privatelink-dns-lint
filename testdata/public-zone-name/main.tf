# Found in the benchmark: the zone group uses a private zone named redis.cache.windows.net, the
# public zone's own name, linked to the VNet. It answers for every Redis name, so lookups get
# NXDOMAIN, and putting the right zone in the zone group isn't enough: the fix also deletes it.
# The cache's name is only known after apply (random_pet), so the proof uses a stand-in.

resource "random_pet" "name" {}

resource "azurerm_virtual_network" "app" {
  name                = "vnet-app"
  location            = "eastus"
  resource_group_name = "rg-app"
  address_space       = ["10.40.0.0/16"]
}

resource "azurerm_subnet" "pe" {
  name                 = "snet-pe"
  resource_group_name  = "rg-app"
  virtual_network_name = azurerm_virtual_network.app.name
  address_prefixes     = ["10.40.1.0/24"]
}

resource "azurerm_redis_cache" "cache" {
  name                = "redis-${random_pet.name.id}"
  location            = "eastus"
  resource_group_name = "rg-app"
  capacity            = 1
  family              = "C"
  sku_name            = "Standard"
}

resource "azurerm_private_dns_zone" "redis" {
  name                = "redis.cache.windows.net"
  resource_group_name = "rg-app"
}

resource "azurerm_private_dns_zone_virtual_network_link" "redis" {
  name                  = "app"
  resource_group_name   = "rg-app"
  private_dns_zone_name = azurerm_private_dns_zone.redis.name
  virtual_network_id    = azurerm_virtual_network.app.id
}

resource "azurerm_private_endpoint" "cache" {
  name                = "pe-redis"
  location            = "eastus"
  resource_group_name = "rg-app"
  subnet_id           = azurerm_subnet.pe.id

  private_service_connection {
    name                           = "redis"
    private_connection_resource_id = azurerm_redis_cache.cache.id
    subresource_names              = ["redisCache"]
    is_manual_connection           = false
  }

  private_dns_zone_group {
    name                 = "default"
    private_dns_zone_ids = [azurerm_private_dns_zone.redis.id]
  }
}
