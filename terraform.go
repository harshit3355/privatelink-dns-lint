package main

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclparse"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/zclconf/go-cty/cty"
	"github.com/zclconf/go-cty/cty/convert"
	"github.com/zclconf/go-cty/cty/function"
	"github.com/zclconf/go-cty/cty/function/stdlib"
)

// Terraform resource types that can be a private link target, with the ARM type they create.
var tfTargets = map[string]string{
	"azurerm_key_vault": "microsoft.keyvault/vaults",
	"azurerm_key_vault_managed_hardware_security_module": "microsoft.keyvault/managedhsms",
	"azurerm_storage_account":                            "microsoft.storage/storageaccounts",
	"azurerm_managed_redis":                              "microsoft.cache/redisenterprise",
	"azurerm_redis_enterprise_cluster":                   "microsoft.cache/redisenterprise",
	"azurerm_redis_cache":                                "microsoft.cache/redis",
	"azurerm_recovery_services_vault":                    "microsoft.recoveryservices/vaults",
	"azurerm_cognitive_account":                          "microsoft.cognitiveservices/accounts",
	"azurerm_ai_services":                                "microsoft.cognitiveservices/accounts",
	"azurerm_container_app_environment":                  "microsoft.app/managedenvironments",
	"azurerm_mssql_server":                               "microsoft.sql/servers",
	"azurerm_sql_server":                                 "microsoft.sql/servers",
	"azurerm_cosmosdb_account":                           "microsoft.documentdb/databaseaccounts",
	"azurerm_container_registry":                         "microsoft.containerregistry/registries",
	"azurerm_search_service":                             "microsoft.search/searchservices",
	"azurerm_servicebus_namespace":                       "microsoft.servicebus/namespaces",
	"azurerm_eventhub_namespace":                         "microsoft.eventhub/namespaces",
	"azurerm_eventgrid_topic":                            "microsoft.eventgrid/topics",
	"azurerm_eventgrid_domain":                           "microsoft.eventgrid/domains",
	"azurerm_postgresql_flexible_server":                 "microsoft.dbforpostgresql/flexibleservers",
	"azurerm_postgresql_server":                          "microsoft.dbforpostgresql/servers",
	"azurerm_mysql_flexible_server":                      "microsoft.dbformysql/flexibleservers",
	"azurerm_linux_web_app":                              "microsoft.web/sites",
	"azurerm_windows_web_app":                            "microsoft.web/sites",
	"azurerm_linux_function_app":                         "microsoft.web/sites",
	"azurerm_windows_function_app":                       "microsoft.web/sites",
	"azurerm_app_service":                                "microsoft.web/sites",
	"azurerm_function_app":                               "microsoft.web/sites",
	"azurerm_app_configuration":                          "microsoft.appconfiguration/configurationstores",
	"azurerm_kubernetes_cluster":                         "microsoft.containerservice/managedclusters",
	"azurerm_machine_learning_workspace":                 "microsoft.machinelearningservices/workspaces",
	"azurerm_data_factory":                               "microsoft.datafactory/factories",
	"azurerm_synapse_workspace":                          "microsoft.synapse/workspaces",
	"azurerm_databricks_workspace":                       "microsoft.databricks/workspaces",
	"azurerm_api_management":                             "microsoft.apimanagement/service",
	"azurerm_signalr_service":                            "microsoft.signalrservice/signalr",
	"azurerm_web_pubsub":                                 "microsoft.signalrservice/webpubsub",
	"azurerm_iothub":                                     "microsoft.devices/iothubs",
	"azurerm_batch_account":                              "microsoft.batch/batchaccounts",
	"azurerm_monitor_private_link_scope":                 "microsoft.insights/privatelinkscopes",
	"azurerm_purview_account":                            "microsoft.purview/accounts",
	"azurerm_static_web_app":                             "microsoft.web/staticsites",
	"azurerm_data_protection_backup_vault":               "microsoft.dataprotection/backupvaults",
	"azurerm_healthcare_workspace":                       "microsoft.healthcareapis/workspaces",
	"azurerm_kusto_cluster":                              "microsoft.kusto/clusters",
	"azurerm_digital_twins_instance":                     "microsoft.digitaltwins/digitaltwinsinstances",
}

var tfFlavor = map[string]string{"azurerm_managed_redis": "managed", "azurerm_redis_enterprise_cluster": "enterprise", "azurerm_ai_services": "aiservices"}

