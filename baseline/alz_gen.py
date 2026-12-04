#!/usr/bin/env python3
"""Regenerate alz.json: the ALZ "Deploy-Private-DNS-Zones" initiative as a static
(private-endpoint type, groupId) -> private DNS zone table. Stdlib + `gh` only.
Writes what the pinned files say, bugs included; nothing is corrected."""
import json, re, subprocess, pathlib
from concurrent.futures import ThreadPoolExecutor

LIB, LIB_SHA = "Azure/Azure-Landing-Zones-Library", "189135720f8f93cee3e25838c89cc5b87210761a"
SET = "platform/alz/policy_set_definitions/Deploy-Private-DNS-Zones.alz_policy_set_definition.json"
ASN = "platform/alz/policy_assignments/Deploy-Private-DNS-Zones.alz_policy_assignment.json"
# The set references Azure built-in policies by GUID; those live in Azure/azure-policy.
AP, AP_SHA = "Azure/azure-policy", "ef6a0f9af504ba0a6171aa4199a0d60065595675"
AP_DIR = "built-in-policies/policyDefinitions/"
BUILTIN = {
    "028bbd88-e9b5-461f-9424-a1b63a7bee1a": "Storage/StoragePrivateDnsZoneGroup_Table.json",
    "06695360-db88-47f6-b976-7500d4297475": "Storage/StorageSync_PrivateDNSZone_DINE.json",
    "0b026355-49cb-467b-8ac4-f777874e175a": "Web PubSub/PrivateEndpointDNSZone_DINE.json",
    "0eddd7f3-3d9b-4927-a07a-806e8ac9486c": "Azure Databricks/Databricks_PrivateDNSZone_DINE.json",
    "1e5ed725-f16c-478b-bd4b-7bfa2f7940b9": "Synapse/WorkspaceUsePrivateDnsZones_DINE.json",
    "34804460-d88b-4922-a7ca-537165e060ed": "Desktop Virtualization/DVWorkspace_PrivateDNSZone_DINE.json",
    "437914ee-c176-4fff-8986-7e05eb971365": "Monitoring/AzureMonitorPrivateLinkScopes_PrivateDNSZones_DINE.json",
    "43d6e3bd-fc6a-4b44-8b4d-2151d8736a11": "HDInsight/PrivateDNSZone_DINE.json",
    "4c8537f8-cd1b-49ec-b704-18e82a42fd58": "Managed Grafana/AMG_PrivateDNSZone_DINE.json",
    "4ec38ebc-381f-45ee-81a4-acbc4be878f8": "Batch/PrivateDnsZones_DINE.json",
    "55c4db33-97b0-437b-8469-c4f4498f5df9": "Azure Arc/Arc_PrivateEndpoint_DNS_DINE.json",
    "6a4e6f44-f2af-4082-9702-033c9e88b9f8": "Bot Service/PrivateDNSZone_DINE.json",
    "6dd01e4f-1be1-4e80-9d0b-d109e04cb064": "Automation/Account_PrivateDnsZones_DINE.json",
    "6df98d03-368a-4438-8730-a93c4d7693d6": "Storage/StoragePrivateDnsZoneGroup_File.json",
    "7590a335-57cf-4c95-babd-ecbc8fafeb1f": "Migrate/PrivateDNSZone_DINE.json",
    "75973700-529f-4de2-b794-fb9b6781b6b0": "Storage/StoragePrivateDnsZoneGroup_Blob.json",
    "7a860e27-9ca2-4fc6-822d-c2d248c300df": "App Configuration/PrivateLink_DNSZone_DINE.json",
    "83c6fe0f-2316-444a-99a1-1ecd8a7872ca": "Storage/StoragePrivateDnsZoneGroup_DFS.json",
    "86cd96e1-1745-420d-94d4-d3f2fe415aa4": "Data Factory/PrivateDnsZones_DINE.json",
    "90bd4cb3-9f59-45f7-a6ca-f69db2726671": "Storage/StoragePrivateDnsZoneGroup_DFSSecondary.json",
    "9427df23-0f42-4e1e-bf99-a6133d841c4a": "Desktop Virtualization/DVHostpool_PrivateDNSZone_DINE.json",
    "942bd215-1a66-44be-af65-6a1c0318dbe2": "Site Recovery/PrivateDnsZones_DINE.json",
    "9adab2a5-05ba-4fbd-831a-5bf958d04218": "Storage/StoragePrivateDnsZoneGroup_Web.json",
    "a222b93a-e6c2-4c01-817f-21e092455b2a": "Internet of Things/DeviceUpdate_DeployPrivateDnsZoneForPrivateEndpoint_DINE.json",
    "a63cc0bd-cda4-4178-b705-37dc439d3e0f": "Cosmos DB/Cosmos_PrivateDNSZone_DINE.json",
    "aaa64d2d-2fa3-45e5-b332-0b031b9b30e8": "Internet of Things/IoTDps_DeployPrivateDnsZoneForPrivateEndpoint_DINE.json",
    "ac673a9a-f77d-4846-b2d8-a57f8e1c01d4": "Key Vault/AutoConfigure_PrivateDNSZone_DINE.json",
    "af783da1-4ad1-42be-800d-d19c70038820": "Backup/AzBackupRSVault_PeDnsConfigDINE.json",
    "b0e86710-7fb7-4a6c-a064-32e9b829509e": "SignalR/PrivateEndpointDNSZone_DINE.json",
    "b318f84a-b872-429b-ac6d-a01b96814452": "App Service/PrivateZoneGroup_DINE.json",
    "b4a7f6c1-585e-4177-ad5b-c2c93f4bb991": "Media Services/PrivateLinkDns_DINE.json",
    "baf19753-7502-405f-8745-370519b20483": "Event Grid/Topics_PrivateDNSZone_DINE.json",
    "bc05b96c-0b36-4ca9-82f0-5c53f96ce05a": "Compute/DiskAccesses_PrivateDnsZones_DINE.json",
    "bcff79fb-2b0d-47c9-97e5-3023479b00d1": "Storage/StoragePrivateDnsZoneGroup_Queue.json",
    "c1d634a5-f73d-4cdd-889f-2cc7006eb47f": "Storage/StoragePrivateDnsZoneGroup_TableSecondary.json",
    "c4bc6f10-cb41-49eb-b000-d5ab82e2a091": "Cognitive Services/PrivateDnsZones_DINE.json",
    "c99ce9c1-ced7-4c3e-aca0-10e69ce0cb02": "Internet of Things/IoTHub_DeployPrivateDnsZoneForPrivateEndpoint_DINE.json",
    "d19ae5f1-b303-4b82-9ca8-7682749faf0c": "Storage/StoragePrivateDnsZoneGroup_WebSecondary.json",
    "d389df0a-e0d7-4607-833c-75a6fdac2c2d": "Event Grid/Domains_PrivateDNSZone_DINE.json",
    "d627d7c6-ded5-481a-8f2e-7e16b1e6faf6": "Internet of Things/IoTCentral_DeployPrivateDnsZoneForPrivateEndpoint_DINE.json",
    "d847d34b-9337-4e2d-99a5-767e5ac9c582": "Storage/StoragePrivateDnsZoneGroup_BlobSecondary.json",
    "da9b4ae8-5ddc-48c5-b9c0-25f8abf7a3d6": "Storage/StoragePrivateDnsZoneGroup_QueueSecondary.json",
    "e016b22b-e0eb-436d-8fd7-160c4eaed6e2": "Cache/RedisCache_PrivateDNSZone_DINE.json",
    "e9585a95-5b8c-4d03-b193-dc7eb5ac4c32": "Container Registry/ACR_PrivateDNSZone_DINE.json",
    "ed66d4f5-8220-45dc-ab4a-20d1749c74e6": "Event Hub/PrivateDNSZone_DINE.json",
    "ee40564d-486e-4f68-a5ca-7a621edae0fb": "Machine Learning/Workspace_PrivateDnsZones_DINE.json",
    "f0fcf93c-c063-4071-9668-c47474bd3564": "Service Bus/PrivateDNSZone_DINE.json",
    "fbc14a67-53e4-4932-abcc-2049c6706009": "Search/PrivateDNSZone_DINE.json",
}

