// Found by reviewing the benchmark's findings: two endpoints whose names are inputs with no default. The
// names can't be worked out, so which endpoint the zone group (declared with parent:) belongs to
// can't either: both are unchecked, instead of one getting the other's zone group.
param blobEndpointName string
param queueEndpointName string
param location string = 'westeurope'

resource vnet 'Microsoft.Network/virtualNetworks@2024-05-01' = {
  name: 'vnet-app'
  location: location
  properties: {
    addressSpace: { addressPrefixes: ['10.50.0.0/16'] }
    subnets: [
      { name: 'snet-pe', properties: { addressPrefix: '10.50.1.0/24' } }
    ]
  }
}

resource sa 'Microsoft.Storage/storageAccounts@2024-01-01' = {
  name: 'stunknown01'
  location: location
  sku: { name: 'Standard_LRS' }
  kind: 'StorageV2'
}

resource blobZone 'Microsoft.Network/privateDnsZones@2024-06-01' = {
  name: 'privatelink.blob.core.windows.net'
  location: 'global'

  resource link 'virtualNetworkLinks' = {
    name: 'app'
    location: 'global'
    properties: {
      registrationEnabled: false
      virtualNetwork: { id: vnet.id }
    }
  }
}

resource blobPe 'Microsoft.Network/privateEndpoints@2024-05-01' = {
  name: blobEndpointName
  location: location
  properties: {
    subnet: { id: '${vnet.id}/subnets/snet-pe' }
    privateLinkServiceConnections: [
      { name: 'blob', properties: { privateLinkServiceId: sa.id, groupIds: ['blob'] } }
    ]
  }
}

resource blobDns 'Microsoft.Network/privateEndpoints/privateDnsZoneGroups@2024-05-01' = {
  parent: blobPe
  name: 'default'
  properties: {
    privateDnsZoneConfigs: [
      { name: 'blob', properties: { privateDnsZoneId: blobZone.id } }
    ]
  }
}

resource queuePe 'Microsoft.Network/privateEndpoints@2024-05-01' = {
  name: queueEndpointName
  location: location
  properties: {
    subnet: { id: '${vnet.id}/subnets/snet-pe' }
    privateLinkServiceConnections: [
      { name: 'queue', properties: { privateLinkServiceId: sa.id, groupIds: ['queue'] } }
    ]
  }
}