// Azure Verified Modules that create a private endpoint from a private_endpoints input map:
// ARM type of the module's resource, and the subresource used when an entry doesn't name one.
var avmModules = map[string][2]string{
	"avm-res-keyvault-vault":                      {"microsoft.keyvault/vaults", "vault"},
	"avm-res-storage-storageaccount":              {"microsoft.storage/storageaccounts", ""},
	"avm-res-cognitiveservices-account":           {"microsoft.cognitiveservices/accounts", "account"},
	"avm-res-containerregistry-registry":          {"microsoft.containerregistry/registries", "registry"},
	"avm-res-documentdb-databaseaccount":          {"microsoft.documentdb/databaseaccounts", ""},
	"avm-res-sql-server":                          {"microsoft.sql/servers", "sqlServer"},
	"avm-res-search-searchservice":                {"microsoft.search/searchservices", "searchService"},
	"avm-res-servicebus-namespace":                {"microsoft.servicebus/namespaces", "namespace"},
	"avm-res-eventhub-namespace":                  {"microsoft.eventhub/namespaces", "namespace"},
	"avm-res-web-site":                            {"microsoft.web/sites", "sites"},
	"avm-res-cache-redis":                         {"microsoft.cache/redis", "redisCache"},
	"avm-res-app-managedenvironment":              {"microsoft.app/managedenvironments", "managedEnvironments"},
	"avm-res-dbforpostgresql-flexibleserver":      {"microsoft.dbforpostgresql/flexibleservers", "postgresqlServer"},
	"avm-res-appconfiguration-configurationstore": {"microsoft.appconfiguration/configurationstores", "configurationStores"},
	"avm-res-machinelearningservices-workspace":   {"microsoft.machinelearningservices/workspaces", "amlworkspace"},
	"avm-res-recoveryservices-vault":              {"microsoft.recoveryservices/vaults", "AzureBackup"},
	"avm-res-datafactory-factory":                 {"microsoft.datafactory/factories", "dataFactory"},
}

var avmSource = regexp.MustCompile(`(?i)^azure/(avm-res-[a-z0-9-]+)/azurerm`)

// tfSource is one parsed module directory.
type tfSource struct {
	dir     string
	vars    map[string]hcl.Expression // defaults (nil: no default)
	locals  map[string]hcl.Expression
	decls   []*tfDecl
	calls   []*tfCall
	outputs map[string]hcl.Expression
	cloud   string // provider "azurerm" environment, when it isn't the public cloud
}

type tfDecl struct {
	kind, typ, name string // kind is "resource" or "data"
	body            *hclsyntax.Body
	loc             Loc
}

type tfCall struct {
	name, source string
	body         *hclsyntax.Body
	loc          Loc
	src          *tfSource // local module
	avm          string    // AVM module name
}

// tfModule is one instance of a module: the root, or a call (one per for_each key / count index).
type tfModule struct {
	src      *tfSource
	prefix   string // e.g. module.a.module.b["k"].
	vars     map[string]cty.Value
	locals   map[string]cty.Value
	insts    map[*tfDecl][]*tfBlock
	children map[*tfCall][]*tfChild
	outputs  map[string]cty.Value
}

type tfChild struct {
	suffix string
	mod    *tfModule            // local module
	inputs map[string]cty.Value // module inputs (used for AVM modules)
}

// tfBlock is one instance of a resource or data block.
type tfBlock struct {
	*tfDecl
	addr   string // e.g. module.a.azurerm_x.y["k"]
	suffix string
	vals   map[string]cty.Value
	ctx    *hcl.EvalContext
	vague  bool // for_each / count couldn't be worked out
}

func (b *tfBlock) key() string { return "tf:" + b.addr }

// provider is the provider alias the block uses ("" for the default). Resources under another
// alias can be in another subscription, so the same name and resource group don't make them
// the same resource.
// ponytail: aliases handed to modules through `providers = {}` aren't followed.
func (b *tfBlock) provider() string {
	a, ok := b.body.Attributes["provider"]
	if !ok {
		return ""
	}
	t, diags := hcl.AbsTraversalForExpr(a.Expr)
	if diags.HasErrors() || len(t) < 2 {
		return ""
	}
	if s, ok := t[1].(hcl.TraverseAttr); ok {
		return s.Name
	}
	return ""
}

var tfFuncs = map[string]function.Function{
	"lower": stdlib.LowerFunc, "upper": stdlib.UpperFunc, "format": stdlib.FormatFunc, "join": stdlib.JoinFunc,
	"concat": stdlib.ConcatFunc, "replace": stdlib.ReplaceFunc, "merge": stdlib.MergeFunc, "lookup": lookupFunc,
	"element": stdlib.ElementFunc, "length": stdlib.LengthFunc, "coalesce": stdlib.CoalesceFunc, "split": stdlib.SplitFunc,
	"trimspace": stdlib.TrimSpaceFunc, "substr": stdlib.SubstrFunc, "keys": stdlib.KeysFunc, "values": stdlib.ValuesFunc,
	"flatten": stdlib.FlattenFunc, "distinct": stdlib.DistinctFunc, "contains": stdlib.ContainsFunc,
	"tolist": stdlib.MakeToFunc(cty.List(cty.DynamicPseudoType)), "toset": stdlib.MakeToFunc(cty.Set(cty.DynamicPseudoType)),
	"tomap": stdlib.MakeToFunc(cty.Map(cty.DynamicPseudoType)), "tostring": stdlib.MakeToFunc(cty.String),
	"try": tryFunc, "can": canFunc, "coalescelist": stdlib.CoalesceListFunc, "compact": stdlib.CompactFunc,
	"trimprefix": stdlib.TrimPrefixFunc, "trimsuffix": stdlib.TrimSuffixFunc, "zipmap": stdlib.ZipmapFunc,
	"regex": stdlib.RegexFunc, "regexall": stdlib.RegexAllFunc, "setunion": stdlib.SetUnionFunc, "range": stdlib.RangeFunc,
	"one": oneFunc, "startswith": startsWith, "endswith": endsWith,
}

