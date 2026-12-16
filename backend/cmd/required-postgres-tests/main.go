package main

import (
	"flag"
	"fmt"
	"os"
	"time"

	"xirang/backend/internal/requiredpostgres"
)

func runPhase(name string, fn func() error) error {
	start := time.Now()
	err := fn()
	fmt.Fprintf(os.Stderr, "ci-phase {\"phase\":%q,\"elapsed_ms\":%d,\"ok\":%t}\n", name, time.Since(start).Milliseconds(), err == nil)
	return err
}

func main() {
	inventory := flag.String("inventory", "", "inventory JSON path")
	listOnly := flag.Bool("list-only", false, "validate inventory without executing tests")
	evidence := flag.String("evidence-dir", "", "new evidence directory")
	shard := flag.Int("shard", 0, "shard number (1-3)")
	merge := flag.String("merge-dir", "", "downloaded shard artifacts directory")
	flag.Parse()
	shardSet, mergeSet := false, false
	flag.Visit(func(f *flag.Flag) {
		if f.Name == "shard" {
			shardSet = true
		}
		if f.Name == "merge-dir" {
			mergeSet = true
		}
	})
	if *inventory == "" || flag.NArg() != 0 || (shardSet && (*shard < 1 || *shard > 3)) || (mergeSet && *merge == "") || (shardSet && mergeSet) || (*listOnly && (shardSet || mergeSet)) || ((shardSet || mergeSet) && *evidence == "") {
		fmt.Fprintln(os.Stderr, "inventory is required and positional arguments are not supported")
		os.Exit(2)
	}
	var inv requiredpostgres.Inventory
	var inventoryBytes []byte
	err := runPhase("load", func() error {
		var err error
		inventoryBytes, err = os.ReadFile(*inventory)
		if err == nil {
			inv, err = requiredpostgres.Decode(inventoryBytes)
		}
		return err
	})
	if err == nil && *merge != "" {
		err = runPhase("merge", func() error { return requiredpostgres.Merge(inv, inventoryBytes, *merge, *evidence) })
		if err != nil {
			err = fmt.Errorf("%w. All PostgreSQL shards must come from this attempt. To retry, use Re-run all jobs", err)
		}
	} else if err == nil {
		err = runPhase("census", func() error { return requiredpostgres.Census(".", inv) })
		if err == nil {
			err = runPhase("native_list", func() error { return requiredpostgres.ValidateNative(inv) })
		}
		if err == nil && !*listOnly {
			err = runPhase("execute", func() error {
				if *shard != 0 {
					return requiredpostgres.RunShard(inv, inventoryBytes, *evidence, *shard)
				}
				return requiredpostgres.Run(inv, *evidence)
			})
		}
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
