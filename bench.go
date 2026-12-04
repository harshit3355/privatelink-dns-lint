package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
)

// The benchmark runs the tool and the baseline people use today over a frozen corpus of public
// Terraform and Bicep code, and scores both against the CoreDNS proof of each endpoint as written.
//
// The baseline is the Azure Landing Zones "Deploy-Private-DNS-Zones" policy table applied
// statically: an endpoint whose zone group differs from the zones the policy assigns is flagged.
// For an endpoint without a zone group, the policy is what would add one at deployment, so the
// benchmark also counts whether the zones it would add are the ones Microsoft's table requires.

type benchUnit struct {
	Repo, Commit, Dir, Kind, URL string
	License                      *string
	Files                        []struct{ Path, Blob string }
}

type alzTable struct {
	Source  map[string]any
	Entries []struct {
		Type, GroupID string
		Zones         []string
	}
}

// zones returns the zones the policy assigns to (typ, groupID), filled in for region, or nil.
// Many built-in rules match on the groupId alone (no type in the entry), so those apply to any
// target; an entry that names the type wins over them, which is the reading most generous to the
// policy. ok is false when a zone depends on a region that isn't known.
func (a *alzTable) zones(typ, groupID, region string) (out []string, ok bool) {
	for _, typed := range []bool{true, false} {
		for _, e := range a.Entries {
			if (e.Type != "") != typed || typed && !strings.EqualFold(e.Type, typ) || !strings.EqualFold(e.GroupID, groupID) {
				continue
			}
			for _, z := range e.Zones {
				z = strings.NewReplacer("{regioncode}", "{regionCode}", "{regionname}", "{regionName}").Replace(z)
				z, err := fill(z, region)
				if err != nil {
					return nil, false
				}
				if !slices.Contains(out, z) {
					out = append(out, z)
				}
			}
		}
		if out != nil {
			return out, true
		}
	}
	return nil, true
}

type benchResult struct {
	Repo, Commit, Kind, License string
	Loc, Endpoint               string
	Type, Subresource           string `json:",omitempty"`
	ZoneGroup                   []string
	Findings                    []string `json:",omitempty"` // severity:rule
	AsWritten, Fixed            []string `json:",omitempty"` // per proved name
	Unresolved                  []string `json:",omitempty"`
	Truth                       string   // ok, broken, or "" when not proved
	Tool                        string   // flag, pass, can't tell
	Baseline                    string   // flag, pass, no row, can't tell (endpoints with a zone group)
	PolicyFix                   string   `json:",omitempty"` // right, wrong, no row (endpoints without one)
}

type parsedUnit struct {
	models   []*Model
	problems []string
	skipped  bool // read through another unit that calls it as a module
}

func readJSONL[T any](path string) ([]T, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []T
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 64<<20)
	for sc.Scan() {
		var v T
		if err := json.Unmarshal(sc.Bytes(), &v); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, sc.Err()
}

func bench(manifest, raw, baseline, outDir string) error {
	units, err := readJSONL[benchUnit](manifest)
	if err != nil {
		return err
	}
	if _, err := exec.LookPath(bicepBin()); err != nil { // or every Bicep unit would count as failed
		return fmt.Errorf("bicep CLI not found: %w", err)
	}
	var alz alzTable
	b, err := os.ReadFile(baseline)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(b, &alz); err != nil {
		return err
	}
	root := func(u *benchUnit) string {
		return filepath.Join(raw, strings.ReplaceAll(u.Repo, "/", "__"), u.Commit)
	}
	called := calledUnits(units, root)

	// Phase 1, in parallel: read every unit (Bicep compiles are the slow part).
	parsed := make([]parsedUnit, len(units))
	work := make(chan int)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for i := range work {
				parsed[i] = readUnit(&units[i], root(&units[i]), called)
				for j, pr := range parsed[i].problems { // paths relative to the repository
					pr = strings.ReplaceAll(pr, root(&units[i])+string(filepath.Separator), "")
					parsed[i].problems[j] = strings.ReplaceAll(pr, raw+string(filepath.Separator), "")
				}
				if i%200 == 0 {
					fmt.Fprintf(os.Stderr, "bench: reading unit %d\n", i)
				}
			}
		})
	}
	for i := range units {
		work <- i
	}
	close(work)
	wg.Wait()

	// Phase 2, one model at a time: checks, proof and baseline per endpoint.
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return err
	}
	out, err := os.Create(filepath.Join(outDir, "results.jsonl"))
	if err != nil {
		return err
	}
	defer out.Close()
	enc := json.NewEncoder(out)
	s := newSummary()
	for i := range units {
		u, p := &units[i], parsed[i]
		s.unit(u, p)
		for _, m := range p.models {
			proofs, err := Prove(m)
			if err != nil {
				s.count("problems", "coredns", 1)
				s.problems = append(s.problems, u.Repo+"\t"+u.Dir+"\tcoredns: "+err.Error())
			}
			for _, e := range m.Endpoints {
				r := score(u, m, e, proofs, &alz)
				s.endpoint(u, r)
				if err := enc.Encode(r); err != nil {
					return err
				}
			}
		}
		if i%100 == 0 {
			fmt.Fprintf(os.Stderr, "bench: %d/%d units\n", i, len(units))
		}
	}
	return s.write(outDir, &alz)
}

