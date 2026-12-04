//go:build ignore

// Generates zones.json from Microsoft Learn, pinned by commit:
//   - "Azure Private Endpoint private DNS zone values" (the zone table, commercial cloud)
//   - "Geo-code mapping" (Azure Backup's region codes)
//
// Both pages are in MicrosoftDocs/azure-docs under CC BY 4.0.
// Run: go run zones_gen.go
package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"strings"
)

const (
	docsRepo   = "MicrosoftDocs/azure-docs"
	zonesPath  = "articles/private-link/private-endpoint-dns.md"
	zonesSHA   = "b766d7c19d1ddc44f442b02f0816e4b82a1131a6"
	geoPath    = "articles/backup/scripts/geo-code-list.md"
	geoSHA     = "1a234f57cbd88f0384d82b08367cbde83679ad6c"
	rawPattern = "https://raw.githubusercontent.com/%s/%s/%s"
)

type service struct {
	Service      string   `json:"service"`
	Type         string   `json:"type"`
	Subresources []string `json:"subresources"`
	Zones        []string `json:"zones"`
	PublicZones  []string `json:"publicZones"`
}

type table struct {
	Sources  []string          `json:"sources"`
	Services []service         `json:"services"`
	GeoCodes map[string]string `json:"geoCodes"`
}

var (
	row   = regexp.MustCompile(`^> \| (.+?) \((Microsoft\.[^)]+)\) \| (.*?) \| (.*?) \| (.*?) \|?\s*$`)
	split = regexp.MustCompile(`\s*<\s*/?\s*br\s*/?\s*>\s*`)
	sup   = regexp.MustCompile(`<sup>.*?</sup>`)
	geo   = regexp.MustCompile(`GeoCode="([^"]+)"\s+RegionName="([^"]+)"`)
)

func fetch(path, sha string) string {
	url := fmt.Sprintf(rawPattern, docsRepo, sha, path)
	resp, err := http.Get(url)
	if err != nil || resp.StatusCode != 200 {
		panic(fmt.Sprintf("fetch %s: %v %v", url, err, resp))
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return string(b)
}

func cells(s string) []string {
	var out []string
	for _, p := range split.Split(strings.TrimSpace(sup.ReplaceAllString(s, "")), -1) {
		if p = strings.Trim(strings.TrimSpace(p), "`"); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func main() {
	t := table{
		Sources: []string{
			fmt.Sprintf("https://github.com/%s/blob/%s/%s", docsRepo, zonesSHA, zonesPath),
			fmt.Sprintf("https://github.com/%s/blob/%s/%s", docsRepo, geoSHA, geoPath),
		},
		GeoCodes: map[string]string{},
	}
	section := ""
	for _, line := range strings.Split(fetch(zonesPath, zonesSHA), "\n") {
		if strings.HasPrefix(line, "## ") {
			section = strings.TrimSpace(line[3:])
		}
		m := row.FindStringSubmatch(line)
		if section != "Commercial" || m == nil {
			continue
		}
		t.Services = append(t.Services, service{
			Service:      strings.TrimSpace(m[1]),
			Type:         strings.ToLower(m[2]),
			Subresources: cells(m[3]),
			Zones:        cells(m[4]),
			PublicZones:  cells(m[5]),
		})
	}
	for _, m := range geo.FindAllStringSubmatch(fetch(geoPath, geoSHA), -1) {
		t.GeoCodes[strings.ToLower(strings.ReplaceAll(m[2], " ", ""))] = strings.ToLower(m[1])
	}
	b, _ := json.MarshalIndent(t, "", "  ")
	if err := os.WriteFile("zones.json", append(b, '\n'), 0o644); err != nil {
		panic(err)
	}
	fmt.Printf("%d services, %d geo-codes\n", len(t.Services), len(t.GeoCodes))
}
