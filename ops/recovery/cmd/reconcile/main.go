// Command reconcile verifies synthetic aggregate fixtures offline.
package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/StealthCat/FlowWatch/ops/recovery"
)

func main() {
	target := flag.String("target", "", "new offline directory")
	backup := flag.String("backup", "", "synthetic manifest")
	changes := flag.String("changes", "", "ordered JSONL journal")
	checkpoint := flag.String("checkpoint", "", "independent current checkpoint")
	flag.Parse()
	if flag.NArg() != 0 || *target == "" || *backup == "" || *changes == "" || *checkpoint == "" {
		flag.Usage()
		os.Exit(1)
	}
	kept, excluded, err := recovery.Reconcile(*target, *backup, *changes, *checkpoint)
	if err != nil {
		fmt.Fprintln(os.Stderr, "offline verification refused")
		os.Exit(1)
	}
	fmt.Printf("Offline only. Retained %d rows, excluded %d. No partial backup hour or daily totals restored.\n", kept, excluded)
}