// calledUnits finds the units that another unit of the same repo and commit reads as a local
// module: Terraform directories and Bicep files. Those are scored through their callers only.
func calledUnits(units []benchUnit, root func(*benchUnit) string) map[string]bool {
	called := map[string]bool{}
	var mu sync.Mutex
	work := make(chan *benchUnit)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for u := range work {
				found := map[string]bool{}
				dir := filepath.Join(root(u), filepath.FromSlash(u.Dir))
				switch u.Kind {
				case "terraform":
					if src, err := parseDir(dir, root(u), map[string]*tfSource{}, 0); err == nil {
						for _, c := range src.calls {
							if c.src != nil {
								abs, _ := filepath.Abs(c.src.dir)
								found[abs] = true
							}
						}
					}
				case "bicep":
					files, _ := filepath.Glob(filepath.Join(dir, "*.bicep"))
					found = bicepModules(files)
				}
				mu.Lock()
				maps.Copy(called, found)
				mu.Unlock()
			}
		})
	}
	for i := range units {
		work <- &units[i]
	}
	close(work)
	wg.Wait()
	return called
}

func readUnit(u *benchUnit, root string, called map[string]bool) (p parsedUnit) {
	defer func() {
		if r := recover(); r != nil {
			p.problems = append(p.problems, fmt.Sprintf("panic: %v", r))
		}
	}()
	dir := filepath.Join(root, filepath.FromSlash(u.Dir))
	switch u.Kind {
	case "terraform":
		if abs, _ := filepath.Abs(dir); called[abs] {
			return parsedUnit{skipped: true}
		}
		m, err := readTerraform(dir, root)
		if err != nil {
			return parsedUnit{problems: []string{"terraform: " + err.Error()}}
		}
		p.models = append(p.models, m)
	case "bicep":
		files, _ := filepath.Glob(filepath.Join(dir, "*.bicep"))
		for _, f := range bicepRoots(files) {
			if abs, _ := filepath.Abs(f); called[abs] {
				continue
			}
			m, err := readBicep(f, root)
			if err != nil {
				p.problems = append(p.problems, "bicep: "+err.Error())
				continue
			}
			p.models = append(p.models, m)
		}
		if len(p.models) == 0 && len(p.problems) == 0 {
			p.skipped = true
		}
	}
	return p
}

func score(u *benchUnit, m *Model, e *Endpoint, proofs []Proof, alz *alzTable) benchResult {
	r := benchResult{Repo: u.Repo, Commit: u.Commit, Kind: u.Kind, Loc: e.Loc.String(), Endpoint: e.Name,
		Unresolved: e.Unresolved, Subresource: strings.Join(e.Subresources, ",")}
	if u.License != nil {
		r.License = *u.License
	}
	t := m.Targets[e.Target]
	if t != nil {
		r.Type = t.Type
	}
	names := []string{}
	for _, id := range e.ZoneIDs {
		if z := m.Zones[id]; z != nil && z.Name != "" {
			names = append(names, z.Name)
		} else {
			names = append(names, "?")
		}
	}
	r.ZoneGroup = names

	r.Tool = "pass"
	for _, f := range checkEndpoint(m, e) {
		r.Findings = append(r.Findings, f.Severity+":"+f.Rule)
		switch {
		case f.Severity == "error" || f.Severity == "warning":
			r.Tool = "flag"
		case f.Severity == "note" && r.Tool == "pass":
			r.Tool = "can't tell"
		}
	}
	for _, p := range proofs {
		if p.ep != e {
			continue
		}
		r.AsWritten, r.Fixed = append(r.AsWritten, p.Before.Kind), append(r.Fixed, p.After.Kind)
		if r.Truth == "" {
			r.Truth = "ok"
		}
		if p.Before.Kind != "private" {
			r.Truth = "broken"
		}
	}

	r.Baseline = "can't tell"
	if t == nil || len(e.Subresources) != 1 {
		return r
	}
	want, ok := alz.zones(t.Type, e.Subresources[0], t.Region)
	switch {
	case !ok:
		if !e.HasZoneGroup {
			r.Baseline, r.PolicyFix = "", "can't tell"
		}
	case !e.HasZoneGroup:
		r.Baseline = ""
		n := needs(m, e)
		switch {
		case len(want) == 0:
			r.PolicyFix = "no row"
		case n.err != nil:
			r.PolicyFix = "can't tell"
		case len(missing(n.Zones, want)) == 0 && !slices.ContainsFunc(want, func(z string) bool { return !n.Allows(z) }):
			r.PolicyFix = "right"
		default:
			r.PolicyFix = "wrong"
		}
	case slices.Contains(names, "?") || slices.Contains(e.Unresolved, "private_dns_zone_ids"):
	case len(want) == 0:
		r.Baseline = "no row"
	case slices.Equal(slices.Sorted(slices.Values(want)), slices.Compact(slices.Sorted(slices.Values(names)))):
		r.Baseline = "pass"
	default:
		r.Baseline = "flag"
	}
	return r
}

