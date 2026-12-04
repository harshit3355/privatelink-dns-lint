// privatelink-dns-lint checks that every Azure private endpoint in Terraform has the private DNS
// zones it needs, linked where it is used, and proves each verdict with a local CoreDNS simulation.
package main

import (
	"fmt"
	"os"
)

const usage = `usage:
  privatelink-dns-lint check DIR...   report endpoints that won't resolve privately (exit 1 on errors)
  privatelink-dns-lint prove DIR...   look each endpoint up in CoreDNS, as written and with the fixes`

func main() {
	if len(os.Args) < 3 || (os.Args[1] != "check" && os.Args[1] != "prove") {
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(2)
	}
	errors := 0
	for _, dir := range os.Args[2:] {
		m, err := readTerraform(dir, dir)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(2)
		}
		switch os.Args[1] {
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
	if errors > 0 {
		os.Exit(1)
	}
}
