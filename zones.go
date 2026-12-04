package main

//go:generate go run zones_gen.go

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"regexp"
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

// Required returns the private DNS zones an endpoint to (typ, sub) needs, with {regionName} and
// {regionCode} filled in for region. An error says why no answer can be given.
func Required(typ, sub, region, flavor string) (*Service, []string, error) {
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
		default:
			err = fmt.Errorf("zone %s has a part (%s) this tool doesn't fill in", z, p)
		}
		return p
	})
	return out, err
}