// lookupFunc is Terraform's lookup(map, key[, default]); go-cty's version requires the default.
var lookupFunc = function.New(&function.Spec{
	Params:   []function.Parameter{{Name: "map", Type: cty.DynamicPseudoType}, {Name: "key", Type: cty.String}},
	VarParam: &function.Parameter{Name: "default", Type: cty.DynamicPseudoType},
	Type:     function.StaticReturnType(cty.DynamicPseudoType),
	Impl: func(args []cty.Value, _ cty.Type) (cty.Value, error) {
		m, k := args[0], args[1].AsString()
		switch {
		case m.Type().IsObjectType() && m.Type().HasAttribute(k):
			return m.GetAttr(k), nil
		case m.Type().IsMapType() && m.HasIndex(args[1]).True():
			return m.Index(args[1]), nil
		case len(args) > 2:
			return args[2], nil
		}
		return cty.DynamicVal, fmt.Errorf("no key %q", k)
	},
})

// tryFunc returns the first wholly known argument (evaluation errors already became unknowns).
var tryFunc = function.New(&function.Spec{
	VarParam: &function.Parameter{Name: "v", Type: cty.DynamicPseudoType, AllowUnknown: true, AllowNull: true, AllowDynamicType: true},
	Type:     function.StaticReturnType(cty.DynamicPseudoType),
	Impl: func(args []cty.Value, _ cty.Type) (cty.Value, error) {
		for _, a := range args {
			if a.IsWhollyKnown() {
				return a, nil
			}
		}
		return cty.DynamicVal, nil
	},
})

var canFunc = function.New(&function.Spec{
	Params: []function.Parameter{{Name: "v", Type: cty.DynamicPseudoType, AllowUnknown: true, AllowNull: true, AllowDynamicType: true}},
	Type:   function.StaticReturnType(cty.Bool),
	Impl: func(args []cty.Value, _ cty.Type) (cty.Value, error) {
		if !args[0].IsWhollyKnown() {
			return cty.UnknownVal(cty.Bool), nil
		}
		return cty.True, nil
	},
})

var oneFunc = function.New(&function.Spec{
	Params: []function.Parameter{{Name: "v", Type: cty.DynamicPseudoType}},
	Type:   function.StaticReturnType(cty.DynamicPseudoType),
	Impl: func(args []cty.Value, _ cty.Type) (cty.Value, error) {
		v := args[0]
		if !v.CanIterateElements() || v.LengthInt() == 0 {
			return cty.NullVal(cty.DynamicPseudoType), nil
		}
		it := v.ElementIterator()
		it.Next()
		_, e := it.Element()
		return e, nil
	},
})

func affix(f func(s, a string) bool) function.Function {
	return function.New(&function.Spec{
		Params: []function.Parameter{{Name: "s", Type: cty.String}, {Name: "a", Type: cty.String}},
		Type:   function.StaticReturnType(cty.Bool),
		Impl: func(args []cty.Value, _ cty.Type) (cty.Value, error) {
			return cty.BoolVal(f(args[0].AsString(), args[1].AsString())), nil
		},
	})
}

var startsWith, endsWith = affix(strings.HasPrefix), affix(strings.HasSuffix)

// parseDir reads the .tf files of one directory, following local module sources.
func parseDir(dir, root string, seen map[string]*tfSource, depth int) (*tfSource, error) {
	abs, _ := filepath.Abs(dir)
	if s, ok := seen[abs]; ok {
		return s, nil
	}
	s := &tfSource{dir: dir, vars: map[string]hcl.Expression{}, locals: map[string]hcl.Expression{}, outputs: map[string]hcl.Expression{}}
	seen[abs] = s
	files, _ := filepath.Glob(filepath.Join(dir, "*.tf"))
	sort.Strings(files)
	p := hclparse.NewParser()
	for _, f := range files {
		file, diags := p.ParseHCLFile(f)
		if diags.HasErrors() {
			return nil, fmt.Errorf("%s: %s", f, diags.Error())
		}
		rel, _ := filepath.Rel(root, f)
		loc := func(r hcl.Range) Loc { return Loc{filepath.ToSlash(rel), r.Start.Line} }
		for _, b := range file.Body.(*hclsyntax.Body).Blocks {
			switch {
			case b.Type == "variable" && len(b.Labels) == 1:
				s.vars[b.Labels[0]] = nil
				if a, ok := b.Body.Attributes["default"]; ok {
					s.vars[b.Labels[0]] = a.Expr
				}
			case b.Type == "provider" && len(b.Labels) == 1 && b.Labels[0] == "azurerm":
				if a, ok := b.Body.Attributes["environment"]; ok {
					if env, _ := str(value(a.Expr, nil)); env != "" && !strings.EqualFold(env, "public") {
						s.cloud = strings.ToLower(env)
					}
				}
			case b.Type == "locals":
				for n, a := range b.Body.Attributes {
					s.locals[n] = a.Expr
				}
			case b.Type == "output" && len(b.Labels) == 1:
				if a, ok := b.Body.Attributes["value"]; ok {
					s.outputs[b.Labels[0]] = a.Expr
				}
			case (b.Type == "resource" || b.Type == "data") && len(b.Labels) == 2:
				s.decls = append(s.decls, &tfDecl{kind: b.Type, typ: b.Labels[0], name: b.Labels[1], body: b.Body, loc: loc(b.DefRange())})
			case b.Type == "module" && len(b.Labels) == 1:
				c := &tfCall{name: b.Labels[0], body: b.Body, loc: loc(b.DefRange())}
				if a, ok := b.Body.Attributes["source"]; ok {
					c.source, _ = str(value(a.Expr, nil))
				}
				switch {
				case (strings.HasPrefix(c.source, "./") || strings.HasPrefix(c.source, "../")) && depth < 6 && isDir(filepath.Join(dir, c.source)):
					child, err := parseDir(filepath.Join(dir, c.source), root, seen, depth+1)
					if err != nil {
						return nil, err
					}
					c.src = child
				case avmSource.MatchString(c.source):
					c.avm = strings.ToLower(avmSource.FindStringSubmatch(c.source)[1])
				}
				s.calls = append(s.calls, c)
			}
		}
	}
	return s, nil
}

