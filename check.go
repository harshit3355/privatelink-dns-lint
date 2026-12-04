package main

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
)

// Finding is one problem with one private endpoint, at the line to change.
type Finding struct {
	Rule     string // no-zone-group, wrong-zone, missing-zone, not-linked, duplicate-zone, unused-zone, unchecked
	Severity string // error (resolves publicly or not at all), warning, info (harmless), note (can't tell)
	Loc      Loc
	Endpoint string
	Message  string
	Fix      string
}

func (f Finding) String() string {
	s := fmt.Sprintf("%s: %s [%s] %s: %s", f.Loc, f.Severity, f.Rule, f.Endpoint, f.Message)
	if f.Fix != "" {
		s += "\n    fix: " + f.Fix
	}
	return s
}

// need is what one endpoint needs, with one host per required zone and the extra names
// recorded inside them.
type need struct {
	Need
	hosts  []host
	extra  []host
	vnet   string // the endpoint's VNet
	dns    string // the VNet whose zone links answer lookups from it
	dnsErr error
	err    error
}

// provable is false when a required zone depends on a value only known after deployment.
func (n need) provable() bool {
	return !slices.ContainsFunc(n.Zones, func(z string) bool { return strings.Contains(z, "*") })
}

// sovereign matches zone names of Azure Government and Azure operated by 21Vianet.
var sovereign = regexp.MustCompile(`\.(usgovcloudapi\.net|azure\.us|chinacloudapi\.cn|azure\.cn)$`)

func needs(m *Model, e *Endpoint) need {
	t := m.Targets[e.Target]
	switch {
	case t == nil || len(e.Subresources) == 0:
		return need{err: fmt.Errorf("can't tell what the endpoint connects to (%s)", strings.Join(e.Unresolved, ", "))}
	case len(e.Subresources) > 1:
		return need{err: fmt.Errorf("more than one subresource (%s)", strings.Join(e.Subresources, ", "))}
	case m.Cloud != "":
		return need{err: fmt.Errorf("the configuration targets the %s cloud, and the zone table covers the commercial cloud only", m.Cloud)}
	}
	for _, id := range e.ZoneIDs {
		if z := m.Zones[id]; z != nil && sovereign.MatchString(z.Name) {
			return need{err: fmt.Errorf("zone %s is in a sovereign cloud, and the zone table covers the commercial cloud only", z.Name)}
		}
	}
	r, err := Required(t.Type, e.Subresources[0], t.Region, t.Flavor)
	n := need{Need: r, vnet: m.VNetOf(e), err: err}
	if n.vnet != "" {
		n.dns, n.dnsErr = m.Resolver(n.vnet)
	}
	if n.dnsErr == nil && len(m.VagueLinks) > 0 {
		n.dnsErr = fmt.Errorf("the VNet link at %s can't be worked out", m.VagueLinks[0])
	}
	for _, z := range r.Zones {
		n.hosts = append(n.hosts, hostFor(t, z))
	}
	for _, z := range r.Subnames {
		n.extra = append(n.extra, hostFor(t, z))
	}
	return n
}

// Check runs the rules over every endpoint.
func Check(m *Model) []Finding {
	var out []Finding
	for _, e := range m.Endpoints {
		out = append(out, checkEndpoint(m, e)...)
	}
	return out
}

