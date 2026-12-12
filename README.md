# privatelink-dns-lint

Will this Azure private endpoint actually resolve privately? `privatelink-dns-lint` answers that from Terraform or Bicep, before anything is deployed, and then proves each answer by looking the name up in real CoreDNS servers built from the configuration.

It needs no Azure account, no credentials and no network (Bicep registry modules aside, see the limits section). It is a research prototype: every number below comes from the fixtures and the frozen corpus in this repo, and its limits are listed at the end.

## Why

A private endpoint only works if its name resolves to the private IP *from the VNet that uses it*. That depends on four things, none of which `terraform plan` checks:

1. the zone group uses the zone Microsoft's table requires for that service and subresource,
2. that zone is linked to the VNet that does the lookup (for hub-and-spoke, the hub where the spoke's DNS server is),
3. no other zone with the same name, linked to that VNet, shadows it,
4. something actually writes the A record.

Get one wrong and the name quietly resolves to the public address, or to nothing. Real reports of exactly this:

| report | what broke |
|---|---|
| [microsoft/scope#1483](https://github.com/microsoft/scope/issues/1483) | Managed Redis endpoint put on the Redis Enterprise zone; every app timed out |
| [Azure/Azure-Landing-Zones#4304](https://github.com/Azure/Azure-Landing-Zones/issues/4304) | DNS left to the landing-zone policies, which have no Managed Redis policy |
| [Azure/enterprise-azure-policy-as-code#1456](https://github.com/Azure/enterprise-azure-policy-as-code/issues/1456) | Backup zone named with the region instead of its geo-code |
| Microsoft Tech Community, 2026-10-12, "Verifying private network paths before you deploy" | a read-only `az` script against a *deployed* environment; its author lists a real lookup from a VM as the remaining gap |

No existing linter covers this (checked 2026-12-04: checkov, KICS, tflint-ruleset-azurerm, PSRule for Azure). The landing-zone `DeployIfNotExists` policies fix zone groups after deployment, in a live subscription, and two of the reports above are bugs in them. Details: [day1/VERDICT.md](day1/VERDICT.md).

## Quick start

Go 1.26 or later. Bicep input also needs the [Bicep CLI](https://github.com/Azure/bicep) on `PATH` (or set `BICEP`).

```sh
go build .
./privatelink-dns-lint scan  path/to/infra    # every endpoint, where it is, what could be worked out
./privatelink-dns-lint check path/to/infra    # findings; exit 1 if any error
./privatelink-dns-lint prove path/to/infra    # CoreDNS lookups, as written and with the fixes
```

A path is a directory (searched for Terraform root modules and `.bicep` files) or one `.bicep` file. On `testdata/hub-spoke`, where the spoke VNet sends lookups to a DNS server in the hub:

```
$ privatelink-dns-lint check hub-spoke
main.tf:80: error [not-linked] azurerm_private_endpoint.kv: privatelink.vaultcore.azure.net isn't linked to VNet vnet-hub (where VNet vnet-spoke's DNS server is), so kv-hubspoke-01.vault.azure.net resolves to the public address there; its link to the endpoint's own VNet isn't used, because that VNet sends lookups to its DNS server
    fix: add a virtual network link from privatelink.vaultcore.azure.net to VNet vnet-hub (where VNet vnet-spoke's DNS server is)
main.tf:201: error [duplicate-zone] azurerm_private_endpoint.queue: records go to privatelink.queue.core.windows.net (main.tf:116), but VNet vnet-hub (where VNet vnet-spoke's DNS server is) resolves privatelink.queue.core.windows.net through another zone with the same name (main.tf:104): NXDOMAIN
    fix: point the zone group at the zone linked to VNet vnet-hub (where VNet vnet-spoke's DNS server is)
main.tf:207: error [no-zone-group] azurerm_private_endpoint.file: no private DNS zone group, so nothing registers sthubspoke01.file.core.windows.net in privatelink.file.core.windows.net; from VNet vnet-hub (where VNet vnet-spoke's DNS server is) the linked zone has no record for it and falls back to the public address
    fix: add a private_dns_zone_group with the privatelink.file.core.windows.net zone, linked to VNet vnet-hub (where VNet vnet-spoke's DNS server is)
main.tf:221: note [unchecked] azurerm_private_endpoint.kv2: VNet vnet-spoke2 uses custom DNS servers that the configuration doesn't spell out, so links can't be checked

$ privatelink-dns-lint prove hub-spoke
main.tf:150 azurerm_private_endpoint.kv: kv-hubspoke-01.vault.azure.net from vnet-spoke: as written PUBLIC 203.0.113.1, fixed PRIVATE 10.250.0.4
main.tf:169 azurerm_private_endpoint.blob: sthubspoke01.blob.core.windows.net from vnet-spoke: as written PRIVATE 10.250.0.5, fixed PRIVATE 10.250.0.5
main.tf:188 azurerm_private_endpoint.queue: sthubspoke01.queue.core.windows.net from vnet-spoke: as written NXDOMAIN, fixed PRIVATE 10.250.0.6
main.tf:207 azurerm_private_endpoint.file: sthubspoke01.file.core.windows.net from vnet-spoke: as written PUBLIC 203.0.113.22, fixed PRIVATE 10.250.0.7
```

## Rules

| rule | severity | meaning |
|---|---|---|
| `wrong-zone` | error | the zone group uses a zone the service's names don't live under, so nothing is registered where lookups go |
| `missing-zone` | error, or warning when other required zones are present | a required zone is absent from the zone group |
| `no-zone-group` | error | nothing registers the endpoint's A record (unless a hand-written record in a linked zone does) |
| `not-linked` | error | the zone isn't linked to the VNet that resolves it |
| `duplicate-zone` | error | another zone with the same name is linked to the resolving VNet, so the record is shadowed |
| `unused-zone` | info | the zone group also holds a zone where none of the service's names live; harmless |
| `unchecked` | note | something needed is unknown or defined elsewhere (an input with no default, a zone, link or record in another stack, DNS servers that aren't spelled out, a sovereign cloud); the tool says what instead of guessing |

## How it works

- **Readers.** Terraform is read from HCL source: `for_each`/`count`, local modules, `dynamic` blocks, the common AVM `private_endpoints` input, variable defaults, locals and references between resources. Bicep goes through `bicep build` and an offline evaluator for the ARM JSON (parameters, variables, copy loops, conditions, nested deployments and their outputs, `reference()`). Every endpoint is reported at its exact file and line, inside modules too.
- **Zone table.** All 93 rows (103 subresource entries) of Microsoft's [Azure services DNS zone configuration](https://learn.microsoft.com/azure/private-link/private-endpoint-dns) table, generated by `zones_gen.go` from a pinned commit, including the footnotes that change what is required: `scm.` and `<region>.data.` names live in the parent zone; some zones are optional (Event Hubs and Service Bus partitioned DNS, IoT Hub's Service Bus zone, DICOM); Foundry zones depend on the account `kind`; Redis zones on the SKU; Backup zones on the region's geo-code.
- **Resolution.** A VNet whose first DNS server is an IP inside another VNet (a hub DNS server or Private Resolver) resolves through that VNet's links, followed across forwarders. `168.63.129.16` or no servers means the VNet itself. Unknown servers make the link checks `unchecked`.
- **Proof.** Public DNS is one CoreDNS server where each public name CNAMEs into its privatelink name, which has a public A record, as Microsoft documents. Each resolving VNet gets a CoreDNS server that answers from the zones linked to it, holds records only where a zone group (or a hand-written record) puts them, honours "fall back to internet" (`NxDomainRedirect`), and forwards the rest to public DNS. The client follows CNAMEs one hop at a time. Each endpoint is looked up as written and again with the suggested fix applied. CoreDNS runs in-process on 127.0.0.1; nothing leaves the machine.

## Tests

`go test ./...` (about a minute) checks:

- **fixtures** reproducing each report, hub-and-spoke cases and every reader bug the source reviews below found, in Terraform and Bicep: exact findings at exact `file:line`, and the CoreDNS result of every name as written and fixed;
- **every row of the zone table** four ways (correct, no zone group, wrong zone, unlinked): the checks find exactly the planted problem and CoreDNS proves all 121 names;
- **the scanner** on modules, `for_each` keys, AVM inputs and Bicep modules, and the hub-and-spoke resolver.

CI runs the same with the Bicep CLI installed, pinned by SHA-256.

## Results on public code

**Corpus.** A GitHub code search on 2026-12-04 for `azurerm_private_endpoint` in `.tf` files and `Microsoft.Network/privateEndpoints` in `.bicep` files found 8,491 units: a Terraform directory or a Bicep file. That count is a lower bound, because one of the size ranges the search was split into hit GitHub's 1,000-result cap. The benchmark uses a uniform sample: the 3,000 units with the smallest hash of repository, directory, kind and commit. 2,998 of them could be fetched, from 2,291 repositories. Each one is pinned to a commit and blob SHA in `corpus/manifest.jsonl`, and `corpus/fetch.py` downloads the same bytes again.

Of those units, 2,771 were read directly and 37 through a caller in the same repository. 190 failed: 159 Bicep files that don't compile on their own (most often because they load a file the corpus doesn't fetch, BCP091) and 31 Terraform directories that don't parse.

**What the tool reported.** The corpus has 4,205 endpoints in 1,831 repositories: 2,531 in Terraform and 1,674 in Bicep.

| verdict | endpoints |
|---|---|
| flagged (an error or a warning) | 385: `no-zone-group` 322, `wrong-zone` 30, `not-linked` 17, `missing-zone` 15, `duplicate-zone` 1 |
| pass | 477 |
| can't tell (`unchecked`) | 3,343 |

Most of the "can't tell" endpoints sit in reusable modules. 2,714 take their subnet (2,595), target (1,678) or zone group (1,689) from inputs that have no default, data sources or remote state. The other 629 depend on something outside the configuration, such as a zone defined in another stack or DNS servers that aren't spelled out. Pointing the tool at the root module that calls a module resolves its inputs.

**Proof.** CoreDNS looked up 754 names for the 623 endpoints that the checks could fully decide. Those endpoints are in 313 repositories. The checks and CoreDNS agree on every one:

- **151 broken**, in 85 repositories. As written, 174 of their names fail: 149 resolve to the public address and 25 get NXDOMAIN. By rule: `no-zone-group` 120, `not-linked` 17, `wrong-zone` 8, `missing-zone` 5, `duplicate-zone` 1.
- **472 ok.**
- With the suggested fix applied, all 754 names resolve privately.

Agreement is expected, because the proof runs on the same model the checks read. What the proof adds is evidence that the DNS reasoning holds: links, shadowing, fallback, and NXDOMAIN versus public. It also caught one incomplete fix. A configuration had linked a private zone named `redis.cache.windows.net`, the public zone's own name. Putting the right zone in the zone group still left every Redis name on NXDOMAIN, so the `wrong-zone` fix now also says to delete that zone ([testdata/public-zone-name](testdata/public-zone-name)).

234 flagged endpoints weren't proved: 150 because their subnet comes from an input, and the rest because of loops, or a VNet or DNS servers the configuration doesn't spell out. The finding itself doesn't need the VNet, but the proof does.

**Source review.** A misread of the source fools the checks and the proof alike, so samples of findings were also reviewed against the original code, independently of the tool's reader. Each round had two separate reviews. All verdicts are in [bench/review.jsonl](bench/review.jsonl).

- **Round 1** had 44 endpoints, before any fixes. All 8 passes were correct. Of the 36 flagged endpoints:
  - 15 were correct;
  - 4 had a real defect in the code that the repository handles elsewhere (a policy or another stack);
  - 16 were wrong: 9 azurerm 5.x links that name the zone by ID, 3 Azure Government zones, 2 hand-written records with apply-time IPs that the reader dropped, and 2 modules judged on an input's empty default;
  - 1 was unclear.

  Each wrong one became a fixture and a fix.
- **Round 2** had 30 new flagged endpoints, drawn after those fixes and stratified by rule. 24 were correct. Weighted by how often each rule fires, about 83% of flagged endpoints are real defects as written (the 95% interval on 30 items is roughly 63% to 90%). Of the 6 wrong:
  - 5 came from reader bugs, now fixed with fixtures: two Bicep endpoints whose unknown names collided, a literal VNet ID, a record in another stack's zone, and Static Web Apps' alternative zones;
  - 1 is the consumer-VNet limit below.

  Also, 8 of the 24 correct findings are in test fixtures or sample inputs for other tools rather than deployed infrastructure. The estimate was measured on the run before the round 2 fixes; the counts above are from after them.

**Against the honest baseline.** The baseline is the landing-zone `Deploy-Private-DNS-Zones` policy set, applied statically: for each endpoint, which zone would the policy put in its zone group?

- **Proved-broken endpoints that have a zone group (31).** The policy view flags 10, passes 18 and has no row for 3. The 18 it passes are 15 `not-linked`, 2 missing a second zone and 1 duplicate zone: a zone-group policy can't see links or shadowing.
- **Proved-ok endpoints (472).** It would flag 21: 20 Foundry or Azure OpenAI accounts, because the policy knows only the `cognitiveservices` zone, plus 1 container registry.
- **Proved-broken endpoints with no zone group (120).** Deployed, the policy would add the right zone for 91 and a wrong one for 3 (Foundry accounts). It has no row for 26: SQL Database 14, PostgreSQL 10, MySQL 1 and API Management 1.

The policy also acts after deployment in a live subscription, which a static check can't do. As a pre-deployment check, its own zone table misses links, shadowing and several common services.

**Reproduce.** Run `python corpus/fetch.py download` (needs an authenticated `gh`), then `privatelink-dns-lint bench corpus/manifest.jsonl corpus/raw baseline/alz.json bench`. It needs the Bicep CLI on `PATH`, and a full run takes about 25 minutes on a laptop. It writes `results.jsonl` (one line per endpoint), `summary.json` and `summary.md`, and `problems.tsv` (units that couldn't be read).

## Limits

- **The table is shared.** The checks and the simulated public DNS both come from Microsoft's table. If the table is wrong, both are wrong together. The simulation still independently proves the consequences of the configuration: links, record placement, shadowing, NXDOMAIN versus public.
- **Some names aren't known before deployment.** Names built from IDs (Backup vaults, Container Apps environments) or only known after apply (a random suffix) use stand-ins; zones with `{subzone}`, `{dnsPrefix}` or `{partitionId}` are matched but not proved.
- **The consumer is assumed to be in the endpoint's VNet** (or the VNet its DNS server is in). Clients in other VNets, on-premises forwarders, DNS forwarding rulesets, NIC-level DNS servers and a firewall's DNS proxy are not modelled. A zone linked only to a peered client VNet is reported `not-linked` even when that is intended (one of the 30 findings in the second source review).
- **Terraform is read from source, not from a plan.** A plan needs an authenticated provider; source doesn't. Values that only exist at apply time, or come from data sources and remote state, show up as `unchecked`. A hand-written A record whose value is only known at apply time is assumed to hold the endpoint's private IP.
- **Modules on their own have unknown inputs.** A module directory is read through its callers when they are in the same tree; on its own, its variables only have their defaults. A zone group that an input switches on or off is `unchecked` only when the input is used directly; provider aliases passed into modules are not followed.
- **Bicep registry modules** need network access for `bicep restore`; without it those files are skipped and reported. A `.bicep` file is read only if it, or a local module it calls, declares a private endpoint, so endpoints created inside registry modules are missed.
- **Commercial cloud only.** Configurations for Azure Government or Azure in China are reported `unchecked`.

## Licences

- **This repository:** all rights reserved; see [LICENSE](LICENSE).
- **Zone table and Backup geo-codes:** generated from [MicrosoftDocs/azure-docs](https://github.com/MicrosoftDocs/azure-docs) at commits `b766d7c` (zone table) and `1a234f5` (geo-codes), CC BY 4.0. Source URLs are recorded in `zones.json`.
- **Baseline:** `baseline/alz.json` is generated by `baseline/alz_gen.py` from [Azure/Azure-Landing-Zones-Library](https://github.com/Azure/Azure-Landing-Zones-Library) at `1891357` and [Azure/azure-policy](https://github.com/Azure/azure-policy) at `ef6a0f9`, both MIT.
- **Dependencies:** CoreDNS (Apache-2.0, linked in-process: `file`, `forward` and `bind` plugins), hashicorp/hcl v2 (MPL-2.0), go-cty (MIT), miekg/dns (BSD-3-Clause).
- **Corpus:** stored as pointers only (repository, commit, path, blob SHA, licence) in `corpus/manifest.jsonl`; `corpus/fetch.py` downloads the files again. No third-party file is committed here.
