package main

import (
	"fmt"
	"maps"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/coredns/caddy"
	"github.com/coredns/coredns/core/dnsserver"
	_ "github.com/coredns/coredns/plugin/bind"
	_ "github.com/coredns/coredns/plugin/file"
	_ "github.com/coredns/coredns/plugin/forward"
	"github.com/miekg/dns"
)

// The proof runs real CoreDNS in-process. One server stands in for public DNS: each endpoint's
// public name CNAMEs into its privatelink name, which has a public A record (203.0.113.0/24).
// One server per VNet stands in for Azure-provided DNS there: it answers from the private zones
// linked to that VNet (file plugin) and forwards everything else to "public DNS". The client
// follows CNAMEs one hop at a time against the VNet's server, as Azure's recursive resolver does,
// so a privatelink name is answered from a linked zone whenever one exists.
func init() {
	dnsserver.Directives = []string{"bind", "file", "forward"}
	dnsserver.Quiet, caddy.Quiet = true, true
}

// host is one name an endpoint answers to, under one of its required zones.
type host struct {
	public string // name the client looks up, e.g. kv1.vault.azure.net
	fqdn   string // privatelink name it CNAMEs to, e.g. kv1.privatelink.vaultcore.azure.net
	label  string // record name in the private zone, e.g. kv1
	zone   string // the private zone
}

// dnsName matches names CoreDNS can load. A zone name with a typo (a space, an empty label)
// isn't one, and the endpoints using it aren't proved.
var dnsName = regexp.MustCompile(`^[a-z0-9_-]+(\.[a-z0-9_-]+)*$`)

var notDNS = regexp.MustCompile(`[^a-z0-9_.-]`)

// safe turns a stand-in for a name only known after apply ("cosmos-tf:random_pet.x") into one
// CoreDNS can load. The simulation applies it to every record and host name it writes or looks up.
func safe(name string) string { return notDNS.ReplaceAllString(name, "-") }

// simHosts are an endpoint's names as the simulation uses them; ok is false when one can't be
// loaded at all (an empty label, from a region or name that isn't known).
func simHosts(n need) (hs []host, ok bool) {
	for _, h := range slices.Concat(n.hosts, n.extra) {
		h.public, h.fqdn, h.label = safe(h.public), safe(h.fqdn), safe(h.label)
		hs = append(hs, h)
		if !dnsName.MatchString(h.public) || !dnsName.MatchString(h.fqdn) {
			return nil, false
		}
	}
	return hs, true
}

// hostFor builds the names for a target under one zone. Most services use <name>.<zone>;
// the exceptions are listed. Names that can't be known before deployment (Backup's vault ID,
// a Container Apps environment's default domain) use the resource name as a stand-in.
func hostFor(t *Target, zone string) host {
	name := strings.ToLower(t.Name)
	if name == "" {
		name = "unnamed"
	}
	label := name
	switch zone {
	case "privatelink.redis.azure.net", "privatelink.redisenterprise.cache.azure.net":
		label = name + "." + strings.ToLower(strings.ReplaceAll(t.Region, " ", ""))
	}
	public := label + "." + strings.Replace(zone, "privatelink.", "", 1)
	if zone == "privatelink.vaultcore.azure.net" {
		public = label + ".vault.azure.net"
	}
	return host{public: public, fqdn: label + "." + zone, label: label, zone: zone}
}

// Resolution is what a lookup returned: private, public, nxdomain, or an rcode / error.
type Resolution struct {
	Kind  string
	IP    string
	Chain []string
}

func (r Resolution) String() string {
	if r.IP != "" {
		return fmt.Sprintf("%s %s", strings.ToUpper(r.Kind), r.IP)
	}
	return strings.ToUpper(r.Kind)
}

// Proof is one name looked up from one VNet, as written and with the tool's fix applied.
type Proof struct {
	ep            *Endpoint
	Endpoint      string
	Loc           Loc
	Host, VNet    string
	Before, After Resolution
}