func isDir(p string) bool { st, err := os.Stat(p); return err == nil && st.IsDir() }

// readTerraform reads one root module and the local modules it calls. Values are worked out from
// variable defaults, module inputs, locals and other resources' literal attributes; a resource's id
// evaluates to "tf:<address>" so references can be followed. Anything else stays unknown.
func readTerraform(dir, root string) (*Model, error) {
	src, err := parseDir(dir, root, map[string]*tfSource{}, 0)
	if err != nil {
		return nil, err
	}
	mod := newModule(src, "", nil)
	for range 4 {
		mod.eval()
	}
	m := newModel()
	m.Cloud = src.cloud
	var blocks []*tfBlock
	var avms []*tfAVM
	mod.collect(&blocks, &avms)
	buildTerraform(m, blocks, avms)
	return m, nil
}

func newModule(src *tfSource, prefix string, inputs map[string]cty.Value) *tfModule {
	mod := &tfModule{src: src, prefix: prefix, vars: map[string]cty.Value{}, locals: map[string]cty.Value{},
		insts: map[*tfDecl][]*tfBlock{}, children: map[*tfCall][]*tfChild{}, outputs: map[string]cty.Value{}}
	mod.setInputs(inputs)
	for n := range src.locals {
		mod.locals[n] = cty.DynamicVal
	}
	return mod
}

func (mod *tfModule) setInputs(inputs map[string]cty.Value) {
	for n, e := range mod.src.vars {
		v, ok := inputs[n]
		switch {
		case ok:
		case e != nil:
			v = value(e, nil)
		default:
			v = cty.DynamicVal
		}
		mod.vars[n] = v
	}
}

// instance is one expansion of count / for_each.
type instance struct {
	suffix string
	each   map[string]cty.Value // the "each" or "count" object
	vague  bool
}

func expand(body *hclsyntax.Body, ctx *hcl.EvalContext) []instance {
	if a, ok := body.Attributes["count"]; ok {
		v := value(a.Expr, ctx)
		n, ok := 0, v.IsKnown() && !v.IsNull() && v.Type() == cty.Number
		if ok {
			f, _ := v.AsBigFloat().Int64()
			n = int(f)
		}
		if !ok || n > 100 {
			return []instance{{suffix: "[?]", each: map[string]cty.Value{"count": cty.ObjectVal(map[string]cty.Value{"index": cty.UnknownVal(cty.Number)})}, vague: true}}
		}
		var out []instance
		for i := range n {
			out = append(out, instance{suffix: fmt.Sprintf("[%d]", i), each: map[string]cty.Value{"count": cty.ObjectVal(map[string]cty.Value{"index": cty.NumberIntVal(int64(i))})}})
		}
		return out
	}
	if a, ok := body.Attributes["for_each"]; ok {
		v := value(a.Expr, ctx)
		if !v.IsWhollyKnown() || v.IsNull() || !(v.Type().IsMapType() || v.Type().IsObjectType() || v.Type().IsSetType()) || v.LengthInt() > 200 {
			return []instance{{suffix: "[?]", each: map[string]cty.Value{"each": cty.ObjectVal(map[string]cty.Value{"key": cty.UnknownVal(cty.String), "value": cty.DynamicVal})}, vague: true}}
		}
		var out []instance
		for it := v.ElementIterator(); it.Next(); {
			k, e := it.Element()
			ks, _ := str(k)
			out = append(out, instance{suffix: fmt.Sprintf("[%q]", ks), each: map[string]cty.Value{"each": cty.ObjectVal(map[string]cty.Value{"key": cty.StringVal(ks), "value": e})}})
		}
		return out
	}
	return []instance{{}}
}

func child(ctx *hcl.EvalContext, vars map[string]cty.Value) *hcl.EvalContext {
	if len(vars) == 0 {
		return ctx
	}
	c := ctx.NewChild()
	c.Variables = vars
	return c
}

