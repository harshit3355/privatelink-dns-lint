// Found by reviewing the benchmark's findings: the subnet ID is built with resourceId() in the
// deployment's resource group, and the VNet link uses a literal VNet ID with the same VNet name.
// The deployment's resource group isn't known, so they may or may not be the same VNet: unchecked,
// instead of not-linked.
param vnetName string = 'vnet-app'
param vnetId string = '/subscriptions/11111111-1111-1111-1111-111111111111/resourceGroups/rg-app/providers/Microsoft.Network/virtualNetworks/vnet-app'
param location string = 'westeurope'

resource kv 'Microsoft.KeyVault/vaults@2024-11-01' = {
  name: 'kv-vnetid-01'
  location: location
  properties: {
    tenantId: subscription().tenantId
    sku: { family: 'A', name: 'standard' }
  }
}

resource vaultZone 'Microsoft.Network/privateDnsZones@2024-06-01' = {
  name: 'privatelink.vaultcore.azure.net'
  location: 'global'
}

#disable-next-line use-parent-property
resource vaultLink 'Microsoft.Network/privateDnsZones/virtualNetworkLinks@2024-06-01' = {
  name: 'privatelink.vaultcore.azure.net/app'
  location: 'global'
  properties: {
    registrationEnabled: false
    virtualNetwork: { id: vnetId }
  }
  dependsOn: [vaultZone]
}

resource kvPe 'Microsoft.Network/privateEndpoints@2024-05-01' = {
  name: 'pe-kv'
  location: location
  properties: {
    subnet: { id: resourceId('Microsoft.Network/virtualNetworks/subnets', vnetName, 'snet-pe') }
    privateLinkServiceConnections: [
      { name: 'kv', properties: { privateLinkServiceId: kv.id, groupIds: ['vault'] } }
    ]
  }

  resource zoneGroup 'privateDnsZoneGroups' = {
    name: 'default'
    properties: {
      privateDnsZoneConfigs: [
        { name: 'vault', properties: { privateDnsZoneId: vaultZone.id } }
      ]
    }
  }
}