type simZone struct {
	name    string
	records map[string]string // label -> rdata ("A 10.0.0.4")
}

type world struct {
	public   map[string]*simZone   // origin -> zone
	vnets    map[string][]*simZone // VNet key -> zones linked to it
	fallback map[string][]string   // VNet key -> zones linked with NxDomainRedirect
}

// build lays out DNS as the configuration writes it, or with every endpoint fixed: its zone
// group uses exactly its required zones, each linked to the endpoint's VNet.
func build(m *Model, fixed bool) *world {
	w := &world{public: map[string]*simZone{}, vnets: map[string][]*simZone{}, fallback: map[string][]string{}}
	fb := map[string]bool{}        // zone key + "|" + VNet -> linked with fallback
	zones := map[string]*simZone{} // zone key -> contents
	links := map[string][]string{} // zone key -> VNets
	for k, z := range m.Zones {
		if !dnsName.MatchString(z.Name) {
			continue // unresolved or invalid name: the endpoints using it aren't proved
		}
		zones[k] = &simZone{name: z.Name, records: map[string]string{}}
		for _, r := range z.Records {
			if ip, err := netip.ParseAddr(r.IPs[0]); err == nil && ip.Is4() && dnsName.MatchString(safe(r.Name)) {
				zones[k].records[safe(r.Name)] = "A " + r.IPs[0]
			}
		}
		for _, l := range z.Links {
			links[k] = append(links[k], l.VNet)
			fb[k+"|"+l.VNet] = l.Fallback
		}
	}
	pub := func(origin, label, rdata string) {
		if w.public[origin] == nil {
			w.public[origin] = &simZone{name: origin, records: map[string]string{}}
		}
		w.public[origin].records[label] = rdata
	}
	for i, e := range m.Endpoints {
		n := needs(m, e)
		hosts, ok := simHosts(n)
		if n.err != nil || !n.provable() || n.dns == "" || n.dnsErr != nil || !ok {
			continue
		}
		if _, ok := w.vnets[n.dns]; !ok {
			w.vnets[n.dns] = nil // a VNet with no linked zone still gets its own resolver
		}
		ip := fmt.Sprintf("10.250.%d.%d", i/250, i%250+4)
		for j, h := range hosts {
			origin := strings.TrimPrefix(h.public, h.label+".")
			pub(origin, h.label, "CNAME "+h.fqdn+".")
			pub(h.zone, h.label, fmt.Sprintf("A 203.0.113.%d", (i*7+j)%250+1))
		}
		ids := e.ZoneIDs
		if fixed {
			for _, k := range ids { // the fix deletes a zone named like the public one (see wrong-zone)
				if z := zones[k]; z != nil && !n.Allows(z.name) && slices.ContainsFunc(hosts, func(h host) bool { return strings.HasSuffix(h.public, "."+z.name) }) {
					delete(links, k)
				}
			}
			ids = nil
			for _, z := range n.Zones {
				k := "fix:" + n.dns + ":" + z
				if zs := m.ZoneSeenBy(n.dns, z); zs != nil {
					k = zs.Key
				} else if zones[k] == nil {
					zones[k] = &simZone{name: z, records: map[string]string{}}
					links[k] = []string{n.dns}
				}
				ids = append(ids, k)
			}
		}
		for _, k := range ids {
			z := zones[k]
			if z == nil {
				continue
			}
			for _, h := range hosts {
				if strings.HasSuffix(h.fqdn, "."+z.name) {
					z.records[strings.TrimSuffix(h.fqdn, "."+z.name)] = "A " + ip
				}
			}
		}
	}
	for _, k := range slices.Sorted(maps.Keys(zones)) {
		for _, v := range links[k] {
			seen := slices.ContainsFunc(w.vnets[v], func(s *simZone) bool { return s.name == zones[k].name })
			if !seen { // Azure refuses a second link with the same zone name
				w.vnets[v] = append(w.vnets[v], zones[k])
				if fb[k+"|"+v] {
					w.fallback[v] = append(w.fallback[v], zones[k].name)
				}
			}
		}
	}
	return w
}

