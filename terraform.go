package main

import (
	"fmt"
	"path/filepath"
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
	"azurerm_key_vault":                  "microsoft.keyvault/vaults",
	"azurerm_storage_account":            "microsoft.storage/storageaccounts",
	"azurerm_managed_redis":              "microsoft.cache/redisenterprise",
	"azurerm_redis_enterprise_cluster":   "microsoft.cache/redisenterprise",
	"azurerm_redis_cache":                "microsoft.cache/redis",
	"azurerm_recovery_services_vault":    "microsoft.recoveryservices/vaults",
	"azurerm_cognitive_account":          "microsoft.cognitiveservices/accounts",
	"azurerm_ai_services":                "microsoft.cognitiveservices/accounts",
	"azurerm_container_app_environment":  "microsoft.app/managedenvironments",
	"azurerm_mssql_server":               "microsoft.sql/servers",
	"azurerm_cosmosdb_account":           "microsoft.documentdb/databaseaccounts",
	"azurerm_container_registry":         "microsoft.containerregistry/registries",
	"azurerm_search_service":             "microsoft.search/searchservices",
	"azurerm_servicebus_namespace":       "microsoft.servicebus/namespaces",
	"azurerm_eventhub_namespace":         "microsoft.eventhub/namespaces",
	"azurerm_postgresql_flexible_server": "microsoft.dbforpostgresql/flexibleservers",
	"azurerm_linux_web_app":              "microsoft.web/sites",
	"azurerm_windows_web_app":            "microsoft.web/sites",
	"azurerm_linux_function_app":         "microsoft.web/sites",
	"azurerm_windows_function_app":       "microsoft.web/sites",
}

var tfFlavor = map[string]string{"azurerm_managed_redis": "managed", "azurerm_redis_enterprise_cluster": "enterprise"}

type tfBlock struct {
	kind, typ, name string // kind is "resource" or "data"
	body            *hclsyntax.Body
	loc             Loc
	vals            map[string]cty.Value
}

func (b *tfBlock) key() string {
	if b.kind == "data" {
		return "tf:data." + b.typ + "." + b.name
	}
	return "tf:" + b.typ + "." + b.name
}

