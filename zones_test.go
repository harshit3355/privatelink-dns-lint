package main

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

func TestRequired(t *testing.T) {
	cases := []struct {
		typ, sub, region, flavor  string
		zones, optional, subnames string // comma-separated; zones "error" when there's no answer
	}{
		{"Microsoft.Cache/redisEnterprise", "redisEnterprise", "westeurope", "managed", "privatelink.redis.azure.net", "", ""},
		{"Microsoft.Cache/redisEnterprise", "redisEnterprise", "westeurope", "enterprise", "privatelink.redisenterprise.cache.azure.net", "", ""},
		{"Microsoft.Cache/redisEnterprise", "redisEnterprise", "westeurope", "", "error", "", ""},
		{"Microsoft.RecoveryServices/vaults", "AzureBackup", "Australia Southeast", "", "privatelink.ase.backup.windowsazure.com,privatelink.blob.core.windows.net,privatelink.queue.core.windows.net", "", ""},
		{"Microsoft.RecoveryServices/vaults", "AzureBackup", "", "", "error", "", ""},
		{"Microsoft.RecoveryServices/vaults", "AzureBackup", "moon", "", "error", "", ""},
		{"Microsoft.App/managedEnvironments", "managedEnvironments", "eastus", "", "privatelink.eastus.azurecontainerapps.io", "", ""},
		{"Microsoft.CognitiveServices/accounts", "account", "", "", "privatelink.cognitiveservices.azure.com,privatelink.openai.azure.com,privatelink.services.ai.azure.com", "", ""},
		{"Microsoft.CognitiveServices/accounts", "account", "", "aiservices", "privatelink.cognitiveservices.azure.com,privatelink.openai.azure.com,privatelink.services.ai.azure.com", "", ""},
		{"Microsoft.CognitiveServices/accounts", "account", "", "openai", "privatelink.openai.azure.com", "privatelink.cognitiveservices.azure.com,privatelink.services.ai.azure.com", ""},
		{"Microsoft.CognitiveServices/accounts", "account", "", "textanalytics", "privatelink.cognitiveservices.azure.com", "privatelink.openai.azure.com,privatelink.services.ai.azure.com", ""},
		{"Microsoft.KeyVault/vaults", "vault", "", "", "privatelink.vaultcore.azure.net", "", ""},
		{"Microsoft.EventHub/namespaces", "namespace", "", "", "privatelink.servicebus.windows.net", "privatelink.eventhubs.azure.net", ""},
		{"Microsoft.ServiceBus/namespaces", "namespace", "", "", "privatelink.servicebus.windows.net", "privatelink.servicebus.azure.net", ""},
		{"Microsoft.Devices/IotHubs", "iotHub", "", "", "privatelink.azure-devices.net", "privatelink.servicebus.windows.net", ""},
		{"Microsoft.Web/sites", "sites", "", "", "privatelink.azurewebsites.net", "scm.privatelink.azurewebsites.net", "scm.privatelink.azurewebsites.net"},
		{"Microsoft.ContainerRegistry/registries", "registry", "West Europe", "", "privatelink.azurecr.io", "westeurope.data.privatelink.azurecr.io", "westeurope.data.privatelink.azurecr.io"},
		{"Microsoft.ContainerService/managedClusters", "management", "eastus", "", "privatelink.eastus.azmk8s.io", "*.privatelink.eastus.azmk8s.io", ""},
		{"Microsoft.Sql/managedInstances", "managedInstance", "", "", "privatelink.*.database.windows.net", "", ""},
		{"Microsoft.Example/things", "thing", "", "", "error", "", ""},
	}
	split := func(s string) []string {
		if s == "" {
			return nil
		}
		return strings.Split(s, ",")
	}
	for _, c := range cases {
		n, err := Required(c.typ, c.sub, c.region, c.flavor)
		if c.zones == "error" {
			if err == nil {
				t.Errorf("Required(%s, %s, %q, %q) = %v, want an error", c.typ, c.sub, c.region, c.flavor, n.Zones)
			}
			continue
		}
		if err != nil || !slices.Equal(n.Zones, split(c.zones)) || !slices.Equal(n.Optional, split(c.optional)) || !slices.Equal(n.Subnames, split(c.subnames)) {
			t.Errorf("Required(%s, %s, %q, %q) = %v / %v / %v (%v), want %s / %s / %s",
				c.typ, c.sub, c.region, c.flavor, n.Zones, n.Optional, n.Subnames, err, c.zones, c.optional, c.subnames)
		}
	}
}

// tableCase is one row and subresource of Microsoft's table.
type tableCase struct {
	svc    *Service
	sub    string
	flavor string
}

func tableCases() []tableCase {
	var out []tableCase
	for i := range table.Services {
		s := &table.Services[i]
		for _, sub := range s.Subresources {
			out = append(out, tableCase{s, sub, flavors[s.Service]})
		}
	}
	return out
}