// freePorts returns n distinct free ports, holding each until all are picked so none repeats.
func freePorts(n int) ([]int, error) {
	var ports []int
	for tries := 0; len(ports) < n; tries++ {
		if tries > 20*n {
			return nil, fmt.Errorf("no free TCP+UDP ports on 127.0.0.1")
		}
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			return nil, err
		}
		defer l.Close()
		port := l.Addr().(*net.TCPAddr).Port
		u, err := net.ListenPacket("udp", fmt.Sprintf("127.0.0.1:%d", port))
		if err != nil {
			continue // DNS needs the UDP port too
		}
		defer u.Close()
		ports = append(ports, port)
	}
	return ports, nil
}

func writeZone(dir string, z *simZone) (string, error) {
	var b strings.Builder
	fmt.Fprintf(&b, "$ORIGIN %s.\n$TTL 30\n@ IN SOA ns.sim.invalid. hostmaster.sim.invalid. 1 3600 600 86400 30\n@ IN NS ns.sim.invalid.\n", z.name)
	for _, l := range slices.Sorted(maps.Keys(z.records)) {
		fmt.Fprintf(&b, "%s IN %s\n", l, z.records[l])
	}
	f, err := os.CreateTemp(dir, "*.db")
	if err != nil {
		return "", err
	}
	defer f.Close()
	_, err = f.WriteString(b.String())
	return f.Name(), err
}

// serve starts CoreDNS for w and returns each VNet's resolver address and a stop function.
// Each port is one server block: the file plugin answers for the zones it holds (the longest
// match wins, NXDOMAIN for names missing from a zone) and hands everything else to forward.
func (w *world) serve() (map[string]string, func(), error) {
	dir, err := os.MkdirTemp("", "pdl-sim-")
	if err != nil {
		return nil, nil, err
	}
	var cf strings.Builder
	server := func(port int, zones []*simZone, forward string, fall []string) error {
		var keys, body []string
		for i, z := range zones {
			f, err := writeZone(dir, z)
			if err != nil {
				return err
			}
			keys = append(keys, fmt.Sprintf("%s:%d", z.name, port))
			// reload 0: the periodic reload would outlive the server and the temp dir. One
			// fallthrough setting covers the whole block: NxDomainRedirect zones pass NXDOMAIN on.
			extra := ""
			if i == 0 && len(fall) > 0 {
				extra = "\n    fallthrough " + strings.Join(fall, " ")
			}
			body = append(body, fmt.Sprintf("file %s %s {\n    reload 0%s\n  }", filepath.ToSlash(f), z.name, extra))
		}
		if forward != "" {
			keys = append(keys, fmt.Sprintf(".:%d", port))
			body = append(body, "forward . "+forward)
		}
		fmt.Fprintf(&cf, "%s {\n  bind 127.0.0.1\n  %s\n}\n", strings.Join(keys, " "), strings.Join(body, "\n  "))
		return nil
	}
	ports, err := freePorts(1 + len(w.vnets))
	if err != nil {
		return nil, nil, err
	}
	var public []*simZone
	for _, o := range slices.Sorted(maps.Keys(w.public)) {
		public = append(public, w.public[o])
	}
	if err := server(ports[0], public, "", nil); err != nil {
		return nil, nil, err
	}
	addrs := map[string]string{}
	for i, v := range slices.Sorted(maps.Keys(w.vnets)) {
		addrs[v] = fmt.Sprintf("127.0.0.1:%d", ports[i+1])
		if err := server(ports[i+1], w.vnets[v], fmt.Sprintf("127.0.0.1:%d", ports[0]), w.fallback[v]); err != nil {
			return nil, nil, err
		}
	}
	inst, err := caddy.Start(caddy.CaddyfileInput{Contents: []byte(cf.String()), Filepath: "Corefile", ServerTypeName: "dns"})
	if err != nil {
		os.RemoveAll(dir)
		return nil, nil, fmt.Errorf("coredns: %w\n%s", err, cf.String())
	}
	return addrs, func() { inst.Stop(); os.RemoveAll(dir) }, nil
}

