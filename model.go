package main

import (
	"fmt"
	"net/netip"
	"strings"
)

// Loc is where something is written: file and 1-based line.
type Loc struct {
	File string
	Line int
}

func (l Loc) String() string { return fmt.Sprintf("%s:%d", l.File, l.Line) }

// Model is what the IaC declares about private endpoints and DNS, whatever the source format.
// Keys are stable references: "tf:<address>" for Terraform, the lowercased ARM ID otherwise.
type Model struct {
	Endpoints []*Endpoint
	Targets   map[string]*Target
	Zones     map[string]*Zone
	VNets     map[string]*VNet
	Subnets   map[string]string // subnet key -> VNet key
	// VagueLinks are VNet links whose zone or VNet couldn't be worked out: any zone might be
	// linked anywhere, so link checks are left unchecked.
	VagueLinks []Loc
	// StrayRecords are hand-written A records in zones this configuration doesn't define (another
	// stack's, or a name it can't work out), so their links are unknown.
	StrayRecords []StrayRecord
	Cloud        string // "usgovernment", "china": the zone table covers the commercial cloud only
}

// StrayRecord is an A record whose zone isn't in the model; Zone and Name are "" when unknown.
type StrayRecord struct {
	Zone string
	Record
}

// Endpoint is one private endpoint (one private service connection).
type Endpoint struct {
	Loc          Loc
	Name         string
	Target       string   // Target key; may be outside the configuration
	Subresources []string // groupIds
	Subnet       string   // subnet key
	HasZoneGroup bool
	ZoneGroupLoc Loc
	ZoneIDs      []string // zone keys in the zone group
	Unresolved   []string // values the reader couldn't work out
}

// Target is the resource an endpoint connects to.
type Target struct {
	Key, Type, Name, Region string
	Flavor                  string // splits rows that share a type (Managed Redis vs Redis Enterprise)
	Loc                     Loc
	External                bool // referenced by ID only; type and name come from the ID
}

// Zone is a private DNS zone. External zones (data sources, literal IDs) have unknown links.
type Zone struct {
	Key, Name, RG string
	Loc           Loc
	External      bool
	Links         []Link
	Records       []Record
}

type Link struct {
	VNet     string
	Loc      Loc
	Fallback bool // resolution policy NxDomainRedirect: names missing from the zone resolve publicly
}

type Record struct {
	Name string
	IPs  []string
	Loc  Loc
}

type VNet struct {
	Key, Name, RG string
	Loc           Loc
	Prefixes      []string // address space
	DNSServers    []string // custom DNS servers; none means Azure-provided DNS
	DNSUnknown    bool     // custom DNS servers are set, but the configuration doesn't say which
}

const azureDNS = "168.63.129.16"

// applyTimeIP stands in for an A record value that is only known after apply.
const applyTimeIP = "10.254.254.254"

// Resolver is the VNet whose Azure-provided DNS answers lookups made from VNet v. When v's first
// DNS server is an address inside another VNet of the configuration (a DNS Private Resolver
// inbound endpoint, a forwarder VM, a firewall's DNS proxy), that VNet's zone links decide the
// answer. An error says the configuration doesn't describe v's DNS server.
func (m *Model) Resolver(v string) (string, error) {
	seen := map[string]bool{}
	for !seen[v] {
		seen[v] = true
		vn := m.VNets[v]
		switch {
		case vn == nil:
			return v, nil
		case vn.DNSUnknown:
			return "", fmt.Errorf("VNet %s uses custom DNS servers that the configuration doesn't spell out", vn.Name)
		case len(vn.DNSServers) == 0 || vn.DNSServers[0] == azureDNS:
			return v, nil
		}
		next := m.vnetWithIP(vn.DNSServers[0])
		if next == "" {
			return "", fmt.Errorf("VNet %s uses DNS server %s, which isn't in any VNet of the configuration", vn.Name, vn.DNSServers[0])
		}
		v = next
	}
	return v, nil // forwarders in a loop: stop at the first repeat
}

func (m *Model) vnetWithIP(s string) string {
	ip, err := netip.ParseAddr(s)
	if err != nil {
		return ""
	}
	for _, k := range sortedKeys(m.VNets) {
		for _, p := range m.VNets[k].Prefixes {
			if pfx, err := netip.ParsePrefix(p); err == nil && pfx.Contains(ip) {
				return k
			}
		}
	}
	return ""
}

func newModel() *Model {
	return &Model{Targets: map[string]*Target{}, Zones: map[string]*Zone{}, VNets: map[string]*VNet{}, Subnets: map[string]string{}}
}

// armID splits /subscriptions/.../resourceGroups/rg/providers/Ns/type/name[/type/name] into
// "ns/type[/type]", the last name and the resource group. ok is false for anything else.
func armID(id string) (typ, name, rg string, ok bool) {
	p := strings.Split(strings.Trim(id, "/"), "/")
	for i := 0; i+1 < len(p); i++ {
		if strings.EqualFold(p[i], "resourceGroups") {
			rg = p[i+1]
		}
		if strings.EqualFold(p[i], "providers") && i+3 < len(p) {
			rest := p[i+1:]
			typ = rest[0]
			for j := 1; j+1 < len(rest); j += 2 {
				typ += "/" + rest[j]
				name = rest[j+1]
			}
			return strings.ToLower(typ), name, rg, name != ""
		}
	}
	return "", "", "", false
}

// externalZone registers a zone referenced only by ARM ID so checks can still name it.
func (m *Model) externalZone(id string) string {
	key := strings.ToLower(id)
	if _, ok := m.Zones[key]; !ok {
		_, name, rg, _ := armID(id)
		m.Zones[key] = &Zone{Key: key, Name: strings.ToLower(name), RG: rg, External: true}
	}
	return key
}

func (m *Model) externalTarget(id string) string {
	key := strings.ToLower(id)
	if _, ok := m.Targets[key]; !ok {
		typ, name, _, _ := armID(id)
		m.Targets[key] = &Target{Key: key, Type: typ, Name: name, External: true}
	}
	return key
}

// VNetOf is the VNet an endpoint's subnet is in, or "".
func (m *Model) VNetOf(e *Endpoint) string { return m.Subnets[e.Subnet] }

// ZoneSeenBy returns the zone named name that vnet resolves through, if one is linked to it.
// Azure refuses a second link with the same zone name, so the first in key order wins, as in the
// simulation.
func (m *Model) ZoneSeenBy(vnet, name string) *Zone {
	for _, k := range sortedKeys(m.Zones) {
		z := m.Zones[k]
		if z.Name != name {
			continue
		}
		for _, l := range z.Links {
			if l.VNet == vnet {
				return z
			}
		}
	}
	return nil
}
