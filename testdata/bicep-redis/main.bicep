// Reproduces microsoft/scope#1483 in Bicep: a Managed Redis endpoint whose zone group uses the
// Redis Enterprise zone, so clients get the public address and time out. The Key Vault
// endpoint next to it is correct.
param location string = 'westeurope'
param name string = 'app'

var zoneNames = [
  'privatelink.redisenterprise.cache.azure.net'
  'privatelink.vaultcore.azure.net'
]

resource vnet 'Microsoft.Network/virtualNetworks@2024-05-01' = {
  name: 'vnet-${name}'
  location: location
  properties: {
    addressSpace: { addressPrefixes: ['10.20.0.0/16'] }
    subnets: [
      { name: 'snet-pe', properties: { addressPrefix: '10.20.1.0/24' } }
    ]
  }
}

resource redis 'Microsoft.Cache/redisEnterprise@2024-10-01' = {
  name: 'redis-${name}'
  location: location
  sku: { name: 'Balanced_B1' }
  properties: {}
}

resource kv 'Microsoft.KeyVault/vaults@2024-11-01' = {
  name: 'kv-${name}-01'
  location: location
  properties: {
    tenantId: subscription().tenantId
    sku: { family: 'A', name: 'standard' }
  }
}

resource zones 'Microsoft.Network/privateDnsZones@2024-06-01' = [for z in zoneNames: {
  name: z
  location: 'global'
}]

resource links 'Microsoft.Network/privateDnsZones/virtualNetworkLinks@2024-06-01' = [for (z, i) in zoneNames: {
  parent: zones[i]
  name: 'link-${name}'
  location: 'global'
  properties: {
    registrationEnabled: false
    virtualNetwork: { id: vnet.id }
  }
}]

module redisPe 'modules/private-endpoint.bicep' = {
  name: 'pe-redis'
  params: {
    name: 'pe-redis-${name}'
    location: location
    subnetId: '${vnet.id}/subnets/snet-pe'
    targetId: redis.id
    groupId: 'redisEnterprise'
    zoneId: zones[0].id
  }
}

module kvPe 'modules/private-endpoint.bicep' = {
  name: 'pe-kv'
  params: {
    name: 'pe-kv-${name}'
    location: location
    subnetId: '${vnet.id}/subnets/snet-pe'
    targetId: kv.id
    groupId: 'vault'
    zoneId: zones[1].id
  }
}