// resolve looks name up at a VNet's resolver, following CNAMEs one hop at a time.
func resolve(addr, name string) Resolution {
	var r Resolution
	c := &dns.Client{Timeout: 3 * time.Second}
	for range 8 {
		q := new(dns.Msg)
		q.SetQuestion(dns.Fqdn(name), dns.TypeA)
		in, _, err := c.Exchange(q, addr)
		if err != nil {
			return Resolution{Kind: "error", IP: err.Error(), Chain: r.Chain}
		}
		if in.Rcode == dns.RcodeNameError {
			r.Kind = "nxdomain"
			return r
		}
		next := ""
		for _, rr := range in.Answer {
			if !strings.EqualFold(rr.Header().Name, dns.Fqdn(name)) {
				continue
			}
			switch v := rr.(type) {
			case *dns.A:
				r.IP, r.Kind = v.A.String(), "public"
				if v.A.IsPrivate() {
					r.Kind = "private"
				}
				return r
			case *dns.CNAME:
				next = v.Target
			}
		}
		if next == "" {
			r.Kind = strings.ToLower(dns.RcodeToString[in.Rcode]) + " (no address)"
			return r
		}
		r.Chain = append(r.Chain, strings.TrimSuffix(next, "."))
		name = next
	}
	r.Kind = "cname loop"
	return r
}

// Prove looks up every endpoint name from the endpoint's VNet, as written and fixed.
// Endpoints the checks can't evaluate, or whose zones live outside the configuration, are skipped.
func Prove(m *Model) ([]Proof, error) {
	type job struct {
		e          *Endpoint
		from, vnet string // the endpoint's VNet, and the VNet whose resolver answers it
		h          host
	}
	var jobs []job
	for _, e := range m.Endpoints {
		n := needs(m, e)
		if n.err != nil || !n.provable() || n.vnet == "" || n.dnsErr != nil || len(e.Unresolved) > 0 || slices.ContainsFunc(e.ZoneIDs, func(k string) bool {
			z := m.Zones[k]
			return z == nil || z.External || !dnsName.MatchString(z.Name)
		}) || slices.ContainsFunc(checkEndpoint(m, e), func(f Finding) bool { return f.Rule == "unchecked" }) {
			continue // only endpoints the checks can decide are proved
		}
		hosts, ok := simHosts(n)
		if !ok {
			continue
		}
		for _, h := range hosts {
			jobs = append(jobs, job{e, n.vnet, n.dns, h})
		}
	}
	if len(jobs) == 0 {
		return nil, nil
	}
	out := make([]Proof, len(jobs))
	for pass, fixed := range []bool{false, true} {
		addrs, stop, err := build(m, fixed).serve()
		if err != nil {
			return nil, err
		}
		var wg sync.WaitGroup
		sem := make(chan struct{}, 16)
		for i, j := range jobs {
			wg.Go(func() {
				sem <- struct{}{}
				defer func() { <-sem }()
				res := resolve(addrs[j.vnet], j.h.public)
				vname := j.from
				if v := m.VNets[j.from]; v != nil {
					vname = v.Name
				}
				out[i].ep, out[i].Endpoint, out[i].Loc, out[i].Host, out[i].VNet = j.e, j.e.Name, j.e.Loc, j.h.public, vname
				if pass == 0 {
					out[i].Before = res
				} else {
					out[i].After = res
				}
			})
		}
		wg.Wait()
		stop()
	}
	return out, nil
}