var metaArgs = map[string]bool{"source": true, "version": true, "providers": true, "depends_on": true, "count": true, "for_each": true}

func (mod *tfModule) eval() {
	ctx := mod.ctx()
	for n, e := range mod.src.locals {
		mod.locals[n] = value(e, ctx)
	}
	for _, d := range mod.src.decls {
		var insts []*tfBlock
		for _, in := range expand(d.body, ctx) {
			b := &tfBlock{tfDecl: d, suffix: in.suffix, vals: map[string]cty.Value{}, ctx: child(ctx, in.each), vague: in.vague}
			b.addr = mod.prefix + d.typ + "." + d.name + in.suffix
			if d.kind == "data" {
				b.addr = mod.prefix + "data." + d.typ + "." + d.name + in.suffix
			}
			for n, a := range d.body.Attributes {
				b.vals[n] = value(a.Expr, b.ctx)
			}
			insts = append(insts, b)
		}
		mod.insts[d] = insts
	}
	for _, c := range mod.src.calls {
		old := mod.children[c]
		var kids []*tfChild
		for i, in := range expand(c.body, ctx) {
			cctx := child(ctx, in.each)
			inputs := map[string]cty.Value{}
			for n, a := range c.body.Attributes {
				if !metaArgs[n] {
					inputs[n] = value(a.Expr, cctx)
				}
			}
			k := &tfChild{suffix: in.suffix, inputs: inputs}
			if c.src != nil {
				if i < len(old) && old[i].mod != nil && old[i].suffix == in.suffix {
					k.mod = old[i].mod
					k.mod.setInputs(inputs)
				} else {
					k.mod = newModule(c.src, mod.prefix+"module."+c.name+in.suffix+".", inputs)
				}
				for range 3 {
					k.mod.eval()
				}
				octx := k.mod.ctx()
				for n, e := range c.src.outputs {
					k.mod.outputs[n] = value(e, octx)
				}
			}
			kids = append(kids, k)
		}
		mod.children[c] = kids
	}
}

// group turns instances into what a reference sees: one object, a tuple (count) or an object (for_each).
func group[T any](items []T, suffix func(T) string, val func(T) cty.Value) cty.Value {
	if len(items) == 1 && suffix(items[0]) == "" {
		return val(items[0])
	}
	if len(items) == 0 || suffix(items[0]) == "[?]" {
		return cty.DynamicVal
	}
	if strings.HasPrefix(suffix(items[0]), "[\"") {
		m := map[string]cty.Value{}
		for _, it := range items {
			s := suffix(it)
			m[strings.Trim(s[1:len(s)-1], `"`)] = val(it)
		}
		return cty.ObjectVal(m)
	}
	var l []cty.Value
	for _, it := range items {
		l = append(l, val(it))
	}
	return cty.TupleVal(l)
}

func (mod *tfModule) ctx() *hcl.EvalContext {
	res, data := map[string]map[string]cty.Value{}, map[string]map[string]cty.Value{}
	for d, insts := range mod.insts {
		v := group(insts, func(b *tfBlock) string { return b.suffix }, func(b *tfBlock) cty.Value {
			obj := map[string]cty.Value{}
			for k, v := range b.vals {
				obj[k] = v
			}
			obj["id"] = cty.StringVal(b.key())
			return cty.ObjectVal(obj)
		})
		m := res
		if d.kind == "data" {
			m = data
		}
		if m[d.typ] == nil {
			m[d.typ] = map[string]cty.Value{}
		}
		m[d.typ][d.name] = v
	}
	mods := map[string]cty.Value{}
	for c, kids := range mod.children {
		mods[c.name] = group(kids, func(k *tfChild) string { return k.suffix }, func(k *tfChild) cty.Value {
			if k.mod == nil {
				return cty.DynamicVal
			}
			return cty.ObjectVal(k.mod.outputs)
		})
	}
	v := map[string]cty.Value{"var": cty.ObjectVal(mod.vars), "local": cty.ObjectVal(mod.locals), "module": cty.ObjectVal(mods),
		"path": cty.ObjectVal(map[string]cty.Value{"module": cty.StringVal("."), "root": cty.StringVal("."), "cwd": cty.StringVal(".")})}
	d := map[string]cty.Value{}
	for t, m := range data {
		d[t] = cty.ObjectVal(m)
	}
	v["data"] = cty.ObjectVal(d)
	for t, m := range res {
		v[t] = cty.ObjectVal(m)
	}
	return &hcl.EvalContext{Variables: v, Functions: tfFuncs}
}

// tfAVM is one instance of an Azure Verified Module call.
type tfAVM struct {
	call   *tfCall
	addr   string
	inputs map[string]cty.Value
}

func (mod *tfModule) collect(blocks *[]*tfBlock, avms *[]*tfAVM) {
	for _, d := range mod.src.decls {
		*blocks = append(*blocks, mod.insts[d]...)
	}
	for _, c := range mod.src.calls {
		for _, k := range mod.children[c] {
			switch {
			case k.mod != nil:
				k.mod.collect(blocks, avms)
			case avmModules[c.avm][0] != "":
				*avms = append(*avms, &tfAVM{call: c, addr: mod.prefix + "module." + c.name + k.suffix, inputs: k.inputs})
			}
		}
	}
}

