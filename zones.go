package main

//go:generate go run zones_gen.go

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

//go:embed zones.json
var zonesJSON []byte

// Service is one row of Microsoft's zone table: a private link resource type and subresource,
// the private DNS zones its endpoint registers into, and the public zones that CNAME into them.
type Service struct {
	Service      string   `json:"service"`
	Type         string   `json:"type"`
	Subresources []string `json:"subresources"`
	Zones        []string `json:"zones"`
	PublicZones  []string `json:"publicZones"`
}

var table struct {
	Sources  []string          `json:"sources"`
	Services []Service         `json:"services"`
	GeoCodes map[string]string `json:"geoCodes"`
}

func init() {
	if err := json.Unmarshal(zonesJSON, &table); err != nil {
		panic(err)
	}
}

// flavors separates rows that share a type and subresource (Microsoft lists Azure Managed Redis
// and Redis Enterprise under the same Microsoft.Cache/redisEnterprise + redisEnterprise).
var flavors = map[string]string{
	"Azure Cache for Redis Enterprise": "enterprise",
	"Azure Managed Redis":              "managed",
}

var placeholder = regexp.MustCompile(`\{[A-Za-z]+\}`)

// optional are zones a row lists that Microsoft's notes make conditional: accepted in a zone
// group, never required. Keyed "service|zone".
var optional = map[string]bool{
	"Azure Event Hubs|privatelink.eventhubs.azure.net":                     true, // note 5: partitioned DNS, rollout-dependent
	"Azure Service Bus|privatelink.servicebus.azure.net":                   true, // note 5
	"Azure IoT Hub|privatelink.servicebus.windows.net":                     true, // note 2: built-in Event Hubs-compatible endpoint
	"Azure Health Data Services|privatelink.dicom.azurehealthcareapis.com": true, // only with the DICOM service
}

// foundryKinds: a Foundry Tools account answers on the endpoints its kind exposes (note 4).
// Other known kinds use cognitiveservices.azure.com only; an unknown kind needs the full row.
var foundryKinds = map[string][]string{
	"openai":     {"privatelink.openai.azure.com"},
	"aiservices": {"privatelink.cognitiveservices.azure.com", "privatelink.openai.azure.com", "privatelink.services.ai.azure.com"},
}

// Need is what an endpoint to one row of the table needs. "*" in a zone stands for one label
// that is only known after deployment (SQL MI's dnsPrefix, a static site's partition ID).
type Need struct {
	Svc      *Service
	Zones    []string // the zone group must contain each of these
	Optional []string // it may also contain these
	Subnames []string // names inside a required zone that get their own record (scm., <region>.data.)
	OneOf    bool     // any one of Zones will do: a static site's zone depends on its partition, set at creation
}

// complete reports whether a zone group with these zones has every zone it needs.
func (n Need) complete(names []string) bool {
	m := len(missing(n.Zones, names))
	return m == 0 || n.OneOf && m < len(n.Zones)
}

func (n Need) list(zones []string) string {
	if n.OneOf {
		return strings.Join(zones, " or ")
	}
	return strings.Join(zones, ", ")
}

// Required returns what an endpoint to (typ, sub) needs, with {regionName} and {regionCode}
// filled in for region. An error says why no answer can be given.
func Required(typ, sub, region, flavor string) (Need, error) {
	s, zones, err := row(typ, sub, region, flavor)
	if err != nil {
		return Need{Svc: s}, err
	}
	n := Need{Svc: s, OneOf: s.Type == "microsoft.web/staticsites"}
	kinds, isFoundry := foundryKinds[flavor]
	for _, z := range zones {
		parent := slices.ContainsFunc(zones, func(p string) bool { return strings.HasSuffix(z, "."+p) })
		switch {
		case parent && !strings.Contains(z, "*"): // notes 1 and 3: "don't deploy this as an additional zone"
			n.Subnames = append(n.Subnames, z)
			n.Optional = append(n.Optional, z)
		case parent, optional[s.Service+"|"+z]: // AKS {subzone}: an alternative zone
			n.Optional = append(n.Optional, z)
		case s.Type == "microsoft.cognitiveservices/accounts" && flavor != "" &&
			!slices.Contains(kinds, z) && (isFoundry || z != "privatelink.cognitiveservices.azure.com"):
			n.Optional = append(n.Optional, z)
		default:
			n.Zones = append(n.Zones, z)
		}
	}
	return n, nil
}

// Allows reports whether a zone named name may be in the zone group.
func (n Need) Allows(name string) bool {
	return slices.ContainsFunc(slices.Concat(n.Zones, n.Optional), func(w string) bool { return zoneMatch(w, name) })
}

// zoneMatch reports whether a zone named name is want, where "*" in want is any one label.
func zoneMatch(want, name string) bool {
	w, n := strings.Split(want, "."), strings.Split(name, ".")
	if len(w) != len(n) {
		return false
	}
	for i := range w {
		if w[i] != "*" && w[i] != n[i] {
			return false
		}
	}
	return true
}

func row(typ, sub, region, flavor string) (*Service, []string, error) {
	var rows []*Service
	for i := range table.Services {
		s := &table.Services[i]
		if s.Type != strings.ToLower(typ) {
			continue
		}
		for _, r := range s.Subresources {
			if strings.EqualFold(r, sub) && (flavor == "" || flavors[s.Service] == "" || flavors[s.Service] == flavor) {
				rows = append(rows, s)
				break
			}
		}
	}
	switch {
	case len(rows) == 0:
		return nil, nil, fmt.Errorf("%s with subresource %q is not in Microsoft's zone table", typ, sub)
	case len(rows) > 1 && rows[0].Service != rows[1].Service:
		return nil, nil, fmt.Errorf("%s/%s is %s or %s, and the configuration doesn't say which", typ, sub, rows[0].Service, rows[1].Service)
	}
	s := rows[0]
	var zones []string
	for _, z := range s.Zones {
		z, err := fill(z, region)
		if err != nil {
			return s, nil, err
		}
		zones = append(zones, z)
	}
	return s, zones, nil
}

func fill(z, region string) (string, error) {
	region = strings.ToLower(strings.ReplaceAll(region, " ", ""))
	var err error
	out := placeholder.ReplaceAllStringFunc(z, func(p string) string {
		switch {
		case region == "" && (p == "{regionName}" || p == "{regionCode}" || p == "{region}"):
			err = fmt.Errorf("zone %s depends on the region, which isn't known", z)
		case p == "{regionName}" || p == "{region}":
			return region
		case p == "{regionCode}":
			if c, ok := table.GeoCodes[region]; ok {
				return c
			}
			err = fmt.Errorf("region %q has no Azure Backup geo-code in Microsoft's list", region)
		default: // {subzone}, {dnsPrefix}, {partitionId}: only known after deployment
			return "*"
		}
		return p
	})
	return out, err
}
