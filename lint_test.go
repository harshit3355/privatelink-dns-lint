package main

import (
	"slices"
	"strings"
	"testing"
)

// Each fixture reproduces one reported failure. The checks must name it at the right line, and
// CoreDNS must show the name failing as written and resolving privately with the fix.
func TestFixtures(t *testing.T) {
	cases := []struct {
		dir           string
		rules         []string // "rule@line"
		before, after []string // per proved name, in order
	}{
		{"redis-wrong-zone", []string{"wrong-zone@60"}, []string{"public"}, []string{"private"}},
		{"redis-no-zone-group", []string{"no-zone-group@39"}, []string{"nxdomain"}, []string{"private"}},
		{"backup-geo-code", []string{"wrong-zone@79"}, []string{"public", "private", "private"}, []string{"private", "private", "private"}},
		{"good", nil, []string{"private", "private"}, []string{"private", "private"}},
	}
	for _, c := range cases {
		t.Run(c.dir, func(t *testing.T) {
			m, err := readTerraform("testdata/"+c.dir, "testdata/"+c.dir)
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, f := range Check(m) {
				got = append(got, f.Rule+"@"+strings.TrimPrefix(f.Loc.String(), "main.tf:"))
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