func value(e hcl.Expression, ctx *hcl.EvalContext) cty.Value {
	v, d := e.Value(ctx)
	if d.HasErrors() || v == cty.NilVal {
		return cty.DynamicVal
	}
	return v
}

func str(v cty.Value) (string, bool) {
	if v == cty.NilVal || !v.IsWhollyKnown() || v.IsNull() {
		return "", false
	}
	s, err := convert.Convert(v, cty.String)
	if err != nil {
		return "", false
	}
	return s.AsString(), true
}

func strs(v cty.Value) ([]string, bool) {
	if v == cty.NilVal || !v.IsWhollyKnown() || v.IsNull() || !(v.Type().IsListType() || v.Type().IsTupleType() || v.Type().IsSetType()) {
		return nil, false
	}
	var out []string
	for it := v.ElementIterator(); it.Next(); {
		_, e := it.Element()
		s, ok := str(e)
		if !ok {
			return nil, false
		}
		out = append(out, s)
	}
	return out, true
}

// attr reads one attribute of an object or map value; NilVal if it isn't there.
func attr(v cty.Value, name string) cty.Value {
	if v == cty.NilVal || !v.IsKnown() || v.IsNull() || !(v.Type().IsObjectType() || v.Type().IsMapType()) {
		return cty.DynamicVal
	}
	if v.Type().IsObjectType() {
		if !v.Type().HasAttribute(name) {
			return cty.NilVal
		}
		return v.GetAttr(name)
	}
	if v.HasIndex(cty.StringVal(name)).True() {
		return v.Index(cty.StringVal(name))
	}
	return cty.NilVal
}

// nb is one nested block (literal or produced by a dynamic block) with the context to evaluate it in.
type nb struct {
	body *hclsyntax.Body
	ctx  *hcl.EvalContext
	line int
}

func nestedBlocks(body *hclsyntax.Body, typ string, ctx *hcl.EvalContext) (out []nb, vague bool) {
	for _, blk := range body.Blocks {
		if blk.Type == typ {
			out = append(out, nb{blk.Body, ctx, blk.DefRange().Start.Line})
		}
		if blk.Type != "dynamic" || len(blk.Labels) != 1 || blk.Labels[0] != typ {
			continue
		}
		iter := typ
		if a, ok := blk.Body.Attributes["iterator"]; ok {
			iter = hcl.ExprAsKeyword(a.Expr)
		}
		content := nested(blk.Body, "content")
		fe, ok := blk.Body.Attributes["for_each"]
		if !ok || len(content) == 0 {
			continue
		}
		v := value(fe.Expr, ctx)
		if !v.IsWhollyKnown() || v.IsNull() || !v.CanIterateElements() {
			vague = true
			out = append(out, nb{content[0].Body, child(ctx, map[string]cty.Value{iter: cty.DynamicVal}), blk.DefRange().Start.Line})
			continue
		}
		for it := v.ElementIterator(); it.Next(); {
			k, e := it.Element()
			out = append(out, nb{content[0].Body, child(ctx, map[string]cty.Value{iter: cty.ObjectVal(map[string]cty.Value{"key": k, "value": e})}), blk.DefRange().Start.Line})
		}
	}
	return out, vague
}

func nested(body *hclsyntax.Body, typ string) []*hclsyntax.Block {
	var out []*hclsyntax.Block
	for _, b := range body.Blocks {
		if b.Type == typ {
			out = append(out, b)
		}
	}
	return out
}

// fromVar reports whether expr reads an input variable. A zone group left out or left empty by
// an input is the caller's choice: with only the defaults in view, it can't be judged.
// ponytail: direct var.x references only, not through locals.
func fromVar(expr hcl.Expression) bool {
	return slices.ContainsFunc(expr.Variables(), func(t hcl.Traversal) bool { return t.RootName() == "var" })
}

func dynamicFromVar(body *hclsyntax.Body, typ string) bool {
	for _, blk := range body.Blocks {
		if blk.Type == "dynamic" && len(blk.Labels) == 1 && blk.Labels[0] == typ {
			if fe, ok := blk.Body.Attributes["for_each"]; ok && fromVar(fe.Expr) {
				return true
			}
		}
	}
	return false
}

func attrValue(b nb, name string) cty.Value {
	if a, ok := b.body.Attributes[name]; ok {
		return value(a.Expr, b.ctx)
	}
	return cty.NilVal
}

