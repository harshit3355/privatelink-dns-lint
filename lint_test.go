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
		{"hub-spoke", []string{"not-linked@main.tf:80", "duplicate-zone@main.tf:201", "no-zone-group@main.tf:207", "unchecked@main.tf:221"},
			[]string{"public", "private", "nxdomain", "public"}, []string{"private", "private", "private", "private"}},
		{"bicep-hub-spoke", []string{"not-linked@main.bicep:25", "no-zone-group@main.bicep:90"}, []string{"public", "public"}, []string{"private", "private"}},
		{"cross-subscription", []string{"duplicate-zone@main.tf:114", "unused-zone@main.tf:133"}, []string{"nxdomain", "private"}, []string{"private", "private"}},
		{"zone-ids", []string{"unchecked@main.tf:106"}, []string{"private", "private"}, []string{"private", "private"}},
		{"usgov", []string{"unchecked@main.tf:43"}, nil, nil},
		{"acr-records", []string{"no-zone-group@main.tf:64", "unchecked@main.tf:86", "unchecked@main.tf:116"}, []string{"private", "nxdomain"}, []string{"private", "private"}},
		{"static-site", nil, nil, nil},
		{"bicep-unknown-names", []string{"unchecked@main.bicep:40", "unchecked@main.bicep:61"}, nil, nil},
		{"bicep-vnet-id", []string{"unchecked@main.bicep:34"}, nil, nil},
		{"public-zone-name", []string{"wrong-zone@main.tf:56"}, []string{"nxdomain"}, []string{"private"}},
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

func TestResolver(t *testing.T) {
	m := newModel()
	vnet := func(key, prefix string, dns ...string) {
		m.VNets[key] = &VNet{Key: key, Name: key, Prefixes: []string{prefix}, DNSServers: dns}
	}
	vnet("hub", "10.0.0.0/16")
	vnet("spoke", "10.1.0.0/16", "10.0.0.4")
	vnet("azure", "10.2.0.0/16", "168.63.129.16", "10.0.0.4")
	vnet("onprem", "10.3.0.0/16", "192.168.1.10")
	vnet("loop-a", "10.4.0.0/16", "10.5.0.4")
	vnet("loop-b", "10.5.0.0/16", "10.4.0.4")
	m.VNets["unknown"] = &VNet{Key: "unknown", Name: "unknown", DNSUnknown: true}
	for v, want := range map[string]string{"hub": "hub", "spoke": "hub", "azure": "azure", "onprem": "error",
		"unknown": "error", "loop-a": "loop-a", "not-declared": "not-declared"} {
		got, err := m.Resolver(v)
		if err != nil {
			got = "error"
		}
		if got != want {
			t.Errorf("Resolver(%s) = %s (%v), want %s", v, got, err, want)
		}
	}
}
