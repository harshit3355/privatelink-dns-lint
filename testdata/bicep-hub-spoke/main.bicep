// Hub and spoke in Bicep: the spoke's DNS server is in the hub. The vault zone is linked to the
// spoke only, and the blob endpoint has no zone group while its zone falls back to internet.
param location string = 'northeurope'

resource hub 'Microsoft.Network/virtualNetworks@2024-05-01' = {
  name: 'vnet-hub'
  location: location
  properties: {
    addressSpace: { addressPrefixes: ['10.0.0.0/16'] }
  }
}

resource spoke 'Microsoft.Network/virtualNetworks@2024-05-01' = {
  name: 'vnet-spoke'
  location: location
  properties: {
    addressSpace: { addressPrefixes: ['10.1.0.0/16'] }
    dhcpOptions: { dnsServers: ['10.0.0.4'] }
    subnets: [
      { name: 'snet-pe', properties: { addressPrefix: '10.1.1.0/24' } }
    ]
  }
}

resource vaultZone 'Microsoft.Network/privateDnsZones@2024-06-01' = {
  name: 'privatelink.vaultcore.azure.net'
  location: 'global'

  resource spokeLink 'virtualNetworkLinks' = {
    name: 'spoke'
    location: 'global'
    properties: {
      registrationEnabled: false
      virtualNetwork: { id: spoke.id }
    }
  }
}

resource blobZone 'Microsoft.Network/privateDnsZones@2024-06-01' = {
  name: 'privatelink.blob.core.windows.net'
  location: 'global'

  resource hubLink 'virtualNetworkLinks' = {
    name: 'hub'
    location: 'global'
    properties: {
      registrationEnabled: false
      resolutionPolicy: 'NxDomainRedirect'
      virtualNetwork: { id: hub.id }
    }
  }
}

resource kv 'Microsoft.KeyVault/vaults@2024-11-01' = {
  name: 'kv-bicephub-01'
  location: location
  properties: {
    tenantId: subscription().tenantId
    sku: { family: 'A', name: 'standard' }
  }
}

resource sa 'Microsoft.Storage/storageAccounts@2024-01-01' = {
  name: 'stbicephub01'
  location: location
  sku: { name: 'Standard_LRS' }
  kind: 'StorageV2'
}

resource kvPe 'Microsoft.Network/privateEndpoints@2024-05-01' = {
  name: 'pe-kv'
  location: location
  properties: {
    subnet: { id: '${spoke.id}/subnets/snet-pe' }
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

resource blobPe 'Microsoft.Network/privateEndpoints@2024-05-01' = {
  name: 'pe-blob'
  location: location
  properties: {
    subnet: { id: '${spoke.id}/subnets/snet-pe' }
    privateLinkServiceConnections: [
      { name: 'blob', properties: { privateLinkServiceId: sa.id, groupIds: ['blob'] } }
    ]
  }
}