func buildTerraform(m *Model, blocks []*tfBlock, avms []*tfAVM) {
	get := func(b *tfBlock, attr string) string { s, _ := str(b.vals[attr]); return s }
	provider := map[string]string{} // zone or VNet key -> provider alias
	// Pass 1: things endpoints point at.
	for _, b := range blocks {
		provider[b.key()] = b.provider()
		switch {
		case b.kind == "resource" && tfTargets[b.typ] != "":
			flavor := tfFlavor[b.typ]
			if flavor == "" {
				flavor = strings.ToLower(get(b, "kind")) // Foundry / Cognitive Services account kind
			}
			m.Targets[b.key()] = &Target{Key: b.key(), Type: tfTargets[b.typ], Name: get(b, "name"),
				Region: get(b, "location"), Flavor: flavor, Loc: b.loc}
		case b.typ == "azurerm_private_dns_zone":
			m.Zones[b.key()] = &Zone{Key: b.key(), Name: strings.ToLower(get(b, "name")), RG: get(b, "resource_group_name"),
				Loc: b.loc, External: b.kind == "data"}
		case b.typ == "azurerm_virtual_network":
			v := &VNet{Key: b.key(), Name: get(b, "name"), RG: get(b, "resource_group_name"), Loc: b.loc}
			v.Prefixes, _ = strs(b.vals["address_space"])
			v.setDNS(b.vals["dns_servers"])
			m.VNets[b.key()] = v
		}
	}
	for _, a := range avms {
		key := "tf:" + a.addr
		name, _ := str(a.inputs["name"])
		loc, _ := str(a.inputs["location"])
		kind, _ := str(a.inputs["kind"])
		m.Targets[key] = &Target{Key: key, Type: avmModules[a.call.avm][0], Name: name, Region: loc, Flavor: strings.ToLower(kind), Loc: a.call.loc}
	}
	vnetByName := func(name, rg, prov string) string {
		for _, k := range sortedKeys(m.VNets) {
			v := m.VNets[k]
			if v.Name != "" && v.Name == name && provider[k] == prov && (rg == "" || v.RG == "" || strings.EqualFold(v.RG, rg)) {
				return v.Key
			}
		}
		return ""
	}
	zonesNamed := func(name, rg, prov string) []*Zone {
		var out []*Zone
		for _, k := range sortedKeys(m.Zones) {
			z := m.Zones[k]
			if z.Name != "" && z.Name == strings.ToLower(name) && provider[k] == prov && (rg == "" || z.RG == "" || strings.EqualFold(z.RG, rg)) {
				out = append(out, z)
			}
		}
		return out
	}
	// zonesOf finds the zones a link or record belongs to: by ID (azurerm 5.x private_dns_zone_id)
	// or by name and resource group (earlier versions).
	// known is false when the block names a zone that can't be worked out.
	zonesOf := func(b *tfBlock, nameAttr string) (zs []*Zone, known bool) {
		for _, attr := range []string{"private_dns_zone_id", "zone_id"} {
			if v, ok := b.vals[attr]; ok && !v.IsNull() {
				if !v.IsKnown() {
					return nil, false
				}
				if z := m.Zones[m.ref(v, "zone", nil)]; z != nil {
					return []*Zone{z}, true
				}
				return nil, true
			}
		}
		name := get(b, nameAttr)
		return zonesNamed(name, get(b, "resource_group_name"), b.provider()), name != ""
	}
	// Pass 2: subnets, links, records.
	for _, b := range blocks {
		switch {
		case b.typ == "azurerm_subnet":
			m.Subnets[b.key()] = vnetByName(get(b, "virtual_network_name"), get(b, "resource_group_name"), b.provider())
		case b.kind != "resource":
		case b.typ == "azurerm_virtual_network_dns_servers":
			id, _ := str(b.vals["virtual_network_id"])
			if v := m.VNets[vnetKey(id)]; v != nil {
				v.setDNS(b.vals["dns_servers"])
			}
		case b.typ == "azurerm_private_dns_zone_virtual_network_link":
			id, idKnown := str(b.vals["virtual_network_id"])
			fallback := strings.EqualFold(get(b, "resolution_policy"), "NxDomainRedirect")
			zs, known := zonesOf(b, "private_dns_zone_name")
			if b.vague || !known || !idKnown || id == "" {
				m.VagueLinks = append(m.VagueLinks, b.loc)
			}
			for _, z := range zs {
				z.Links = append(z.Links, Link{VNet: vnetKey(id), Loc: b.loc, Fallback: fallback})
			}
		case b.typ == "azurerm_private_dns_a_record":
			ips, ok := strs(b.vals["records"])
			if !ok {
				// Only known after apply, almost always an endpoint's private_ip_address.
				// ponytail: assumed private; a public IP here would be wrongly proved private.
				ips = []string{applyTimeIP}
			}
			rec := Record{Name: strings.ToLower(get(b, "name")), IPs: ips, Loc: b.loc}
			zs, known := zonesOf(b, "zone_name")
			if !known || len(zs) == 0 {
				m.StrayRecords = append(m.StrayRecords, StrayRecord{strings.ToLower(get(b, "zone_name")), rec})
			}
			for _, z := range zs {
				z.Records = append(z.Records, rec)
			}
		}
	}
	// Pass 3: endpoints.
	for _, b := range blocks {
		if b.kind != "resource" || b.typ != "azurerm_private_endpoint" {
			continue
		}
		e := &Endpoint{Loc: b.loc, Name: b.addr}
		if b.vague {
			e.Unresolved = append(e.Unresolved, "for_each/count")
		}
		e.Subnet = m.ref(b.vals["subnet_id"], "subnet", &e.Unresolved)
		pscs, vague := nestedBlocks(b.body, "private_service_connection", b.ctx)
		if vague || len(pscs) == 0 {
			e.Unresolved = append(e.Unresolved, "private_service_connection")
		}
		for _, psc := range pscs {
			e.Target = m.ref(attrValue(psc, "private_connection_resource_id"), "target", &e.Unresolved)
			if s, ok := strs(attrValue(psc, "subresource_names")); ok {
				e.Subresources = s
			} else {
				e.Unresolved = append(e.Unresolved, "subresource_names")
			}
		}
		zgs, vague := nestedBlocks(b.body, "private_dns_zone_group", b.ctx)
		if vague || len(zgs) == 0 && dynamicFromVar(b.body, "private_dns_zone_group") {
			e.Unresolved = append(e.Unresolved, "private_dns_zone_ids")
		}
		for _, zg := range zgs {
			e.HasZoneGroup, e.ZoneGroupLoc = true, Loc{b.loc.File, zg.line}
			ids, ok := strs(attrValue(zg, "private_dns_zone_ids"))
			a := zg.body.Attributes["private_dns_zone_ids"]
			if !ok || a != nil && fromVar(a.Expr) && (len(ids) == 0 || slices.Contains(ids, "")) {
				e.Unresolved = append(e.Unresolved, "private_dns_zone_ids")
			}
			for _, id := range ids {
				e.ZoneIDs = append(e.ZoneIDs, m.ref(cty.StringVal(id), "zone", nil))
			}
		}
		m.Endpoints = append(m.Endpoints, e)
	}
	for _, a := range avms {
		m.avmEndpoints(a)
	}
}