func checkEndpoint(m *Model, e *Endpoint) []Finding {
	n := needs(m, e)
	f := func(rule, sev string, loc Loc, msg, fix string) Finding {
		return Finding{rule, sev, loc, e.Name, msg, fix}
	}
	if n.err != nil {
		return []Finding{f("unchecked", "note", e.Loc, n.err.Error(), "")}
	}
	where := "its VNet"
	if v := m.VNets[n.vnet]; v != nil {
		where = "VNet " + v.Name
	}
	if n.dns != "" && n.dns != n.vnet {
		hub := n.dns
		if v := m.VNets[n.dns]; v != nil {
			hub = v.Name
		}
		where = fmt.Sprintf("VNet %s (where %s's DNS server is)", hub, where)
	}
	var out []Finding
	if slices.Contains(e.Unresolved, "private_dns_zone_ids") {
		loc := e.ZoneGroupLoc
		if !e.HasZoneGroup {
			loc = e.Loc
		}
		return []Finding{f("unchecked", "note", loc, "can't work out the zone group's zone IDs, or whether it has one (it depends on an input)", "")}
	}
	if !e.HasZoneGroup {
		// Every name the proof looks up, sub-names (ACR's <region>.data) included: their
		// records live in the parent zone.
		for _, h := range slices.Concat(n.hosts, n.extra) {
			z := h.zone
			for _, rz := range n.Zones {
				if strings.HasSuffix(h.fqdn, "."+rz) {
					z = rz
				}
			}
			label := strings.TrimSuffix(h.fqdn, "."+z)
			zs := m.ZoneSeenBy(n.dns, z)
			if zs != nil && zs.hasRecord(label) {
				continue // a hand-written A record in a linked zone does the job
			}
			covers := func(o *Zone) bool { return o.Name == z && (o.hasRecord(label) || o.hasRecord("")) }
			maybe := slices.ContainsFunc(slices.Collect(maps.Values(m.Zones)), covers)
			elsewhere := slices.ContainsFunc(m.StrayRecords, func(r StrayRecord) bool {
				return (r.Zone == "" || r.Zone == z) && (r.Name == "" || r.Name == label)
			}) || slices.ContainsFunc(slices.Collect(maps.Values(m.Zones)), func(o *Zone) bool { return o.External && covers(o) })
			why := ""
			switch {
			case maybe && n.dnsErr != nil:
				why = n.dnsErr.Error()
			case maybe && n.dns == "":
				why = "the endpoint's VNet can't be worked out"
			case zs != nil && zs.hasRecord(""):
				why = "the record's name can't be worked out"
			case elsewhere:
				why = "the record's zone isn't defined in this configuration, so its links can't be checked"
			}
			if why != "" {
				out = append(out, f("unchecked", "note", e.Loc, "a hand-written record in "+z+" may cover "+h.public+", but "+why, ""))
				continue
			}
			result := "it resolves to the public address"
			switch {
			case zs != nil && zs.fallsBack(n.dns):
				result = "the linked zone has no record for it and falls back to the public address"
			case zs != nil:
				result = "the linked zone has no record for it: NXDOMAIN"
			}
			out = append(out, f("no-zone-group", "error", e.Loc,
				fmt.Sprintf("no private DNS zone group, so nothing registers %s in %s; from %s %s", h.public, z, where, result),
				fmt.Sprintf("add a private_dns_zone_group with the %s zone, linked to %s", z, where)))
		}
		return out
	}
	var names []string
	for _, id := range e.ZoneIDs {
		z := m.Zones[id]
		if z == nil || z.Name == "" {
			return []Finding{f("unchecked", "note", e.ZoneGroupLoc, "can't work out the name of zone "+id, "")}
		}
		names = append(names, z.Name)
	}
	for _, name := range names {
		switch {
		case n.Allows(name):
		case n.complete(names): // every required zone is there too
			out = append(out, f("unused-zone", "info", e.ZoneGroupLoc,
				fmt.Sprintf("zone group also uses %s, where no %s (%s) name lives, so nothing is registered there", name, n.Svc.Service, e.Subresources[0]),
				"remove "+name+" from the zone group"))
		default:
			fix := fmt.Sprintf("use %s instead of %s", n.list(missing(n.Zones, names)), name)
			if slices.ContainsFunc(n.hosts, func(h host) bool { return strings.HasSuffix(h.public, "."+name) }) {
				fix += ", and delete " + name + ": a private zone named like the public one answers for every name in it, so they get NXDOMAIN"
			}
			out = append(out, f("wrong-zone", "error", e.ZoneGroupLoc,
				fmt.Sprintf("zone group uses %s, but %s (%s) names live under %s, so nothing is registered there", name, n.Svc.Service, e.Subresources[0], n.list(n.Zones)), fix))
		}
	}
	wrong := slices.ContainsFunc(out, func(f Finding) bool { return f.Rule == "wrong-zone" }) // it already says which zone to use
	for i, z := range n.Zones {
		if len(missing([]string{z}, names)) > 0 {
			if wrong || n.OneOf && (i > 0 || n.complete(names)) {
				continue
			}
			sev, want := "error", z
			if n.OneOf {
				want = n.list(n.Zones)
			} else if len(missing(n.Zones, names)) < len(n.Zones) {
				sev = "warning" // multi-zone services: only the endpoints the workload uses must resolve
			}
			out = append(out, f("missing-zone", sev, e.ZoneGroupLoc,
				fmt.Sprintf("zone group has no %s zone, so %s resolves to the public address", want, n.hosts[i].public),
				"add "+want+" to the zone group"))
			continue
		}
		for _, id := range e.ZoneIDs {
			zone := m.Zones[id]
			if !zoneMatch(z, zone.Name) {
				continue
			}
			z := zone.Name
			other := m.ZoneSeenBy(n.dns, z)
			switch {
			case zone.External:
				out = append(out, f("unchecked", "note", e.ZoneGroupLoc, z+" is defined outside this configuration, so its VNet links can't be checked", ""))
			case n.vnet == "":
				out = append(out, f("unchecked", "note", e.Loc, "can't tell which VNet the endpoint's subnet is in, so links can't be checked", ""))
			case n.dnsErr != nil:
				out = append(out, f("unchecked", "note", e.Loc, n.dnsErr.Error()+", so links can't be checked", ""))
			case other == zone:
			case other != nil:
				result := "NXDOMAIN"
				if other.fallsBack(n.dns) {
					result = "it falls back to the public address"
				}
				out = append(out, f("duplicate-zone", "error", e.ZoneGroupLoc,
					fmt.Sprintf("records go to %s (%s), but %s resolves %s through another zone with the same name (%s): %s", z, zone.Loc, where, z, other.Loc, result),
					"point the zone group at the zone linked to "+where))
			default:
				also := ""
				if n.dns != n.vnet && zone.linked(n.vnet) {
					also = "; its link to the endpoint's own VNet isn't used, because that VNet sends lookups to its DNS server"
				}
				out = append(out, f("not-linked", "error", zone.Loc,
					fmt.Sprintf("%s isn't linked to %s, so %s resolves to the public address there%s", z, where, n.hosts[i].public, also),
					fmt.Sprintf("add a virtual network link from %s to %s", z, where)))
			}
		}
	}
	return out
}

func missing(want, have []string) []string {
	var out []string
	for _, w := range want {
		if !slices.ContainsFunc(have, func(h string) bool { return zoneMatch(w, h) }) {
			out = append(out, w)
		}
	}
	return out
}

func (z *Zone) linked(vnet string) bool {
	return slices.ContainsFunc(z.Links, func(l Link) bool { return l.VNet == vnet })
}

func (z *Zone) fallsBack(vnet string) bool {
	return slices.ContainsFunc(z.Links, func(l Link) bool { return l.VNet == vnet && l.Fallback })
}

func (z *Zone) hasRecord(label string) bool {
	return slices.ContainsFunc(z.Records, func(r Record) bool { return r.Name == label && len(r.IPs) > 0 })
}