def gh(repo, sha, path):
    out = subprocess.run(["gh", "api", "-H", "Accept: application/vnd.github.raw",
                          f"repos/{repo}/contents/{path}?ref={sha}"],
                         capture_output=True, text=True, check=True, encoding="utf8").stdout
    return json.loads(out)

def group_ids(node, refparams, defparams):
    """groupId literals the built-in rule's `if` matches on (resolving [parameters('x')])."""
    found = []
    def val(v):
        m = re.fullmatch(r"\[parameters\('(\w+)'\)\]", v) if isinstance(v, str) else None
        if not m: return [v]
        p = m.group(1)
        r = refparams[p]["value"] if p in refparams else defparams[p].get("defaultValue")
        return r if isinstance(r, list) else [r]
    def walk(n):
        if isinstance(n, dict):
            if str(n.get("field", "")).endswith("groupIds[*]"):
                for k in ("equals", "in", "contains"):  # App Service uses `contains`
                    if k in n: found.extend(val(n[k]))
            for v in n.values(): walk(v)
        elif isinstance(n, list):
            for v in n: walk(v)
    walk(node)
    return found

def target_type(node):
    """Resource type from privateLinkServiceId `contains`, or None if the rule only checks groupId."""
    s = json.dumps(node)
    m = re.search(r'privateLinkServiceId", "contains": "([^"]+)"', s)
    return m.group(1).lower() if m else None