// rowModel puts one endpoint per table entry in a model, set up as mode says: "ok" (zone group
// with the required zones, all linked to one VNet), "none" (no zone group), "wrong" (a zone
// group with a zone the service doesn't use, linked) or "unlinked" (the right zones, not linked).
// Zones whose names are only known after deployment get a concrete stand-in label.
func rowModel(t *testing.T, mode string) (*Model, []Need) {
	m := newModel()
	var needs []Need
	for i, c := range tableCases() {
		n, err := Required(c.svc.Type, c.sub, "eastus", c.flavor)
		if err != nil || n.Svc.Service != c.svc.Service || len(n.Zones) == 0 {
			t.Fatalf("%s/%s: %v %v", c.svc.Service, c.sub, n.Zones, err)
		}
		needs = append(needs, n)
		vnet := "vnet"
		if mode != "ok" {
			vnet = fmt.Sprintf("vnet%d", i)
		}
		m.VNets[vnet] = &VNet{Key: vnet, Name: vnet}
		m.Subnets[vnet+"/snet"] = vnet
		tk := fmt.Sprintf("target%d", i)
		m.Targets[tk] = &Target{Key: tk, Type: c.svc.Type, Name: fmt.Sprintf("r%d", i), Region: "eastus", Flavor: c.flavor}
		e := &Endpoint{Name: fmt.Sprintf("%d %s/%s", i, c.svc.Service, c.sub), Target: tk,
			Subresources: []string{c.sub}, Subnet: vnet + "/snet", HasZoneGroup: mode != "none"}
		zones := n.Zones
		switch mode {
		case "none":
			zones = nil
		case "wrong":
			zones = []string{"privatelink.vaultcore.azure.net"}
			if n.Allows(zones[0]) {
				zones = []string{"privatelink.blob.core.windows.net"}
			}
		}
		for _, z := range zones {
			z = strings.ReplaceAll(z, "*", "x1")
			key := "zone:" + z
			if mode != "ok" {
				key = fmt.Sprintf("zone%d:%s", i, z)
			}
			if m.Zones[key] == nil {
				m.Zones[key] = &Zone{Key: key, Name: z}
			}
			if mode != "unlinked" && !m.Zones[key].linked(vnet) {
				m.Zones[key].Links = append(m.Zones[key].Links, Link{VNet: vnet})
			}
			e.ZoneIDs = append(e.ZoneIDs, key)
		}
		m.Endpoints = append(m.Endpoints, e)
	}
	return m, needs
}

// TestTableRows covers every entry of Microsoft's table: the checks must find exactly the planted
// problem, and CoreDNS must show every name the endpoint answers to failing as written (or
// private when correct) and private once fixed.
func TestTableRows(t *testing.T) {
	if n, m := len(table.Services), len(tableCases()); n != 93 || m != 103 {
		t.Fatalf("table has %d rows and %d subresource entries; update this test after regenerating zones.json", n, m)
	}
	want := map[string]struct{ rule, before string }{
		"ok":       {"", "private"},
		"none":     {"no-zone-group", "public"},
		"wrong":    {"wrong-zone", "public"},
		"unlinked": {"not-linked", "public"},
	}
	for _, mode := range []string{"ok", "none", "wrong", "unlinked"} {
		t.Run(mode, func(t *testing.T) {
			m, needs := rowModel(t, mode)
			rules := map[string][]string{}
			for _, f := range Check(m) {
				rules[f.Endpoint] = append(rules[f.Endpoint], f.Rule)
			}
			proofs, err := Prove(m)
			if err != nil {
				t.Fatal(err)
			}
			proved := map[string][]Proof{}
			for _, p := range proofs {
				proved[p.Endpoint] = append(proved[p.Endpoint], p)
			}
			names := 0
			for i, e := range m.Endpoints {
				w := want[mode]
				got := slices.Compact(slices.Sorted(slices.Values(rules[e.Name])))
				if w.rule == "" && len(got) > 0 || w.rule != "" && !slices.Equal(got, []string{w.rule}) {
					t.Errorf("%s: findings %v, want %q", e.Name, got, w.rule)
				}
				n := needs[i]
				wantProofs := len(n.Zones) + len(n.Subnames)
				if slices.ContainsFunc(n.Zones, func(z string) bool { return strings.Contains(z, "*") }) {
					wantProofs = 0 // names only known after deployment aren't proved
				}
				if len(proved[e.Name]) != wantProofs {
					t.Errorf("%s: %d names proved, want %d", e.Name, len(proved[e.Name]), wantProofs)
				}
				for _, p := range proved[e.Name] {
					names++
					if p.Before.Kind != w.before || p.After.Kind != "private" {
						t.Errorf("%s: %s as written %s, fixed %s; want %s, private", e.Name, p.Host, p.Before, p.After, w.before)
					}
				}
			}
			t.Logf("%d table entries, %d names proved", len(m.Endpoints), names)
		})
	}
}
