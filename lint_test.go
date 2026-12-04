package main

import (
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
)

// needBicep skips Bicep fixtures where the CLI isn't installed, except in CI.
func needBicep(t *testing.T, dir string) {
	if !strings.HasPrefix(dir, "bicep") {
		return
	}
	if _, err := exec.LookPath(bicepBin()); err != nil {
		if os.Getenv("CI") != "" {
			t.Fatal("bicep CLI not found")
		}
		t.Skip("bicep CLI not found; set BICEP or put it on PATH")
	}
}

func loadOne(t *testing.T, dir string) *Model {
	needBicep(t, dir)
	models, problems := load("testdata/" + dir)
	if len(problems) > 0 || len(models) != 1 {
		t.Fatalf("%d models, problems %v", len(models), problems)
	}
	return models[0]
}

// Each fixture reproduces reported failures. The checks must name each one at the right file and
// line, and CoreDNS must show the name failing as written and resolving privately with the fix.
func TestFixtures(t *testing.T) {
	cases := []struct {
		dir           string
		rules         []string // "rule@file:line"
		before, after []string // per proved name, in order
	}{
		{"redis-wrong-zone", []string{"wrong-zone@main.tf:60"}, []string{"public"}, []string{"private"}},
		{"redis-no-zone-group", []string{"no-zone-group@main.tf:39"}, []string{"nxdomain"}, []string{"private"}},
		{"backup-geo-code", []string{"wrong-zone@main.tf:79"}, []string{"public", "private", "private"}, []string{"private", "private", "private"}},
		{"good", nil, []string{"private", "private"}, []string{"private", "private"}},
		{"tf-modules", []string{"not-linked@main.tf:32", "wrong-zone@modules/kv-pe/main.tf:31"},
			[]string{"private", "public", "nxdomain", "private"}, []string{"private", "private", "private", "private"}},
		{"bicep-redis", []string{"wrong-zone@modules/private-endpoint.bicep:24"}, []string{"public", "private"}, []string{"private", "private"}},
	}
	for _, c := range cases {
		t.Run(c.dir, func(t *testing.T) {
			m := loadOne(t, c.dir)
			var got []string
			for _, f := range Check(m) {
				got = append(got, f.Rule+"@"+f.Loc.String())
			}
			if !slices.Equal(got, c.rules) {
				t.Errorf("findings %v, want %v", got, c.rules)
			}
			proofs, err := Prove(m)
			if err != nil {
				t.Fatal(err)
			}
			var before, after []string
			for _, p := range proofs {
				before, after = append(before, p.Before.Kind), append(after, p.After.Kind)
			}
			if !slices.Equal(before, c.before) || !slices.Equal(after, c.after) {
				t.Errorf("as written %v, fixed %v; want %v, %v", before, after, c.before, c.after)
			}
		})
	}
}

// TestScan pins where each endpoint is reported and checks that the reader resolved everything:
// for_each keys, local modules, dynamic blocks, AVM private_endpoints and Bicep modules.
func TestScan(t *testing.T) {
	cases := map[string][]string{
		"tf-modules": {
			`main.tf:54 azurerm_private_endpoint.sa["blob"]`,
			`main.tf:54 azurerm_private_endpoint.sa["queue"]`,
			`modules/kv-pe/main.tf:18 module.kv.azurerm_private_endpoint.this`,
			`main.tf:83 module.st2.private_endpoints["blob"]`,
		},
		"bicep-redis": {
			`modules/private-endpoint.bicep:8 pe-redis-app`,
			`modules/private-endpoint.bicep:8 pe-kv-app`,
		},
	}
	for dir, want := range cases {
		t.Run(dir, func(t *testing.T) {
			m := loadOne(t, dir)
			var got []string
			for _, e := range m.Endpoints {
				got = append(got, fmt.Sprintf("%s %s", e.Loc, e.Name))
				if len(e.Unresolved) > 0 || m.Targets[e.Target] == nil || !e.HasZoneGroup {
					t.Errorf("%s: unresolved %v, target %q, zone group %v", e.Name, e.Unresolved, e.Target, e.HasZoneGroup)
				}
			}
			if !slices.Equal(got, want) {
				t.Errorf("endpoints\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
			}
		})
	}
}

func TestRequired(t *testing.T) {
	cases := []struct{ typ, sub, region, flavor, want string }{
		{"Microsoft.Cache/redisEnterprise", "redisEnterprise", "westeurope", "managed", "privatelink.redis.azure.net"},
		{"Microsoft.Cache/redisEnterprise", "redisEnterprise", "westeurope", "enterprise", "privatelink.redisenterprise.cache.azure.net"},
		{"Microsoft.Cache/redisEnterprise", "redisEnterprise", "westeurope", "", "error"},
		{"Microsoft.RecoveryServices/vaults", "AzureBackup", "Australia Southeast", "", "privatelink.ase.backup.windowsazure.com"},
		{"Microsoft.App/managedEnvironments", "managedEnvironments", "eastus", "", "privatelink.eastus.azurecontainerapps.io"},
		{"Microsoft.CognitiveServices/accounts", "account", "", "", "privatelink.cognitiveservices.azure.com"},
		{"Microsoft.KeyVault/vaults", "vault", "", "", "privatelink.vaultcore.azure.net"},
		{"Microsoft.Example/things", "thing", "", "", "error"},
	}
	for _, c := range cases {
		_, zones, err := Required(c.typ, c.sub, c.region, c.flavor)
		got := "error"
		if err == nil {
			got = zones[0]
		}
		if got != c.want {
			t.Errorf("Required(%s, %s, %s, %s) = %s (%v), want %s", c.typ, c.sub, c.region, c.flavor, got, err, c.want)
		}
	}
}