var tfFuncs = map[string]function.Function{
	"lower": stdlib.LowerFunc, "upper": stdlib.UpperFunc, "format": stdlib.FormatFunc, "join": stdlib.JoinFunc,
	"concat": stdlib.ConcatFunc, "replace": stdlib.ReplaceFunc, "merge": stdlib.MergeFunc, "lookup": lookupFunc,
	"element": stdlib.ElementFunc, "length": stdlib.LengthFunc, "coalesce": stdlib.CoalesceFunc, "split": stdlib.SplitFunc,
	"trimspace": stdlib.TrimSpaceFunc, "substr": stdlib.SubstrFunc, "keys": stdlib.KeysFunc, "values": stdlib.ValuesFunc,
	"flatten": stdlib.FlattenFunc, "distinct": stdlib.DistinctFunc, "contains": stdlib.ContainsFunc,
	"tolist": stdlib.MakeToFunc(cty.List(cty.DynamicPseudoType)), "toset": stdlib.MakeToFunc(cty.Set(cty.DynamicPseudoType)),
	"tostring": stdlib.MakeToFunc(cty.String),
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

// readTerraform reads the .tf files of one module directory. Values are worked out from variable
// defaults, locals and other resources' literal attributes; a resource's id evaluates to "tf:<address>"
// so references can be followed. Anything that can't be worked out stays unknown.
func readTerraform(dir, root string) (*Model, error) {
	files, _ := filepath.Glob(filepath.Join(dir, "*.tf"))
	sort.Strings(files)
	p := hclparse.NewParser()
	vars := map[string]cty.Value{}
	localExprs := map[string]hcl.Expression{}
	var blocks []*tfBlock
	for _, f := range files {
		file, diags := p.ParseHCLFile(f)
		if diags.HasErrors() {
			return nil, fmt.Errorf("%s: %s", f, diags.Error())
		}
		rel, _ := filepath.Rel(root, f)
		for _, b := range file.Body.(*hclsyntax.Body).Blocks {
			switch {
			case b.Type == "variable" && len(b.Labels) == 1:
				vars[b.Labels[0]] = cty.DynamicVal
				if a, ok := b.Body.Attributes["default"]; ok {
					if v, d := a.Expr.Value(nil); !d.HasErrors() {
						vars[b.Labels[0]] = v
					}
				}
			case b.Type == "locals":
				for n, a := range b.Body.Attributes {
					localExprs[n] = a.Expr
				}
			case (b.Type == "resource" || b.Type == "data") && len(b.Labels) == 2:
				blocks = append(blocks, &tfBlock{kind: b.Type, typ: b.Labels[0], name: b.Labels[1], body: b.Body,
					loc: Loc{filepath.ToSlash(rel), b.DefRange().Start.Line}, vals: map[string]cty.Value{}})
			}
		}
	}
	locals := map[string]cty.Value{}
	for n := range localExprs {
		locals[n] = cty.DynamicVal
	}
	for range 5 { // references between resources and locals settle in a few passes
		ctx := evalCtx(vars, locals, blocks)
		for n, e := range localExprs {
			locals[n] = value(e, ctx)
		}
		for _, b := range blocks {
			for n, a := range b.body.Attributes {
				b.vals[n] = value(a.Expr, ctx)
			}
		}
	}
	return buildTerraform(blocks, evalCtx(vars, locals, blocks)), nil
}

func value(e hcl.Expression, ctx *hcl.EvalContext) cty.Value {
	v, d := e.Value(ctx)
	if d.HasErrors() || v == cty.NilVal {
		return cty.DynamicVal
	}
	return v
}

func evalCtx(vars, locals map[string]cty.Value, blocks []*tfBlock) *hcl.EvalContext {
	res, data := map[string]map[string]cty.Value{}, map[string]map[string]cty.Value{}
	for _, b := range blocks {
		obj := map[string]cty.Value{}
		for k, v := range b.vals {
			obj[k] = v
		}
		obj["id"] = cty.StringVal(b.key())
		m := res
		if b.kind == "data" {
			m = data
		}
		if m[b.typ] == nil {
			m[b.typ] = map[string]cty.Value{}
		}
		m[b.typ][b.name] = cty.ObjectVal(obj)
	}
	v := map[string]cty.Value{"var": cty.ObjectVal(vars), "local": cty.ObjectVal(locals)}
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

func nested(body *hclsyntax.Body, typ string) []*hclsyntax.Block {
	var out []*hclsyntax.Block
	for _, b := range body.Blocks {
		if b.Type == typ {
			out = append(out, b)
		}
	}
	return out
}

func attrValue(b *hclsyntax.Block, name string, ctx *hcl.EvalContext) cty.Value {
	if a, ok := b.Body.Attributes[name]; ok {
		return value(a.Expr, ctx)
	}
	return cty.NilVal
}

func buildTerraform(blocks []*tfBlock, ctx *hcl.EvalContext) *Model {
	m := newModel()
	get := func(b *tfBlock, attr string) string { s, _ := str(b.vals[attr]); return s }
	// Pass 1: things endpoints point at.
	for _, b := range blocks {
		switch {
		case b.kind == "resource" && tfTargets[b.typ] != "":
			m.Targets[b.key()] = &Target{Key: b.key(), Type: tfTargets[b.typ], Name: get(b, "name"),
				Region: get(b, "location"), Flavor: tfFlavor[b.typ], Loc: b.loc}
		case b.typ == "azurerm_private_dns_zone":
			m.Zones[b.key()] = &Zone{Key: b.key(), Name: strings.ToLower(get(b, "name")), RG: get(b, "resource_group_name"),
				Loc: b.loc, External: b.kind == "data"}
		case b.kind == "resource" && b.typ == "azurerm_virtual_network":
			v := &VNet{Key: b.key(), Name: get(b, "name"), RG: get(b, "resource_group_name"), Loc: b.loc}
			v.DNSServers, _ = strs(b.vals["dns_servers"])
			m.VNets[b.key()] = v
		}
	}
	vnetByName := func(name, rg string) string {
		for _, v := range m.VNets {
			if v.Name == name && (rg == "" || v.RG == "" || v.RG == rg) {
				return v.Key
			}
		}
		return ""
	}
	zonesNamed := func(name, rg string) []*Zone {
		var out []*Zone
		for _, z := range m.Zones {
			if z.Name == strings.ToLower(name) && (rg == "" || z.RG == "" || strings.EqualFold(z.RG, rg)) {
				out = append(out, z)
			}
		}
		return out
	}
	vnetKey := func(id string) string {
		if strings.HasPrefix(id, "tf:") {
			return id
		}
		if i := strings.Index(strings.ToLower(id), "/subnets/"); i >= 0 {
			id = id[:i]
		}
		return strings.ToLower(id)
	}
	// Pass 2: subnets, links, records.
	for _, b := range blocks {
		if b.kind != "resource" {
			continue
		}
		switch b.typ {
		case "azurerm_subnet":
			m.Subnets[b.key()] = vnetByName(get(b, "virtual_network_name"), get(b, "resource_group_name"))
		case "azurerm_private_dns_zone_virtual_network_link":
			id, _ := str(b.vals["virtual_network_id"])
			for _, z := range zonesNamed(get(b, "private_dns_zone_name"), get(b, "resource_group_name")) {
				z.Links = append(z.Links, Link{VNet: vnetKey(id), Loc: b.loc})
			}
		case "azurerm_private_dns_a_record":
			ips, _ := strs(b.vals["records"])
			for _, z := range zonesNamed(get(b, "zone_name"), get(b, "resource_group_name")) {
				z.Records = append(z.Records, Record{Name: strings.ToLower(get(b, "name")), IPs: ips, Loc: b.loc})
			}
		}
	}
	// Pass 3: endpoints.
	for _, b := range blocks {
		if b.kind != "resource" || b.typ != "azurerm_private_endpoint" {
			continue
		}
		e := &Endpoint{Loc: b.loc, Name: strings.TrimPrefix(b.key(), "tf:")}
		if id, ok := str(b.vals["subnet_id"]); ok {
			e.Subnet = id
			if !strings.HasPrefix(id, "tf:") {
				e.Subnet = strings.ToLower(id)
				m.Subnets[e.Subnet] = vnetKey(id)
			}
		} else {
			e.Unresolved = append(e.Unresolved, "subnet_id")
		}
		for _, psc := range nested(b.body, "private_service_connection") {
			if id, ok := str(attrValue(psc, "private_connection_resource_id", ctx)); ok {
				e.Target = id
				if !strings.HasPrefix(id, "tf:") {
					e.Target = m.externalTarget(id)
				}
			} else {
				e.Unresolved = append(e.Unresolved, "private_connection_resource_id")
			}
			if s, ok := strs(attrValue(psc, "subresource_names", ctx)); ok {
				e.Subresources = s
			} else {
				e.Unresolved = append(e.Unresolved, "subresource_names")
			}
		}
		for _, zg := range nested(b.body, "private_dns_zone_group") {
			e.HasZoneGroup, e.ZoneGroupLoc = true, Loc{b.loc.File, zg.DefRange().Start.Line}
			ids, ok := strs(attrValue(zg, "private_dns_zone_ids", ctx))
			if !ok {
				e.Unresolved = append(e.Unresolved, "private_dns_zone_ids")
			}
			for _, id := range ids {
				if !strings.HasPrefix(id, "tf:") {
					id = m.externalZone(id)
				}
				e.ZoneIDs = append(e.ZoneIDs, id)
			}
		}
		m.Endpoints = append(m.Endpoints, e)
	}
	return m
}
