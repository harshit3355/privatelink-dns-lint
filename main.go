// privatelink-dns-lint checks that every Azure private endpoint in Terraform and Bicep has the
// private DNS zones it needs, linked where it is used, and proves each verdict with CoreDNS.
package main

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

const usage = `usage: privatelink-dns-lint COMMAND PATH...

  scan    list every private endpoint with its location and what could be worked out
  check   report endpoints that won't resolve privately (exit 1 if any)
  prove   look each endpoint up in CoreDNS, as written and with the fixes

PATH is a directory (searched for Terraform root modules and .bicep files) or a .bicep file.

  privatelink-dns-lint bench MANIFEST RAWDIR BASELINE OUTDIR
          score the tool and the landing-zone policy baseline on a frozen corpus`

func main() {
	if len(os.Args) == 6 && os.Args[1] == "bench" {
		if err := bench(os.Args[2], os.Args[3], os.Args[4], os.Args[5]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(2)
		}
		return
	}
	if len(os.Args) < 3 || !slices.Contains([]string{"scan", "check", "prove"}, os.Args[1]) {
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(2)
	}
	errors := 0
	for _, path := range os.Args[2:] {
		models, problems := load(path)
		for _, p := range problems {
			fmt.Fprintln(os.Stderr, "skipped:", p)
		}
		for _, m := range models {
			switch os.Args[1] {
			case "scan":
				for _, e := range m.Endpoints {
					fmt.Println(describe(m, e))
				}
			case "check":
				for _, f := range Check(m) {
					fmt.Println(f)
					if f.Severity == "error" {
						errors++
					}
				}
			case "prove":
				proofs, err := Prove(m)
				if err != nil {
					fmt.Fprintln(os.Stderr, err)
					os.Exit(2)
				}
				for _, p := range proofs {
					fmt.Printf("%s %s: %s from %s: as written %s, fixed %s\n", p.Loc, p.Endpoint, p.Host, p.VNet, p.Before, p.After)
				}
			}
		}
	}
	if errors > 0 {
		os.Exit(1)
	}
}

// load reads every Terraform root module and Bicep file under path. Directories that another
// directory calls as a local module are read through their callers, not on their own.
func load(path string) (models []*Model, problems []string) {
	if strings.HasSuffix(path, ".bicep") {
		m, err := readBicep(path, filepath.Dir(path))
		if err != nil {
			return nil, []string{err.Error()}
		}
		return []*Model{m}, nil
	}
	var tfDirs, bicepFiles []string
	filepath.WalkDir(path, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() && p != path && (strings.HasPrefix(d.Name(), ".") || d.Name() == "node_modules") {
			return filepath.SkipDir
		}
		switch {
		case !d.IsDir() && strings.HasSuffix(p, ".tf") && !slices.Contains(tfDirs, filepath.Dir(p)):
			tfDirs = append(tfDirs, filepath.Dir(p))
		case !d.IsDir() && strings.HasSuffix(p, ".bicep"):
			bicepFiles = append(bicepFiles, p)
		}
		return nil
	})
	called := map[string]bool{}
	for _, dir := range tfDirs {
		src, err := parseDir(dir, path, map[string]*tfSource{}, 0)
		if err != nil {
			continue
		}
		for _, c := range src.calls {
			if c.src != nil {
				abs, _ := filepath.Abs(c.src.dir)
				called[abs] = true
			}
		}
	}
	for _, dir := range tfDirs {
		if abs, _ := filepath.Abs(dir); called[abs] {
			continue
		}
		m, err := readTerraform(dir, path)
		if err != nil {
			problems = append(problems, err.Error())
			continue
		}
		models = append(models, m)
	}
	for _, f := range bicepRoots(bicepFiles) {
		m, err := readBicep(f, path)
		if err != nil {
			problems = append(problems, err.Error())
			continue
		}
		models = append(models, m)
	}
	return models, problems
}

// describe is one scan line: where the endpoint is, and what the reader worked out.
func describe(m *Model, e *Endpoint) string {
	var parts []string
	if t := m.Targets[e.Target]; t != nil {
		parts = append(parts, fmt.Sprintf("-> %s %q in %q", t.Type, t.Name, t.Region))
	}
	if len(e.Subresources) > 0 {
		parts = append(parts, "["+strings.Join(e.Subresources, ",")+"]")
	}
	switch {
	case e.HasZoneGroup:
		var names []string
		for _, id := range e.ZoneIDs {
			if z := m.Zones[id]; z != nil && z.Name != "" {
				names = append(names, z.Name)
			} else {
				names = append(names, "?")
			}
		}
		parts = append(parts, "zone group: "+strings.Join(names, ", "))
	default:
		parts = append(parts, "no zone group")
	}
	if v := m.VNets[m.VNetOf(e)]; v != nil {
		parts = append(parts, "vnet: "+v.Name)
	}
	if len(e.Unresolved) > 0 {
		parts = append(parts, "can't tell: "+strings.Join(e.Unresolved, ", "))
	}
	return fmt.Sprintf("%s %s %s", e.Loc, e.Name, strings.Join(parts, "  "))
}