// summary is counts only; results.jsonl has every endpoint.
type summary struct {
	Counts   map[string]map[string]int
	Examples map[string][]string
	problems []string // "repo<TAB>dir<TAB>message", one per unit problem
}

func newSummary() *summary {
	return &summary{Counts: map[string]map[string]int{}, Examples: map[string][]string{}}
}

func (s *summary) count(group, key string, n int) {
	if s.Counts[group] == nil {
		s.Counts[group] = map[string]int{}
	}
	s.Counts[group][key] += n
}

func (s *summary) example(key string, u *benchUnit, r benchResult) {
	if len(s.Examples[key]) < 5 {
		s.Examples[key] = append(s.Examples[key], fmt.Sprintf("https://github.com/%s/blob/%s/%s", u.Repo, u.Commit, strings.Replace(r.Loc, ":", "#L", 1)))
	}
}

func (s *summary) unit(u *benchUnit, p parsedUnit) {
	s.count("units", u.Kind, 1)
	switch {
	case p.skipped:
		s.count("units", "read through a caller", 1)
	case len(p.models) == 0:
		s.count("units", "failed", 1)
	default:
		s.count("units", "read", 1)
	}
	for _, pr := range p.problems {
		kind, _, _ := strings.Cut(pr, ":")
		s.count("problems", kind, 1)
		s.problems = append(s.problems, u.Repo+"\t"+u.Dir+"\t"+strings.ReplaceAll(pr, "\n", " "))
	}
	lic := "none"
	if u.License != nil && *u.License != "" {
		lic = *u.License
	}
	s.count("licences", lic, 1)
}

func (s *summary) endpoint(u *benchUnit, r benchResult) {
	s.count("endpoints", u.Kind, 1)
	s.count("tool", r.Tool, 1)
	for _, f := range slices.Compact(slices.Sorted(slices.Values(r.Findings))) {
		s.count("findings", f, 1)
		if !strings.HasPrefix(f, "note:") {
			s.example(f, u, r)
		}
	}
	for _, x := range r.Unresolved {
		s.count("can't tell", x, 1)
	}
	if r.Truth == "" {
		s.count("truth", "not proved", 1)
		if r.PolicyFix != "" {
			s.count("no zone group, not proved: policy fix", r.PolicyFix, 1)
		}
		return
	}
	s.count("truth", r.Truth, 1)
	s.count("tool vs truth", r.Tool+" / "+r.Truth, 1)
	if r.Tool == "pass" && r.Truth == "broken" || r.Tool == "flag" && r.Truth == "ok" {
		s.example("tool disagrees with proof", u, r)
	}
	if r.PolicyFix != "" {
		s.count("no zone group: policy fix", r.PolicyFix, 1)
		if r.PolicyFix != "right" {
			s.example("policy fix "+r.PolicyFix+" ("+r.Type+"/"+r.Subresource+")", u, r)
		}
		return
	}
	s.count("baseline vs truth", r.Baseline+" / "+r.Truth, 1)
	if r.Baseline != "flag" && r.Truth == "broken" {
		s.example("baseline misses", u, r)
	}
	if r.Baseline == "flag" && r.Truth == "ok" {
		s.example("baseline false alarm", u, r)
	}
}

func (s *summary) write(dir string, alz *alzTable) error {
	b, err := json.MarshalIndent(map[string]any{"baseline": alz.Source, "counts": s.Counts, "examples": s.Examples}, "", " ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "summary.json"), append(b, '\n'), 0o644); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "problems.tsv"), []byte(strings.Join(s.problems, "\n")+"\n"), 0o644); err != nil {
		return err
	}
	var md strings.Builder
	for _, g := range slices.Sorted(maps.Keys(s.Counts)) {
		fmt.Fprintf(&md, "\n### %s\n\n| | count |\n|---|---|\n", g)
		for _, k := range slices.Sorted(maps.Keys(s.Counts[g])) {
			fmt.Fprintf(&md, "| %s | %d |\n", k, s.Counts[g][k])
		}
	}
	fmt.Print(md.String())
	return os.WriteFile(filepath.Join(dir, "summary.md"), []byte(strings.TrimSpace(md.String())+"\n"), 0o644)
}