def main():
    pset = gh(LIB, LIB_SHA, SET)["properties"]
    asn = gh(LIB, LIB_SHA, ASN)["properties"]["parameters"]
    names = pset["parameters"]["dnsZoneNames"]["defaultValue"]
    refs = pset["policyDefinitions"]
    guids = sorted({r["policyDefinitionId"].rsplit("/", 1)[1] for r in refs})
    with ThreadPoolExecutor(8) as ex:
        defs = dict(zip(guids, ex.map(lambda g: gh(AP, AP_SHA, AP_DIR + BUILTIN[g]), guids)))
    entries, notes = [], []
    for r in refs:
        g = r["policyDefinitionId"].rsplit("/", 1)[1]
        d = defs[g]["properties"]
        # zone keys = dnsZoneNames.<key> used by each reference parameter, in parameter order
        keys = [re.search(r"dnsZoneNames'\)\.(\w+)", str(p["value"])).group(1)
                for p in r["parameters"].values() if "dnsZoneNames" in str(p.get("value"))]
        zones = [names[k].lower() for k in keys]
        for k, z in zip(keys, zones):  # compare with the assignment's explicit zone IDs
            az = asn.get(k, {}).get("value", "").rsplit("/", 1)[-1].lower()
            if az != z: notes.append(f"{r['policyDefinitionReferenceId']}: set dnsZoneNames.{k}={z!r} but assignment parameter {k} ends in {az!r}")
        typ = target_type(d["policyRule"]["if"])
        for gid in group_ids(d["policyRule"]["if"], r["parameters"], d["parameters"]):
            entries.append({"type": typ, "groupId": gid, "zones": zones, "policy": g,
                            "ref": r["policyDefinitionReferenceId"], "displayName": d["displayName"]})
    entries.sort(key=lambda e: (e["type"] or "", e["groupId"].lower(), e["ref"]))
    used = {k for r in refs for p in r["parameters"].values() for k in re.findall(r"dnsZoneNames'\)\.(\w+)", str(p.get("value")))}
    notes += [f"dnsZoneNames.{k}={v!r} is defined in the set but no policy reference uses it" for k, v in sorted(names.items()) if k not in used]
    notes.insert(0, "type is null where the built-in rule matches only privateEndpoints/...groupIds[*] and never names the target service; type cannot be derived from the files (use displayName/groupId).")
    notes.insert(1, "zones come from the set's dnsZoneNames defaults (the path taken when dnsZoneSubscriptionId is set); placeholders {regionname}/{regioncode} are kept literally. The assignment's literal IDs are compared in the notes below.")
    out = {"source": {"repo": LIB, "commit": LIB_SHA, "paths": [SET, ASN],
                      "builtin_policy_repo": {"repo": AP, "commit": AP_SHA, "license": gh_license()},
                      "license": gh_license(LIB)}, "entries": entries, "notes": notes}
    p = pathlib.Path(__file__).with_name("alz.json")
    p.write_text(json.dumps(out, indent=2, ensure_ascii=False) + chr(10), encoding="utf8")
    print(len(entries), "entries ->", p)

def gh_license(repo=AP):
    return subprocess.run(["gh", "api", f"repos/{repo}", "--jq", ".license.spdx_id"],
                          capture_output=True, text=True, check=True).stdout.strip()

if __name__ == "__main__":
    main()
