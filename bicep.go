package main

import (
	"bufio"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"maps"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Bicep is read through `bicep build --stdout` (the Bicep CLI on PATH, or $BICEP). The ARM JSON is
// evaluated by a small interpreter for the ARM template language. Anything it can't work out
// (reference() to a deployed resource, lambdas, deployment-time values) stays unknown. Each ARM
// resource is mapped back to its .bicep declaration by type and order of declaration, which is
// the order Bicep emits them in.

type unknownT struct{}

var unknown = unknownT{}

const subID = "00000000-0000-0000-0000-000000000000"

func isUnknown(v any) bool { _, ok := v.(unknownT); return ok }

// bicepSource is what one .bicep file declares, with line numbers.
type bicepSource struct {
	file, root string
	resources  map[string][]int // lowercase full type -> declaration lines, in order
	symbols    map[string]int   // symbolic name -> line (languageVersion 2.0 keys resources by it)
	modules    []bicepModule    // in order
}

type bicepModule struct {
	symbol string
	line   int
	path   string // local .bicep file, or "" for a registry module
}

var (
	bicepResource = regexp.MustCompile(`^\s*resource\s+(\w+)\s+'([^'@]+)(?:@[^']*)?'(\s+existing)?`)
	bicepModuleRe = regexp.MustCompile(`^\s*module\s+(\w+)\s+'([^']+)'`)
)

func parseBicepSource(path, root string) *bicepSource {
	rel, err := filepath.Rel(root, path)
	if err != nil {
		rel = path
	}
	s := &bicepSource{file: filepath.ToSlash(rel), root: root, resources: map[string][]int{}, symbols: map[string]int{}}
	f, err := os.Open(path)
	if err != nil {
		return s
	}
	defer f.Close()
	type open struct {
		depth int
		typ   string
	}
	var stack []open // enclosing resource declarations, for nested child types
	depth := 0
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for line := 1; sc.Scan(); line++ {
		text := sc.Text()
		for len(stack) > 0 && depth <= stack[len(stack)-1].depth {
			stack = stack[:len(stack)-1]
		}
		if m := bicepResource.FindStringSubmatch(text); m != nil {
			typ := strings.ToLower(m[2])
			if !strings.Contains(typ, ".") && len(stack) > 0 { // nested child, e.g. 'privateDnsZoneGroups'
				typ = stack[len(stack)-1].typ + "/" + typ
			}
			if m[3] == "" {
				s.resources[typ] = append(s.resources[typ], line)
				s.symbols[m[1]] = line
			}
			stack = append(stack, open{depth, typ})
		} else if m := bicepModuleRe.FindStringSubmatch(text); m != nil {
			mod := bicepModule{symbol: m[1], line: line}
			if !strings.Contains(m[2], ":") { // br:, br/public:, ts: are registries
				mod.path = filepath.Join(filepath.Dir(path), m[2])
			}
			s.modules = append(s.modules, mod)
			s.symbols[m[1]] = line
		}
		// ponytail: braces inside strings and comments are counted too; '${x}' is balanced on its line.
		depth += strings.Count(text, "{") - strings.Count(text, "}")
	}
	return s
}

// bicepModules returns the local .bicep files that other files use as modules.
func bicepModules(files []string) map[string]bool {
	out := map[string]bool{}
	for _, f := range files {
		for _, m := range parseBicepSource(f, filepath.Dir(f)).modules {
			if m.path != "" {
				abs, _ := filepath.Abs(m.path)
				out[abs] = true
			}
		}
	}
	return out
}

// bicepRoots is the files worth compiling: not a local module of another file, and mentioning
// a private endpoint itself or through its local modules. Compiling takes seconds per file, and
// a modules/ directory is mostly files that can't declare an endpoint.
// ponytail: a text match, so a registry module that creates endpoints without the caller
// saying "privateEndpoint" anywhere is missed.
func bicepRoots(files []string) []string {
	local := bicepModules(files)
	var out []string
	for _, f := range files {
		if abs, _ := filepath.Abs(f); !local[abs] && mentionsEndpoint(f, map[string]bool{}) {
			out = append(out, f)
		}
	}
	return out
}

func mentionsEndpoint(path string, seen map[string]bool) bool {
	if seen[path] {
		return false
	}
	seen[path] = true
	b, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	if strings.Contains(strings.ToLower(string(b)), "privateendpoint") {
		return true
	}
	for _, m := range parseBicepSource(path, filepath.Dir(path)).modules {
		if m.path != "" && mentionsEndpoint(m.path, seen) {
			return true
		}
	}
	return false
}

func bicepBin() string {
	if b := os.Getenv("BICEP"); b != "" {
		return b
	}
	return "bicep"
}

func bicepBuild(path string) (map[string]any, error) {
	out, err := exec.Command(bicepBin(), "build", "--stdout", path).Output()
	if err != nil {
		msg := err.Error()
		if ee, ok := err.(*exec.ExitError); ok {
			msg, _, _ = strings.Cut(strings.TrimSpace(string(ee.Stderr)), "\n")
		}
		return nil, fmt.Errorf("%s: bicep build: %s", path, msg)
	}
	var t map[string]any
	if err := json.Unmarshal(out, &t); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return t, nil
}

// armResource is one evaluated resource instance.
type armResource struct {
	typ, name, id, rg string
	body              map[string]any
	loc               Loc
	vague             bool // in a copy loop whose count isn't known
}

// readBicep compiles one .bicep file and builds the model from its ARM template.
func readBicep(path, root string) (*Model, error) {
	t, err := bicepBuild(path)
	if err != nil {
		return nil, err
	}
	var res []*armResource
	evalTemplate(t, map[string]any{}, "rg", parseBicepSource(path, root), &res)
	return buildARM(res), nil
}

// ev is the evaluation scope of one template instance.
type ev struct {
	rawParams, rawVars map[string]any
	params, vars       map[string]any // evaluated on first use
	rg                 string
	copy               map[string]int            // loop name ("" for the resource loop) -> index
	outputs            map[string]map[string]any // lowercase deployment name or symbol -> outputs
	missed             bool                      // a module's outputs were used before it was evaluated
}

func evalTemplate(t map[string]any, args map[string]any, rg string, src *bicepSource, out *[]*armResource) map[string]any {
	e := &ev{rawParams: map[string]any{}, rawVars: map[string]any{}, params: map[string]any{}, vars: map[string]any{},
		rg: rg, copy: map[string]int{}, outputs: map[string]map[string]any{}}
	if ps, ok := t["parameters"].(map[string]any); ok {
		e.rawParams = ps
	}
	if vs, ok := t["variables"].(map[string]any); ok {
		e.rawVars = vs
	}
	for k, v := range args {
		e.params[k] = v
	}
	var list []any
	var symbols []string
	switch r := t["resources"].(type) {
	case []any:
		list = r
	case map[string]any: // languageVersion 2.0
		symbols = sortedKeys(r)
		for _, k := range symbols {
			list = append(list, r[k])
		}
	}
	res := e.resources(list, symbols, src)
	if e.missed { // a module used another's outputs before it was evaluated: once more, with them
		e.missed, e.vars = false, map[string]any{}
		res = e.resources(list, symbols, src)
	}
	*out = append(*out, res...)
	outs := map[string]any{}
	o, _ := t["outputs"].(map[string]any)
	for k, v := range o {
		m, _ := v.(map[string]any)
		if c, ok := m["copy"].(map[string]any); ok {
			outs[k] = map[string]any{"value": e.loop("", c["count"], c["input"])}
		} else {
			outs[k] = map[string]any{"value": e.eval(m["value"])}
		}
	}
	return outs
}

func (e *ev) resources(list []any, symbols []string, src *bicepSource) []*armResource {
	var out []*armResource
	seen := map[string]int{}
	nmod := 0
	for i, item := range list {
		r, ok := item.(map[string]any)
		if !ok || r["existing"] == true {
			continue
		}
		typ := strings.ToLower(fmt.Sprint(r["type"]))
		loc := Loc{src.file, 0}
		var mod *bicepModule
		switch {
		case typ == "microsoft.resources/deployments":
			if symbols != nil {
				if j := slices.IndexFunc(src.modules, func(m bicepModule) bool { return m.symbol == symbols[i] }); j >= 0 {
					mod = &src.modules[j]
				}
			} else if nmod < len(src.modules) {
				mod = &src.modules[nmod]
				nmod++
			}
			if mod != nil {
				loc.Line = mod.line
			}
		case symbols != nil:
			loc.Line = src.symbols[symbols[i]]
		default:
			if lines := src.resources[typ]; seen[typ] < len(lines) {
				loc.Line = lines[seen[typ]]
			}
			seen[typ]++
		}
		idxs, vague := e.instances(r)
		for _, idx := range idxs {
			e.copy[""] = idx
			if c, ok := r["condition"]; ok && e.eval(c) == false {
				continue
			}
			var body map[string]any
			if typ == "microsoft.resources/deployments" { // the inner template is evaluated in its own scope
				body = map[string]any{"name": e.eval(r["name"]), "resourceGroup": e.eval(r["resourceGroup"])}
			} else {
				body = e.evalMap(r)
			}
			name, ok := body["name"].(string)
			if !ok {
				name = "?"
			}
			rrg := e.rg
			if g, ok := body["resourceGroup"].(string); ok {
				rrg = g
			}
			a := &armResource{typ: typ, name: name, rg: rrg, id: armIDOf(rrg, typ, name), body: body, loc: loc, vague: vague}
			if typ == "microsoft.resources/deployments" {
				sym := ""
				if symbols != nil {
					sym = symbols[i]
				}
				out = append(out, e.deploy(r, a, sym, mod, src)...)
				continue
			}
			out = append(out, a)
		}
		delete(e.copy, "")
	}
	return out
}

// deploy evaluates a nested deployment (a Bicep module) with its parameters.
func (e *ev) deploy(raw map[string]any, a *armResource, sym string, mod *bicepModule, src *bicepSource) []*armResource {
	props, _ := raw["properties"].(map[string]any)
	tmpl, _ := props["template"].(map[string]any)
	if tmpl == nil {
		return nil
	}
	args := map[string]any{}
	if ps, ok := props["parameters"].(map[string]any); ok {
		for k, v := range ps {
			if m, ok := v.(map[string]any); ok {
				args[k] = e.eval(m["value"])
			}
		}
	}
	child := &bicepSource{file: src.file, root: src.root, resources: map[string][]int{}, symbols: map[string]int{}}
	if mod != nil && mod.path != "" {
		child = parseBicepSource(mod.path, src.root)
	}
	var inner []*armResource
	outs := evalTemplate(tmpl, args, a.rg, child, &inner)
	if mod == nil || mod.path == "" { // registry or inline module: its resources point at the module line
		for _, r := range inner {
			r.loc = a.loc
		}
	}
	e.outputs[strings.ToLower(a.name)] = outs
	if sym != "" {
		e.outputs[strings.ToLower(sym)] = outs
	}
	return inner
}

// maybeSameID reports whether two different lowercased resource IDs could name the same resource:
// same provider path, and where the scopes differ, one is the deployment's own unknown one.
func maybeSameID(a, b string) bool {
	pa, pb := strings.Split(a, "/"), strings.Split(b, "/")
	if a == b || len(pa) < 7 || len(pb) < 7 || pa[1] != "subscriptions" || pb[1] != "subscriptions" ||
		pa[3] != "resourcegroups" || pb[3] != "resourcegroups" || !slices.Equal(pa[5:], pb[5:]) {
		return false
	}
	same := func(x, y, placeholder string) bool { return x == y || x == placeholder || y == placeholder }
	return same(pa[2], pb[2], subID) && same(pa[4], pb[4], "rg")
}

func armIDOf(rg, typ, name string) string {
	segs := strings.Split(typ, "/")
	names := strings.Split(name, "/")
	id := "/subscriptions/" + subID + "/resourcegroups/" + rg + "/providers/" + segs[0]
	for i := 1; i < len(segs); i++ {
		n := "?"
		if i-1 < len(names) {
			n = names[i-1]
		}
		id += "/" + segs[i] + "/" + n
	}
	return strings.ToLower(id)
}

func (e *ev) instances(r map[string]any) ([]int, bool) {
	c, ok := r["copy"].(map[string]any)
	if !ok {
		return []int{0}, false
	}
	n, ok := e.eval(c["count"]).(float64)
	if !ok || n > 100 {
		return []int{0}, true // one instance stands in for an unknown count
	}
	out := make([]int, int(n))
	for i := range out {
		out[i] = i
	}
	return out, false
}

// loop evaluates a property, variable or output copy loop.
func (e *ev) loop(name string, count, input any) any {
	n, ok := e.eval(count).(float64)
	if !ok || n > 1000 {
		return unknown
	}
	arr := []any{}
	for i := range int(n) {
		e.copy[name] = i
		arr = append(arr, e.eval(input))
	}
	delete(e.copy, name)
	return arr
}

func (e *ev) evalMap(m map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range m {
		if loops, ok := v.([]any); ok && k == "copy" { // property loops
			for _, l := range loops {
				lm, _ := l.(map[string]any)
				out[fmt.Sprint(lm["name"])] = e.loop(fmt.Sprint(lm["name"]), lm["count"], lm["input"])
			}
			continue
		}
		out[k] = e.eval(v)
	}
	return out
}

func (e *ev) eval(v any) any {
	switch x := v.(type) {
	case string:
		if strings.HasPrefix(x, "[[") {
			return x[1:]
		}
		if strings.HasPrefix(x, "[") && strings.HasSuffix(x, "]") {
			p := &parser{s: x[1 : len(x)-1], e: e}
			r := p.expr()
			if p.err || p.i < len(p.s) {
				return unknown
			}
			return r
		}
		return x
	case map[string]any:
		return e.evalMap(x)
	case []any:
		out := make([]any, len(x))
		for i, y := range x {
			out[i] = e.eval(y)
		}
		return out
	}
	return v
}

func (e *ev) param(name string) any {
	if v, ok := e.params[name]; ok {
		return v
	}
	e.params[name] = unknown // guards cycles
	var v any = unknown
	if p, ok := e.rawParams[name].(map[string]any); ok {
		if d, ok := p["defaultValue"]; ok {
			v = e.eval(d)
		} else if p["nullable"] == true {
			v = nil
		}
	}
	e.params[name] = v
	return v
}

func (e *ev) variable(name string) any {
	if v, ok := e.vars[name]; ok {
		return v
	}
	e.vars[name] = unknown // guards cycles
	var v any = unknown
	if raw, ok := e.rawVars[name]; ok {
		v = e.eval(raw)
	} else if loops, ok := e.rawVars["copy"].([]any); ok { // variable loops
		for _, l := range loops {
			if lm, _ := l.(map[string]any); fmt.Sprint(lm["name"]) == name {
				v = e.loop(name, lm["count"], lm["input"])
			}
		}
	}
	e.vars[name] = v
	return v
}

// parser evaluates one ARM expression while it parses it.
type parser struct {
	s   string
	i   int
	e   *ev
	err bool
}

func (p *parser) ws() {
	for p.i < len(p.s) && p.s[p.i] == ' ' {
		p.i++
	}
}

func (p *parser) fail() any {
	p.err, p.i = true, len(p.s)
	return unknown
}

func (p *parser) expr() any {
	v := p.primary()
	for !p.err {
		p.ws()
		if p.i >= len(p.s) {
			return v
		}
		switch p.s[p.i] {
		case '.':
			p.i++
			optional := p.i < len(p.s) && p.s[p.i] == '?'
			if optional {
				p.i++
			}
			v = member(v, p.ident(), optional)
		case '[':
			p.i++
			p.ws()
			optional := p.i < len(p.s) && p.s[p.i] == '?'
			if optional {
				p.i++
			}
			k := p.expr()
			p.ws()
			if p.i >= len(p.s) || p.s[p.i] != ']' {
				return p.fail()
			}
			p.i++
			v = index(v, k, optional)
		default:
			return v
		}
	}
	return unknown
}

func (p *parser) ident() string {
	start := p.i
	for p.i < len(p.s) && (isAlnum(p.s[p.i]) || strings.IndexByte("_$#", p.s[p.i]) >= 0) {
		p.i++
	}
	return p.s[start:p.i]
}

func isAlnum(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}

func (p *parser) primary() any {
	p.ws()
	if p.i >= len(p.s) {
		return p.fail()
	}
	switch c := p.s[p.i]; {
	case c == '\'':
		var b strings.Builder
		for p.i++; p.i < len(p.s); p.i++ {
			if p.s[p.i] != '\'' {
				b.WriteByte(p.s[p.i])
			} else if p.i+1 < len(p.s) && p.s[p.i+1] == '\'' {
				b.WriteByte('\'')
				p.i++
			} else {
				p.i++
				return b.String()
			}
		}
		return p.fail()
	case c == '-' || c >= '0' && c <= '9':
		start := p.i
		for p.i++; p.i < len(p.s) && (p.s[p.i] >= '0' && p.s[p.i] <= '9' || p.s[p.i] == '.'); p.i++ {
		}
		f, err := strconv.ParseFloat(p.s[start:p.i], 64)
		if err != nil {
			return p.fail()
		}
		return f
	}
	name := p.ident()
	p.ws()
	if name == "" || p.i >= len(p.s) || p.s[p.i] != '(' {
		return p.fail()
	}
	p.i++
	var args []any
	for {
		p.ws()
		if p.i >= len(p.s) {
			return p.fail()
		}
		if p.s[p.i] == ')' {
			p.i++
			break
		}
		if strings.HasPrefix(p.s[p.i:], "lambda(") { // lambdas aren't evaluated
			p.skipBalanced()
			args = append(args, unknown)
		} else {
			args = append(args, p.expr())
		}
		p.ws()
		if p.i < len(p.s) && p.s[p.i] == ',' {
			p.i++
		}
		if p.err {
			return unknown
		}
	}
	return p.e.call(strings.ToLower(name), args)
}

func (p *parser) skipBalanced() {
	depth, inStr := 0, false
	for p.i < len(p.s) {
		c := p.s[p.i]
		p.i++
		switch {
		case c == '\'':
			inStr = !inStr
		case inStr:
		case c == '(':
			depth++
		case c == ')':
			if depth--; depth == 0 {
				return
			}
		}
	}
}

// member reads a property; ARM property names are case-insensitive.
func member(v any, name string, optional bool) any {
	m, ok := v.(map[string]any)
	if !ok {
		if v == nil && optional {
			return nil
		}
		return unknown
	}
	if x, ok := m[name]; ok {
		return x
	}
	for k, x := range m {
		if strings.EqualFold(k, name) {
			return x
		}
	}
	if optional {
		return nil
	}
	return unknown
}

func index(v, k any, optional bool) any {
	switch x := v.(type) {
	case []any:
		if f, ok := k.(float64); ok && f >= 0 && int(f) < len(x) {
			return x[int(f)]
		}
	case map[string]any:
		if s, ok := k.(string); ok {
			return member(x, s, optional)
		}
	case nil:
		if optional {
			return nil
		}
	}
	return unknown
}

func toStr(v any) (string, bool) {
	switch x := v.(type) {
	case string:
		return x, true
	case float64:
		if x == math.Trunc(x) {
			return strconv.Itoa(int(x)), true
		}
		return strconv.FormatFloat(x, 'f', -1, 64), true
	case bool:
		return strconv.FormatBool(x), true
	}
	return "", false
}

// hash stands in for uniqueString() and guid(): deterministic, not Azure's algorithm.
func hash(args []any) string {
	h := fnv.New128a()
	for _, a := range args {
		fmt.Fprint(h, a, "|")
	}
	return hex.EncodeToString(h.Sum(nil))
}

var formatArg = regexp.MustCompile(`\{(\d+)(:[^}]*)?\}`)

// call evaluates one ARM template function. An unknown argument makes the result unknown,
// except for the functions that pick between their arguments.
func (e *ev) call(name string, args []any) any {
	str := func(i int) string { s, _ := toStr(args[i]); return s }
	switch name {
	case "parameters":
		return e.param(str(0))
	case "variables":
		return e.variable(str(0))
	case "if":
		if len(args) == 3 {
			if b, ok := args[0].(bool); ok {
				if b {
					return args[1]
				}
				return args[2]
			}
		}
		return unknown
	case "coalesce":
		for _, a := range args {
			if isUnknown(a) || a != nil {
				return a
			}
		}
		return nil
	case "tryget":
		v := args[0]
		for _, k := range args[1:] {
			v = index(v, k, true)
		}
		return v
	case "null":
		return nil
	case "true":
		return true
	case "false":
		return false
	case "copyindex":
		loop, off := "", 0.0
		for _, a := range args {
			switch x := a.(type) {
			case string:
				loop = x
			case float64:
				off = x
			}
		}
		if i, ok := e.copy[loop]; ok {
			return float64(i) + off
		}
		return unknown
	case "resourcegroup":
		return map[string]any{"name": e.rg, "location": unknown, "id": "/subscriptions/" + subID + "/resourceGroups/" + e.rg}
	case "subscription":
		return map[string]any{"subscriptionId": subID, "id": "/subscriptions/" + subID, "tenantId": subID}
	case "tenant":
		return map[string]any{"tenantId": subID}
	case "environment":
		return map[string]any{"name": "AzureCloud", "suffixes": map[string]any{
			"storage": "core.windows.net", "sqlServerHostname": ".database.windows.net", "keyvaultDns": ".vault.azure.net",
			"acrLoginServer": ".azurecr.io"}}
	case "reference":
		s, ok := args[0].(string)
		if !ok {
			return unknown
		}
		key := strings.ToLower(s)
		if t, n, _, ok := armID(s); ok {
			if t != "microsoft.resources/deployments" {
				return unknown
			}
			key = strings.ToLower(n)
		} else if strings.Contains(s, "/") {
			return unknown
		}
		if o, ok := e.outputs[key]; ok {
			return map[string]any{"outputs": o}
		}
		e.missed = true
		return unknown
	}
	if slices.ContainsFunc(args, isUnknown) {
		return unknown
	}
	switch name {
	case "concat":
		if len(args) > 0 {
			if _, ok := args[0].([]any); ok {
				var out []any
				for _, a := range args {
					l, _ := a.([]any)
					out = append(out, l...)
				}
				return out
			}
		}
		var b strings.Builder
		for _, a := range args {
			s, ok := toStr(a)
			if !ok {
				return unknown
			}
			b.WriteString(s)
		}
		return b.String()
	case "format":
		return formatArg.ReplaceAllStringFunc(str(0), func(m string) string {
			i, _ := strconv.Atoi(formatArg.FindStringSubmatch(m)[1])
			if i+1 < len(args) {
				s, _ := toStr(args[i+1])
				return s
			}
			return m
		})
	case "tolower":
		return strings.ToLower(str(0))
	case "toupper":
		return strings.ToUpper(str(0))
	case "string":
		if s, ok := toStr(args[0]); ok {
			return s
		}
		b, _ := json.Marshal(args[0])
		return string(b)
	case "replace":
		return strings.ReplaceAll(str(0), str(1), str(2))
	case "trim":
		return strings.TrimSpace(str(0))
	case "substring":
		s := str(0)
		start, _ := args[1].(float64)
		n := float64(len(s)) - start
		if len(args) > 2 {
			n, _ = args[2].(float64)
		}
		if start < 0 || n < 0 || int(start+n) > len(s) {
			return unknown
		}
		return s[int(start):int(start+n)]
	case "split":
		var out []any
		for _, p := range strings.Split(str(0), str(1)) {
			out = append(out, p)
		}
		return out
	case "join":
		l, _ := args[0].([]any)
		var parts []string
		for _, x := range l {
			s, _ := toStr(x)
			parts = append(parts, s)
		}
		return strings.Join(parts, str(1))
	case "first", "last":
		switch x := args[0].(type) {
		case []any:
			if len(x) == 0 {
				return nil
			}
			if name == "first" {
				return x[0]
			}
			return x[len(x)-1]
		case string:
			if x == "" {
				return ""
			}
			if name == "first" {
				return x[:1]
			}
			return x[len(x)-1:]
		}
		return unknown
	case "length":
		switch x := args[0].(type) {
		case []any:
			return float64(len(x))
		case string:
			return float64(len(x))
		case map[string]any:
			return float64(len(x))
		}
		return unknown
	case "empty":
		switch x := args[0].(type) {
		case nil:
			return true
		case []any:
			return len(x) == 0
		case string:
			return x == ""
		case map[string]any:
			return len(x) == 0
		}
		return unknown
	case "contains":
		switch x := args[0].(type) {
		case string:
			return strings.Contains(x, str(1))
		case []any:
			return slices.ContainsFunc(x, func(y any) bool { return fmt.Sprint(y) == fmt.Sprint(args[1]) })
		case map[string]any:
			return member(x, str(1), true) != nil
		}
		return unknown
	case "equals":
		return fmt.Sprint(args[0]) == fmt.Sprint(args[1])
	case "not":
		if b, ok := args[0].(bool); ok {
			return !b
		}
		return unknown
	case "and", "or":
		res := name == "and"
		for _, a := range args {
			b, ok := a.(bool)
			if !ok {
				return unknown
			}
			if name == "and" {
				res = res && b
			} else {
				res = res || b
			}
		}
		return res
	case "createobject":
		m := map[string]any{}
		for i := 0; i+1 < len(args); i += 2 {
			m[str(i)] = args[i+1]
		}
		return m
	case "createarray":
		return args
	case "array":
		if l, ok := args[0].([]any); ok {
			return l
		}
		return args
	case "union", "shallowmerge":
		if name == "shallowmerge" {
			args, _ = args[0].([]any)
		}
		if len(args) > 0 {
			if _, ok := args[0].([]any); ok {
				var out []any
				for _, a := range args {
					l, _ := a.([]any)
					for _, x := range l {
						if !slices.ContainsFunc(out, func(y any) bool { return fmt.Sprint(y) == fmt.Sprint(x) }) {
							out = append(out, x)
						}
					}
				}
				return out
			}
		}
		m := map[string]any{}
		for _, a := range args {
			am, _ := a.(map[string]any)
			for k, v := range am {
				m[k] = v
			}
		}
		return m
	case "items":
		m, _ := args[0].(map[string]any)
		var out []any
		for _, k := range sortedKeys(m) {
			out = append(out, map[string]any{"key": k, "value": m[k]})
		}
		return out
	case "range":
		a, _ := args[0].(float64)
		n, _ := args[1].(float64)
		var out []any
		for i := range int(n) {
			out = append(out, a+float64(i))
		}
		return out
	case "int":
		if f, ok := args[0].(float64); ok {
			return f
		}
		f, err := strconv.ParseFloat(str(0), 64)
		if err != nil {
			return unknown
		}
		return f
	case "bool":
		if b, ok := args[0].(bool); ok {
			return b
		}
		return strings.EqualFold(str(0), "true")
	case "json":
		var v any
		if json.Unmarshal([]byte(str(0)), &v) != nil {
			return unknown
		}
		return v
	case "startswith":
		return strings.HasPrefix(strings.ToLower(str(0)), strings.ToLower(str(1)))
	case "endswith":
		return strings.HasSuffix(strings.ToLower(str(0)), strings.ToLower(str(1)))
	case "indexof":
		return float64(strings.Index(strings.ToLower(str(0)), strings.ToLower(str(1))))
	case "greater", "less", "greaterorequals", "lessorequals":
		a, ok1 := args[0].(float64)
		b, ok2 := args[1].(float64)
		if !ok1 || !ok2 {
			return unknown
		}
		return map[string]bool{"greater": a > b, "less": a < b, "greaterorequals": a >= b, "lessorequals": a <= b}[name]
	case "uniquestring":
		return hash(args)[:13]
	case "guid":
		h := hash(args)
		return h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
	case "take", "skip":
		n, _ := args[1].(float64)
		switch x := args[0].(type) {
		case []any:
			k := max(0, min(int(n), len(x)))
			if name == "take" {
				return x[:k]
			}
			return x[k:]
		case string:
			k := max(0, min(int(n), len(x)))
			if name == "take" {
				return x[:k]
			}
			return x[k:]
		}
		return unknown
	case "resourceid", "subscriptionresourceid", "tenantresourceid", "extensionresourceid":
		return e.resourceID(name, args)
	}
	return unknown
}

// resourceID builds what resourceId() and friends return, with this tool's fixed subscription.
func (e *ev) resourceID(name string, args []any) any {
	var ss []string
	for _, a := range args {
		s, ok := toStr(a)
		if !ok {
			return unknown
		}
		ss = append(ss, s)
	}
	prefix := ""
	if name == "extensionresourceid" && len(ss) > 1 {
		prefix, ss = ss[0], ss[1:]
	}
	t := slices.IndexFunc(ss, func(s string) bool {
		ns, _, ok := strings.Cut(s, "/")
		return ok && strings.Contains(ns, ".")
	})
	if t < 0 || len(ss)-t-1 != strings.Count(ss[t], "/") {
		return unknown
	}
	sub, rg := subID, e.rg
	if t >= 1 {
		rg = ss[t-1]
	}
	if t >= 2 {
		sub = ss[t-2]
	}
	switch name {
	case "resourceid":
		prefix = "/subscriptions/" + sub + "/resourceGroups/" + rg
	case "subscriptionresourceid":
		prefix = "/subscriptions/" + ss[0]
		if t == 0 {
			prefix = "/subscriptions/" + subID
		}
	}
	segs := strings.Split(ss[t], "/")
	id := prefix + "/providers/" + segs[0]
	for i, n := range ss[t+1:] {
		id += "/" + segs[i+1] + "/" + n
	}
	return id
}

// buildARM turns evaluated ARM resources into the model.
func buildARM(res []*armResource) *Model {
	m := newModel()
	get := func(v any, path ...string) any {
		for _, p := range path {
			v = member(v, p, true)
		}
		return v
	}
	s := func(v any) string { x, _ := toStr(v); return x }
	key := func(v any) string { x, _ := v.(string); return strings.ToLower(x) }
	last := func(name string) string { return name[strings.LastIndex(name, "/")+1:] }
	parent := func(id string) string { return id[:strings.LastIndex(id[:strings.LastIndex(id, "/")], "/")] }
	tableTypes := map[string]bool{}
	for _, sv := range table.Services {
		tableTypes[sv.Type] = true
	}
	for _, r := range res {
		switch {
		case tableTypes[r.typ]:
			t := &Target{Key: r.id, Type: r.typ, Name: last(r.name), Region: s(r.body["location"]), Loc: r.loc,
				Flavor: strings.ToLower(s(r.body["kind"]))} // Foundry / Cognitive Services account kind
			if r.typ == "microsoft.cache/redisenterprise" {
				switch sku := strings.ToLower(s(get(r.body, "sku", "name"))); {
				case strings.HasPrefix(sku, "enterprise"):
					t.Flavor = "enterprise"
				case sku != "":
					t.Flavor = "managed"
				}
			}
			m.Targets[r.id] = t
		case r.typ == "microsoft.network/privatednszones":
			z := &Zone{Key: r.id, Name: strings.ToLower(last(r.name)), RG: r.rg, Loc: r.loc}
			if z.Name == "?" {
				z.Name = ""
			}
			m.Zones[r.id] = z
		case r.typ == "microsoft.network/virtualnetworks":
			v := &VNet{Key: r.id, Name: last(r.name), RG: r.rg, Loc: r.loc}
			if l, ok := get(r.body, "properties", "addressSpace", "addressPrefixes").([]any); ok {
				for _, x := range l {
					v.Prefixes = append(v.Prefixes, s(x))
				}
			}
			switch l := get(r.body, "properties", "dhcpOptions", "dnsServers").(type) {
			case nil:
			case []any:
				for _, x := range l {
					ip, ok := x.(string)
					v.DNSServers, v.DNSUnknown = append(v.DNSServers, ip), v.DNSUnknown || !ok
				}
			default:
				v.DNSUnknown = true
			}
			m.VNets[r.id] = v
			if l, ok := get(r.body, "properties", "subnets").([]any); ok {
				for _, sn := range l {
					m.Subnets[r.id+"/subnets/"+strings.ToLower(s(get(sn, "name")))] = r.id
				}
			}
		case r.typ == "microsoft.network/virtualnetworks/subnets":
			m.Subnets[r.id] = vnetKey(r.id)
		}
	}
	for _, r := range res {
		z := m.Zones[parent(r.id)]
		switch {
		case z == nil && r.typ == "microsoft.network/privatednszones/a": // an `existing` zone, or one whose name is unknown
			zone, label, _ := strings.Cut(r.name, "/")
			m.StrayRecords = append(m.StrayRecords, StrayRecord{strings.ToLower(strings.Trim(zone, "?")),
				Record{Name: strings.ToLower(strings.Trim(label, "?")), IPs: []string{applyTimeIP}, Loc: r.loc}})
		case z == nil:
		case r.typ == "microsoft.network/privatednszones/virtualnetworklinks":
			z.Links = append(z.Links, Link{VNet: vnetKey(key(get(r.body, "properties", "virtualNetwork", "id"))), Loc: r.loc,
				Fallback: strings.EqualFold(s(get(r.body, "properties", "resolutionPolicy")), "NxDomainRedirect")})
		case r.typ == "microsoft.network/privatednszones/a":
			rec := Record{Name: strings.ToLower(strings.Trim(last(r.name), "?")), Loc: r.loc}
			if l, ok := get(r.body, "properties", "aRecords").([]any); ok {
				for _, a := range l {
					rec.IPs = append(rec.IPs, s(get(a, "ipv4Address")))
				}
			}
			z.Records = append(z.Records, rec)
		}
	}
	byID := map[string]*Endpoint{}
	ids := map[string]int{}
	for _, r := range res {
		ids[r.id]++
	}
	for _, r := range res {
		if r.typ != "microsoft.network/privateendpoints" {
			continue
		}
		e := &Endpoint{Loc: r.loc, Name: r.name}
		if r.vague {
			e.Unresolved = append(e.Unresolved, "for_each/count")
		}
		if ids[r.id] > 1 { // names that can't be worked out: which zone group is whose is unknown
			e.Unresolved = append(e.Unresolved, "private_dns_zone_ids")
		}
		if e.Subnet = key(get(r.body, "properties", "subnet", "id")); e.Subnet == "" {
			e.Unresolved = append(e.Unresolved, "subnet")
		} else if _, ok := m.Subnets[e.Subnet]; !ok {
			m.Subnets[e.Subnet] = vnetKey(e.Subnet)
		}
		conns, _ := get(r.body, "properties", "privateLinkServiceConnections").([]any)
		if len(conns) == 0 {
			conns, _ = get(r.body, "properties", "manualPrivateLinkServiceConnections").([]any)
		}
		if len(conns) == 0 {
			e.Unresolved = append(e.Unresolved, "private_service_connection")
		}
		for _, c := range conns {
			switch id := key(get(c, "properties", "privateLinkServiceId")); {
			case id == "":
				e.Unresolved = append(e.Unresolved, "target")
			case m.Targets[id] != nil:
				e.Target = id
			default:
				e.Target = m.externalTarget(id)
			}
			l, ok := get(c, "properties", "groupIds").([]any)
			if !ok {
				e.Unresolved = append(e.Unresolved, "subresource_names")
			}
			for _, g := range l {
				e.Subresources = append(e.Subresources, s(g))
			}
		}
		m.Endpoints = append(m.Endpoints, e)
		if ids[r.id] == 1 {
			byID[r.id] = e
		}
	}
	// The deployment's own subscription and resource group aren't known, so an ID built from them
	// (resourceId('...', vnetName)) may or may not name the same VNet as a literal ID with the same
	// name: links that depend on it can't be judged.
	vnets := slices.Collect(maps.Values(m.Subnets))
	for _, k := range sortedKeys(m.Zones) {
		for _, l := range m.Zones[k].Links {
			if !slices.Contains(vnets, l.VNet) && slices.ContainsFunc(vnets, func(v string) bool { return maybeSameID(v, l.VNet) }) {
				m.VagueLinks = append(m.VagueLinks, l.Loc)
			}
		}
	}
	for _, r := range res {
		e := byID[parent(r.id)]
		if r.typ != "microsoft.network/privateendpoints/privatednszonegroups" || e == nil {
			continue
		}
		e.HasZoneGroup, e.ZoneGroupLoc = true, r.loc
		cfgs, ok := get(r.body, "properties", "privateDnsZoneConfigs").([]any)
		if !ok {
			e.Unresolved = append(e.Unresolved, "private_dns_zone_ids")
		}
		for _, c := range cfgs {
			id := key(get(c, "properties", "privateDnsZoneId"))
			if id == "" {
				e.Unresolved = append(e.Unresolved, "private_dns_zone_ids")
				continue
			}
			if m.Zones[id] == nil {
				id = m.externalZone(id)
			}
			e.ZoneIDs = append(e.ZoneIDs, id)
		}
	}
	return m
}
