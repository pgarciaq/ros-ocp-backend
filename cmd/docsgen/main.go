// Command docsgen rewrites the generated regions of committed docs pages from
// the Go code that owns those facts (#1116).
//
// Usage:
//
//	go run ./cmd/docsgen          # rewrite the marker blocks
//	go run ./cmd/docsgen -check   # fail when a block is stale (CI gate)
//	go run ./cmd/docsgen -root . # repo root (defaults to the module root)
package main

import (
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/redhatinsights/ros-ocp-backend/internal/docsgen"
)

func main() {
	var (
		check = flag.Bool("check", false, "report stale blocks and exit 1 instead of rewriting")
		root  = flag.String("root", ".", "repository root")
	)
	flag.Parse()

	changes, err := docsgen.Generate(*root, !*check)
	if err != nil {
		fmt.Fprintf(os.Stderr, "docsgen: %v\n", err)
		os.Exit(1)
	}

	if len(changes) == 0 {
		fmt.Println("docsgen: all generated blocks are current")
		return
	}

	if *check {
		for _, c := range changes {
			fmt.Fprintf(os.Stderr, "docsgen: stale block: %s (%s) — run 'make docs-generate' and commit the result\n",
				c.Path, strings.Join(c.Slugs, ", "))
		}
		os.Exit(1)
	}
	for _, c := range changes {
		fmt.Printf("docsgen: rewrote %s (%s)\n", c.Path, strings.Join(c.Slugs, ", "))
	}
}