// avmEndpoints adds one endpoint per entry of an AVM module's private_endpoints input.
func (m *Model) avmEndpoints(a *tfAVM) {
	pes, ok := a.inputs["private_endpoints"]
	if !ok || (pes.IsKnown() && (pes.IsNull() || (pes.CanIterateElements() && pes.LengthInt() == 0))) {
		return
	}
	target := "tf:" + a.addr
	if !pes.IsWhollyKnown() || !pes.CanIterateElements() {
		m.Endpoints = append(m.Endpoints, &Endpoint{Loc: a.call.loc, Name: a.addr + ".private_endpoints", Target: target, Unresolved: []string{"private_endpoints"}})
		return
	}
	manage := true
	if v, ok := a.inputs["private_endpoints_manage_dns_zone_group"]; ok && v.IsKnown() && !v.IsNull() && v.Type() == cty.Bool {
		manage = v.True()
	}
	for it := pes.ElementIterator(); it.Next(); {
		k, pe := it.Element()
		ks, _ := str(k)
		e := &Endpoint{Loc: a.call.loc, Name: fmt.Sprintf("%s.private_endpoints[%q]", a.addr, ks), Target: target}
		e.Subnet = m.ref(attr(pe, "subnet_resource_id"), "subnet", &e.Unresolved)
		sub := avmModules[a.call.avm][1]
		if s, ok := str(attr(pe, "subresource_name")); ok {
			sub = s
		}
		if sub == "" {
			e.Unresolved = append(e.Unresolved, "subresource_name")
		} else {
			e.Subresources = []string{sub}
		}
		ids := attr(pe, "private_dns_zone_resource_ids")
		if manage && ids != cty.NilVal && !(ids.IsKnown() && (ids.IsNull() || (ids.CanIterateElements() && ids.LengthInt() == 0))) {
			e.HasZoneGroup, e.ZoneGroupLoc = true, a.call.loc
			l, ok := strs(ids)
			if !ok {
				e.Unresolved = append(e.Unresolved, "private_dns_zone_ids")
			}
			for _, id := range l {
				e.ZoneIDs = append(e.ZoneIDs, m.ref(cty.StringVal(id), "zone", nil))
			}
		}
		m.Endpoints = append(m.Endpoints, e)
	}
}

// ref turns an ID value into a model key: "tf:..." stays, an ARM ID becomes an external entry.
func (m *Model) ref(v cty.Value, kind string, unresolved *[]string) string {
	id, ok := str(v)
	if !ok || id == "" || strings.Contains(id, "[?]") {
		if unresolved != nil {
			*unresolved = append(*unresolved, kind)
		}
		return ""
	}
	if strings.HasPrefix(id, "tf:") {
		return id
	}
	switch kind {
	case "subnet":
		key := strings.ToLower(id)
		if _, ok := m.Subnets[key]; !ok {
			m.Subnets[key] = vnetKey(id)
		}
		return key
	case "target":
		return m.externalTarget(id)
	}
	return m.externalZone(id)
}

// setDNS records a dns_servers value: absent or empty means Azure-provided DNS.
func (v *VNet) setDNS(val cty.Value) {
	if val == cty.NilVal || val.IsKnown() && val.IsNull() {
		return
	}
	var ok bool
	v.DNSServers, ok = strs(val)
	v.DNSUnknown = !ok
}

func vnetKey(id string) string {
	if strings.HasPrefix(id, "tf:") {
		return id
	}
	if i := strings.Index(strings.ToLower(id), "/subnets/"); i >= 0 {
		id = id[:i]
	}
	return strings.ToLower(id)
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}
